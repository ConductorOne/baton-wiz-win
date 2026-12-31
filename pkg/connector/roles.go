package connector

import (
	"context"
	"fmt"
	"slices"
	"sync"

	v2 "github.com/conductorone/baton-sdk/pb/c1/connector/v2"
	"github.com/conductorone/baton-sdk/pkg/annotations"
	ent "github.com/conductorone/baton-sdk/pkg/types/entitlement"
	"github.com/conductorone/baton-sdk/pkg/types/grant"
	"github.com/conductorone/baton-sdk/pkg/types/resource"
	"github.com/conductorone/baton-wiz-win/pkg/wiz"
	"github.com/grpc-ecosystem/go-grpc-middleware/logging/zap/ctxzap"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	roleExclusionGroup = "wiz-role"

	// maxExclusionGroupSize is the SDK limit. A larger group fails the sync.
	maxExclusionGroupSize = 50
)

type roleBuilder struct {
	client   wiz.Client
	updateMu *sync.Mutex
}

func (r *roleBuilder) ResourceType(ctx context.Context) *v2.ResourceType {
	return roleResourceType
}

// List returns roles from Wiz as resource objects, one page at a time.
func (r *roleBuilder) List(ctx context.Context, parentResourceID *v2.ResourceId, attr resource.SyncOpAttrs) ([]*v2.Resource, *resource.SyncOpResults, error) {
	var resources []*v2.Resource

	// Get the page token from the sync attributes
	var cursor *string
	if attr.PageToken.Token != "" {
		cursor = &attr.PageToken.Token
	}

	// Fetch one page of roles
	resp, err := r.client.ListUserRoles(ctx, cursor)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to list roles: %w", err)
	}

	for _, role := range resp.Nodes {
		roleResource, err := resource.NewRoleResource(
			role.Name,
			roleResourceType,
			role.ID,
			[]resource.RoleTraitOption{},
		)
		if err != nil {
			return nil, nil, fmt.Errorf("wiz-connector: failed to create role resource: %w", err)
		}

		resources = append(resources, roleResource)
	}

	// Prepare the sync results with next page token if there are more pages
	syncResults := &resource.SyncOpResults{}
	if resp.PageInfo.HasNextPage {
		syncResults.NextPageToken = resp.PageInfo.EndCursor
	}

	return resources, syncResults, nil
}

// StaticEntitlements returns a static "member" entitlement template for all roles.
func (r *roleBuilder) StaticEntitlements(ctx context.Context, _ resource.SyncOpAttrs) ([]*v2.Entitlement, *resource.SyncOpResults, error) {
	roles, err := r.client.ListUserRoles(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to count roles: %w", err)
	}

	opts := []ent.EntitlementOption{
		ent.WithDisplayName("Role Member"),
		ent.WithDescription("Has this Wiz role. A Wiz user has at most one role: granting replaces the current role, and revoking removes the role assigned in Wiz."),
		ent.WithGrantableTo(userResourceType),
	}
	if len(roles.Nodes) <= maxExclusionGroupSize {
		opts = append(opts, ent.WithExclusionGroup(roleExclusionGroup))
	} else {
		ctxzap.Extract(ctx).Debug("wiz-connector: too many roles for an exclusion group; roles will not be marked as mutually exclusive",
			zap.Int("role_count", len(roles.Nodes)), zap.Int("limit", maxExclusionGroupSize))
	}

	return []*v2.Entitlement{ent.NewAssignmentEntitlement(nil, memberEntitlement, opts...)}, nil, nil
}

// Entitlements is required by ResourceSyncerV2 but we use StaticEntitlements instead.
// This should not be called due to the SkipEntitlements annotation on the resource type.
func (r *roleBuilder) Entitlements(ctx context.Context, res *v2.Resource, _ resource.SyncOpAttrs) ([]*v2.Entitlement, *resource.SyncOpResults, error) {
	return nil, nil, nil
}

// Grants returns grants for users who have this role.
// Role grants are now emitted from the user resource type to avoid querying all users for each role.
// See users.go Grants() method.
func (r *roleBuilder) Grants(ctx context.Context, res *v2.Resource, attr resource.SyncOpAttrs) ([]*v2.Grant, *resource.SyncOpResults, error) {
	return nil, nil, nil
}

// Grant assigns the role to the user, replacing the role assigned before.
func (r *roleBuilder) Grant(ctx context.Context, principal *v2.Resource, entitlement *v2.Entitlement) ([]*v2.Grant, annotations.Annotations, error) {
	if slug := entitlementSlug(entitlement); slug != memberEntitlement {
		return nil, nil, status.Errorf(codes.InvalidArgument, "wiz-connector: unsupported role entitlement %q", slug)
	}
	roleID := entitlement.GetResource().GetId().GetResource()
	if roleID == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "wiz-connector: entitlement has no role ID")
	}

	userID, err := resolveWizUserID(ctx, r.client, principal)
	if err != nil {
		return nil, nil, err
	}

	r.updateMu.Lock()
	defer r.updateMu.Unlock()

	current, err := getWizUser(ctx, r.client, userID)
	if err != nil {
		return nil, nil, err
	}

	g := grant.NewGrant(entitlement.GetResource(), memberEntitlement, principal.GetId())
	if current.EffectiveRole.ID == roleID {
		return []*v2.Grant{g}, annotations.New(&v2.GrantAlreadyExists{}), nil
	}

	assignment, err := roleAssignment(current)
	if err != nil {
		return nil, nil, err
	}
	role, err := r.client.GetUserRole(ctx, roleID)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to get role %q: %w", roleID, err)
	}

	assignment.Role = roleID
	switch {
	case !role.IsProjectScoped:
		assignment.AssignedProjects = nil
	case !current.EffectiveRole.IsProjectScoped:
		assignment.AssignedProjects = []string{}
	}
	updated, err := r.client.UpdateUserRBAC(ctx, current.ID, []wiz.UserRBACInput{assignment})
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to assign role %q to user %q: %w", roleID, current.ID, err)
	}
	if updated.EffectiveRole.ID != roleID {
		return nil, nil, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: Wiz accepted the update but user %q has role %q instead of %q; check whether the identity provider allows manual role overrides",
			current.ID, updated.EffectiveRole.ID, roleID)
	}

	var annos annotations.Annotations
	if previousRoleID := current.EffectiveRole.ID; previousRoleID != "" {
		previousRole := &v2.Resource{Id: &v2.ResourceId{ResourceType: roleResourceType.Id, Resource: previousRoleID}}
		annos = grant.AppendGrantReplaced(annos, grant.NewGrant(previousRole, memberEntitlement, principal.GetId()).GetId())
	}
	return []*v2.Grant{g}, annos, nil
}

// Revoke removes the role assigned in Wiz. The user goes back to the role from
// the identity provider, or to no role.
func (r *roleBuilder) Revoke(ctx context.Context, g *v2.Grant) (annotations.Annotations, error) {
	if slug := entitlementSlug(g.GetEntitlement()); slug != memberEntitlement {
		return nil, status.Errorf(codes.InvalidArgument, "wiz-connector: unsupported role entitlement %q", slug)
	}
	roleID := g.GetEntitlement().GetResource().GetId().GetResource()
	if roleID == "" {
		return nil, status.Error(codes.InvalidArgument, "wiz-connector: grant has no role ID")
	}

	userID, err := resolveWizUserID(ctx, r.client, g.GetPrincipal())
	if err != nil {
		if isUserNotFound(err) {
			return annotations.New(&v2.GrantAlreadyRevoked{}), nil
		}
		return nil, err
	}

	r.updateMu.Lock()
	defer r.updateMu.Unlock()

	current, err := getWizUser(ctx, r.client, userID)
	if err != nil {
		if isUserNotFound(err) {
			return annotations.New(&v2.GrantAlreadyRevoked{}), nil
		}
		return nil, err
	}

	remaining := make([]wiz.UserRBACInput, 0, len(current.RBAC))
	for _, assignment := range current.RBAC {
		if assignment.Role.ID != roleID {
			remaining = append(remaining, rbacInput(assignment))
		}
	}
	if len(remaining) == len(current.RBAC) {
		if current.EffectiveRole.ID != roleID {
			return annotations.New(&v2.GrantAlreadyRevoked{}), nil
		}
		return nil, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: role %q of user %q comes from the identity provider; remove it there", roleID, current.ID)
	}

	updated, err := r.client.UpdateUserRBAC(ctx, current.ID, remaining)
	if err != nil {
		return nil, fmt.Errorf("wiz-connector: failed to remove role %q from user %q: %w", roleID, current.ID, err)
	}
	if slices.ContainsFunc(updated.RBAC, func(a wiz.UserRBAC) bool { return a.Role.ID == roleID }) {
		return nil, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: Wiz accepted the update but role %q is still assigned to user %q", roleID, current.ID)
	}
	if updated.EffectiveRole.ID == roleID {
		return nil, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: role %q assigned in Wiz was removed, but user %q still has it from the identity provider; remove it there", roleID, current.ID)
	}
	return nil, nil
}

func newRoleBuilder(client wiz.Client, updateMu *sync.Mutex) *roleBuilder {
	return &roleBuilder{client: client, updateMu: updateMu}
}
