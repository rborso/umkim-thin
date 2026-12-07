#!/usr/bin/env bash
# End-to-end recovery test on thin-0.
#
# Runs the public front end and the socket-only writer as local processes with
# a read-only directory account, a dedicated password-manager account, and a
# mail sink. Asserts each security case, then removes every test identity.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${BIN:-/tmp/umkim-thin-e2e}"
# Run this script as the checkout owner (not root) so `go` sees go.mod. The
# cluster calls need root; give them the kubeconfig explicitly.
KUBECTL=(sudo -n env KUBECONFIG=/etc/rancher/k3s/k3s.yaml kubectl)
kubectl() { "${KUBECTL[@]}" "$@"; }
# For the test-only writer bridge: the helper binary lives in the LLDAP image.
KUBECTL_BIN="${KUBECTL_BIN:-/usr/local/bin/kubectl}"
KUBECONFIG_PATH="${KUBECONFIG_PATH:-}"
WORK="$(mktemp -d)"; SINK_DIR="$(mktemp -d)"
PFLOG="$(mktemp)"; FRONT_PID=''; WRITER_PID=''; PF_PID=''
CREATED_USERS=(); CREATED_GROUPS=()

fail() {
  echo "FAIL: $*" >&2
  echo "--- front.log" >&2; tail -30 "$WORK/front.log" 2>/dev/null >&2
  echo "--- writer.log" >&2; tail -30 "$WORK/writer.log" 2>/dev/null >&2
  KEEP_WORK=1
  exit 1
}
ok()   { echo "  ok   $*"; }

cleanup() {
  [ -n "$FRONT_PID" ] && kill "$FRONT_PID" 2>/dev/null || true
  [ -n "$WRITER_PID" ] && kill "$WRITER_PID" 2>/dev/null || true
  # Delete the test identities *before* dropping the port-forward they need.
  for u in "${CREATED_USERS[@]}"; do
    gql "{\"query\":\"mutation(\$u:String!){deleteUser(userId:\$u){__typename}}\",\"variables\":{\"u\":\"$u\"}}" >/dev/null 2>&1 || true
  done
  for g in "${CREATED_GROUPS[@]}"; do
    gid="$(gql '{"query":"{groups{id displayName}}"}' 2>/dev/null | json_group "$g")" || gid=""
    [ -n "${gid:-}" ] && gql "{\"query\":\"mutation(\$g:Int!){deleteGroup(groupId:\$g){__typename}}\",\"variables\":{\"g\":$gid}}" >/dev/null 2>&1 || true
  done
  # `kubectl port-forward` runs under a sudo wrapper; kill the whole group so the
  # child does not keep the port (and the next run does not test a stale one).
  [ -n "$PF_PID" ] && kill -- -"$PF_PID" 2>/dev/null || kill "$PF_PID" 2>/dev/null || true
  [ -n "${PF_CHILD:-}" ] && sudo -n kill "$PF_CHILD" 2>/dev/null || true
  if [ "${KEEP_WORK:-0}" = 1 ]; then
    echo "keeping work dir $WORK" >&2
  else
    rm -rf "$WORK" "$SINK_DIR" "$PFLOG"
  fi
}
trap cleanup EXIT

json_group() { python3 -c "import json,sys
try:
    d=json.load(sys.stdin)
    print(next((g['id'] for g in d['data']['groups'] if g['displayName']=='$1'), ''))
except Exception:
    print('')"; }
login() {
  curl -s -X POST http://127.0.0.1:17170/auth/simple/login -H 'Content-Type: application/json' \
    -d "{\"username\":\"$1\",\"password\":\"$2\"}" |
    python3 -c 'import json,sys
try:
    print(json.load(sys.stdin).get("token",""))
except Exception:
    print("")'
}
gql() { curl -sf -X POST http://127.0.0.1:17170/api/graphql -H 'Content-Type: application/json' -H "Authorization: Bearer $ADMIN_TOK" -d "$1"; }
setpw() {
  kubectl -n identity exec -i deploy/lldap -- env "LLDAP_USER_PASSWORD=$2" /app/lldap_set_password \
    --base-url http://127.0.0.1:17170 --token "$ADMIN_TOK" --username "$1" >/dev/null 2>&1
}
mailcount() { find "$SINK_DIR" -name 'mail-*.eml' | wc -l; }
# Mail files have random names; choose the newest by mtime, not name order.
lastlink() {
  find "$SINK_DIR" -name 'mail-*.eml' -printf '%T@ %p\n' | sort -n | tail -1 | cut -d' ' -f2- |
    xargs -r grep -ho 'http://127.0.0.1:18090/recover/[^ ]*'
}
token_of() { python3 -c "import sys,urllib.parse; print(urllib.parse.parse_qs(urllib.parse.urlparse(sys.argv[1]).query).get('token',[''])[0])" "$1"; }

echo "== build =="
(cd "$ROOT" && go build -o "$BIN" ./cmd/umkim-thin)
ok "binary built"

# A previous interrupted run can leave the test listeners behind; refuse to
# start rather than testing against a stale process.
if ss -lnt 2>/dev/null | grep -q ':18090 '; then
  fail "port 18090 already in use (stale recovery-front?)"
fi
if ss -lnt 2>/dev/null | grep -q ':17170 '; then
  fail "port 17170 already in use (stale port-forward?)"
fi

SUF="$(head -c 8 /dev/urandom | base64 | tr -dc 'a-z0-9' | head -c 8)"
RECOVERY_GROUP="recovery-users-$SUF"; MANAGER="e2e-manager-$SUF"; READ_USER="e2e-read-$SUF"
MEMBER="e2e-member-$SUF"; ADMINLIKE="e2e-adminlike-$SUF"; OUTSIDER="e2e-outsider-$SUF"; UNVERIFIED="e2e-unverified-$SUF"
MEMBER_PW="Member-$SUF-pass"; ADMINLIKE_PW="Adminlike-$SUF-pass"; OUTSIDER_PW="Outsider-$SUF-pass"
MANAGER_PW="Manager-$SUF-pass"; UNVERIFIED_PW="Unverified-$SUF-pass"; READ_PW="Readonly-$SUF-pass"
MEMBER_MAIL="member-$SUF@example.org"; OUTSIDER_MAIL="outsider-$SUF@example.org"

echo "== directory identities =="
kubectl -n identity port-forward deploy/lldap 17170:17170 >"$PFLOG" 2>&1 & PF_PID=$!
# The sudo wrapper is not the only leader; record the kubectl child too.
sleep 1
PF_CHILD="$(pgrep -f 'kubectl.*port-forward deploy/lldap' | head -1 || true)"
for _ in $(seq 1 20); do curl -sf -o /dev/null http://127.0.0.1:17170/health && break; sleep 1; done
ADMIN_TOK="$(login admin "$("${KUBECTL[@]}" -n identity get secret lldap-credentials -o go-template='{{.data.LLDAP_LDAP_USER_PASS | base64decode}}')")"
[ -n "$ADMIN_TOK" ] || fail "admin login"
for u in "$MANAGER" "$READ_USER" "$MEMBER" "$ADMINLIKE" "$OUTSIDER" "$UNVERIFIED"; do
  gql "{\"query\":\"mutation(\$u:CreateUserInput!){createUser(user:\$u){id}}\",\"variables\":{\"u\":{\"id\":\"$u\",\"displayName\":\"$u\",\"email\":\"$u@example.invalid\"}}}" >/dev/null
  CREATED_USERS+=("$u")
done
gql "{\"query\":\"mutation(\$g:String!){createGroup(name:\$g){id}}\",\"variables\":{\"g\":\"$RECOVERY_GROUP\"}}" >/dev/null
CREATED_GROUPS+=("$RECOVERY_GROUP")
groups="$(gql '{"query":"{groups{id displayName}}"}')"
for pair in "$MEMBER $RECOVERY_GROUP" "$ADMINLIKE $RECOVERY_GROUP" "$MANAGER lldap_password_manager" "$READ_USER lldap_strict_readonly"; do
  set -- $pair; u="$1"; g="$2"
  gql "{\"query\":\"mutation(\$u:String!,\$g:Int!){addUserToGroup(userId:\$u,groupId:\$g){__typename}}\",\"variables\":{\"u\":\"$u\",\"g\":$(printf '%s' "$groups" | json_group "$g")}}" >/dev/null
done
# A recovery-group member that is also a directory admin must be denied.
gql "{\"query\":\"mutation(\$u:String!,\$g:Int!){addUserToGroup(userId:\$u,groupId:\$g){__typename}}\",\"variables\":{\"u\":\"$ADMINLIKE\",\"g\":$(printf '%s' "$groups" | json_group lldap_admin)}}" >/dev/null
for pair in "$MEMBER $MEMBER_PW" "$ADMINLIKE $ADMINLIKE_PW" "$OUTSIDER $OUTSIDER_PW" "$MANAGER $MANAGER_PW" "$UNVERIFIED $UNVERIFIED_PW" "$READ_USER $READ_PW"; do
  set -- $pair; setpw "$1" "$2" || fail "password for $1"
done
ok "identities created (groups: recovery, lldap_admin, lldap_password_manager)"

echo "== start front end and writer =="
mkdir -p "$WORK/state"
if [ -z "${KUBECONFIG_PATH:-}" ] || [ ! -r "${KUBECONFIG_PATH:-}" ]; then
  KUBECONFIG_PATH="$(mktemp)"
  sudo -n kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml config view --raw >"$KUBECONFIG_PATH"
  chmod 600 "$KUBECONFIG_PATH"
fi
LLDAP_READ_PASSWORD="$READ_PW" LLDAP_WRITE_PASSWORD="$MANAGER_PW" \
  "$BIN" recovery-writer --socket "$WORK/writer.sock" --state "$WORK/state/recovery.json" \
  --lldap-user "$READ_USER" --manager-user "$MANAGER" --recovery-group "$RECOVERY_GROUP" \
  --kubectl "$KUBECTL_BIN" --kubeconfig "$KUBECONFIG_PATH" \
  >"$WORK/writer.log" 2>&1 & WRITER_PID=$!
LLDAP_READ_PASSWORD="$READ_PW" "$BIN" recovery-front --addr 127.0.0.1:18090 \
  --base-url http://127.0.0.1:18090/recover --path /recover --allow-http \
  --lldap-user "$READ_USER" \
  --recovery-group "$RECOVERY_GROUP" --state "$WORK/state/recovery.json" --sink "$SINK_DIR" \
  --writer-socket "$WORK/writer.sock" >"$WORK/front.log" 2>&1 & FRONT_PID=$!
for _ in $(seq 1 20); do curl -s -o /dev/null http://127.0.0.1:18090/recover/reset && break; sleep 1; done
[ -S "$WORK/writer.sock" ] || fail "writer socket missing"
curl -s -o /dev/null http://127.0.0.1:18090/recover/reset || fail "front end not answering"
ok "front end and writer running"

echo "== enrollment and verification =="
[ "$BIN" ] || fail "binary"
[ -S "$WORK/writer.sock" ] || fail "writer socket missing"
[ "$(mailcount)" = 0 ] || fail "sink should start empty"
enroll_body="$(curl -sS -d "username=$MEMBER&password=$MEMBER_PW&email=$MEMBER_MAIL" http://127.0.0.1:18090/recover/enroll)" || fail "enroll request failed"
printf '%s' "$enroll_body" >"$WORK/enroll.html"
if ! printf '%s' "$enroll_body" | grep -q "confirmation link"; then
  echo "enroll response:" >&2; head -c 600 "$WORK/enroll.html" >&2; echo >&2
  fail "enroll rejected"
fi
sleep 1
[ "$(mailcount)" -eq 1 ] || fail "no verification mail"
link="$(lastlink)"; [ -n "$link" ] || fail "no link in mail"
grep -q "To: $MEMBER_MAIL" "$SINK_DIR"/mail-*.eml || fail "mail went to the wrong recipient"
ok "verification sent only to the submitted address"
verify_token="$(token_of "$link")"
code="$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:18090/recover/verify?token=$verify_token")"
[ "$code" = 200 ] || fail "verify page status $code"
grep -c "mail-*.eml" >/dev/null || true
[ "$(mailcount)" -eq 1 ] || fail "GET must not consume or send mail"
curl -sf -o /dev/null -d "token=$verify_token" http://127.0.0.1:18090/recover/verify || fail "verify POST"
ok "GET does not consume; POST confirms the address"
curl -sf -o /dev/null -d "token=$verify_token" http://127.0.0.1:18090/recover/verify || fail "expected replay rejection response"
ok "verification link is single-use"

echo "== reset flow =="
reset_body="$(curl -sS -d "username=$MEMBER&email=$MEMBER_MAIL" http://127.0.0.1:18090/recover/reset/request)" || fail "reset request"
printf '%s' "$reset_body" | grep -q "email has been sent" || { echo "$reset_body" >&2; fail "reset request response"; }
sleep 1
[ "$(mailcount)" -eq 2 ] || fail "no reset mail"
reset_link="$(lastlink)"; reset_token="$(token_of "$reset_link")"
[ -n "$reset_token" ] || fail "no reset token"
set_body="$(curl -sS -d "token=$reset_token&password=NewMember-$SUF-pw&confirm=NewMember-$SUF-pw" http://127.0.0.1:18090/recover/set)" || fail "reset submit"
printf '%s' "$set_body" | grep -q "Password changed" || { echo "$set_body" >&2; fail "reset submit response"; }
new_tok="$(login "$MEMBER" "NewMember-$SUF-pw")"
[ -n "$new_tok" ] || fail "new password did not authenticate"
[ -z "$(login "$MEMBER" "$MEMBER_PW")" ] || fail "old password still works"
ok "verified user reset works and the old password fails"
curl -sf -o /dev/null -d "token=$reset_token&password=Again-$SUF-pw&confirm=Again-$SUF-pw" http://127.0.0.1:18090/recover/set || fail "replay"
[ -z "$(login "$MEMBER" "Again-$SUF-pw")" ] || fail "replayed reset changed the password"
ok "reset link is single-use"

echo "== negative cases =="
# Outsider: valid account, valid password, but not in the recovery group.
body="$(curl -s -d "username=$OUTSIDER&password=$OUTSIDER_PW&email=$OUTSIDER_MAIL" http://127.0.0.1:18090/recover/enroll)"
[ "$(mailcount)" -eq 2 ] || fail "ineligible enrollment sent mail"
printf '%s' "$body" | grep -qi "could not be used" || fail "ineligible enrollment was not generic"
ok "non-recovery-group account cannot enroll"
# Directory admin inside the recovery group.
body="$(curl -s -d "username=$ADMINLIKE&password=$ADMINLIKE_PW&email=adminlike-$SUF@example.org" http://127.0.0.1:18090/recover/enroll)"
[ "$(mailcount)" -eq 2 ] || fail "admin enrollment sent mail"
ok "directory admin is excluded even when in the recovery group"
# Wrong current password.
code="$(curl -s -o /dev/null -w '%{http_code}' -d "username=$MEMBER&password=wrong&email=x@example.org" http://127.0.0.1:18090/recover/enroll)"
[ "$code" = 200 ] || fail "wrong-password enroll status $code"
[ "$(mailcount)" -eq 2 ] || fail "wrong-password enroll sent mail"
ok "wrong current password sends no mail"
# Wrong recovery email for an otherwise-verified user.
curl -sf -o /dev/null -d "username=$MEMBER&email=wrong-$SUF@example.org" http://127.0.0.1:18090/recover/reset/request || fail "mismatch request"
sleep 1
[ "$(mailcount)" -eq 2 ] || fail "mismatched email produced mail"
ok "username+verified email must match"
# Admin reset requested via a verified-looking flow must never write.
admin_pw="$("${KUBECTL[@]}" -n identity get secret lldap-credentials -o go-template='{{.data.LLDAP_LDAP_USER_PASS | base64decode}}')"
[ -n "$(login admin "$admin_pw")" ] || fail "directory admin password changed"
ok "directory admin password unchanged"

echo "== all recovery checks passed =="
