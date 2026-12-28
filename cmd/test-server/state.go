package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
)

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
	for n := len(s.projects) + 1; n <= generatedRows; n++ {
		s.projects = append(s.projects, &project{id: projectID(n), name: fmt.Sprintf("Project %d", n)})
	}
	return s
}

func (s *state) listUsers(args map[string]any) (object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	filter, _ := args["filterBy"].(map[string]any)
	search, _ := filter["search"].(string)
	var nodes []object
	for _, u := range s.users {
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
		if u.id == id {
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
