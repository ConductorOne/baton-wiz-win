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

	if userID := principalWizUserID(principal); userID != "" {
		return userID, nil
	}

	email := principal.GetId().GetResource()
	if email == "" {
		return "", status.Error(codes.InvalidArgument, "wiz-connector: principal has no user ID or email")
	}
	user, err := c.FindUserByEmail(ctx, email)
	if err != nil {
		return "", fmt.Errorf("wiz-connector: failed to find user %q: %w", email, err)
	}
	if user == nil {
		return "", &userNotFoundError{userID: email}
	}
	return user.ID, nil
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

func principalWizUserID(principal *v2.Resource) string {
	if id := principal.GetExternalId().GetId(); id != "" { //nolint:staticcheck // Deprecated, but sync still sets it.
		return id
	}
	id, _ := resource.GetProfileStringValue(resource.GetProfile(principal), profileUserIDKey)
	return id
}

func entitlementSlug(e *v2.Entitlement) string {
	if s := e.GetSlug(); s != "" {
		return s
	}
	id := e.GetId()
	if i := strings.LastIndex(id, ":"); i >= 0 {
		return id[i+1:]
	}
	return id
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
	for _, item := range v.GetListValue().GetValues() {
		if s := item.GetStringValue(); s != "" {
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
		return wiz.UserRBACInput{Role: user.EffectiveRole.ID}, nil
	}
	return rbacInput(user.RBAC[0]), nil
}

func rbacInput(r wiz.UserRBAC) wiz.UserRBACInput {
	in := wiz.UserRBACInput{Role: r.Role.ID}
	if r.AssignedProjects != nil {
		in.AssignedProjects = projectIDs(r.AssignedProjects)
	}
	for _, g := range r.AssignedTenantGroups {
		in.AssignedTenantGroups = append(in.AssignedTenantGroups, g.ID)
	}
	return in
}
