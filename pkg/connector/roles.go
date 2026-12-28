package connector

import (
	"context"
	"fmt"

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

	// maxExclusionGroupSize is the SDK's limit per exclusion group. A larger
	// group fails the whole sync.
	maxExclusionGroupSize = 50
)

type roleBuilder struct {
	client wiz.Client

	// fallbackRoleID is the role a user is moved to when their held role is
	// revoked. When empty, revoking a held role is refused.
	fallbackRoleID string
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
// The SDK will expand this template for each role resource, constructing the ID, display name, and description.
// Roles share an exclusion group because a Wiz user holds exactly one, unless
// the tenant has more roles than a group can hold.
func (r *roleBuilder) StaticEntitlements(ctx context.Context, _ resource.SyncOpAttrs) ([]*v2.Entitlement, *resource.SyncOpResults, error) {
	roles, err := r.client.ListUserRoles(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to count roles: %w", err)
	}

	description := "Has this Wiz role. Each Wiz user has exactly one role: granting replaces the current role, and a held role can't be revoked, only replaced."
	if r.fallbackRoleID != "" {
		description = "Has this Wiz role. Each Wiz user has exactly one role: granting replaces the current role, and revoking moves the user to the configured fallback role."
	}
	opts := []ent.EntitlementOption{
		ent.WithDisplayName("Role Member"),
		ent.WithDescription(description),
		ent.WithGrantableTo(userResourceType),
	}
	if len(roles.Nodes) <= maxExclusionGroupSize {
		opts = append(opts, ent.WithExclusionGroup(roleExclusionGroup))
	} else {
		ctxzap.Extract(ctx).Warn("wiz-connector: too many roles for an exclusion group; roles will not be marked as mutually exclusive",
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

// Grant assigns the role to the user. Wiz users hold exactly one role, so
// this replaces the user's current role and reports the old role grant as
// replaced.
func (r *roleBuilder) Grant(ctx context.Context, principal *v2.Resource, entitlement *v2.Entitlement) ([]*v2.Grant, annotations.Annotations, error) {
	if slug := entitlementSlug(entitlement); slug != memberEntitlement {
		return nil, nil, status.Errorf(codes.InvalidArgument, "wiz-connector: unsupported role entitlement %q", slug)
	}
	roleID := entitlement.GetResource().GetId().GetResource()
	if roleID == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "wiz-connector: entitlement has no role ID")
	}

	user, err := resolveWizUser(ctx, r.client, principal)
	if err != nil {
		return nil, nil, err
	}

	unlock := r.client.LockObject("user:" + user.ID)
	defer unlock()

	// Re-read under the lock so the already-granted check is current.
	current, err := r.client.GetUser(ctx, user.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to get user %q: %w", user.ID, err)
	}
	if current == nil {
		return nil, nil, status.Errorf(codes.NotFound, "wiz-connector: user %q no longer exists", user.ID)
	}

	g := grant.NewGrant(entitlement.GetResource(), memberEntitlement, principal.GetId())
	if current.EffectiveRole.ID == roleID {
		return []*v2.Grant{g}, annotations.New(&v2.GrantAlreadyExists{}), nil
	}

	if err := r.setRole(ctx, current.ID, roleID); err != nil {
		return nil, nil, err
	}

	var annos annotations.Annotations
	if previousRoleID := current.EffectiveRole.ID; previousRoleID != "" {
		previousRole := &v2.Resource{Id: &v2.ResourceId{ResourceType: roleResourceType.Id, Resource: previousRoleID}}
		annos = grant.AppendGrantReplaced(annos, grant.NewGrant(previousRole, memberEntitlement, principal.GetId()).GetId())
	}
	return []*v2.Grant{g}, annos, nil
}

// setRole assigns the role and checks that it took effect.
func (r *roleBuilder) setRole(ctx context.Context, userID, roleID string) error {
	updated, err := r.client.UpdateUserRole(ctx, userID, roleID)
	if err != nil {
		return fmt.Errorf("wiz-connector: failed to assign role %q to user %q: %w", roleID, userID, err)
	}
	if updated.EffectiveRole.ID != roleID {
		return status.Errorf(codes.FailedPrecondition,
			"wiz-connector: Wiz accepted the update but user %q still has role %q instead of %q; check whether SSO manages this user's role",
			userID, updated.EffectiveRole.ID, roleID)
	}
	return nil
}

// Revoke moves a user who holds the role to the fallback role, since Wiz
// requires every user to hold one. A role the user no longer holds is already
// revoked, so a late revoke never undoes a newer grant.
func (r *roleBuilder) Revoke(ctx context.Context, g *v2.Grant) (annotations.Annotations, error) {
	if slug := entitlementSlug(g.GetEntitlement()); slug != memberEntitlement {
		return nil, status.Errorf(codes.InvalidArgument, "wiz-connector: unsupported role entitlement %q", slug)
	}
	roleID := g.GetEntitlement().GetResource().GetId().GetResource()
	if roleID == "" {
		return nil, status.Error(codes.InvalidArgument, "wiz-connector: grant has no role ID")
	}

	user, err := resolveWizUser(ctx, r.client, g.GetPrincipal())
	if err != nil {
		if isUserNotFound(err) {
			return annotations.New(&v2.GrantAlreadyRevoked{}), nil
		}
		return nil, err
	}

	unlock := r.client.LockObject("user:" + user.ID)
	defer unlock()

	current, err := r.client.GetUser(ctx, user.ID)
	if err != nil {
		return nil, fmt.Errorf("wiz-connector: failed to get user %q: %w", user.ID, err)
	}
	if current == nil || current.EffectiveRole.ID != roleID {
		return annotations.New(&v2.GrantAlreadyRevoked{}), nil
	}

	if r.fallbackRoleID == "" {
		return nil, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: every Wiz user must hold a role, so role %q cannot be removed from user %q; set a revoke fallback role or grant the user a different role",
			roleID, current.ID)
	}
	if r.fallbackRoleID == roleID {
		return nil, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: role %q is the revoke fallback role, so it cannot be removed from user %q", roleID, current.ID)
	}

	if err := r.setRole(ctx, current.ID, r.fallbackRoleID); err != nil {
		return nil, err
	}
	return nil, nil
}

func newRoleBuilder(client wiz.Client, fallbackRoleID string) *roleBuilder {
	return &roleBuilder{client: client, fallbackRoleID: fallbackRoleID}
}
