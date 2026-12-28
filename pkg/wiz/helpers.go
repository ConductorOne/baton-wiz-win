package wiz

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GraphQLError is an error from a GraphQL response body, with its gRPC code.
type GraphQLError struct {
	Code   codes.Code
	Errors []graphQLError
}

func (e *GraphQLError) Error() string {
	return fmt.Sprintf("graphql errors: %+v", e.Errors)
}

func (e *GraphQLError) GRPCStatus() *status.Status {
	return status.New(e.Code, e.Error())
}

func graphQLErrorCode(errs []graphQLError) codes.Code {
	switch strings.ToUpper(errs[0].Extensions.Code) {
	case "NOT_FOUND":
		return codes.NotFound
	case "FORBIDDEN", "PERMISSION_DENIED", "UNAUTHORIZED":
		return codes.PermissionDenied
	case "UNAUTHENTICATED":
		return codes.Unauthenticated
	case "BAD_USER_INPUT", "INVALID_INPUT", "GRAPHQL_VALIDATION_FAILED":
		return codes.InvalidArgument
	case "RATE_LIMIT_EXCEEDED", "RATE_LIMITED", "TOO_MANY_REQUESTS", "SERVICE_UNAVAILABLE", "INTERNAL_SERVER_ERROR", "TIMEOUT":
		return codes.Unavailable
	default:
		return codes.Unknown
	}
}

// isRootNotFound reports whether Wiz says the root object itself is missing,
// as opposed to a nested field or an HTTP 404.
func isRootNotFound(err error, rootField string) bool {
	var gqlErr *GraphQLError
	if !errors.As(err, &gqlErr) || len(gqlErr.Errors) == 0 {
		return false
	}
	for _, e := range gqlErr.Errors {
		if !strings.EqualFold(e.Extensions.Code, "NOT_FOUND") || len(e.Path) != 1 || e.Path[0] != rootField {
			return false
		}
	}
	return true
}

// NextPageToken returns the next cursor. A page with more results but no
// cursor is an error, so the objects not listed do not look deleted.
func NextPageToken(pi PageInfo) (string, error) {
	if !pi.HasNextPage {
		return "", nil
	}
	if pi.EndCursor == "" {
		return "", status.Error(codes.Internal, "wiz reported more results but returned no cursor")
	}
	return pi.EndCursor, nil
}

// keyedLocker keeps concurrent updates to the same object from overwriting
// each other, since every mutation replaces a whole list.
type keyedLocker struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

func (k *keyedLocker) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*sync.Mutex)
	}
	l, ok := k.locks[key]
	if !ok {
		l = &sync.Mutex{}
		k.locks[key] = l
	}
	k.mu.Unlock()

	l.Lock()
	return l.Unlock
}
