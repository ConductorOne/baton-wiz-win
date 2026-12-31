# Test server

In-memory mock of the Wiz API. CI uses it because no Wiz tenant is available for writes.

| | Wiz | Test server |
| --- | --- | --- |
| Token endpoint | `https://auth.app.wiz.io/oauth/token` | `http://localhost:8765/oauth/token` |
| GraphQL endpoint | `https://api.<region>.app.wiz.io/graphql` | `http://localhost:8765/graphql` |
| Credentials | Service account | `test-client` / `test-secret` |

Supported operations: `users`, `user`, `projects`, `project`, `userRolesV2`, `userRole`, `updateUserV2`, `updateProject`. A query that asks for an unknown field fails.

## Source of the behavior

The Wiz API reference needs a login, so the shapes come from the schema and read-only responses of a real tenant.

- **Seen in Wiz**: field names and nullability, `NOT_FOUND` for a missing user or project, name `N/A` for an unknown role, null projects meaning every project, deleted users listed with their role unless the `status` filter excludes them.
- **Not verified**: the effect of the two mutations, their errors for an unknown role or project, and the token endpoint errors. They follow the schema and RFC 6749.

If Wiz behaves differently, change the test server first and then the connector.

## Run

```bash
go build ./cmd/baton-wiz-win && go run ./cmd/test-server &

export BATON_WIZ_API_URL=http://localhost:8765/graphql
export BATON_WIZ_AUTH_ENDPOINT=http://localhost:8765/oauth/token
export BATON_WIZ_CLIENT_ID=test-client BATON_WIZ_CLIENT_SECRET=test-secret
./baton-wiz-win
```

`check.sh` runs the cases that the shared `sync-test` action does not cover. Restart the server to reset its data; the seed is in `newState` in `main.go`.
