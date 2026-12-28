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

const (
	memberEntitlement   = "member"
	ownerEntitlement    = "owner"
	championEntitlement = "champion"

	// profileUserIDKey holds the native Wiz user ID on user resources.
	profileUserIDKey = "user_id"

	profileOwnerEmailsKey    = "owner_emails"
	profileChampionEmailsKey = "champion_emails"
)

// userNotFoundError marks a principal with no Wiz user. Revoke treats it as
// already revoked; matching on this type, not on codes.NotFound, keeps
// transport 404s from reading as a revoked grant.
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

// resolveWizUserID returns the Wiz user ID behind a principal. The user
// resource ID is the email, kept so existing syncs, grants and policies keep
// their IDs. Only principals synced before the Wiz user ID was recorded fall
// back to an exact email match.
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

// getWizUser loads a user, or returns a userNotFoundError when it does not exist.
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

// principalWizUserID returns the Wiz user ID recorded on the principal during
// sync, or "" for a principal synced before it was recorded.
func principalWizUserID(principal *v2.Resource) string {
	if id := principal.GetExternalId().GetId(); id != "" { //nolint:staticcheck // Still set during sync; profile is the fallback.
		return id
	}
	id, _ := resource.GetProfileStringValue(resource.GetProfile(principal), profileUserIDKey)
	return id
}

// entitlementSlug returns the entitlement's slug, deriving it from the ID
// ("<type>:<resource>:<slug>") when the slug is not set.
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

func projectIDs(refs []wiz.ProjectRef) []string {
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	return ids
}

// projectMember is a user listed as a project owner or security champion.
type projectMember struct {
	ID    string
	Email string
}

func isSameMember(m projectMember, user *wiz.User) bool {
	return (m.ID != "" && m.ID == user.ID) || (m.Email != "" && strings.EqualFold(m.Email, user.Email))
}

func isListedMember(members []projectMember, user *wiz.User) bool {
	for _, m := range members {
		if isSameMember(m, user) {
			return true
		}
	}
	return false
}

// otherMemberIDs returns the IDs of the list's members other than the user.
// The update replaces the whole list, so a member without an ID is an error
// rather than being sent as "" or dropped.
func otherMemberIDs(members []projectMember, user *wiz.User) ([]string, error) {
	ids := make([]string, 0, len(members))
	for _, m := range members {
		if isSameMember(m, user) {
			continue
		}
		if m.ID == "" {
			return nil, status.Errorf(codes.FailedPrecondition, "wiz-connector: project member %q has no user ID", m.Email)
		}
		ids = append(ids, m.ID)
	}
	return ids, nil
}

func projectMembers(project *wiz.Project, field wiz.ProjectMemberField) []projectMember {
	var out []projectMember
	if field == wiz.ProjectOwnersField {
		for _, o := range project.ProjectOwners {
			out = append(out, projectMember{ID: o.ID, Email: o.Email})
		}
		return out
	}
	for _, c := range project.SecurityChampions {
		out = append(out, projectMember{ID: c.ID, Email: c.Email})
	}
	return out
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
