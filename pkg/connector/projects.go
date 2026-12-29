package connector

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	v2 "github.com/conductorone/baton-sdk/pb/c1/connector/v2"
	"github.com/conductorone/baton-sdk/pkg/annotations"
	ent "github.com/conductorone/baton-sdk/pkg/types/entitlement"
	"github.com/conductorone/baton-sdk/pkg/types/grant"
	"github.com/conductorone/baton-sdk/pkg/types/resource"
	"github.com/conductorone/baton-wiz-win/pkg/wiz"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	ownerEntitlement    = "owner"
	championEntitlement = "champion"

	profileOwnerEmailsKey    = "owner_emails"
	profileChampionEmailsKey = "champion_emails"
)

// projectBuilder syncs Wiz projects. Member grants come from userBuilder.
type projectBuilder struct {
	client   wiz.Client
	updateMu *sync.Mutex
}

func (p *projectBuilder) ResourceType(ctx context.Context) *v2.ResourceType {
	return projectResourceType
}

// List returns projects from Wiz as resource objects, one page at a time.
func (p *projectBuilder) List(ctx context.Context, parentResourceID *v2.ResourceId, attr resource.SyncOpAttrs) ([]*v2.Resource, *resource.SyncOpResults, error) {
	var projects []*v2.Resource

	// Get the page token from the sync attributes
	var cursor *string
	if attr.PageToken.Token != "" {
		cursor = &attr.PageToken.Token
	}

	// Fetch one page of projects
	resp, err := p.client.ListProjects(ctx, cursor)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to list projects: %w", err)
	}

	for _, project := range resp.Nodes {
		owners := make([]any, 0, len(project.ProjectOwners))
		for _, owner := range project.ProjectOwners {
			if owner.Email != "" {
				owners = append(owners, owner.Email)
			}
		}
		champions := make([]any, 0, len(project.SecurityChampions))
		for _, champion := range project.SecurityChampions {
			if champion.Email != "" {
				champions = append(champions, champion.Email)
			}
		}
		profile := map[string]any{
			profileOwnerEmailsKey:    owners,
			profileChampionEmailsKey: champions,
		}

		projectResource, err := resource.NewGroupResource(
			project.Name,
			projectResourceType,
			project.ID,
			[]resource.GroupTraitOption{},
			resource.WithDescription(project.Description),
			resource.WithResourceProfile(profile),
		)
		if err != nil {
			return nil, nil, fmt.Errorf("wiz-connector: failed to create project resource: %w", err)
		}

		projects = append(projects, projectResource)
	}

	next, err := wiz.NextPageToken(resp.PageInfo)
	if err != nil {
		return nil, nil, fmt.Errorf("wiz-connector: failed to list projects: %w", err)
	}

	return projects, &resource.SyncOpResults{NextPageToken: next}, nil
}

// StaticEntitlements returns static "owner", "champion", and "member" entitlements for all projects.
// This is called once per resource type, not per resource.
func (p *projectBuilder) StaticEntitlements(ctx context.Context, _ resource.SyncOpAttrs) ([]*v2.Entitlement, *resource.SyncOpResults, error) {
	var entitlements []*v2.Entitlement

	entitlements = append(
		entitlements,
		ent.NewAssignmentEntitlement(
			nil,
			ownerEntitlement,
			ent.WithDisplayName("Project Owner"),
			ent.WithDescription("Owner of a Wiz project with full administrative access"),
			ent.WithGrantableTo(userResourceType),
		),
		ent.NewAssignmentEntitlement(
			nil,
			championEntitlement,
			ent.WithDisplayName("Security Champion"),
			ent.WithDescription("Security champion for a Wiz project"),
			ent.WithGrantableTo(userResourceType),
		),
		ent.NewAssignmentEntitlement(
			nil,
			memberEntitlement,
			ent.WithDisplayName("Project Member"),
			ent.WithDescription("General member of a Wiz project"),
			ent.WithGrantableTo(userResourceType),
		),
	)

	return entitlements, nil, nil
}

// Entitlements is required by ResourceSyncerV2 but we use StaticEntitlements instead.
// This should not be called due to the SkipEntitlements annotation on the resource type.
func (p *projectBuilder) Entitlements(ctx context.Context, res *v2.Resource, _ resource.SyncOpAttrs) ([]*v2.Entitlement, *resource.SyncOpResults, error) {
	return nil, nil, nil
}

// Grants returns owner and security champion grants from the profile written during List.
// Each grant carries only the project ID. With the profile, the response would
// grow with the square of the number of owners and champions.
func (p *projectBuilder) Grants(ctx context.Context, res *v2.Resource, attr resource.SyncOpAttrs) ([]*v2.Grant, *resource.SyncOpResults, error) {
	projectResource := &v2.Resource{Id: res.GetId()}
	var grants []*v2.Grant
	for _, membership := range []struct {
		key  string
		slug string
	}{
		{profileOwnerEmailsKey, ownerEntitlement},
		{profileChampionEmailsKey, championEntitlement},
	} {
		for _, email := range profileStrings(res, membership.key) {
			userResource, err := resource.NewResourceID(userResourceType, email)
			if err != nil {
				return nil, nil, fmt.Errorf("wiz-connector: failed to create user resource ID for %s: %w", membership.slug, err)
			}
			grants = append(grants, grant.NewGrant(projectResource, membership.slug, userResource))
		}
	}
	return grants, nil, nil
}

// Grant adds the user to the project as a member, owner, or security champion.
func (p *projectBuilder) Grant(ctx context.Context, principal *v2.Resource, entitlement *v2.Entitlement) ([]*v2.Grant, annotations.Annotations, error) {
	slug := entitlementSlug(entitlement)
	projectID := entitlement.GetResource().GetId().GetResource()
	if projectID == "" {
		return nil, nil, status.Error(codes.InvalidArgument, "wiz-connector: entitlement has no project ID")
	}

	userID, err := resolveWizUserID(ctx, p.client, principal)
	if err != nil {
		return nil, nil, err
	}

	var exists bool
	switch slug {
	case memberEntitlement:
		exists, err = p.addProjectAssignment(ctx, userID, projectID)
	case ownerEntitlement:
		exists, err = p.addProjectMember(ctx, userID, projectID, wiz.ProjectOwnersField)
	case championEntitlement:
		exists, err = p.addProjectMember(ctx, userID, projectID, wiz.SecurityChampionsField)
	default:
		return nil, nil, status.Errorf(codes.InvalidArgument, "wiz-connector: unsupported project entitlement %q", slug)
	}
	if err != nil {
		return nil, nil, err
	}

	g := grant.NewGrant(entitlement.GetResource(), slug, principal.GetId())
	if exists {
		return []*v2.Grant{g}, annotations.New(&v2.GrantAlreadyExists{}), nil
	}
	return []*v2.Grant{g}, nil, nil
}

// Revoke removes the user from the project's members, owners, or security champions.
func (p *projectBuilder) Revoke(ctx context.Context, g *v2.Grant) (annotations.Annotations, error) {
	slug := entitlementSlug(g.GetEntitlement())
	projectID := g.GetEntitlement().GetResource().GetId().GetResource()
	if projectID == "" {
		return nil, status.Error(codes.InvalidArgument, "wiz-connector: grant has no project ID")
	}

	userID, err := resolveWizUserID(ctx, p.client, g.GetPrincipal())
	if err != nil {
		if isUserNotFound(err) {
			return annotations.New(&v2.GrantAlreadyRevoked{}), nil
		}
		return nil, err
	}

	var alreadyAbsent bool
	switch slug {
	case memberEntitlement:
		alreadyAbsent, err = p.removeProjectAssignment(ctx, userID, projectID)
	case ownerEntitlement:
		alreadyAbsent, err = p.removeProjectMember(ctx, userID, projectID, wiz.ProjectOwnersField)
	case championEntitlement:
		alreadyAbsent, err = p.removeProjectMember(ctx, userID, projectID, wiz.SecurityChampionsField)
	default:
		return nil, status.Errorf(codes.InvalidArgument, "wiz-connector: unsupported project entitlement %q", slug)
	}
	if err != nil {
		return nil, err
	}
	if alreadyAbsent {
		return annotations.New(&v2.GrantAlreadyRevoked{}), nil
	}
	return nil, nil
}

// addProjectAssignment reports whether the project was already assigned.
func (p *projectBuilder) addProjectAssignment(ctx context.Context, userID, projectID string) (bool, error) {
	p.updateMu.Lock()
	defer p.updateMu.Unlock()

	current, err := getWizUser(ctx, p.client, userID)
	if err != nil {
		return false, err
	}

	assigned := projectIDs(current.EffectiveAssignedProjects)
	if slices.Contains(assigned, projectID) {
		return true, nil
	}
	if !current.EffectiveRole.IsProjectScoped {
		return false, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: user %q has role %q, which is not project-scoped; grant a project-scoped role before assigning projects",
			current.ID, current.EffectiveRole.ID)
	}
	if assigned == nil {
		return false, allProjectsError(current.ID)
	}
	assignment, err := roleAssignment(current)
	if err != nil {
		return false, err
	}
	assigned = append(assigned, projectID)
	assignment.AssignedProjects = assigned

	updated, err := p.client.UpdateUserRBAC(ctx, current.ID, []wiz.UserRBACInput{assignment})
	if err != nil {
		return false, fmt.Errorf("wiz-connector: failed to assign project %q to user %q: %w", projectID, current.ID, err)
	}
	if !slices.Contains(projectIDs(updated.EffectiveAssignedProjects), projectID) {
		return false, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: Wiz accepted the update but user %q still does not have project %q; check whether SSO manages this user's projects", current.ID, projectID)
	}
	return false, nil
}

// removeProjectAssignment reports whether the project was already absent.
func (p *projectBuilder) removeProjectAssignment(ctx context.Context, userID, projectID string) (bool, error) {
	p.updateMu.Lock()
	defer p.updateMu.Unlock()

	current, err := getWizUser(ctx, p.client, userID)
	if err != nil {
		if isUserNotFound(err) {
			return true, nil
		}
		return false, err
	}

	assigned := projectIDs(current.EffectiveAssignedProjects)
	if assigned == nil && current.EffectiveRole.IsProjectScoped {
		return false, allProjectsError(current.ID)
	}
	if !slices.Contains(assigned, projectID) {
		stored := assignmentWithProject(current.RBAC, projectID)
		if stored == -1 {
			everyProject, err := p.hasEveryProjectAssignment(ctx, current.RBAC)
			if err != nil {
				return false, err
			}
			if everyProject {
				return false, allProjectsError(current.ID)
			}
			return true, nil
		}
		assigned = projectIDs(current.RBAC[stored].AssignedProjects)
	}
	if len(current.RBAC) == 0 {
		return false, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: project %q of user %q comes from the identity provider; remove it there", projectID, current.ID)
	}

	assignment, err := roleAssignment(current)
	if err != nil {
		return false, err
	}
	assignment.AssignedProjects = slices.DeleteFunc(assigned, func(id string) bool { return id == projectID })
	updated, err := p.client.UpdateUserRBAC(ctx, current.ID, []wiz.UserRBACInput{assignment})
	if err != nil {
		return false, fmt.Errorf("wiz-connector: failed to remove project %q from user %q: %w", projectID, current.ID, err)
	}
	if assignmentWithProject(updated.RBAC, projectID) != -1 {
		return false, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: Wiz accepted the update but project %q is still assigned to user %q", projectID, current.ID)
	}
	if slices.Contains(projectIDs(updated.EffectiveAssignedProjects), projectID) {
		return false, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: Wiz accepted the update but user %q still has project %q; check whether SSO manages this user's projects", current.ID, projectID)
	}
	return false, nil
}

// assignmentWithProject returns the index of the assignment that lists the
// project, or -1.
func assignmentWithProject(rbac []wiz.UserRBAC, projectID string) int {
	return slices.IndexFunc(rbac, func(a wiz.UserRBAC) bool {
		return slices.Contains(projectIDs(a.AssignedProjects), projectID)
	})
}

// hasEveryProjectAssignment looks for a project-scoped role with nil projects.
// Global roles have nil projects too, so the role has to be read.
func (p *projectBuilder) hasEveryProjectAssignment(ctx context.Context, rbac []wiz.UserRBAC) (bool, error) {
	for _, assignment := range rbac {
		if assignment.AssignedProjects != nil {
			continue
		}
		role, err := p.client.GetUserRole(ctx, assignment.Role.ID)
		if err != nil {
			return false, fmt.Errorf("wiz-connector: failed to get role %q: %w", assignment.Role.ID, err)
		}
		if role.IsProjectScoped {
			return true, nil
		}
	}
	return false, nil
}

func allProjectsError(userID string) error {
	return status.Errorf(codes.FailedPrecondition,
		"wiz-connector: user %q has access to every project; limit their projects in Wiz before changing one", userID)
}

// addProjectMember reports whether the user was already an owner or champion.
func (p *projectBuilder) addProjectMember(ctx context.Context, userID, projectID string, field wiz.ProjectMemberField) (bool, error) {
	user, err := getWizUser(ctx, p.client, userID)
	if err != nil {
		return false, err
	}

	p.updateMu.Lock()
	defer p.updateMu.Unlock()

	project, err := p.client.GetProject(ctx, projectID)
	if err != nil {
		return false, fmt.Errorf("wiz-connector: failed to get project %q: %w", projectID, err)
	}
	if project == nil {
		return false, status.Errorf(codes.NotFound, "wiz-connector: project %q not found", projectID)
	}

	members := projectMembers(project, field)
	if isListedMember(members, user) {
		return true, nil
	}
	others, err := otherMemberIDs(members, user)
	if err != nil {
		return false, err
	}

	updated, err := p.client.UpdateProjectMembers(ctx, projectID, field, append(others, user.ID))
	if err != nil {
		return false, fmt.Errorf("wiz-connector: failed to add user %q to project %q: %w", user.ID, projectID, err)
	}
	if !isListedMember(projectMembers(updated, field), user) {
		return false, status.Errorf(codes.Internal, "wiz-connector: Wiz accepted the update but user %q is not in %s of project %q", user.ID, field, projectID)
	}
	return false, nil
}

// removeProjectMember reports whether the user was already absent.
func (p *projectBuilder) removeProjectMember(ctx context.Context, userID, projectID string, field wiz.ProjectMemberField) (bool, error) {
	user, err := getWizUser(ctx, p.client, userID)
	if err != nil {
		if isUserNotFound(err) {
			return true, nil
		}
		return false, err
	}

	p.updateMu.Lock()
	defer p.updateMu.Unlock()

	project, err := p.client.GetProject(ctx, projectID)
	if err != nil {
		return false, fmt.Errorf("wiz-connector: failed to get project %q: %w", projectID, err)
	}
	if project == nil {
		return true, nil
	}

	members := projectMembers(project, field)
	if !isListedMember(members, user) {
		return true, nil
	}
	others, err := otherMemberIDs(members, user)
	if err != nil {
		return false, err
	}

	updated, err := p.client.UpdateProjectMembers(ctx, projectID, field, others)
	if err != nil {
		return false, fmt.Errorf("wiz-connector: failed to remove user %q from project %q: %w", user.ID, projectID, err)
	}
	if isListedMember(projectMembers(updated, field), user) {
		return false, status.Errorf(codes.Internal, "wiz-connector: Wiz accepted the update but user %q is still in %s of project %q", user.ID, field, projectID)
	}
	return false, nil
}

func newProjectBuilder(client wiz.Client, updateMu *sync.Mutex) *projectBuilder {
	return &projectBuilder{client: client, updateMu: updateMu}
}

func isSameMember(m wiz.ProjectMember, user *wiz.User) bool {
	return (m.ID != "" && m.ID == user.ID) || (m.Email != "" && strings.EqualFold(m.Email, user.Email))
}

func isListedMember(members []wiz.ProjectMember, user *wiz.User) bool {
	for _, member := range members {
		if isSameMember(member, user) {
			return true
		}
	}
	return false
}

// otherMemberIDs fails on a member without an ID, because the update replaces
// the whole list and would drop them.
func otherMemberIDs(members []wiz.ProjectMember, user *wiz.User) ([]string, error) {
	ids := make([]string, 0, len(members))
	for _, member := range members {
		if isSameMember(member, user) {
			continue
		}
		if member.ID == "" {
			return nil, status.Errorf(codes.FailedPrecondition, "wiz-connector: project member %q has no user ID", member.Email)
		}
		ids = append(ids, member.ID)
	}
	return ids, nil
}

func projectMembers(project *wiz.Project, field wiz.ProjectMemberField) []wiz.ProjectMember {
	if field == wiz.ProjectOwnersField {
		return project.ProjectOwners
	}
	return project.SecurityChampions
}
