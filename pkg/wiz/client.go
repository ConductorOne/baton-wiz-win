package wiz

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/conductorone/baton-sdk/pkg/uhttp"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Client defines the interface for interacting with the Wiz API.
type Client interface {
	ListUsers(ctx context.Context, cursor *string) (*UserConnection, error)
	ListProjects(ctx context.Context, cursor *string) (*ProjectConnection, error)
	ListUserRoles(ctx context.Context, cursor *string) (*UserRoleConnection, error)

	GetUser(ctx context.Context, userID string) (*User, error)
	FindUserByEmail(ctx context.Context, email string) (*User, error)
	GetUserRole(ctx context.Context, roleID string) (*UserRoleRef, error)
	UpdateUserRBAC(ctx context.Context, userID string, rbac []UserRBACInput) (*User, error)
	GetProject(ctx context.Context, projectID string) (*Project, error)
	UpdateProjectMembers(ctx context.Context, projectID string, field ProjectMemberField, userIDs []string) (*Project, error)
	LockObject(key string) func()
}

// client implements the Client interface.
type client struct {
	wrapper *uhttp.BaseHttpClient
	apiURL  string
	locker  keyedLocker
}

// NewClient creates a new Wiz API client with OAuth2 authentication.
func NewClient(ctx context.Context, apiURL, clientID, clientSecret, authEndpoint string) (Client, error) {
	// Configure OAuth2 client credentials flow
	// Wiz requires the "audience=wiz-api" parameter for token requests
	config := clientcredentials.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		TokenURL:     authEndpoint,
		AuthStyle:    oauth2.AuthStyleInParams,
		EndpointParams: map[string][]string{
			"audience": {"wiz-api"},
		},
	}

	// Create an HTTP client that automatically handles token management
	httpClient := config.Client(ctx)

	// Wrap with baton-sdk's HTTP client wrapper for proper error handling and retries
	wrapper, err := uhttp.NewBaseHttpClientWithContext(ctx, httpClient)
	if err != nil {
		return nil, fmt.Errorf("failed to create http client wrapper: %w", err)
	}

	return &client{
		wrapper: wrapper,
		apiURL:  apiURL,
	}, nil
}

// graphQLRequest makes a GraphQL request to the Wiz API using baton-sdk's HTTP wrapper.
// The wrapper handles retries, rate limiting, and error wrapping automatically.
// GraphQL errors are reported as codes.Unknown.
func (c *client) graphQLRequest(ctx context.Context, query string, variables map[string]interface{}, result interface{}) error {
	gqlErrs, err := c.doGraphQL(ctx, query, variables, result)
	if err != nil {
		return err
	}
	if len(gqlErrs) > 0 {
		return status.Errorf(codes.Unknown, "graphql errors: %+v", gqlErrs)
	}
	return nil
}

func (c *client) doGraphQL(ctx context.Context, query string, variables map[string]interface{}, result interface{}) ([]graphQLError, error) {
	requestBody := map[string]interface{}{
		"query":     query,
		"variables": variables,
	}

	// Parse the API URL
	parsedURL, err := url.Parse(c.apiURL)
	if err != nil {
		return nil, fmt.Errorf("failed to parse API URL: %w", err)
	}

	req, err := c.wrapper.NewRequest(ctx, http.MethodPost, parsedURL, uhttp.WithJSONBody(requestBody))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Use a temporary struct to capture the GraphQL response envelope
	var gqlResp graphQLResponse
	gqlResp.Data = result

	// Execute the request with JSON response handling
	resp, err := c.wrapper.Do(req, uhttp.WithJSONResponse(&gqlResp))
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil {
		if len(gqlResp.Errors) > 0 {
			return nil, fmt.Errorf("failed to execute request: %w: %+v", err, gqlResp.Errors)
		}
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}

	return gqlResp.Errors, nil
}

// ListUsers retrieves a paginated list of users from Wiz.
// Note: Uses users endpoint which requires read:users permission and includes role and project information.
func (c *client) ListUsers(ctx context.Context, cursor *string) (*UserConnection, error) {
	query := `
		query ListUsers($first: Int, $after: String) {
			users(first: $first, after: $after) {
				nodes {
					id
					name
					email
					effectiveRole {
						id
						name
					}
					effectiveAssignedProjects {
						id
						name
					}
				}
				pageInfo {
					endCursor
					hasNextPage
				}
			}
		}
	`

	variables := map[string]interface{}{
		"first": 100,
	}
	if cursor != nil && *cursor != "" {
		variables["after"] = *cursor
	}

	var result struct {
		Users UserConnection `json:"users"`
	}
	if err := c.graphQLRequest(ctx, query, variables, &result); err != nil {
		return nil, fmt.Errorf("failed to list users: %w", err)
	}

	return &result.Users, nil
}

// ListProjects retrieves a paginated list of projects from Wiz.
func (c *client) ListProjects(ctx context.Context, cursor *string) (*ProjectConnection, error) {
	query := `
		query ListProjects($cursor: String) {
			projects(first: 100, after: $cursor) {
				nodes {
					id
					name
					description
					projectOwners {
						id
						email
					}
					securityChampions {
						id
						email
					}
				}
				pageInfo {
					hasNextPage
					endCursor
				}
			}
		}
	`

	variables := map[string]interface{}{}
	if cursor != nil && *cursor != "" {
		variables["cursor"] = *cursor
	}

	var result projectsQueryResponse
	if err := c.graphQLRequest(ctx, query, variables, &result); err != nil {
		return nil, fmt.Errorf("failed to list projects: %w", err)
	}

	return &result.Projects, nil
}

// ListUserRoles retrieves all user roles from Wiz using userRolesV2.
// Note: userRolesV2 doesn't require specific permissions - any valid service account can query it.
func (c *client) ListUserRoles(ctx context.Context, cursor *string) (*UserRoleConnection, error) {
	query := `
		query ListUserRoles($filterBy: UserRoleFilters) {
			userRolesV2(filterBy: $filterBy) {
				id
				name
				description
				scopes
				builtin
				isProjectScoped
			}
		}
	`

	variables := map[string]interface{}{
		"filterBy": map[string]interface{}{},
	}

	var result struct {
		UserRolesV2 []UserRole `json:"userRolesV2"`
	}
	if err := c.graphQLRequest(ctx, query, variables, &result); err != nil {
		return nil, fmt.Errorf("failed to list user roles: %w", err)
	}

	// Convert the array response to UserRoleConnection format
	// Note: userRolesV2 returns a plain array, not a Relay connection
	connection := &UserRoleConnection{
		Nodes: result.UserRolesV2,
	}

	return connection, nil
}

func (c *client) graphQLRequestClassified(ctx context.Context, query string, variables map[string]interface{}, result interface{}) error {
	gqlErrs, err := c.doGraphQL(ctx, query, variables, result)
	if err != nil {
		return err
	}
	if len(gqlErrs) > 0 {
		return &GraphQLError{Code: graphQLErrorCode(gqlErrs), Errors: gqlErrs}
	}
	return nil
}

const provisioningUserFields = `
	id
	email
	name
	effectiveRole {
		id
		name
		isProjectScoped
	}
	effectiveAssignedProjects {
		id
		name
	}
	rbac {
		role {
			id
			name
			isProjectScoped
		}
		assignedProjects {
			id
			name
		}
		assignedTenantGroups {
			id
		}
	}
`

const provisioningProjectFields = `
	id
	name
	description
	projectOwners {
		id
		email
	}
	securityChampions {
		id
		email
	}
`

// GetUser returns the user with the given Wiz user ID, or nil when it does not exist.
func (c *client) GetUser(ctx context.Context, userID string) (*User, error) {
	query := `query GetUser($id: ID!) { user(id: $id) {` + provisioningUserFields + `} }`

	var result struct {
		User *User `json:"user"`
	}
	if err := c.graphQLRequestClassified(ctx, query, map[string]interface{}{"id": userID}, &result); err != nil {
		if isRootNotFound(err, "user") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get wiz user: %w", err)
	}
	return result.User, nil
}

// FindUserByEmail returns the user with that exact email, ignoring case, or nil when it does not exist.
func (c *client) FindUserByEmail(ctx context.Context, email string) (*User, error) {
	query := `query FindUser($first: Int, $after: String, $filterBy: UserFilters) {
		users(first: $first, after: $after, filterBy: $filterBy) {
			nodes {` + provisioningUserFields + `}
			pageInfo {
				endCursor
				hasNextPage
			}
		}
	}`

	cursor := ""
	for {
		variables := map[string]interface{}{
			"first":    100,
			"filterBy": map[string]interface{}{"search": email},
		}
		if cursor != "" {
			variables["after"] = cursor
		}

		var result struct {
			Users UserConnection `json:"users"`
		}
		if err := c.graphQLRequestClassified(ctx, query, variables, &result); err != nil {
			return nil, fmt.Errorf("failed to search wiz users: %w", err)
		}

		for i := range result.Users.Nodes {
			if strings.EqualFold(result.Users.Nodes[i].Email, email) {
				return &result.Users.Nodes[i], nil
			}
		}

		next, err := NextPageToken(result.Users.PageInfo)
		if err != nil {
			return nil, fmt.Errorf("failed to search wiz users: %w", err)
		}
		if next == "" {
			return nil, nil
		}
		if next == cursor {
			return nil, status.Error(codes.Internal, "failed to search wiz users: wiz returned the same cursor twice")
		}
		cursor = next
	}
}

// GetUserRole returns the role with the given ID, or nil when it does not exist.
func (c *client) GetUserRole(ctx context.Context, roleID string) (*UserRoleRef, error) {
	query := `query GetUserRole($id: ID!) { userRole(id: $id) { id name isProjectScoped } }`

	var result struct {
		UserRole *UserRoleRef `json:"userRole"`
	}
	if err := c.graphQLRequestClassified(ctx, query, map[string]interface{}{"id": roleID}, &result); err != nil {
		if isRootNotFound(err, "userRole") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get wiz role: %w", err)
	}
	return result.UserRole, nil
}

// UpdateUserRBAC replaces the user's role assignments and returns the updated user.
func (c *client) UpdateUserRBAC(ctx context.Context, userID string, rbac []UserRBACInput) (*User, error) {
	if rbac == nil {
		rbac = []UserRBACInput{}
	}
	query := `mutation UpdateUser($input: UpdateUserInputV2!) {
		updateUserV2(input: $input) {
			user {` + provisioningUserFields + `}
		}
	}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"id":          userID,
			"patchStrict": map[string]interface{}{"rbac": rbac},
		},
	}
	var result struct {
		UpdateUser struct {
			User *User `json:"user"`
		} `json:"updateUserV2"`
	}
	if err := c.graphQLRequestClassified(ctx, query, variables, &result); err != nil {
		return nil, fmt.Errorf("failed to update wiz user role assignments: %w", err)
	}
	user := result.UpdateUser.User
	if user == nil || user.ID != userID {
		return nil, status.Errorf(codes.Internal, "wiz did not confirm the update of user %q", userID)
	}
	return user, nil
}

// GetProject returns the project with the given ID, or nil when it does not exist.
func (c *client) GetProject(ctx context.Context, projectID string) (*Project, error) {
	query := `query GetProject($id: ID!) { project(id: $id) {` + provisioningProjectFields + `} }`

	var result struct {
		Project *Project `json:"project"`
	}
	if err := c.graphQLRequestClassified(ctx, query, map[string]interface{}{"id": projectID}, &result); err != nil {
		if isRootNotFound(err, "project") {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get wiz project: %w", err)
	}
	return result.Project, nil
}

// ProjectMemberField names a project list a user can be added to.
type ProjectMemberField string

const (
	ProjectOwnersField     ProjectMemberField = "projectOwners"
	SecurityChampionsField ProjectMemberField = "securityChampions"
)

// UpdateProjectMembers replaces the project's owners or security champions and returns the updated project.
func (c *client) UpdateProjectMembers(ctx context.Context, projectID string, field ProjectMemberField, userIDs []string) (*Project, error) {
	if field != ProjectOwnersField && field != SecurityChampionsField {
		return nil, fmt.Errorf("unsupported project member field %q", field)
	}
	if userIDs == nil {
		userIDs = []string{}
	}
	query := `mutation UpdateProject($input: UpdateProjectInput!) {
		updateProject(input: $input) {
			project {` + provisioningProjectFields + `}
		}
	}`
	variables := map[string]interface{}{
		"input": map[string]interface{}{
			"id":    projectID,
			"patch": map[string]interface{}{string(field): userIDs},
		},
	}
	var result struct {
		UpdateProject struct {
			Project *Project `json:"project"`
		} `json:"updateProject"`
	}
	if err := c.graphQLRequestClassified(ctx, query, variables, &result); err != nil {
		return nil, fmt.Errorf("failed to update wiz project %s: %w", field, err)
	}
	project := result.UpdateProject.Project
	if project == nil || project.ID != projectID {
		return nil, status.Errorf(codes.Internal, "wiz did not confirm the update of project %q", projectID)
	}
	return project, nil
}

// LockObject locks one Wiz user or project in this process and returns the unlock function.
func (c *client) LockObject(key string) func() {
	return c.locker.lock(key)
}
