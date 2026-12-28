![Baton Logo](./baton-logo.png)

# `baton-wiz-win` [![Go Reference](https://pkg.go.dev/badge/github.com/conductorone/baton-wiz-win.svg)](https://pkg.go.dev/github.com/conductorone/baton-wiz-win) ![verify](https://github.com/conductorone/baton-wiz-win/actions/workflows/verify.yaml/badge.svg)

`baton-wiz-win` is a connector for Wiz.io cloud security platform built using the [Baton SDK](https://github.com/conductorone/baton-sdk). It syncs IAM resources (users, roles, projects) from Wiz to enable comprehensive identity and access management.

Check out [Baton](https://github.com/conductorone/baton-sdk) to learn more the project in general.

# Prerequisites

- **Wiz Account**: You need an active Wiz account with API access
- **OAuth2 Credentials**: Create an OAuth2 client in Wiz with the following permissions:
  - `read:users` - To sync user information
  - `read:projects` - To sync project/workspace information
  - `admin:users` - Only for provisioning: to assign roles and project membership
  - `admin:projects` - Only for provisioning: to assign project owners and security champions
- **API Endpoints**: You'll need both the GraphQL API URL and the OAuth2 token endpoint for your Wiz region

# Getting Started

## brew

```bash
brew install conductorone/baton/baton conductorone/baton/baton-wiz-win

baton-wiz-win \
  --wiz-api-url "https://api.wiz.io/graphql" \
  --wiz-client-id "your-client-id" \
  --wiz-client-secret "your-client-secret" \
  --wiz-auth-endpoint "https://auth.wiz.io/oauth/token"

baton resources
```

## docker

```bash
docker run --rm -v $(pwd):/out \
  -e BATON_WIZ_API_URL="https://api.wiz.io/graphql" \
  -e BATON_WIZ_CLIENT_ID="your-client-id" \
  -e BATON_WIZ_CLIENT_SECRET="your-client-secret" \
  -e BATON_WIZ_AUTH_ENDPOINT="https://auth.wiz.io/oauth/token" \
  public.ecr.aws/conductorone/baton-wiz-win:latest -f "/out/sync.c1z"
```

## source

```bash
git clone --depth 1 https://github.com/ConductorOne/baton-sdk && (cd baton-sdk && go install ./cmd/baton)
go install github.com/conductorone/baton-wiz-win/cmd/baton-wiz-win@main

baton-wiz-win \
  --wiz-api-url "https://api.wiz.io/graphql" \
  --wiz-client-id "your-client-id" \
  --wiz-client-secret "your-client-secret" \
  --wiz-auth-endpoint "https://auth.wiz.io/oauth/token"

baton resources
```

# Data Model

`baton-wiz-win` synchronizes information about the following Wiz resources:

- **Users**: Wiz user accounts with email, name, status, and role assignments
- **Roles**: Wiz permission levels (Admin, Editor, Viewer, etc.) with member entitlements
- **Projects**: Wiz projects/workspaces with membership entitlements

`baton-wiz-win` supports entitlement provisioning (run with `--provisioning`):

| Entitlement | Grant | Revoke |
| --- | --- | --- |
| `role:<id>:member` | Sets the user's role. Replaces the role assigned before. | Removes the role assigned in Wiz. The user goes back to the role from the identity provider, or to no role. Fails if the user still has the role from the identity provider. |
| `project:<id>:member` | Adds the project to the user's assigned projects. Refused for users with a global role, which already covers every project. | Removes the project from the user's assigned projects. Fails if the project comes only from the identity provider. |
| `project:<id>:owner` / `project:<id>:champion` | Adds the user to the project's owners / security champions. | Removes the user from that list. |

For SSO users, a grant is a manual override of the role from the identity provider. The identity provider in Wiz must allow manual role overrides.

For users with more than one role assignment, the connector refuses role grants and project membership changes. A role revoke removes only that role. The connector also refuses to change the project membership of a user whose project-scoped role covers every project.

Access to a project folder also covers the projects inside it. Sync shows only the access to the folder, and a revoke of a project inside it does not remove the access that comes from the folder.

`baton-wiz-win` does not support account provisioning.

# Contributing, Support and Issues

We started Baton because we were tired of taking screenshots and manually
building spreadsheets. We welcome contributions, and ideas, no matter how
small&mdash;our goal is to make identity and permissions sprawl less painful for
everyone. If you have questions, problems, or ideas: Please open a GitHub Issue!

See [CONTRIBUTING.md](https://github.com/ConductorOne/baton/blob/main/CONTRIBUTING.md) for more details.

# `baton-wiz-win` Command Line Usage

```
baton-wiz-win

Usage:
  baton-wiz-win [flags]
  baton-wiz-win [command]

Available Commands:
  capabilities       Get connector capabilities
  completion         Generate the autocompletion script for the specified shell
  help               Help about any command

Flags:
  -f, --file string                  The path to the c1z file to sync with ($BATON_FILE) (default "sync.c1z")
  -h, --help                         help for baton-wiz-win
      --log-format string            The output format for logs: json, console ($BATON_LOG_FORMAT) (default "json")
      --log-level string             The log level: debug, info, warn, error ($BATON_LOG_LEVEL) (default "info")
  -p, --provisioning                 If this connector supports provisioning, this must be set in order for provisioning actions to be enabled ($BATON_PROVISIONING)
      --ticketing                    This must be set to enable ticketing support ($BATON_TICKETING)
  -v, --version                      version for baton-wiz-win
      --wiz-api-url string           required: The Wiz GraphQL API endpoint (e.g., https://api.wiz.io/graphql) ($BATON_WIZ_API_URL)
      --wiz-auth-endpoint string     required: OAuth2 token endpoint (e.g., https://auth.wiz.io/oauth/token) ($BATON_WIZ_AUTH_ENDPOINT)
      --wiz-client-id string         required: OAuth2 client ID for Wiz API authentication ($BATON_WIZ_CLIENT_ID)
      --wiz-client-secret string     required: OAuth2 client secret for Wiz API authentication ($BATON_WIZ_CLIENT_SECRET)

Use "baton-wiz-win [command] --help" for more information about a command.
```
