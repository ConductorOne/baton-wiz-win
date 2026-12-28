// Command test-server is an in-memory mock of the Wiz API for integration tests.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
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
