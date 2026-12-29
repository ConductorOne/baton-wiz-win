#!/usr/bin/env bash
# Checks that sync-test does not cover. Needs a running test server, the
# BATON_WIZ_* variables from ci.yaml, and the baton CLI.
set -euo pipefail

connector=$1
project_1=00000000-0000-4000-9000-000000000001
project_2=00000000-0000-4000-9000-000000000002
failed_precondition=9

# user_rbac EMAIL prints the assignments stored for the user, as compact JSON.
user_rbac() {
  curl -sf "$BATON_WIZ_API_URL" -H 'Authorization: Bearer test-access-token' -d "$(jq -n --arg email "$1" '{
    query: "query($f: UserFilters) { users(first: 1, filterBy: $f) { nodes { rbac { role { id } assignedProjects { id } } } } }",
    variables: {f: {search: $email}}}')" |
    jq -c '[.data.users.nodes[0].rbac[]? | [.role.id, (.assignedProjects | if . == null then null else map(.id) end)]]'
}

# set_rbac EMAIL ASSIGNMENTS replaces the assignments stored for the user. The
# test server uses the first one as the effective role.
set_rbac() {
  local id
  id=$(curl -sf "$BATON_WIZ_API_URL" -H 'Authorization: Bearer test-access-token' -d "$(jq -n --arg email "$1" '{
    query: "query($f: UserFilters) { users(first: 1, filterBy: $f) { nodes { id } } }",
    variables: {f: {search: $email}}}')" | jq -r '.data.users.nodes[0].id')
  curl -sf "$BATON_WIZ_API_URL" -H 'Authorization: Bearer test-access-token' -d "$(jq -n --arg id "$id" --argjson rbac "$2" '{
    query: "mutation UpdateUser($input: UpdateUserInputV2!) { updateUserV2(input: $input) { user { id } } }",
    variables: {input: {id: $id, patchStrict: {rbac: $rbac}}}}')" |
    jq --exit-status '.errors == null' >/dev/null
}

expect_rbac() {
  local got
  got=$(user_rbac "$1")
  if [ "$got" != "$2" ]; then
    echo "$1: expected assignments $2, got $got"
    exit 1
  fi
}

grant() {
  "$connector" --grant-principal="$1" --grant-principal-type=user --grant-entitlement="$2"
}

# revoke EMAIL ENTITLEMENT syncs first, because the CLI looks the grant up in the sync file.
revoke() {
  "$connector" || return
  "$connector" --revoke-grant="$2:user:$1"
}

# refused COMMAND... passes only when the connector exits with FailedPrecondition.
refused() {
  local code=0
  "$@" || code=$?
  if [ "$code" -ne "$failed_precondition" ]; then
    echo "expected exit $failed_precondition from: $*; got $code"
    exit 1
  fi
}

"$connector"
for type in user project; do
  baton resources --resource-type="$type" --output-format=json | jq --exit-status '.resources | length == 110' >/dev/null
done
baton resources --resource-type=user --output-format=json | jq --exit-status 'all(.. | strings; . != "deleted@example.com")' >/dev/null

echo "Revoking the last project leaves no projects, not every project."
grant norole@example.com role:PROJECT_READER:member
grant norole@example.com "project:$project_2:member"
revoke norole@example.com "project:$project_2:member"
expect_rbac norole@example.com '[["PROJECT_READER",[]]]'

echo "Changing between project-scoped roles keeps the projects."
grant member@example.com role:PROJECT_ADMIN:member
expect_rbac member@example.com "[[\"PROJECT_ADMIN\",[\"$project_1\",\"$project_2\"]]]"

echo "A user with every project is not reduced to one."
refused grant allprojects@example.com "project:$project_1:member"
grant allprojects@example.com role:PROJECT_ADMIN:member
expect_rbac allprojects@example.com '[["PROJECT_ADMIN",null]]'

echo "Access from the identity provider can only be overridden, not revoked."
refused revoke sso@example.com role:PROJECT_READER:member
refused revoke sso@example.com "project:$project_1:member"
expect_rbac sso@example.com '[]'
grant sso@example.com role:GLOBAL_READER:member
revoke sso@example.com role:GLOBAL_READER:member
expect_rbac sso@example.com '[]'

echo "Users with several assignments or a global role are left alone."
refused grant tworoles@example.com role:GLOBAL_ADMIN:member
refused grant admin@example.com "project:$project_1:member"
expect_rbac tworoles@example.com "[[\"PROJECT_READER\",[\"$project_1\"]],[\"GLOBAL_READER\",null]]"
expect_rbac admin@example.com '[["GLOBAL_ADMIN",null]]'

echo "An assignment that is not the effective one is not reported as already revoked."
project_reader="{\"role\":\"PROJECT_READER\",\"assignedProjects\":[\"$project_1\"]}"
global_reader='{"role":"GLOBAL_READER"}'
"$connector"
set_rbac tworoles@example.com "[$global_reader,$project_reader]"
refused "$connector" --revoke-grant="project:$project_1:member:user:tworoles@example.com"
expect_rbac tworoles@example.com "[[\"GLOBAL_READER\",null],[\"PROJECT_READER\",[\"$project_1\"]]]"
set_rbac tworoles@example.com "[$global_reader,{\"role\":\"PROJECT_READER\"}]"
refused "$connector" --revoke-grant="project:$project_1:member:user:tworoles@example.com"
"$connector"
set_rbac tworoles@example.com "[$project_reader,$global_reader]"
"$connector" --revoke-grant="role:GLOBAL_READER:member:user:tworoles@example.com"
expect_rbac tworoles@example.com "[[\"PROJECT_READER\",[\"$project_1\"]]]"
set_rbac tworoles@example.com "[$project_reader,$global_reader]"

echo "Revoking one of several roles keeps the others."
revoke tworoles@example.com role:PROJECT_READER:member
expect_rbac tworoles@example.com '[["GLOBAL_READER",null]]'

echo "All checks passed."
