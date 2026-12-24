#!/usr/bin/env bash
# Roles in a workspace (ADR 0042, 0043) end to end against the local dev stack: what a viewer, a
# member, an admin and someone outside the workspace can do to its projects, and that access ends
# when a member is removed (their API tokens too) or a project moves to a workspace they are not in.
# The users are made in the database with the admin's password; nothing is deployed.
#
# Usage: scripts/roles-test.sh
set -euo pipefail

URL=${SERVERA_URL:-http://servera.localhost}
EMAIL=${SERVERA_EMAIL:-admin@example.com}
PASSWORD=${SERVERA_PASSWORD:-correct-horse-battery}
WORK=$(mktemp -d)
STAMP=$(date +%H%M%S)
FAILED=0
ROLES=(viewer member admin outsider)

ok() { printf '\033[32m✔ %s\033[0m\n' "$*"; }
fail() { printf '\033[31m✖ %s\033[0m\n' "$*"; FAILED=1; }
step() { printf '\n\033[1;36m▸ %s\033[0m\n' "$*"; }
req() { curl -sS -b "$WORK/$1" -c "$WORK/$1" -X "$2" "$URL/api/v1$3" -H "Content-Type: application/json" -H "Origin: $URL" ${4:+-d "$4"} -w '\n%{http_code}'; }
body() { req "$@" | sed '$d'; }
code() { req "$@" | tail -n1; }
json() { python3 -c "import sys,json; d=json.load(sys.stdin); print($1)"; }
psql() { docker exec -i servera-db psql -U servera -d servera -tAq "$@"; }
mail() { echo "roles-$1-$STAMP@example.com"; }

cleanup() {
  psql -c "DELETE FROM users WHERE email LIKE 'roles-%-$STAMP@example.com';" >/dev/null 2>&1 || true
  for p in ${PROJECTS[@]+"${PROJECTS[@]}"}; do
    name=$(body owner GET "/projects/$p" 2>/dev/null | json 'd["project"]["name"]' 2>/dev/null || true)
    [ -n "$name" ] && code owner DELETE "/projects/$p" "{\"confirmName\":\"$name\",\"skipFinalBackup\":true}" >/dev/null 2>&1 || true
  done
  # Deleted as the dashboard deletes one: its row stays for the projects deleted in it.
  psql -c "UPDATE workspaces SET deleted_at=now() WHERE name LIKE 'Roles $STAMP%' AND deleted_at IS NULL;" >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT
PROJECTS=()

# expect NAME EXPECTED... : one status per role in ROLES order, for the request after --.
expect() {
  local what=$1; shift
  local want=("${@:1:4}"); shift 4
  local i got=() bad=""
  for i in 0 1 2 3; do
    got+=("$(code "${ROLES[$i]}" "$@")")
    [ "${got[$i]}" = "${want[$i]}" ] || bad=1
  done
  if [ -z "$bad" ]; then ok "$what: viewer ${got[0]}, member ${got[1]}, admin ${got[2]}, outsider ${got[3]}"
  else fail "$what: want ${want[*]}, got ${got[*]}"; fi
}

code owner POST /auth/login "$(printf '{"email":"%s","password":"%s"}' "$EMAIL" "$PASSWORD")" >/dev/null
W=$(body owner POST /workspaces "{\"name\":\"Roles $STAMP\"}" | json 'd["id"]')
for r in "${ROLES[@]}"; do
  psql -c "INSERT INTO users (id,email,name,password_hash,admin) SELECT gen_random_uuid(),'$(mail "$r")','$r',password_hash,false FROM users WHERE lower(email)=lower('$EMAIL');" >/dev/null
  [ "$r" = outsider ] || psql -c "INSERT INTO workspace_members (workspace_id,user_id,role) SELECT '$W',id,'$r' FROM users WHERE email='$(mail "$r")';" >/dev/null
  [ "$(code "$r" POST /auth/login "$(printf '{"email":"%s","password":"%s"}' "$(mail "$r")" "$PASSWORD")")" = 200 ] || fail "$r cannot sign in"
done
RES=$(body owner POST /projects "{\"name\":\"roles $STAMP\",\"workspaceId\":\"$W\"}")
P=$(echo "$RES" | json 'd["project"]["id"]'); E=$(echo "$RES" | json 'd["environment"]["id"]'); PROJECTS+=("$P")
S=$(body owner POST "/projects/$P/services?environment=$E" '{"name":"web","source":{"type":"image","image":"traefik/whoami"}}' | json 'd["id"]')

step "What each role can do"
expect "see the project" 200 200 200 404 GET "/projects/$P"
expect "list the workspace's projects" 200 200 200 200 GET /projects
[ "$(body outsider GET /projects | json "sum(1 for p in d if p['id']=='$P')")" = 0 ] && ok "the outsider's list leaves the project out" || fail "the outsider lists the project"
expect "see deployments" 200 200 200 404 GET "/services/$S/deployments?environment=$E"
expect "read variables (secrets)" 403 200 200 404 GET "/services/$S/variables?environment=$E"
expect "change variables" 403 204 204 404 PATCH "/services/$S/variables?environment=$E" '{"set":{"ROLE_TEST":"1"}}'
for r in viewer member admin outsider; do H="$r-$STAMP.example.com"; c=$(code "$r" POST "/services/$S/domains?environment=$E" "{\"hostname\":\"$H\"}"); echo "$c" >"$WORK/domain-$r"; done
[ "$(cat "$WORK"/domain-{viewer,member,admin,outsider} | tr '\n' ' ')" = "403 201 201 404 " ] && ok "add a domain: viewer 403, member 201, admin 201, outsider 404" || fail "add a domain: got $(cat "$WORK"/domain-{viewer,member,admin,outsider} | tr '\n' ' ')"
expect "rename the project" 403 403 200 404 PATCH "/projects/$P" "{\"name\":\"roles $STAMP\"}"
expect "make an environment" 403 403 201 404 POST "/projects/$P/environments" "{\"name\":\"stage-$STAMP\"}"
expect "invite someone" 403 403 201 404 POST "/workspaces/$W/invites" "{\"email\":\"x-$STAMP@example.com\",\"role\":\"viewer\"}"
expect "add a server (the installation's)" 403 403 403 403 POST /nodes '{"name":"nope"}'
expect "read Cloudflare settings (the installation's)" 403 403 403 403 GET /settings/cloudflare
expect "read Hetzner settings (the installation's)" 403 403 403 403 GET /settings/hetzner
expect "see the servers' details (the installation's)" 200 200 200 200 GET /nodes
[ "$(body member GET /nodes | json 'all(set(n) <= {"id","name","status","online","schedulable","buildServer","public"} and n.get("public") in (None,True,False) for n in d)')" = True ] && ok "others see a server's name and state, not its address, capacity or load" || fail "a non-administrator sees server details"
NODE=$(body owner GET /nodes | json 'd[0]["id"]')
expect "read a server's metrics" 403 403 403 403 GET "/nodes/$NODE/metrics"
BASE=$(body owner GET /me | json 'd["baseDomain"]')
expect "claim a name under the installation's domain" 403 422 422 404 POST "/services/$S/domains?environment=$E" "{\"hostname\":\"taken-$STAMP.$BASE\"}"
OTHERSVC=01a2617f-d163-72e1-b2d5-000000000001
expect "run another service's build as an image" 403 422 422 404 PUT "/services/$S/config?environment=$E" "{\"source\":{\"type\":\"image\",\"image\":\"servera/$OTHERSVC:01a2617f-d163-72e1-b2d5-000000000002\"}}"
expect "list GitHub repositories of a workspace they are not in" 404 404 404 404 GET "/github/repos?workspace=$(body owner GET /me | json 'd["workspaces"][0]["id"]')"
P2=$(body owner POST /projects "{\"name\":\"roles del $STAMP\",\"workspaceId\":\"$W\"}" | json 'd["project"]["id"]'); PROJECTS+=("$P2")
expect "delete a project (owners only)" 403 403 403 404 DELETE "/projects/$P2" "{\"confirmName\":\"roles del $STAMP\",\"skipFinalBackup\":true}"

step "Removing a member ends their access, tokens included"
TOK=$(body member POST /tokens '{"name":"roles","role":"member","expiresInDays":1}' | json 'd["token"]')
tcode() { curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TOK" "$URL/api/v1$1"; }
[ "$(tcode "/projects/$P")" = 200 ] && ok "the member's API token reaches the project" || fail "the member's token does not reach the project"
MID=$(psql -c "SELECT id FROM users WHERE email='$(mail member)'")
[ "$(code owner DELETE "/workspaces/$W/members/$MID")" = 204 ] && ok "the owner removes the member" || fail "removing the member failed"
[ "$(code member GET "/projects/$P")" = 404 ] && ok "their session no longer sees the project" || fail "a removed member still sees the project"
[ "$(tcode "/projects/$P")" = 404 ] && ok "nor does their API token" || fail "a removed member's token still reaches the project"
[ "$(tcode "/services/$S/variables?environment=$E")" = 404 ] && ok "nor its variables" || fail "a removed member's token still reads variables"

step "Moving a project ends access from the workspace it left"
W2=$(body owner POST /workspaces "{\"name\":\"Roles $STAMP elsewhere\"}" | json 'd["id"]')
[ "$(code owner POST "/projects/$P/move" "{\"workspaceId\":\"$W2\"}")" = 204 ] && ok "the owner moves the project" || fail "moving failed"
for r in viewer admin; do
  [ "$(code "$r" GET "/projects/$P")" = 404 ] && ok "the $r of the old workspace no longer sees it" || fail "the $r of the old workspace still sees the moved project"
done
[ "$(code admin GET "/services/$S/deployments?environment=$E")" = 404 ] && ok "nor its services" || fail "the old workspace's admin still reaches its services"
[ "$(code owner GET "/projects/$P")" = 200 ] && ok "the owner, in both, still does" || fail "the owner lost the moved project"

if [ "$FAILED" = 0 ]; then printf '\n\033[1;32mRoles passed.\033[0m\n'; else printf '\n\033[1;31mRoles failed.\033[0m\n'; exit 1; fi
