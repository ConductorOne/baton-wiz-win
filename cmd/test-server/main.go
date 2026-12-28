// Command test-server is an in-memory mock of the Wiz API for integration tests.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	listenAddr       = "localhost:8765"
	testClientID     = "test-client"
	testClientSecret = "test-secret"
	testAccessToken  = "test-access-token"
	wizAudience      = "wiz-api"

	codeNotFound         = "NOT_FOUND"
	codeBadUserInput     = "BAD_USER_INPUT"
	codeValidationFailed = "GRAPHQL_VALIDATION_FAILED"
)

type graphQLError struct {
	Message    string            `json:"message"`
	Path       []string          `json:"path,omitempty"`
	Extensions map[string]string `json:"extensions"`
}

func (e *graphQLError) Error() string {
	return e.Message
}

func newError(code, message string) *graphQLError {
	return &graphQLError{Message: message, Extensions: map[string]string{"code": code}}
}

func handleToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	switch {
	case r.PostForm.Get("grant_type") != "client_credentials":
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type")
	case r.PostForm.Get("audience") != wizAudience:
		writeOAuthError(w, http.StatusBadRequest, "invalid_request")
	case r.PostForm.Get("client_id") != testClientID || r.PostForm.Get("client_secret") != testClientSecret:
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client")
	default:
		writeJSON(w, http.StatusOK, object{"access_token": testAccessToken, "token_type": "Bearer", "expires_in": 3600})
	}
}

func handleGraphQL(s *state) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testAccessToken {
			writeJSON(w, http.StatusUnauthorized, object{"errors": []*graphQLError{newError("UNAUTHENTICATED", "invalid token")}})
			return
		}

		var req struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, object{"errors": []*graphQLError{newError(codeBadUserInput, err.Error())}})
			return
		}

		root, err := parseOperation(req.Query, req.Variables)
		if err != nil {
			writeJSON(w, http.StatusOK, object{"data": nil, "errors": []*graphQLError{newError(codeValidationFailed, err.Error())}})
			return
		}

		result, err := resolve(s, root)
		if err != nil {
			var gqlErr *graphQLError
			if !errors.As(err, &gqlErr) {
				gqlErr = newError(codeValidationFailed, err.Error())
			}
			gqlErr.Path = []string{root.name}
			writeJSON(w, http.StatusOK, object{"data": object{root.name: nil}, "errors": []*graphQLError{gqlErr}})
			return
		}
		writeJSON(w, http.StatusOK, object{"data": object{root.name: result}})
	}
}

func resolve(s *state, root field) (any, error) {
	var result any
	var err error
	switch root.name {
	case "users":
		result, err = s.listUsers(root.args)
	case "projects":
		result, err = s.listProjects(root.args)
	case "userRolesV2":
		result = s.listRoles()
	case "user":
		result, err = s.getUser(root.args)
	case "project":
		result, err = s.getProject(root.args)
	case "userRole":
		result = s.getRole(root.args)
	case "updateUserV2":
		result, err = s.updateUser(root.args)
	case "updateProject":
		result, err = s.updateProject(root.args)
	default:
		err = fmt.Errorf("unknown field %q", root.name)
	}
	if err != nil {
		return nil, err
	}
	return selectFields(result, root)
}

func writeOAuthError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, object{"error": code})
}

func writeJSON(w http.ResponseWriter, status int, body object) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		fmt.Fprintf(os.Stderr, "write response: %v\n", err)
	}
}

type object = map[string]any

// field is one requested field with its arguments and nested fields.
type field struct {
	name   string
	args   map[string]any
	fields []field
}

var tokenPattern = regexp.MustCompile(`\$?[A-Za-z_][A-Za-z0-9_]*|[0-9]+|[^\s,]`)

type parser struct {
	tokens []string
	vars   map[string]any
}

// parseOperation reads a query or mutation with one root field. It supports
// only what the connector uses: no aliases, fragments, or directives.
func parseOperation(query string, vars map[string]any) (field, error) {
	p := &parser{tokens: tokenPattern.FindAllString(query, -1), vars: vars}
	for p.peek() != "{" {
		if p.next() == "" {
			return field{}, errors.New("operation has no selection")
		}
	}
	fields, err := p.selection()
	if err != nil {
		return field{}, err
	}
	if len(fields) != 1 || p.peek() != "" {
		return field{}, errors.New("expected one root field")
	}
	return fields[0], nil
}

func (p *parser) peek() string {
	if len(p.tokens) == 0 {
		return ""
	}
	return p.tokens[0]
}

func (p *parser) next() string {
	t := p.peek()
	if t != "" {
		p.tokens = p.tokens[1:]
	}
	return t
}

func (p *parser) selection() ([]field, error) {
	p.next()
	var fields []field
	for p.peek() != "}" {
		f := field{name: p.next(), args: map[string]any{}}
		if f.name == "" {
			return nil, errors.New("selection is not closed")
		}
		if p.peek() == "(" {
			if err := p.arguments(f.args); err != nil {
				return nil, err
			}
		}
		if p.peek() == "{" {
			nested, err := p.selection()
			if err != nil {
				return nil, err
			}
			f.fields = nested
		}
		fields = append(fields, f)
	}
	p.next()
	if len(fields) == 0 {
		return nil, errors.New("selection is empty")
	}
	return fields, nil
}

func (p *parser) arguments(args map[string]any) error {
	p.next()
	for p.peek() != ")" {
		name, colon, value := p.next(), p.next(), p.next()
		if colon != ":" || value == "" {
			return fmt.Errorf("invalid argument %q", name)
		}
		if value[0] == '$' {
			args[name] = p.vars[value[1:]]
			continue
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("unsupported value %q for argument %q", value, name)
		}
		args[name] = n
	}
	p.next()
	return nil
}

// selectFields returns only the requested fields and rejects unknown ones, so
// a query that forgets a field fails here as it does in Wiz.
func selectFields(value any, f field) (any, error) {
	switch v := value.(type) {
	case object:
		if v == nil {
			return nil, nil
		}
		if len(f.fields) == 0 {
			return nil, fmt.Errorf("field %q needs a selection", f.name)
		}
		out := make(object, len(f.fields))
		for _, nested := range f.fields {
			child, ok := v[nested.name]
			if !ok {
				return nil, fmt.Errorf("unknown field %q in %q", nested.name, f.name)
			}
			selected, err := selectFields(child, nested)
			if err != nil {
				return nil, err
			}
			out[nested.name] = selected
		}
		return out, nil
	case []object:
		if v == nil {
			return nil, nil
		}
		out := make([]any, 0, len(v))
		for _, item := range v {
			selected, err := selectFields(item, f)
			if err != nil {
				return nil, err
			}
			out = append(out, selected)
		}
		return out, nil
	default:
		return value, nil
	}
}

type role struct {
	id            string
	projectScoped bool
}

// assignment gives a user a role. Nil projects means every project.
type assignment struct {
	Role         string   `json:"role"`
	Projects     []string `json:"assignedProjects"`
	TenantGroups []string `json:"assignedTenantGroups"`
}

// user has assignments made in Wiz (rbac) and, for SSO users, one from the
// identity provider. The ones made in Wiz win.
type user struct {
	id    string
	email string
	rbac  []assignment
	idp   *assignment
	// Wiz lists deleted users, but does not return them by ID.
	deleted bool
}

type project struct {
	id        string
	name      string
	owners    []string
	champions []string
}

type state struct {
	mu       sync.Mutex
	roles    []role
	users    []*user
	projects []*project
}

// Enough generated rows to need a second page of 100.
const generatedRows = 110

func userID(n int) string    { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
func projectID(n int) string { return fmt.Sprintf("00000000-0000-4000-9000-%012d", n) }

func newState() *state {
	s := &state{
		roles: []role{
			{id: "GLOBAL_ADMIN"},
			{id: "GLOBAL_READER"},
			{id: "PROJECT_ADMIN", projectScoped: true},
			{id: "PROJECT_READER", projectScoped: true},
		},
		users: []*user{
			{id: userID(1), email: "admin@example.com", rbac: []assignment{{Role: "GLOBAL_ADMIN"}}},
			{id: userID(2), email: "member@example.com", rbac: []assignment{{Role: "PROJECT_READER", Projects: []string{projectID(1), projectID(2)}}}},
			{id: userID(3), email: "sso@example.com", idp: &assignment{Role: "PROJECT_READER", Projects: []string{projectID(1)}}},
			{id: userID(4), email: "norole@example.com"},
			{id: userID(5), email: "tworoles@example.com", rbac: []assignment{{Role: "PROJECT_READER", Projects: []string{projectID(1)}}, {Role: "GLOBAL_READER"}}},
			{id: userID(6), email: "allprojects@example.com", rbac: []assignment{{Role: "PROJECT_READER"}}},
		},
		projects: []*project{
			{id: projectID(1), name: "Project 1", owners: []string{userID(1)}, champions: []string{userID(2)}},
			{id: projectID(2), name: "Project 2"},
		},
	}
	for n := len(s.users) + 1; n <= generatedRows; n++ {
		s.users = append(s.users, &user{id: userID(n), email: fmt.Sprintf("user%d@example.com", n), rbac: []assignment{{Role: "GLOBAL_READER"}}})
	}
	s.users = append(s.users, &user{id: userID(generatedRows + 1), email: "deleted@example.com", rbac: []assignment{{Role: "GLOBAL_ADMIN"}}, deleted: true})
	for n := len(s.projects) + 1; n <= generatedRows; n++ {
		s.projects = append(s.projects, &project{id: projectID(n), name: fmt.Sprintf("Project %d", n)})
	}
	return s
}

func (s *state) listUsers(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var filter struct {
		Search string `json:"search"`
		Status struct {
			NotEquals []string `json:"notEquals"`
		} `json:"status"`
	}
	if err := decodeInput(args["filterBy"], &filter); err != nil {
		return nil, err
	}
	search := filter.Search
	excludeDeleted := slices.Contains(filter.Status.NotEquals, "DELETED")
	var nodes []object
	for _, u := range s.users {
		if u.deleted && excludeDeleted {
			continue
		}
		if strings.Contains(strings.ToLower(u.email), strings.ToLower(search)) {
			nodes = append(nodes, s.userObject(u))
		}
	}
	return page(nodes, args)
}

func (s *state) listProjects(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	nodes := make([]object, 0, len(s.projects))
	for _, p := range s.projects {
		nodes = append(nodes, s.projectObject(p))
	}
	return page(nodes, args)
}

func (s *state) listRoles() []object {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]object, 0, len(s.roles))
	for _, r := range s.roles {
		out = append(out, s.roleObject(r.id))
	}
	return out
}

func (s *state) getUser(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, err := s.findUser(args["id"])
	if err != nil {
		return nil, err
	}
	return s.userObject(u), nil
}

func (s *state) getProject(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, err := s.findProject(args["id"])
	if err != nil {
		return nil, err
	}
	return s.projectObject(p), nil
}

func (s *state) getRole(args map[string]any) object {
	s.mu.Lock()
	defer s.mu.Unlock()

	id, _ := args["id"].(string)
	return s.roleObject(id)
}

func (s *state) updateUser(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var input struct {
		ID    string `json:"id"`
		Patch struct {
			RBAC []assignment `json:"rbac"`
		} `json:"patchStrict"`
	}
	if err := decodeInput(args["input"], &input); err != nil {
		return nil, err
	}
	u, err := s.findUser(input.ID)
	if err != nil {
		return nil, err
	}
	for _, a := range input.Patch.RBAC {
		if !slices.ContainsFunc(s.roles, func(r role) bool { return r.id == a.Role }) {
			return nil, newError(codeBadUserInput, fmt.Sprintf("unknown role %q", a.Role))
		}
		for _, id := range a.Projects {
			if _, err := s.findProject(id); err != nil {
				return nil, err
			}
		}
	}
	u.rbac = input.Patch.RBAC
	return object{"user": s.userObject(u)}, nil
}

func (s *state) updateProject(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var input struct {
		ID    string `json:"id"`
		Patch struct {
			Owners    *[]string `json:"projectOwners"`
			Champions *[]string `json:"securityChampions"`
		} `json:"patch"`
	}
	if err := decodeInput(args["input"], &input); err != nil {
		return nil, err
	}
	p, err := s.findProject(input.ID)
	if err != nil {
		return nil, err
	}
	for _, list := range []*[]string{input.Patch.Owners, input.Patch.Champions} {
		if list == nil {
			continue
		}
		for _, id := range *list {
			if _, err := s.findUser(id); err != nil {
				return nil, err
			}
		}
	}
	if input.Patch.Owners != nil {
		p.owners = *input.Patch.Owners
	}
	if input.Patch.Champions != nil {
		p.champions = *input.Patch.Champions
	}
	return object{"project": s.projectObject(p)}, nil
}

func (s *state) findUser(id any) (*user, error) {
	for _, u := range s.users {
		if u.id == id && !u.deleted {
			return u, nil
		}
	}
	return nil, newError(codeNotFound, "Resource not found")
}

func (s *state) findProject(id any) (*project, error) {
	for _, p := range s.projects {
		if p.id == id {
			return p, nil
		}
	}
	return nil, newError(codeNotFound, "Resource not found")
}

func (s *state) userObject(u *user) object {
	effective := assignment{}
	switch {
	case len(u.rbac) > 0:
		effective = u.rbac[0]
	case u.idp != nil:
		effective = *u.idp
	}
	effectiveRole := object{"id": "", "name": "", "isProjectScoped": false}
	if effective.Role != "" {
		effectiveRole = s.roleObject(effective.Role)
	}

	var rbac []object
	for _, a := range u.rbac {
		rbac = append(rbac, object{
			"role":                 s.roleObject(a.Role),
			"assignedProjects":     s.projectRefs(a.Projects),
			"assignedTenantGroups": idRefs(a.TenantGroups),
		})
	}
	return object{
		"id":                        u.id,
		"name":                      u.email,
		"email":                     u.email,
		"effectiveRole":             effectiveRole,
		"effectiveAssignedProjects": s.projectRefs(effective.Projects),
		"rbac":                      rbac,
	}
}

func (s *state) projectObject(p *project) object {
	return object{
		"id":                p.id,
		"name":              p.name,
		"description":       "",
		"projectOwners":     s.userRefs(p.owners),
		"securityChampions": s.userRefs(p.champions),
	}
}

// roleObject returns name "N/A" for an unknown role, as Wiz does.
func (s *state) roleObject(id string) object {
	out := object{"id": id, "name": "N/A", "description": "", "scopes": []string{}, "builtin": true, "isProjectScoped": false}
	for _, r := range s.roles {
		if r.id == id {
			out["name"] = r.id
			out["isProjectScoped"] = r.projectScoped
		}
	}
	return out
}

func (s *state) projectRefs(ids []string) []object {
	if ids == nil {
		return nil
	}
	refs := make([]object, 0, len(ids))
	for _, id := range ids {
		if p, err := s.findProject(id); err == nil {
			refs = append(refs, object{"id": p.id, "name": p.name})
		}
	}
	return refs
}

func (s *state) userRefs(ids []string) []object {
	refs := make([]object, 0, len(ids))
	for _, id := range ids {
		if u, err := s.findUser(id); err == nil {
			refs = append(refs, object{"id": u.id, "email": u.email})
		}
	}
	return refs
}

func idRefs(ids []string) []object {
	var refs []object
	for _, id := range ids {
		refs = append(refs, object{"id": id})
	}
	return refs
}

func page(nodes []object, args map[string]any) (object, error) {
	first, ok := args["first"].(float64)
	if !ok || first < 1 {
		return nil, newError(codeBadUserInput, "first must be a positive number")
	}
	start := 0
	if after, ok := args["after"].(string); ok {
		n, err := strconv.Atoi(strings.TrimPrefix(after, "cursor-"))
		if err != nil || n < 0 || n > len(nodes) {
			return nil, newError(codeBadUserInput, "invalid cursor")
		}
		start = n
	}
	end := min(start+int(first), len(nodes))
	pageInfo := object{"hasNextPage": end < len(nodes), "endCursor": nil}
	if end > start {
		pageInfo["endCursor"] = fmt.Sprintf("cursor-%d", end)
	}
	return object{"nodes": append([]object{}, nodes[start:end]...), "pageInfo": pageInfo}, nil
}

func decodeInput(input, target any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return newError(codeBadUserInput, err.Error())
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return newError(codeBadUserInput, err.Error())
	}
	return nil
}

func run() error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /oauth/token", handleToken)
	mux.HandleFunc("POST /graphql", handleGraphQL(newState()))

	srv := &http.Server{Addr: listenAddr, Handler: mux, ReadHeaderTimeout: 30 * time.Second}
	return srv.ListenAndServe()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, strings.TrimSpace(err.Error()))
		os.Exit(1)
	}
}
