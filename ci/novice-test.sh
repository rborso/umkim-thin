#!/usr/bin/env bash
# Tier 1 checks for the one-command installer. No root and no cluster.
set -euo pipefail
cd "$(dirname "$0")/.."
[ -f charts/apps/gitea/Chart.yaml ] || {
  echo "charts/apps submodule is missing; run: git submodule update --init --recursive" >&2
  exit 1
}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
ok()   { echo "  ok    $*"; }

echo "== installer syntax =="
bash -n install.sh
ok "bash -n install.sh"
if command -v shellcheck >/dev/null 2>&1; then
  if shellcheck -S warning install.sh; then
    ok "shellcheck"
  else
    echo "  warn  shellcheck reported issues (not fatal for this test)" >&2
  fi
fi

echo "== help =="
./install.sh --help >/dev/null
ok "--help"

if [ -x teardown.sh ]; then
  ./teardown.sh --help >/dev/null
  ok "teardown --help"
  ./teardown.sh --dry-run >/dev/null 2>&1
  ok "teardown dry-run"
else
  fail "teardown.sh is missing or not executable"
fi
if [ -x uninstall-ha.sh ]; then
  ./uninstall-ha.sh --help >/dev/null
  ok "uninstall-ha --help"
else
  fail "uninstall-ha.sh is missing or not executable"
fi
if [ -x install-single.sh ]; then
  bash -n install-single.sh
  ok "bash -n install-single.sh"
  ./install-single.sh --help >/dev/null
  ok "install-single --help"
  # Exercise the prompts and env rendering without touching a host.
  printf '%s\n' \
    example.com \
    192.0.2.10 \
    '' \
    '' \
    admin@example.com \
    '' \
    '' \
    1 \
    '' '' '' '' '' '' '' |
    ./install-single.sh --dry-run >/dev/null
  ok "install-single dry-run"
else
  fail "install-single.sh is missing or not executable"
fi

echo "== upgrade reuse =="
# An existing install reuses its zone/email, so an upgrade is one flag. This
# fixture tests the upgrade plan, not the runner's RAM, disk or cluster access.
reuse_state="$tmp/state"
mkdir -p "$reuse_state"
printf 'UMKIM_THIN_ZONE=example.com\nUMKIM_THIN_ACME_EMAIL=admin@example.com\n' >"$reuse_state/config.env"
out=$(UMKIM_THIN_STATE_DIR="$reuse_state" ./install.sh --reuse-k3s --dry-run --skip-preflight 2>&1) || fail "install.sh --reuse-k3s --dry-run failed: $out"
printf '%s' "$out" | grep -q "reusing zone example.com" || fail "the zone was not reused"
printf '%s' "$out" | grep -q "reusing email admin@example.com" || fail "the email was not reused"
ok "reuses zone and email from the existing install"

echo "== CLI parity =="
# Every console surface has a CLI command. These run without a cluster, so they
# catch a command that no longer builds or parses its flags.
if [ -x ./umkim-thin ]; then
  bin=./umkim-thin
else
  bin="go run ./cmd/umkim-thin"
fi
$bin version --offline >/dev/null && ok "version --offline"
$bin version --json --offline >/dev/null && ok "version --json"
$bin config >/dev/null && ok "config"
$bin config --json >/dev/null && ok "config --json"
for sub in "app plan --help" "app storage --help" "app validate --help" "account-mail --help" "servarr settings --help" \
           "servarr indexers --help" "servarr profiles --help" "invite --help" "status --help" \
           "version --help" "config --help"; do
  # shellcheck disable=SC2086
  $bin $sub >/dev/null || fail "$sub exited non-zero"
done
ok "new subcommands parse their flags"

echo "== render-only =="
./install.sh --render-only --zone example.com --email admin@example.com --out "$tmp/render" >/dev/null
for f in identity-values.yml console-values.yml recovery-values.yml config.env traefik-config.yaml; do
  [ -s "$tmp/render/$f" ] || fail "render-only did not write $f"
done
grep -qx 'enabled: false' "$tmp/render/recovery-values.yml" || fail "recovery must be off by default"
ok "rendered all four files"

# The rendered values must be usable by the charts, not just syntactically YAML.
helm template identity charts/identity -f "$tmp/render/identity-values.yml" >/dev/null
ok "identity values render"
console_render=$(helm template console charts/umkim-thin -f "$tmp/render/console-values.yml")
python3 -c '
import sys, yaml
docs = list(yaml.safe_load_all(sys.stdin))
pod = next(d["spec"]["template"]["spec"] for d in docs
           if d and d["kind"] == "Deployment" and d["metadata"]["name"] == "umkim-thin-console")
volumes = {v["name"]: v for v in pod["volumes"]}
assert volumes["state"]["persistentVolumeClaim"]["claimName"] == "umkim-thin-state"
secret = volumes["account-mail"]["secret"]
assert secret["secretName"] == "umkim-thin-smtp" and secret["optional"] is True
assert not any(d and d["kind"] == "Secret" and d["metadata"]["name"] == "umkim-thin-smtp" for d in docs)
mount = next(m for c in pod["containers"] if c["name"] == "console"
             for m in c["volumeMounts"] if m["name"] == "account-mail")
assert mount["readOnly"] and "subPath" not in mount
assert all(m["name"] != "account-mail" for c in pod["initContainers"] for m in c["volumeMounts"])
' <<<"$console_render" || fail "the console requires or owns the SMTP Secret, or uses a different state PVC"
ok "console values render"
python3 - "$tmp/render/traefik-config.yaml" <<'PY'
import sys, yaml
with open(sys.argv[1]) as f:
    d = yaml.safe_load(f)
assert d["kind"] == "HelmChartConfig", d
values = d["spec"]["valuesContent"]
assert "certificatesresolvers.letsencrypt.acme.email" in values
assert "identity-traefik" in values
assert "acme.httpchallenge.entrypoint=web" in values, "ACME must use HTTP-01"
assert "allowACMEByPass: true" in values, "the web entrypoint must let ACME bypass the redirect"
assert "nodePort: 30080" in values, "Traefik web must pin 30080 for the router"
assert "nodePort: 30443" in values, "Traefik websecure must pin 30443 for the router"
assert "nodePort: 30444" in values, "Traefik vpn must pin the internal 30444 port"
print("  ok    traefik config parses")
PY

grep -q '^UMKIM_THIN_ZONE=example.com$' "$tmp/render/config.env" || fail "zone missing from config.env"
grep -q '^UMKIM_THIN_IDENTITY_CHART=/data/chart-mirror/identity-' "$tmp/render/config.env" || fail "identity chart path missing"
grep -q '^UMKIM_THIN_WG_ENDPOINT=wg.example.com:51820$' "$tmp/render/config.env" || fail "WireGuard endpoint is not wg.<zone>:<port>"
grep -q '^UMKIM_THIN_TRUSTED_ACCESS_ENABLED=true$' "$tmp/render/config.env" || fail "trusted access should default on"
grep -q '^UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED=false$' "$tmp/render/config.env" || fail "trusted management should default off without CIDRs"
grep -q '^consoleHost: "console.example.com"$' "$tmp/render/console-values.yml" || fail "console host missing"
grep -q '^  portalHost: "auth.example.com"$' "$tmp/render/identity-values.yml" || fail "portal host missing"
ok "generated config has the expected values"

mode=$(stat -c '%a' "$tmp/render/identity-values.yml")
[ "$mode" = "600" ] || fail "identity-values.yml mode is $mode, want 600"
ok "identity values are 0600"

# An endpoint that already carries a port must not get a second one; the
# Ansible template used to append it unconditionally.
./install.sh --render-only --zone example.com --email admin@example.com \
  --wg-endpoint wg.example.com:51999 --out "$tmp/render-wg" >/dev/null
grep -q '^UMKIM_THIN_WG_ENDPOINT=wg.example.com:51999$' "$tmp/render-wg/config.env" \
  || fail "an explicit WireGuard endpoint port was doubled"
ok "an explicit WireGuard endpoint port is kept"

echo "== external proxy render =="
./install.sh --render-only --zone example.com --email admin@example.com \
  --external-proxy --out "$tmp/render-proxy" >/dev/null || fail "install.sh --external-proxy --render-only failed"
grep -q '^UMKIM_THIN_EXTERNAL_PROXY=true$' "$tmp/render-proxy/config.env" \
  || fail "external-proxy mode is not recorded in config.env"
grep -q '^  portalEntrypoint: web$' "$tmp/render-proxy/identity-values.yml" \
  || fail "the portal is not published on the web entrypoint behind a proxy"
grep -q '^  portalTLS: false$' "$tmp/render-proxy/identity-values.yml" \
  || fail "the portal still terminates TLS behind a proxy"
grep -q '^externalProxy: true$' "$tmp/render-proxy/console-values.yml" \
  || fail "the console values do not enable external-proxy mode"
python3 - "$tmp/render-proxy/traefik-config.yaml" <<'PY'
import sys, yaml
values = yaml.safe_load(open(sys.argv[1]))["spec"]["valuesContent"]
assert "certificatesresolvers" not in values, "ACME is still configured behind a proxy"
assert "redirections" not in values, "web must not redirect to websecure behind a proxy"
assert "nodePort: 30080" in values
PY
helm template identity charts/identity -f "$tmp/render-proxy/identity-values.yml" >/dev/null || \
  fail "the external-proxy identity values do not render"
helm template console charts/umkim-thin -f "$tmp/render-proxy/console-values.yml" >/dev/null || \
  fail "the external-proxy console values do not render"
ok "--external-proxy publishes plain HTTP and disables ACME"

# Pinning the proxy's source addresses must replace the insecure trust with an
# explicit allowlist and force Local traffic policy: under Cluster policy k3s
# servicelb presents its own pod address, which the allowlist cannot match.
./install.sh --render-only --zone example.com --email admin@example.com \
  --external-proxy --external-proxy-trusted-ips 10.0.0.5,10.0.0.6 --out "$tmp/render-proxy-ips" >/dev/null || \
  fail "install.sh --external-proxy-trusted-ips --render-only failed"
python3 - "$tmp/render-proxy-ips/traefik-config.yaml" <<'PY'
import sys, yaml
values = yaml.safe_load(open(sys.argv[1]))["spec"]["valuesContent"]
assert "web.forwardedHeaders.trustedIPs=10.0.0.5,10.0.0.6" in values, values
assert "websecure.forwardedHeaders.trustedIPs=10.0.0.5,10.0.0.6" in values, values
assert "forwardedHeaders.insecure" not in values, "an allowlist must not also trust every source"
assert "externalTrafficPolicy: Local" in values, "an allowlist requires Local traffic policy"
PY
ok "--external-proxy-trusted-ips pins the forwarded-header trust"

./install.sh --render-only --zone example.com --email admin@example.com \
  --external-proxy --external-proxy-trusted-ips 10.0.0.5 \
  --external-traffic-policy Cluster --out "$tmp/render-proxy-cluster" >/dev/null 2>&1 && \
  fail "an allowlist with Cluster traffic policy must be refused"
ok "an allowlist refuses Cluster traffic policy"

echo "== trust-lan detection =="
fakebin="$tmp/fakebin"
mkdir -p "$fakebin"
cat >"$fakebin/ip" <<'EOS'
#!/bin/sh
case "$*" in
  *"route show scope link"*) echo "192.168.50.0/24 dev eth9 proto kernel src 192.168.50.10" ;;
  *"route show default"*) echo "default via 192.168.50.1 dev eth9 proto static" ;;
  *) exit 0 ;;
esac
EOS
chmod +x "$fakebin/ip"
out=$(PATH="$fakebin:$PATH" ./install.sh --render-only --zone example.com \
  --email admin@example.com --trust-lan --out "$tmp/render-lan" 2>&1) || \
  fail "install.sh --trust-lan failed: $out"
printf '%s' "$out" | grep -q "trusting the host LAN: 192.168.50.0/24" || \
  fail "trust-lan did not report the detected subnet: $out"
for want in \
  '^UMKIM_THIN_TRUSTED_ACCESS_ENABLED=true$' \
  '^UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED=true$' \
  '^UMKIM_THIN_TRUSTED_MANAGEMENT_CIDRS=192.168.50.0/24$' \
  '^UMKIM_THIN_TRUSTED_MANAGEMENT_EXCLUDE_CIDRS=192.168.50.1/32$'; do
  grep -q "$want" "$tmp/render-lan/config.env" || fail "trust-lan config missing $want"
done
ok "--trust-lan trusts the attached subnet and excludes the gateway"

echo "== chart mirror names =="
mirror="$tmp/mirror"
mkdir -p "$mirror"
for d in charts/identity charts/umkim-thin charts/wireguard-gateway charts/apps/*; do
  [ -d "$d" ] || continue
  helm package "$d" --destination "$mirror" >/dev/null
done
for f in catalog/*.yaml; do
  ref=$(awk '/^chart:/{c=1} c && /^  ref:/{print $2; exit}' "$f")
  ver=$(awk '/^chart:/{c=1} c && /^  version:/{print $2; exit}' "$f")
  name=${ref##*/}
  [ -f "$mirror/$name-$ver.tgz" ] || { echo "missing chart package: $name-$ver.tgz" >&2; exit 1; }
done
ok "every catalog entry has a packaged chart"

echo "== input validation =="
if ./install.sh --render-only --zone invalid --email a@b.com --out "$tmp/bad" >/dev/null 2>&1; then
  fail "an invalid zone was accepted"
fi
if ./install.sh --render-only --zone example.com --out "$tmp/bad" >/dev/null 2>&1; then
  fail "a missing email was accepted"
fi
ok "invalid input is rejected"

echo "== dry run =="
out=$(./install.sh --dry-run --zone example.com --email admin@example.com --skip-preflight)
printf '%s\n' "$out" | grep "dry run" >/dev/null || fail "dry run did not print the plan"
ok "dry run prints a plan"

echo "== doctor without a cluster =="
# It must explain the failure, not crash.
if ./install.sh --doctor >"$tmp/doctor" 2>&1; then
  # A developer machine may have a live cluster; both outcomes are valid as
  # long as the command did not crash.
  :
fi
grep -qE "FAIL|ok" "$tmp/doctor" || fail "doctor produced no checks"
ok "doctor runs without a cluster"
