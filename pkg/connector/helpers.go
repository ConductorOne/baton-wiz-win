package connector

import (
	"context"
	"errors"
	"fmt"
	"strings"

	v2 "github.com/conductorone/baton-sdk/pb/c1/connector/v2"
	"github.com/conductorone/baton-sdk/pkg/types/resource"
	"github.com/conductorone/baton-wiz-win/pkg/wiz"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const memberEntitlement = "member"

// userNotFoundError marks a missing Wiz user. Revoke matches this type and not
// codes.NotFound, so an HTTP 404 does not read as a revoked grant.
type userNotFoundError struct {
	userID string
}

func (e *userNotFoundError) Error() string {
	return fmt.Sprintf("wiz-connector: Wiz user %q not found", e.userID)
}

func (e *userNotFoundError) GRPCStatus() *status.Status {
	return status.New(codes.NotFound, e.Error())
}

func isUserNotFound(err error) bool {
	var nf *userNotFoundError
	return errors.As(err, &nf)
}

// resolveWizUserID returns the principal's Wiz user ID. It looks the user up
// by email only when the last sync did not record the ID.
func resolveWizUserID(ctx context.Context, c wiz.Client, principal *v2.Resource) (string, error) {
	if principal.GetId().GetResourceType() != userResourceType.Id {
		return "", status.Errorf(codes.InvalidArgument, "wiz-connector: only Wiz users can be provisioned, got principal type %q", principal.GetId().GetResourceType())
	}

	if userID, _ := resource.GetProfileStringValue(resource.GetProfile(principal), profileUserIDKey); userID != "" {
		return userID, nil
	}

	email := principal.GetId().GetResource()
	if email == "" {
		return "", status.Error(codes.InvalidArgument, "wiz-connector: principal has no user ID or email")
	}
	return findWizUserID(ctx, c, email)
}

func findWizUserID(ctx context.Context, c wiz.Client, email string) (string, error) {
	cursor := ""
	for {
		page, err := c.SearchUsers(ctx, email, cursor)
		if err != nil {
			return "", fmt.Errorf("wiz-connector: failed to find user %q: %w", email, err)
		}
		for _, user := range page.Nodes {
			if strings.EqualFold(user.Email, email) {
				return user.ID, nil
			}
		}
		next, err := wiz.NextPageToken(page.PageInfo)
		if err != nil {
			return "", fmt.Errorf("wiz-connector: failed to find user %q: %w", email, err)
		}
		if next == "" {
			return "", &userNotFoundError{userID: email}
		}
		if next == cursor {
			return "", status.Error(codes.Internal, "wiz-connector: wiz returned the same cursor twice")
		}
		cursor = next
	}
}

func getWizUser(ctx context.Context, c wiz.Client, userID string) (*wiz.User, error) {
	user, err := c.GetUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("wiz-connector: failed to get user %q: %w", userID, err)
	}
	if user == nil {
		return nil, &userNotFoundError{userID: userID}
	}
	return user, nil
}

// entitlementSlug reads the slug from the entitlement ID, because the slug
// field can be edited in C1.
func entitlementSlug(e *v2.Entitlement) string {
	id := e.GetId()
	return id[strings.LastIndex(id, ":")+1:]
}

func profileStrings(r *v2.Resource, key string) []string {
	profile := resource.GetProfile(r)
	if profile == nil {
		return nil
	}
	v, ok := profile.GetFields()[key]
	if !ok {
		return nil
	}
	var out []string
	for _, value := range v.GetListValue().GetValues() {
		if s := value.GetStringValue(); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// roleAssignment returns the user's role assignment. The update replaces the
// whole list, so a user with several assignments is refused.
func roleAssignment(user *wiz.User) (wiz.UserRBACInput, error) {
	if len(user.RBAC) > 1 {
		return wiz.UserRBACInput{}, status.Errorf(codes.FailedPrecondition,
			"wiz-connector: user %q has %d role assignments in Wiz; only users with one can be changed", user.ID, len(user.RBAC))
	}
	if len(user.RBAC) == 0 {
		return wiz.UserRBACInput{
			Role:             user.EffectiveRole.ID,
			AssignedProjects: projectIDs(user.EffectiveAssignedProjects),
		}, nil
	}
	return rbacInput(user.RBAC[0]), nil
}

func rbacInput(r wiz.UserRBAC) wiz.UserRBACInput {
	in := wiz.UserRBACInput{Role: r.Role.ID, AssignedProjects: projectIDs(r.AssignedProjects)}
	for _, group := range r.AssignedTenantGroups {
		in.AssignedTenantGroups = append(in.AssignedTenantGroups, group.ID)
	}
	return in
}

// projectIDs keeps nil, which means every project, apart from an empty list.
func projectIDs(projects []wiz.ProjectRef) []string {
	if projects == nil {
		return nil
	}
	ids := make([]string, 0, len(projects))
	for _, project := range projects {
		ids = append(ids, project.ID)
	}
	return ids
}
