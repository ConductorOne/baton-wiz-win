While developing the connector, please fill out this form. This information is needed to write docs and to help other users set up the connector.

## Connector capabilities

1. What resources does the connector sync?

   The connector syncs the following resources from Wiz:
   
   * **Users** - User accounts from the `users` GraphQL query. Includes user email, name, effective role, and assigned projects. Role grants and project member grants come from these fields.
   
   * **Roles** - User roles from the `userRolesV2` GraphQL query. Includes role name, description, scopes, whether it's built-in, and project-scoped status.
   
   * **Projects** - Wiz projects/workspaces from the `projects` GraphQL endpoint. Includes project name, description, project owners, and security champions. Creates grants for project owners and security champions (matched by email).
   
2. Can the connector provision any resources? If so, which ones? 

   Yes, entitlements only (no account provisioning):

   * **Role member** - Grant sets the user's role assignment (`updateUserV2`, `rbac`). Revoke removes it, and the user goes back to the role from the identity provider or to no role.
   * **Project member** - Grant/revoke adds or removes the project from the user's assigned projects in `rbac` (`updateUserV2`). Refused for users with a global role.
   * **Project owner / security champion** - Grant/revoke adds or removes the user from `projectOwners` / `securityChampions` (`updateProject`).

## Connector credentials 

1. What credentials or information are needed to set up the connector? (For example, API key, client ID and secret, domain, etc.)

   The connector requires four pieces of information:
   
   * **Wiz API URL** - The GraphQL API endpoint for your Wiz region (e.g., `https://api.us83.app.wiz.io/graphql`)
   * **OAuth2 Client ID** - The service account's client ID
   * **OAuth2 Client Secret** - The service account's client secret
   * **OAuth2 Auth Endpoint** - The token endpoint for authentication (typically `https://auth.app.wiz.io/oauth/token`)

2. For each item in the list above: 

   **How does a user create or look up that credential or info?**
   
   1. Log in to the Wiz portal (https://app.wiz.io)
   2. Navigate to Settings > Service Accounts
   3. Click "Add Service Account"
   4. Provide a name (e.g., "ConductorOne Baton Connector")
   5. Select the required permissions (see below)
   6. Click "Create"
   7. Copy the **Client ID** and **Client Secret** (the secret is only shown once!)
   8. The **API URL** can be found in your Wiz portal settings or documentation (varies by region: us17, us83, eu1, etc.)
   9. The **Auth Endpoint** is typically `https://auth.app.wiz.io/oauth/token` for all regions
   
   Documentation: https://docs.wiz.io/wiz-docs/docs/using-the-wiz-api (may be gated)
   
   **Does the credential need any specific scopes or permissions?**
   
   Yes, the service account must have the following permissions:
   
   * `read:users` - Required to sync users, role grants, and project members
   * `read:projects` - Required to sync projects, project owners, and security champions
   
   Note: The exact permission names may vary. Check them in the Wiz service account settings.
   
   **Is the list of scopes or permissions different to sync (read) versus provision (read-write)?**
   
   Yes. Sync needs only read permissions. Provisioning also needs `admin:users` (roles and project membership) and `admin:projects` (project owners and security champions).
   
   **What level of access or permissions does the user need in order to create the credentials?**
   
   The user must have permissions to create service accounts in Wiz. This typically requires:
   
   * **Admin** or **Project Admin** role in Wiz
   * Access to Settings > Service Accounts in the Wiz portal
   
   Note: Standard users typically cannot create service accounts. Contact your Wiz administrator if you don't have access to create service accounts.

## Known Limitations

The connector has the following known limitations:

1. **User ID Inconsistency**: Wiz returns different user IDs for the same user across different endpoints:
   - The connector uses email addresses as the canonical user identifier to work around this
   - Users without email addresses are skipped during sync

2. **Project folders**: a user with access to a project folder also has access to the projects inside it. The connector syncs only the direct assignment, so revoking a project inside the folder does not remove the access that comes from the folder
