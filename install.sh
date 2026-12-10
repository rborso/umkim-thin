#!/usr/bin/env bash
# umkim-thin — one-command install on a single Rocky Linux 9/10 host.
#
#   sudo ./install.sh --zone example.com --email you@example.com
#   sudo ./install.sh --zone example.com --email you@example.com --image <ref>
#   sudo ./install.sh --backup
#   sudo ./install.sh --doctor
#
# The script is idempotent: re-running it upgrades the charts and keeps the
# generated secrets. It never regenerates a secret that already exists.
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$SCRIPT_DIR"

# Release version. It must be the *exact* release, not "the last tag in
# history": a build from a commit between releases used to claim the previous
# release and mislead the console's update check. A git checkout is a release
# only when HEAD is on a v* tag and the tracked tree is clean; anything else is
# a dev build (the update check stays off). Source tarballs without .git carry
# the checked-in VERSION file. UMKIM_THIN_VERSION overrides both for a release
# build.
build_version() {
  if [ -n "${UMKIM_THIN_VERSION:-}" ]; then
    printf '%s' "${UMKIM_THIN_VERSION#v}"
    return
  fi
  if git rev-parse --git-dir >/dev/null 2>&1; then
    local tag
    if tag=$(git describe --tags --exact-match --match 'v[0-9]*' 2>/dev/null) &&
       [ -z "$(git status --porcelain --untracked-files=no 2>/dev/null)" ]; then
      printf '%s' "${tag#v}"
    else
      printf 'dev+%s' "$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
    fi
    return
  fi
  if [ -f VERSION ]; then
    tr -d '[:space:]' < VERSION
    return
  fi
  printf 'dev'
}
VERSION="$(build_version)"
ZONE=""
EMAIL=""
LAN_CIDR="${UMKIM_THIN_LAN_CIDR:-192.168.1.0/24}"
WG_SUBNET="${UMKIM_THIN_WG_SUBNET:-192.168.168.0/24}"
WG_SERVER_IP="${UMKIM_THIN_WG_SERVER_IP:-192.168.168.1}"
IMAGE=""
IMAGE_PULL_POLICY=""
IMAGE_TAR=""
BUILD_IMAGE=1
DRY_RUN=0
RENDER_ONLY=0
ASSUME_YES=0
ACME_STAGING=0
# External TLS termination: a front proxy holds the wildcard certificate and
# Traefik only serves plain HTTP. Sticky on an upgrade like the trusted flags.
EXTERNAL_PROXY="${UMKIM_THIN_EXTERNAL_PROXY:-}"
# Optional source addresses of that proxy ("10.0.0.5,10.0.0.6"); empty trusts
# forwarded headers from any source on web/websecure.
EXTERNAL_PROXY_TRUSTED_IPS="${UMKIM_THIN_EXTERNAL_PROXY_TRUSTED_IPS:-}"
# Concrete address of the proxy, used for in-cluster OIDC host aliases. Defaults
# to the first trusted IP; set it explicitly when the proxy name is not one of
# the source addresses.
EXTERNAL_PROXY_ADDR="${UMKIM_THIN_EXTERNAL_PROXY_ADDR:-}"
# Traefik Service traffic policy. Empty keeps Cluster, which is what the
# trusted-address list assumes (NodePort rewrites the source to a node address).
EXTERNAL_TRAFFIC_POLICY="${UMKIM_THIN_EXTERNAL_TRAFFIC_POLICY:-}"
SKIP_PREFLIGHT=0
SKIP_DNS_CHECK=0
SKIP_PORT_CHECK=0
REUSE_K3S=0
QUIET=0
OUT=""
MODE="install"

DATA_DIR="${UMKIM_THIN_DATA_DIR:-/var/lib/umkim-thin}"
STATE_DIR="${UMKIM_THIN_STATE_DIR:-/etc/umkim-thin}"
# Writable root mounted at /backups; the console creates new targets below it.
BACKUP_ROOT="${UMKIM_THIN_BACKUP_ROOT_HOST:-/srv/umkim-thin/backups}"
HELM_VERSION="3.22.2"
K3S_CHANNEL="${K3S_CHANNEL:-stable}"
WG_PORT="${WG_PORT:-51820}"
WG_ENDPOINT="${WG_ENDPOINT:-}"
# Optional NFS backup target, "server:/path", mounted at /backups/nfs.
BACKUP_NFS="${BACKUP_NFS:-}"
# Trusted access is sticky: an empty value means "reuse config.env" (see
# reuse_previous_values), so a re-run never flips a security switch silently.
# A fresh install turns the VPN bypass on; --no-trusted-access opts out.
TRUSTED_ACCESS_ENABLED="${TRUSTED_ACCESS_ENABLED:-}"
TRUSTED_MANAGEMENT_ENABLED="${TRUSTED_MANAGEMENT_ENABLED:-}"
TRUSTED_MANAGEMENT_CIDRS="${TRUSTED_MANAGEMENT_CIDRS:-}"
TRUSTED_MANAGEMENT_EXCLUDE_CIDRS="${TRUSTED_MANAGEMENT_EXCLUDE_CIDRS:-}"
# --trust-lan adds the host's directly attached private IPv4 subnets to the
# trusted-management CIDRs; it is an install-time convenience, not a stored
# setting (the resulting CIDRs are saved in config.env).
TRUST_LAN="${TRUST_LAN:-}"
# Opt-in verified-email password recovery. Off by default; sticky on upgrade.
PASSWORD_RECOVERY="${UMKIM_THIN_PASSWORD_RECOVERY:-}"
HELM=""
# The directory base DN. This must stay stable for the life of a cluster: LLDAP's
# entries and every app's bind search base are rooted at it, so changing it on an
# upgrade breaks every app's directory login (the shell default below is only a
# first-install convenience; reuse_previous_values keeps the stored one).
BASE_DN="${BASE_DN:-}"
CONSOLE_NAMESPACE="umkim-thin"
IDENTITY_NAMESPACE="identity"
# The console chart carries RBAC in this namespace so it can manage the
# optional WireGuard gateway. The gateway chart may not be installed yet, so
# the installer creates the namespace up front (the Ansible path does too).
WG_NAMESPACE="wireguard"

log()  { printf '\n==> %s\n' "$*"; }
info() { printf '    %s\n' "$*"; }
warn() { printf 'WARN: %s\n' "$*" >&2; }
die()  { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

usage() {
  cat <<'USAGE'
umkim-thin installer — single-node Rocky Linux 9/10

Usage:
  sudo ./install.sh --zone <domain> --email <address> [options]
  sudo ./install.sh --backup [--out <dir>]
  sudo ./install.sh --doctor [--insecure]
  sudo ./install.sh --uninstall [--purge-data]   (runs teardown.sh)

Required for an install:
  --zone <domain>       Public zone; auth.<zone>, console.<zone> and apps use it.
  --email <address>     ACME account email (also the directory admin email).

Options:
  --build-image         Build the console image from this checkout (the default;
                        needs podman or docker).
  --image <ref>         Use an already-available console image instead.
  --image-tar <file>    Import an image archive into k3s; pass --image with the
                        archive's tag (default localhost/umkim-thin:novice).
  --acme-staging        Use the Let's Encrypt staging directory (testing only).
  --base-dn <dn>        Directory base DN for a fresh install (default
                        dc=umkim,dc=thin). It is fixed for the life of the
                        cluster: apps bind into this subtree, so a re-run always
                        reuses the stored value.
  --external-proxy      A reverse proxy in front of the cluster terminates TLS
                        (a wildcard certificate). Traefik serves plain HTTP on
                        the "web" entrypoint and requests no ACME certificates;
                        public URLs stay https://<zone>.
  --external-proxy-trusted-ips <csv>
                        Source addresses of that proxy; Traefik accepts its
                        X-Forwarded-* headers only from them. The installer also
                        trusts this node's addresses when a NodePort rewrites the
                        source. Empty trusts any source (safe only while web is
                        reachable solely by the proxy).
  --external-proxy-addr <ip>
                        Address of the front proxy used for the in-cluster OIDC
                        host aliases (default: the first trusted IP). Pointing
                        the alias at the proxy gives the app the public
                        certificate instead of Traefik's self-signed one.
  --external-traffic-policy <Cluster|Local>
                        Traefik Service traffic policy. With
                        --external-proxy-trusted-ips the installer forces Local:
                        Cluster policy presents k3s's servicelb pod address to
                        Traefik, so no per-proxy allowlist can match. Local
                        preserves the proxy address but only serves on a node
                        that runs Traefik, so point the proxy at those nodes
                        (see docs/install.md).
  --reuse-k3s           Use an existing k3s installation.
  --skip-preflight      Skip OS/resource/command checks (not recommended).
  --skip-dns-check      Do not require auth.<zone>/console.<zone> to resolve.
  --skip-port-check     Do not require ports 80/443/6443/51820 to be free.
  --wg-endpoint <host>  Public WireGuard address clients dial (default
                        wg.<zone>); the port is appended unless you give one.
  --backup-nfs <server:/path>
                        Mount an NFS export as a selectable backup target
                        (kept across re-runs; see Backups in the console).
  --trusted-access      Let VPN clients use the public app URL (the app's own
                        login); on by default, kept across re-runs.
  --no-trusted-access   Turn the VPN bypass off explicitly.
  --trust-lan           Trust the host's directly attached private IPv4
                        subnets too (the LAN); excludes the default gateway.
                        Implies --trusted-access.
  --trusted-management-cidrs <csv>
                        Source ranges allowed to skip Authelia (management);
                        enables the management bypass for those ranges.
  --no-trusted-management
                        Disable the LAN/management bypass (required when no
                        CIDR is configured, e.g. behind a NAT that rewrites
                        sources).
  --enable-password-recovery
                        Install opt-in verified-email password recovery. Needs
                        the console SMTP Secret (docs/account-mail.md) and the
                        recovery-writer image (docs/password-recovery.md).
  --no-password-recovery
                        Leave password recovery off (the default).
  --dry-run             Check and print the plan; make no changes.
  --render-only         Write the generated values to --out (no root, no changes).
  --out <dir>           Output directory for --render-only or --backup.
  --quiet               Do not print generated passwords at the end.
  -y, --yes             Do not ask for confirmation.
  -h, --help            This help.
  --version             Print the installer version.

Examples:
  sudo ./install.sh --zone example.com --email admin@example.com
  # upgrade an existing install: zone and email come from /etc/umkim-thin
  sudo ./install.sh --reuse-k3s
  sudo ./install.sh --render-only --zone example.com --email admin@example.com --out /tmp/umkim
  sudo ./install.sh --backup --out /var/backups/umkim-thin
  sudo ./install.sh --doctor
USAGE
}

while [ $# -gt 0 ]; do
  case "$1" in
    --zone)            ZONE="${2:?--zone needs a value}"; shift 2 ;;
    --zone=*)          ZONE="${1#*=}"; shift ;;
    --email)           EMAIL="${2:?--email needs a value}"; shift 2 ;;
    --email=*)         EMAIL="${1#*=}"; shift ;;
    --image)           IMAGE="${2:?--image needs a value}"; BUILD_IMAGE=0; shift 2 ;;
    --image=*)         IMAGE="${1#*=}"; BUILD_IMAGE=0; shift ;;
    --image-tar)       IMAGE_TAR="${2:?--image-tar needs a value}"; BUILD_IMAGE=0; shift 2 ;;
    --image-tar=*)     IMAGE_TAR="${1#*=}"; BUILD_IMAGE=0; shift ;;
    --out)             OUT="${2:?--out needs a value}"; shift 2 ;;
    --out=*)           OUT="${1#*=}"; shift ;;
    --build-image)     BUILD_IMAGE=1; shift ;;
    --acme-staging)    ACME_STAGING=1; shift ;;
    --base-dn)         BASE_DN="${2:?--base-dn needs a value}"; shift 2 ;;
    --base-dn=*)       BASE_DN="${1#*=}"; shift ;;
    --external-proxy)  EXTERNAL_PROXY=true; shift ;;
    --no-external-proxy) EXTERNAL_PROXY=false; shift ;;
    --external-proxy-trusted-ips) EXTERNAL_PROXY_TRUSTED_IPS="${2:?--external-proxy-trusted-ips needs a value}"; EXTERNAL_PROXY=true; shift 2 ;;
    --external-proxy-trusted-ips=*) EXTERNAL_PROXY_TRUSTED_IPS="${1#*=}"; EXTERNAL_PROXY=true; shift ;;
    --external-proxy-addr) EXTERNAL_PROXY_ADDR="${2:?--external-proxy-addr needs a value}"; EXTERNAL_PROXY=true; shift 2 ;;
    --external-proxy-addr=*) EXTERNAL_PROXY_ADDR="${1#*=}"; EXTERNAL_PROXY=true; shift ;;
    --external-traffic-policy) EXTERNAL_TRAFFIC_POLICY="${2:?--external-traffic-policy needs Cluster or Local}"; shift 2 ;;
    --external-traffic-policy=*) EXTERNAL_TRAFFIC_POLICY="${1#*=}"; shift ;;
    --reuse-k3s)       REUSE_K3S=1; shift ;;
    --skip-preflight)  SKIP_PREFLIGHT=1; shift ;;
    --skip-dns-check)  SKIP_DNS_CHECK=1; shift ;;
    --skip-port-check) SKIP_PORT_CHECK=1; shift ;;
    --wg-endpoint)     WG_ENDPOINT="${2:?--wg-endpoint needs a value}"; shift 2 ;;
    --wg-endpoint=*)   WG_ENDPOINT="${1#*=}"; shift ;;
    --backup-nfs)      BACKUP_NFS="${2:?--backup-nfs needs server:/path}"; shift 2 ;;
    --backup-nfs=*)    BACKUP_NFS="${1#*=}"; shift ;;
    --trusted-access)  TRUSTED_ACCESS_ENABLED=true; shift ;;
    --no-trusted-access) TRUSTED_ACCESS_ENABLED=false; shift ;;
    --trust-lan)       TRUST_LAN=true; TRUSTED_ACCESS_ENABLED=true; TRUSTED_MANAGEMENT_ENABLED=true; shift ;;
    --trusted-management-cidrs) TRUSTED_MANAGEMENT_CIDRS="${2:?--trusted-management-cidrs needs a value}"; TRUSTED_MANAGEMENT_ENABLED=true; TRUSTED_ACCESS_ENABLED=true; shift 2 ;;
    --trusted-management-cidrs=*) TRUSTED_MANAGEMENT_CIDRS="${1#*=}"; TRUSTED_MANAGEMENT_ENABLED=true; TRUSTED_ACCESS_ENABLED=true; shift ;;
    --no-trusted-management) TRUSTED_MANAGEMENT_ENABLED=false; shift ;;
    --enable-password-recovery) PASSWORD_RECOVERY=true; shift ;;
    --no-password-recovery) PASSWORD_RECOVERY=false; shift ;;
    --dry-run)         DRY_RUN=1; shift ;;
    --render-only)     RENDER_ONLY=1; shift ;;
    --version)         printf 'umkim-thin installer %s\n' "$VERSION"; exit 0 ;;
    --quiet)           QUIET=1; shift ;;
    -y|--yes)          ASSUME_YES=1; shift ;;
    --insecure)        INSECURE=1; shift ;;
    --backup)          MODE="backup"; shift ;;
    --doctor)          MODE="doctor"; shift ;;
    --uninstall)       MODE="uninstall"; shift ;;
    --purge-data)      PURGE_DATA=1; shift ;;
    -h|--help)         usage; exit 0 ;;
    *) die "unknown option: $1 (try --help)" ;;
  esac
done

# reuse_previous_values fills --zone/--email from the existing install so an
# upgrade does not have to repeat them. Explicit flags always win; a fresh host
# has nothing to reuse and still gets the required-flag error.
reuse_previous_values() {
  local cfg="$STATE_DIR/config.env" got
  [ -r "$cfg" ] || return 0

  if [ -z "$ZONE" ]; then
    got=$(sed -n 's/^UMKIM_THIN_ZONE=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      ZONE="$got"
      info "reusing zone $ZONE from $cfg"
    fi
  fi

  if [ -z "$EMAIL" ]; then
    got=$(sed -n 's/^UMKIM_THIN_ACME_EMAIL=//p' "$cfg" | head -1)
    # Installs that predate that key: the rendered Traefik config carries the
    # ACME address, and the identity values carry the directory admin email.
    if [ -z "$got" ] && [ -r "$STATE_DIR/traefik-config.yaml" ]; then
      got=$(sed -n 's/.*acme\.email=\([^"[:space:]]*\).*/\1/p' "$STATE_DIR/traefik-config.yaml" | head -1)
    fi
    if [ -z "$got" ] && [ -r "$STATE_DIR/identity-values.yml" ]; then
      got=$(sed -n 's/^[[:space:]]*adminEmail:[[:space:]]*"\(.*\)"/\1/p' "$STATE_DIR/identity-values.yml" | head -1)
    fi
    if [ -n "$got" ]; then
      EMAIL="$got"
      info "reusing email $EMAIL from the existing install"
    fi
  fi

  # The base DN is fixed at first install. A re-run that silently reset it (as
  # it did when it was hardcoded) rewrote config.env and left every app pointing
  # at a subtree LLDAP does not serve, which breaks directory login everywhere.
  if [ -z "$BASE_DN" ]; then
    got=$(sed -n 's/^UMKIM_THIN_BASE_DN=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      BASE_DN="$got"
      info "reusing directory base DN $BASE_DN from $cfg"
    fi
  fi

  # Keep a custom WireGuard endpoint on an upgrade; the port is re-appended
  # from WG_PORT, so strip it (and the doubled form older templates wrote).
  if [ -z "$WG_ENDPOINT" ]; then
    got=$(sed -n 's/^UMKIM_THIN_WG_ENDPOINT=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      got=${got#*://}
      got=${got%/}
      while [ "${got%:$WG_PORT}" != "$got" ]; do
        got=${got%:$WG_PORT}
      done
      if [ -n "$got" ]; then
        WG_ENDPOINT="$got"
        info "reusing WireGuard endpoint $WG_ENDPOINT from $cfg"
      fi
    fi
  fi

  if [ -z "$BACKUP_NFS" ]; then
    got=$(sed -n 's/^UMKIM_THIN_BACKUP_TARGET_NFS=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      BACKUP_NFS="$got"
      info "reusing NFS backup target $BACKUP_NFS from $cfg"
    fi
  fi

  if [ -z "$PASSWORD_RECOVERY" ]; then
    got=$(sed -n 's/^UMKIM_THIN_PASSWORD_RECOVERY=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      PASSWORD_RECOVERY="$got"
      info "reusing password recovery ($got) from $cfg"
    fi
  fi

  # Trusted access is a security switch: a re-run must not silently flip it.
  # An explicit flag or environment value wins; otherwise the file decides.
  if [ -z "$TRUSTED_ACCESS_ENABLED" ]; then
    got=$(sed -n 's/^UMKIM_THIN_TRUSTED_ACCESS_ENABLED=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      TRUSTED_ACCESS_ENABLED="$got"
      info "reusing trusted access ($got) from $cfg"
    fi
  fi
  if [ -z "$TRUSTED_MANAGEMENT_ENABLED" ]; then
    got=$(sed -n 's/^UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      TRUSTED_MANAGEMENT_ENABLED="$got"
    fi
  fi
  if [ -z "$TRUSTED_MANAGEMENT_CIDRS" ]; then
    got=$(sed -n 's/^UMKIM_THIN_TRUSTED_MANAGEMENT_CIDRS=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      TRUSTED_MANAGEMENT_CIDRS="$got"
    fi
  fi
  if [ -z "$TRUSTED_MANAGEMENT_EXCLUDE_CIDRS" ]; then
    got=$(sed -n 's/^UMKIM_THIN_TRUSTED_MANAGEMENT_EXCLUDE_CIDRS=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      TRUSTED_MANAGEMENT_EXCLUDE_CIDRS="$got"
    fi
  fi

  # TLS termination is a security switch too: keep it across re-runs unless a
  # flag or the environment says otherwise.
  if [ -z "$EXTERNAL_PROXY" ]; then
    got=$(sed -n 's/^UMKIM_THIN_EXTERNAL_PROXY=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      EXTERNAL_PROXY="$got"
      info "reusing external-proxy mode ($got) from $cfg"
    fi
  fi
  if [ -z "$EXTERNAL_PROXY_TRUSTED_IPS" ]; then
    got=$(sed -n 's/^UMKIM_THIN_EXTERNAL_PROXY_TRUSTED_IPS=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      EXTERNAL_PROXY_TRUSTED_IPS="$got"
    fi
  fi
  if [ -z "$EXTERNAL_PROXY_ADDR" ]; then
    got=$(sed -n 's/^UMKIM_THIN_EXTERNAL_PROXY_ADDR=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      EXTERNAL_PROXY_ADDR="$got"
    fi
  fi
  if [ -z "$EXTERNAL_TRAFFIC_POLICY" ]; then
    got=$(sed -n 's/^UMKIM_THIN_EXTERNAL_TRAFFIC_POLICY=//p' "$cfg" | head -1)
    if [ -n "$got" ]; then
      EXTERNAL_TRAFFIC_POLICY="$got"
    fi
  fi
  return 0
}

# merge_words deduplicates a whitespace/comma-separated list, keeping order.
merge_words() {
  local out="" w
  for w in $(printf '%s %s' "$1" "$2" | tr ',' ' '); do
    [ -n "$w" ] || continue
    case " $out " in
      *" $w "*) continue ;;
    esac
    out="${out:+$out }$w"
  done
  printf '%s' "$out"
}


# detect_trusted_lan adds the host's directly attached private IPv4 subnets to
# the trusted-management CIDRs and excludes the default gateway. Excluding the
# gateway matters when the public ingress path SNATs public traffic to the
# router's LAN address; otherwise that traffic would look trusted.
detect_trusted_lan() {
  if ! command -v ip >/dev/null 2>&1; then
    warn "--trust-lan needs iproute2 (ip); no LAN ranges were added"
    return 0
  fi
  local cidrs="" excludes="" cidr gw
  while read -r cidr; do
    case "$cidr" in
      10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*) ;;
      *) continue ;;
    esac
    cidrs="$cidrs $cidr"
  done < <(ip -o -4 route show scope link 2>/dev/null | \
    awk '$1 ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+\/[0-9]+$/ {print $1}')
  while read -r gw; do
    [ -n "$gw" ] || continue
    excludes="$excludes $gw/32"
  done < <(ip -o -4 route show default 2>/dev/null | \
    awk '{for (i = 1; i <= NF; i++) if ($i == "via") print $(i + 1)}')
  if [ -z "${cidrs# }" ]; then
    warn "--trust-lan found no directly attached private IPv4 subnet; no LAN ranges were added"
    return 0
  fi
  TRUSTED_MANAGEMENT_CIDRS=$(merge_words "$TRUSTED_MANAGEMENT_CIDRS" "$cidrs")
  TRUSTED_MANAGEMENT_EXCLUDE_CIDRS=$(merge_words "$TRUSTED_MANAGEMENT_EXCLUDE_CIDRS" "$excludes")
  TRUSTED_MANAGEMENT_ENABLED=true
  info "trusting the host LAN:${cidrs} (default gateway excluded)"
}

validate_inputs() {
  if [ "$RENDER_ONLY" -eq 1 ] || [ "$MODE" = "install" ]; then
    [ -f charts/apps/gitea/Chart.yaml ] || \
      die "charts/apps submodule is missing; run: git submodule update --init --recursive"
    reuse_previous_values
    # A first install (nothing reused above) gets the default directory DN.
    [ -n "$BASE_DN" ] || BASE_DN="dc=umkim,dc=thin"
    if [ "$TRUST_LAN" = true ] && [ "$TRUSTED_MANAGEMENT_ENABLED" != false ]; then
      detect_trusted_lan
    fi
    # Management trusted access needs CIDRs; an old config can carry the switch
    # on with an empty list, which would make every app install fail.
    if [ "$TRUSTED_MANAGEMENT_ENABLED" = true ] && \
       [ -z "$(printf '%s' "$TRUSTED_MANAGEMENT_CIDRS" | tr -d ' ,')" ]; then
      warn "trusted management is enabled but has no CIDRs; disabling the management bypass"
      TRUSTED_MANAGEMENT_ENABLED=false
    fi
    if [ -z "$EXTERNAL_PROXY_ADDR" ] && external_proxy_enabled; then
      EXTERNAL_PROXY_ADDR=$(printf '%s' "$EXTERNAL_PROXY_TRUSTED_IPS" | tr ',' '\n' |
        awk 'NF {print $1; exit}' | sed 's#/.*##')
    fi
    [ -n "$ZONE" ] || die "--zone is required on a first install (an existing install reuses it from $STATE_DIR/config.env)"
    [ -n "$EMAIL" ] || die "--email is required on a first install (an existing install reuses it)"
    ZONE=$(printf '%s' "$ZONE" | tr '[:upper:]' '[:lower:]' | sed 's/\.$//')
    case "$ZONE" in
      *[!a-z0-9.-]*|.*|*.-*|*-.*|*..*) die "invalid --zone: $ZONE" ;;
    esac
    case "$ZONE" in
      *.*) ;;
      *) die "--zone must be a domain with a dot, for example example.com" ;;
    esac
    case "$EMAIL" in
      *@*.*) ;;
      *) die "invalid --email: $EMAIL" ;;
    esac
  fi
  if [ "$MODE" = "install" ]; then
    if [ -z "$IMAGE" ]; then
      if [ "$BUILD_IMAGE" -eq 1 ] || [ -n "$IMAGE_TAR" ]; then
        IMAGE="localhost/umkim-thin:novice"
      else
        die "--image is required when image building is disabled"
      fi
    fi
    if [ -z "$IMAGE_PULL_POLICY" ]; then
      if [ "$BUILD_IMAGE" -eq 1 ] || [ -n "$IMAGE_TAR" ]; then
        IMAGE_PULL_POLICY="Never"
      else
        IMAGE_PULL_POLICY="IfNotPresent"
      fi
    fi
  fi
  # wg.<zone> is the documented public name for the tunnel; override it with
  # --wg-endpoint when the DNS record lives elsewhere. Only computed when the
  # zone is known (an upgrade without flags keeps the value from config.env).
  if [ -n "$ZONE" ]; then
    WG_ENDPOINT="${WG_ENDPOINT:-wg.$ZONE}"
  fi
}

# wg_endpoint_host_port normalizes the public endpoint to host:port. A value
# that already carries a port is kept, so "--wg-endpoint wg.example.com:51820"
# does not become "wg.example.com:51820:51820".
wg_endpoint_host_port() {
  local e
  e=$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')
  e=${e#*://}
  e=${e%/}
  e=$(printf '%s' "$e" | sed 's/[[:space:]]//g')
  case "$e" in
    "") printf '' ;;
    *:*) printf '%s' "$e" ;;
    *) printf '%s:%s' "$e" "$WG_PORT" ;;
  esac
}

need_root() {
  [ "$(id -u)" -eq 0 ] || die "run as root (sudo ./install.sh ...)"
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || die "required command not found: $1"
}

check_os() {
  [ -r /etc/os-release ] || die "/etc/os-release is missing; this installer supports Rocky Linux 9/10"
  # Read os-release in a subshell: sourcing it here would overwrite this
  # script's own VERSION (the release tag baked into the image).
  local os_id os_version os_pretty
  os_id=$(. /etc/os-release; printf '%s' "${ID:-}")
  os_version=$(. /etc/os-release; printf '%s' "${VERSION_ID:-}")
  os_pretty=$(. /etc/os-release; printf '%s' "${PRETTY_NAME:-}")
  case "$os_id" in
    rocky) ;;
    *)
      # A dry run renders and checks the plan without touching the host, so it
      # can validate the installer anywhere (the CI runner is Fedora).
      if [ "${DRY_RUN:-0}" -eq 1 ]; then
        warn "unsupported OS '${os_id:-unknown}' (dry run: checking the plan only)"
      else
        die "unsupported OS '${os_id:-unknown}'; this path supports Rocky Linux 9/10 (the Ansible path covers other RHEL-family hosts)"
      fi
      ;;
  esac
  if [ "$os_id" = rocky ]; then
    case "$os_version" in
      9|9.*|10|10.*) ;;
      *) warn "Rocky Linux ${os_version:-unknown} is not a tested release; 9 and 10 are supported" ;;
    esac
  fi
  info "OS: ${os_pretty:-$os_id}"
}

check_arch() {
  case "$(uname -m)" in
    x86_64|aarch64) info "architecture: $(uname -m)" ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
}

check_resources() {
  local mem_kb disk_kb
  mem_kb=$(awk '/^MemTotal:/{print $2}' /proc/meminfo)
  [ "${mem_kb:-0}" -ge 3500000 ] || die "at least 4 GB of RAM is required (found $((mem_kb / 1024)) MB)"
  disk_kb=$(df -Pk /var | awk 'NR==2{print $4}')
  [ "${disk_kb:-0}" -ge 15000000 ] || die "at least 15 GB free on /var is required (found $((disk_kb / 1024)) MB)"
  info "RAM: $((mem_kb / 1024)) MB; free on /var: $((disk_kb / 1024)) MB"
}

check_commands() {
  local missing=""
  for c in curl openssl tar gzip ss hostname; do
    command -v "$c" >/dev/null 2>&1 || missing="$missing $c"
  done
  if [ -n "$missing" ]; then
    info "installing:$missing"
    if [ "$DRY_RUN" -eq 0 ]; then
      command -v dnf >/dev/null 2>&1 || die "dnf not found; this installer targets Rocky Linux"
      # iproute provides ss; ca-certificates is needed for ACME.
      dnf -y install curl ca-certificates openssl tar gzip iproute hostname >/dev/null
    fi
  fi
}

prepare_host() {
  log "preparing the Rocky Linux host"
  if [ "$DRY_RUN" -eq 0 ]; then
    if [ -n "$(swapon --show --noheadings 2>/dev/null)" ]; then
      swapoff -a
      info "swap disabled for this boot"
    fi
    if grep -qE '^[^#].*[[:space:]]swap[[:space:]]' /etc/fstab 2>/dev/null; then
      sed -i.bak -E 's/^([^#].*[[:space:]]swap[[:space:]].*)$/#\1/' /etc/fstab
      info "swap entries commented out in /etc/fstab"
    fi
  else
    info "+ swapoff -a; comment swap entries in /etc/fstab"
  fi
  if [ "$DRY_RUN" -eq 0 ]; then
    printf 'net.ipv4.ip_forward = 1\nfs.inotify.max_user_instances = 1024\nfs.inotify.max_user_watches = 524288\n' > /etc/sysctl.d/99-k3s.conf
    sysctl --system >/dev/null 2>&1 || warn "could not apply sysctl settings"
  else
    info "+ net.ipv4.ip_forward=1"
  fi
  if systemctl cat chronyd.service >/dev/null 2>&1; then
    run systemctl enable --now chronyd >/dev/null 2>&1 || warn "chronyd did not start"
    # A VM restored from a snapshot boots with a stale clock; ACME and Authelia
    # sessions both care. Step it as soon as chrony has a source (the command is
    # harmless when it does not).
    if command -v chronyc >/dev/null 2>&1; then
      run chronyc makestep >/dev/null 2>&1 || true
    fi
  fi
  local u
  for u in nm-cloud-setup.service nm-cloud-setup.timer; do
    if systemctl cat "$u" >/dev/null 2>&1; then
      run systemctl disable --now "$u" >/dev/null 2>&1 || true
    fi
  done
  if [ "$DRY_RUN" -eq 0 ]; then
    dnf -y install iptables iptables-nft conntrack-tools >/dev/null ||
      warn "could not install iptables/conntrack"
  fi
  if command -v getenforce >/dev/null 2>&1 && [ "$(getenforce)" = "Enforcing" ]; then
    if [ "$DRY_RUN" -eq 0 ]; then
      dnf -y install container-selinux policycoreutils-python-utils chrony >/dev/null ||
        warn "could not install the host tooling"
      if ! rpm -q k3s-selinux >/dev/null 2>&1; then
        cat > /etc/yum.repos.d/rancher-k3s-common.repo <<'REPO'
[rancher-k3s-common-stable]
name=Rancher K3s Common (stable)
baseurl=https://rpm.rancher.io/k3s/stable/common/centos/9/noarch
enabled=1
gpgcheck=1
repo_gpgcheck=0
gpgkey=https://rpm.rancher.io/public.key
REPO
        if ! dnf -y install k3s-selinux >/dev/null; then
          warn "k3s-selinux could not be installed; SELinux may block pods"
        fi
      fi
    else
      info "+ install container-selinux, policycoreutils-python-utils and k3s-selinux"
    fi
  else
    info "SELinux is not enforcing; skipping the k3s SELinux policy"
  fi
  if [ "$DRY_RUN" -eq 0 ] &&
     ! find "/lib/modules/$(uname -r)" -name 'xt_mark.ko*' -print -quit 2>/dev/null | grep -q .; then
    die "kernel $(uname -r) has no xt_mark module; install a stock kernel (sudo dnf install kernel kernel-modules), reboot, and rerun"
  fi
}

port_in_use() {
  ss -lntu 2>/dev/null | awk '{print $5}' | grep -E "[:.]$1\$" >/dev/null
}

check_ports() {
  if [ "$REUSE_K3S" -eq 1 ]; then
    info "port checks skipped (--reuse-k3s)"
    return 0
  fi
  local p
  for p in 80 443 6443 "$WG_PORT"; do
    if port_in_use "$p"; then
      if [ "$p" = "6443" ] && [ "$REUSE_K3S" -eq 1 ]; then
        info "port $p is in use (existing k3s)"
        continue
      fi
      die "port $p is already in use; stop the service or pass --skip-port-check"
    fi
  done
  info "ports 80, 443, 6443 and ${WG_PORT}/udp are free"
}

check_dns() {
  local h
  for h in "auth.$ZONE" "console.$ZONE" "lldap.$ZONE"; do
    if ! getent ahostsv4 "$h" >/dev/null 2>&1; then
      die "$h does not resolve. Create the DNS records first (a wildcard covers lldap and apps), or pass --skip-dns-check"
    fi
  done
  info "DNS: auth.$ZONE, console.$ZONE and lldap.$ZONE resolve"
}

preflight() {
  [ "$SKIP_PREFLIGHT" -eq 1 ] && { warn "preflight skipped"; return 0; }
  check_os
  check_arch
  check_resources
  check_commands
  [ "$SKIP_PORT_CHECK" -eq 1 ] || check_ports
  [ "$SKIP_DNS_CHECK" -eq 1 ] || check_dns
  if [ -f /etc/rancher/k3s/k3s.yaml ] && [ "$REUSE_K3S" -eq 0 ]; then
    die "k3s is already installed; pass --reuse-k3s to use it, or remove it first"
  fi
}

run() {
  if [ "$DRY_RUN" -eq 1 ]; then
    printf '    + %s\n' "$*"
    return 0
  fi
  "$@"
}

kubectl() {
  local kc="${KUBECONFIG:-/etc/rancher/k3s/k3s.yaml}"
  if [ -x /usr/local/bin/kubectl ]; then
    KUBECONFIG="$kc" /usr/local/bin/kubectl "$@"
  elif bin=$(type -P kubectl) && [ -n "$bin" ]; then
    KUBECONFIG="$kc" "$bin" "$@"
  else
    KUBECONFIG="$kc" /usr/local/bin/k3s kubectl "$@"
  fi
}

have_k3s() {
  [ -x /usr/local/bin/k3s ] || command -v k3s >/dev/null 2>&1
}

install_k3s() {
  if [ "$REUSE_K3S" -eq 1 ] && have_k3s; then
    log "using the existing k3s"
  else
    log "installing k3s"
    if [ "$DRY_RUN" -eq 0 ]; then
      curl -sfL https://get.k3s.io |
        INSTALL_K3S_CHANNEL="$K3S_CHANNEL" \
        INSTALL_K3S_EXEC="server --cluster-init --write-kubeconfig-mode 600 --kube-apiserver-arg=request-timeout=1h --tls-san auth.$ZONE --tls-san console.$ZONE --kubelet-arg=image-gc-high-threshold=70 --kubelet-arg=image-gc-low-threshold=60 --kubelet-arg=eviction-hard=memory.available<200Mi,nodefs.available<10%,imagefs.available<15% --kubelet-arg=eviction-soft=memory.available<400Mi,nodefs.available<15% --kubelet-arg=eviction-soft-grace-period=memory.available=2m,nodefs.available=2m --kubelet-arg=eviction-max-pod-grace-period=60 --kubelet-arg=system-reserved=cpu=100m,memory=256Mi --kubelet-arg=kube-reserved=cpu=100m,memory=256Mi" \
        sh -
    else
      info "+ install k3s (channel $K3S_CHANNEL, embedded etcd, TLS SANs auth.$ZONE and console.$ZONE)"
    fi
  fi
  [ "$DRY_RUN" -eq 1 ] && return 0
  local i
  for i in $(seq 1 90); do
    if kubectl get nodes >/dev/null 2>&1; then break; fi
    sleep 2
    [ "$i" -eq 90 ] && die "k3s did not become ready"
  done
  kubectl wait --for=condition=Ready node --all --timeout=180s >/dev/null
  # sudo's secure PATH on Rocky/RHEL omits /usr/local/bin; expose the k3s
  # symlink through /usr/bin so admin commands can use `sudo kubectl`.
  if [ -x /usr/local/bin/kubectl ]; then
    if [ ! -e /usr/bin/kubectl ] ||
       [ "$(readlink /usr/bin/kubectl 2>/dev/null || true)" = "/usr/local/bin/kubectl" ]; then
      ln -sfn /usr/local/bin/kubectl /usr/bin/kubectl
    fi
  fi
  mkdir -p "$STATE_DIR"
  chmod 700 "$STATE_DIR"
  cp -f /etc/rancher/k3s/k3s.yaml "$STATE_DIR/kubeconfig"
  chmod 600 "$STATE_DIR/kubeconfig"
  info "k3s is ready"
}

install_helm() {
  local current=""
  if [ -x /usr/local/bin/helm ]; then
    HELM=/usr/local/bin/helm
    current=$("$HELM" version --short 2>/dev/null || true)
  elif command -v helm >/dev/null 2>&1; then
    HELM=$(type -P helm)
    current=$("$HELM" version --short 2>/dev/null || true)
  fi
  # A pinned Helm is part of the platform. Do not keep an older host binary just
  # because one exists: the release bump must reach an existing install too.
  case "$current" in
    v${HELM_VERSION}*|${HELM_VERSION}*) info "helm: $current"; return 0 ;;
  esac
  log "installing helm $HELM_VERSION"
  local arch tmp tarball
  case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64) arch=arm64 ;;
    *) die "unsupported architecture" ;;
  esac
  tarball="helm-v${HELM_VERSION}-linux-${arch}.tar.gz"
  tmp=$(mktemp -d)
  run curl -fsSL "https://get.helm.sh/$tarball" -o "$tmp/$tarball"
  run curl -fsSL "https://get.helm.sh/$tarball.sha256sum" -o "$tmp/$tarball.sha256"
  if [ "$DRY_RUN" -eq 0 ]; then
    (cd "$tmp" && sha256sum -c "$tarball.sha256")
    tar -xzf "$tmp/$tarball" -C "$tmp"
    install -m 0755 "$tmp/linux-${arch}/helm" /usr/local/bin/helm
    HELM=/usr/local/bin/helm
  fi
  rm -rf "$tmp"
}

rand() { openssl rand -base64 "${1:-32}" | tr -d '\n'; }

generate_secrets() {
  mkdir -p "$STATE_DIR"
  chmod 700 "$STATE_DIR"
  if [ "$RENDER_ONLY" -eq 1 ]; then
    SECRET_LLDAP_ADMIN="ci-only-lldap-admin"
    SECRET_LLDAP_JWT="ci-only-lldap-jwt"
    SECRET_LLDAP_BIND="ci-only-lldap-bind"
    SECRET_AUTHELIA_SESSION="ci-only-authelia-session"
    SECRET_AUTHELIA_STORAGE="ci-only-authelia-storage"
    SECRET_AUTHELIA_RESET="ci-only-authelia-reset"
    return 0
  fi
  if [ ! -f "$STATE_DIR/secrets.yml" ]; then
    log "generating directory, portal and console secrets (first run only)"
    umask 077
    cat > "$STATE_DIR/secrets.yml" <<EOF
secret_lldap_admin_password: "$(rand 24)"
secret_lldap_jwt: "$(rand 32)"
secret_lldap_bind: "$(rand 24)"
secret_authelia_session: "$(rand 32)"
secret_authelia_storage: "$(rand 32)"
secret_authelia_reset: "$(rand 32)"
secret_console_localadmin_password: "$(openssl rand -base64 18 | tr -d '=+/')"
EOF
  fi
  chmod 600 "$STATE_DIR/secrets.yml"
  SECRET_LLDAP_ADMIN=$(secret_value secret_lldap_admin_password)
  SECRET_LLDAP_JWT=$(secret_value secret_lldap_jwt)
  SECRET_LLDAP_BIND=$(secret_value secret_lldap_bind)
  SECRET_AUTHELIA_SESSION=$(secret_value secret_authelia_session)
  SECRET_AUTHELIA_STORAGE=$(secret_value secret_authelia_storage)
  SECRET_AUTHELIA_RESET=$(secret_value secret_authelia_reset)
  [ -n "$SECRET_LLDAP_ADMIN" ] || die "secrets.yml has no secret_lldap_admin_password"
  [ -f "$STATE_DIR/console-session-key" ] || head -c 32 /dev/urandom | base64 | tr -d '\n' > "$STATE_DIR/console-session-key"
  [ -f "$STATE_DIR/authelia-oidc-hmac" ] || head -c 32 /dev/urandom | base64 | tr -d '\n' > "$STATE_DIR/authelia-oidc-hmac"
  [ -f "$STATE_DIR/authelia-oidc-key.pem" ] || openssl genrsa -out "$STATE_DIR/authelia-oidc-key.pem" 2048 2>/dev/null
  [ -f "$STATE_DIR/identity-apps.yml" ] || printf '{}\n' > "$STATE_DIR/identity-apps.yml"
  chmod 600 "$STATE_DIR"/console-session-key "$STATE_DIR"/authelia-oidc-hmac "$STATE_DIR"/authelia-oidc-key.pem "$STATE_DIR"/identity-apps.yml
}

secret_value() {
  sed -n "s/^$1: \"\\(.*\\)\"/\\1/p" "$STATE_DIR/secrets.yml" | head -1
}

identity_version() {
  awk '/^version:/{print $2; exit}' charts/identity/Chart.yaml
}

# external_proxy_bool is "true" when a front proxy terminates TLS. An unset
# value means the default (Traefik + ACME), so a fresh install never silently
# lands in the proxy mode.
external_proxy_bool() {
  case "$(printf '%s' "${EXTERNAL_PROXY:-}" | tr '[:upper:]' '[:lower:]')" in
    true|1|yes|on) printf 'true' ;;
    *) printf 'false' ;;
  esac
}

external_proxy_enabled() {
  [ "$(external_proxy_bool)" = "true" ]
}

write_identity_values() {
  local portal_entrypoint="websecure" portal_tls="true"
  if external_proxy_enabled; then
    portal_entrypoint="web"
    portal_tls="false"
  fi
  cat > "$STATE_DIR/identity-values.yml" <<EOF
# Generated by install.sh. Contains secrets; keep it 0600.
namespace: $IDENTITY_NAMESPACE
createNamespace: false

cluster:
  dnsServiceIP: 10.43.0.10

persistence:
  storageClass: local-path

lldap:
  baseDN: "$BASE_DN"
  adminEmail: "$EMAIL"
  adminPassword: "$SECRET_LLDAP_ADMIN"
  jwtSecret: "$SECRET_LLDAP_JWT"
  # Public but only behind the portal: the household admin uses it for the
  # occasional password reset or removal. The wildcard DNS record covers it.
  exposeWebUI: true
  webUIHost: "lldap.$ZONE"
  bindAccount:
    enabled: true
    password: "$SECRET_LLDAP_BIND"

valkey:
  # Reuse the generated Authelia session secret as the internal Valkey
  # password; it is already rendered into the identity Secret.
  password: "$SECRET_AUTHELIA_SESSION"

authelia:
  portalHost: "auth.$ZONE"
  publicURL: "https://auth.$ZONE"
  cookieDomain: "$ZONE"
  sessionSecret: "$SECRET_AUTHELIA_SESSION"
  storageEncryptionKey: "$SECRET_AUTHELIA_STORAGE"
  resetPasswordJWTSecret: "$SECRET_AUTHELIA_RESET"
  accessDomains:
    - "*.$ZONE"
    - "$ZONE"

traefik:
  deployMiddleware: true
  middlewareNamespace: kube-system
  portalEntrypoint: $portal_entrypoint
  portalTLS: $portal_tls
  portalCertResolver: letsencrypt
  vpnSourceRanges:
    - "$WG_SUBNET"
  vpnLocalSourceRanges:
    - "$WG_SUBNET"
    - "$LAN_CIDR"
    - "127.0.0.1/32"
    # NodePort traffic can be SNATed to the node/CNI networks.
    - "10.42.0.0/16"
    - "10.43.0.0/16"

signup:
  enabled: true
  redeemURL: "http://umkim-thin-console.umkim-thin.svc.cluster.local:8080/api/invites/redeem"
EOF
  chmod 600 "$STATE_DIR/identity-values.yml"
}

write_console_values() {
  local backup_targets="backupTargets: []"
  if [ -n "$BACKUP_NFS" ]; then
    local srv path
    srv=${BACKUP_NFS%%:*}
    path=${BACKUP_NFS#*:}
    if [ -z "$srv" ] || [ "$path" = "$BACKUP_NFS" ] || [ "${path#/}" = "$path" ]; then
      die "--backup-nfs needs server:/absolute/path (got '$BACKUP_NFS')"
    fi
    backup_targets=$(printf 'backupTargets:\n  - name: nfs\n    nfs:\n      server: "%s"\n      path: "%s"' "$srv" "$path")
  fi
  local recovery_status_url=""
  recovery_enabled && recovery_status_url="http://recovery-front.$IDENTITY_NAMESPACE.svc.cluster.local:8091/internal/recovery/records"
  cat > "$STATE_DIR/console-values.yml" <<EOF
# Generated by install.sh.
image: "$IMAGE"
imagePullPolicy: "$IMAGE_PULL_POLICY"
consoleHost: "console.$ZONE"
externalProxy: $(external_proxy_bool)
forwardAuthMiddleware: identity-authelia@file
persistence:
  storageClass: local-path
  size: 2Gi
configMapName: umkim-thin-config
seedSecretName: umkim-thin-secrets
mirrorConfigMap: umkim-thin-mirror
storageSocket: /run/umkim-thin
ha: false
backupRoot:
  hostPath:
    path: "$BACKUP_ROOT"
podSecurity:
  # The console reads/writes host-backed paths (storage socket and backup root)
  # on the single-node SELinux-enforcing path.
  seLinuxType: "spc_t"
$backup_targets
recoveryStatusURL: "$recovery_status_url"
EOF
  chmod 644 "$STATE_DIR/console-values.yml"
}

write_config_env() {
  local identity_tgz
  identity_tgz="identity-$(identity_version).tgz"
  cat > "$STATE_DIR/config.env" <<EOF
# Generated by install.sh. Read by the console in the cluster.
UMKIM_THIN_KUBECONFIG=/tmp/kubeconfig
UMKIM_THIN_STATE_DIR=/data
UMKIM_THIN_CHART_MIRROR=/data/chart-mirror
UMKIM_THIN_ZONE=$ZONE
# Kept so a re-run can reuse the ACME/directory address without the flag.
UMKIM_THIN_ACME_EMAIL=$EMAIL
UMKIM_THIN_PORTAL_HOST=auth.$ZONE
UMKIM_THIN_TENANT=default-tenant
UMKIM_THIN_STORAGE_CONFIG_CLASS=local-path
UMKIM_THIN_STORAGE_MEDIA_CLASS=local-path
UMKIM_THIN_STORAGE_MEDIA_ACCESS_MODE=ReadWriteOnce
UMKIM_THIN_SERVICE_CIDR=10.43.0.0/16
UMKIM_THIN_POD_CIDR=10.42.0.0/16
UMKIM_THIN_DNS_IP=10.43.0.10
UMKIM_THIN_MIDDLEWARE=identity-authelia@file
UMKIM_THIN_IDENTITY_NAMESPACE=$IDENTITY_NAMESPACE
UMKIM_THIN_IDENTITY_CHART=/data/chart-mirror/$identity_tgz
UMKIM_THIN_IDENTITY_VALUES=/data/identity-values.yml
UMKIM_THIN_IDENTITY_APPS=/data/identity-apps.yml
UMKIM_THIN_IDENTITY_CERTS=/data/identity-certs.yml
UMKIM_THIN_IDENTITY_SETTINGS=/data/identity-settings.yml
UMKIM_THIN_BIND_SECRET=lldap-service-accounts
UMKIM_THIN_BASE_DN=$BASE_DN
UMKIM_THIN_LLDAP_HOST=lldap.identity.svc.cluster.local
# Public directory (LLDAP) web UI; the home page links here for a password change.
UMKIM_THIN_LLDAP_URL=https://lldap.$ZONE
UMKIM_THIN_LLDAP_PORT=3890
UMKIM_THIN_SECRETS_FILE=/data/secrets.yml
UMKIM_THIN_CONSOLE_SESSION_KEY_FILE=/data/console-session-key
UMKIM_THIN_INVITES=/data/invites.json
UMKIM_THIN_WG_STATE=/data/wg-clients.json
UMKIM_THIN_APPS_STATE=/data/apps-state.json
UMKIM_THIN_HELM=/usr/local/bin/helm
UMKIM_THIN_KUBECTL=/usr/local/bin/kubectl
UMKIM_THIN_CONSOLE_IMAGE=$IMAGE
UMKIM_THIN_BOOTSTRAP_IMAGE=localhost/umkim-thin/servarr-bootstrap
UMKIM_THIN_BOOTSTRAP_CONTEXT=/opt/umkim-thin/bootstrap
UMKIM_THIN_BUILDER_IMAGE=gcr.io/kaniko-project/executor:v1.24.0-debug@sha256:2562c4fe551399514277ffff7dcca9a3b1628c4ea38cb017d7286dc6ea52f4cd
UMKIM_THIN_BUILD_NAMESPACE=umkim-thin-build
UMKIM_THIN_BOOTSTRAP_NODE=$(hostname)
UMKIM_THIN_CONSOLE_ADMIN_USER=admin
UMKIM_THIN_CONSOLE_LOCAL_USER=localadmin
UMKIM_THIN_CONSOLE_LOCAL_PASSWORD_FILE=/data/console-localadmin-password
UMKIM_THIN_WG_NAMESPACE=wireguard
UMKIM_THIN_WG_SECRET=wireguard-peers
UMKIM_THIN_WG_SUBNET=$WG_SUBNET
UMKIM_THIN_WG_SERVER_IP=$WG_SERVER_IP
UMKIM_THIN_WG_PORT=$WG_PORT
UMKIM_THIN_WG_TRAEFIK_PORT=30444
UMKIM_THIN_TRAEFIK_NODE_IP=
UMKIM_THIN_WG_ENDPOINT=$(wg_endpoint_host_port "$WG_ENDPOINT")
UMKIM_THIN_WG_ALLOWED_IPS=10.42.0.0/16,10.43.0.0/16,192.168.168.0/24
UMKIM_THIN_VPN_SUBNET=$WG_SUBNET
UMKIM_THIN_VPN_DNS_IP=10.43.200.53
# Backups: one archive per run on the console PVC plus a VolumeSnapshot per
# application PVC when the storage driver provides a snapshot class.
UMKIM_THIN_BACKUP_DIR=/data/backups
UMKIM_THIN_BACKUP_KEEP=${BACKUP_KEEP:-7}
UMKIM_THIN_BACKUP_INTERVAL=${BACKUP_INTERVAL:-off}
UMKIM_THIN_BACKUP_SNAPSHOTS=${BACKUP_SNAPSHOTS:-true}
UMKIM_THIN_BACKUP_COMPRESSION=${BACKUP_COMPRESSION:-default}
UMKIM_THIN_BACKUP_TARGET_NFS=$BACKUP_NFS
UMKIM_THIN_HA=false
UMKIM_THIN_BACKUP_ROOT_SHARED=false
# The console's read-only release check (it asks the public release metadata
# for a newer umkim-thin). Cached and silent on failure; set false when the
# console has no egress, e.g. an air-gapped install.
UMKIM_THIN_UPDATE_CHECK=${UPDATE_CHECK:-true}
UMKIM_THIN_PASSWORD_RECOVERY=$(recovery_bool)
UMKIM_THIN_TRUSTED_ACCESS_ENABLED=${TRUSTED_ACCESS_ENABLED:-true}
UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED=${TRUSTED_MANAGEMENT_ENABLED:-false}
UMKIM_THIN_TRUSTED_MANAGEMENT_CIDRS=${TRUSTED_MANAGEMENT_CIDRS:-}
UMKIM_THIN_TRUSTED_MANAGEMENT_EXCLUDE_CIDRS=${TRUSTED_MANAGEMENT_EXCLUDE_CIDRS:-}
# Traefik terminates no TLS: a front proxy holds the wildcard certificate and
# forwards plain HTTP to the web entrypoint. Sticky across re-runs.
UMKIM_THIN_EXTERNAL_PROXY=$(external_proxy_bool)
UMKIM_THIN_EXTERNAL_PROXY_TRUSTED_IPS=$EXTERNAL_PROXY_TRUSTED_IPS
UMKIM_THIN_EXTERNAL_PROXY_ADDR=$EXTERNAL_PROXY_ADDR
UMKIM_THIN_EXTERNAL_TRAFFIC_POLICY=$EXTERNAL_TRAFFIC_POLICY
EOF
  chmod 644 "$STATE_DIR/config.env"
}

write_traefik_config() {
  local acme_block="" web_redirect web_redirect_comment proxy_block=""
  local etp_block="" trusted="" trusted_ips=""
  # Behind an external TLS-terminating proxy Traefik must NOT redirect web to
  # websecure: the proxy forwards plain HTTP, so a redirect would loop. The
  # ACME resolver arguments are dropped as well; no certificate is issued here.
  if external_proxy_enabled; then
    web_redirect_comment='        # Plain HTTP is the published path (a front proxy terminates TLS).'
    web_redirect='        allowACMEByPass: true'
    # Traefik ignores a proxy's X-Forwarded-Proto unless it trusts the source.
    # Authelia then sees an http target URL and rejects forward-auth.
    if [ -n "$EXTERNAL_PROXY_TRUSTED_IPS" ]; then
      # With Local traffic policy the request reaches Traefik with the proxy's
      # real source address (see the policy check below). With Cluster policy
      # k3s's servicelb forwards from its own pod address, which no per-proxy
      # allowlist can match without trusting the whole pod network.
      trusted="      - \"--entryPoints.web.forwardedHeaders.trustedIPs=$EXTERNAL_PROXY_TRUSTED_IPS\"
      - \"--entryPoints.websecure.forwardedHeaders.trustedIPs=$EXTERNAL_PROXY_TRUSTED_IPS\"
"
    else
      # A NodePort (Cluster traffic policy) is SNATed to the node, so a proxy
      # dialing the VIP usually appears as a node address rather than its own;
      # insecure=true is the practical default and is safe while web is
      # reachable solely by the proxy.
      trusted="      - \"--entryPoints.web.forwardedHeaders.insecure=true\"
      - \"--entryPoints.websecure.forwardedHeaders.insecure=true\"
"
    fi
    proxy_block='      # A front proxy terminates TLS, so Traefik must accept its
      # X-Forwarded-Proto / X-Forwarded-For. Without that Authelia sees an http
      # target URL and rejects the forward-auth request as insecure.
'"$trusted"
  else
    web_redirect_comment='        # Send plain HTTP to HTTPS, but never redirect the ACME HTTP-01
        # challenge (or certificate issuance breaks).'
    web_redirect='        allowACMEByPass: true
        http:
          redirections:
            entryPoint:
              to: websecure
              scheme: https
              permanent: true'
    acme_block='      - "--certificatesresolvers.letsencrypt.acme.email='"$EMAIL"'"
      - "--certificatesresolvers.letsencrypt.acme.storage=/data/acme.json"
      - "--certificatesresolvers.letsencrypt.acme.httpchallenge.entrypoint=web"
'
    if [ "$ACME_STAGING" -eq 1 ]; then
      acme_block="$acme_block      - \"--certificatesresolvers.letsencrypt.acme.caserver=https://acme-staging-v02.api.letsencrypt.org/directory\"
"
    fi
  fi
  case "$EXTERNAL_TRAFFIC_POLICY" in
    "") ;;
    Cluster|cluster) EXTERNAL_TRAFFIC_POLICY=Cluster ;;
    Local|local) EXTERNAL_TRAFFIC_POLICY=Local ;;
    *) die "--external-traffic-policy must be Cluster or Local" ;;
  esac
  # A proxy allowlist needs the proxy's real source address. Under Cluster
  # policy k3s's servicelb forwards from its own pod address instead, so the
  # allowlist can never match. Default to Local; refuse an explicit Cluster.
  if [ -n "$EXTERNAL_PROXY_TRUSTED_IPS" ]; then
    if [ "$EXTERNAL_TRAFFIC_POLICY" = Cluster ]; then
      die "--external-traffic-policy Cluster cannot work with --external-proxy-trusted-ips; use Local or omit the allowlist"
    fi
    EXTERNAL_TRAFFIC_POLICY=Local
    info "front proxy: Traefik uses Local traffic policy so its source address survives"
  fi
  if [ "$EXTERNAL_TRAFFIC_POLICY" = Local ]; then
    etp_block='        externalTrafficPolicy: Local
'
  fi
  cat > "$STATE_DIR/traefik-config.yaml" <<EOF
# Generated by install.sh. k3s ships Traefik as a HelmChart; this config adds
# the file provider for the identity middleware (and, unless a front proxy
# terminates TLS, ACME), plus a stable volume.
apiVersion: helm.cattle.io/v1
kind: HelmChartConfig
metadata:
  name: traefik
  namespace: kube-system
spec:
  valuesContent: |-
    service:
      spec:
        type: LoadBalancer
${etp_block}    ports:
      web:
        # Pin the NodePorts the lab router forwards to (WAN 80/443 ->
        # 192.0.2.10:30080/30443). The Ansible path pins the same ports.
        nodePort: 30080
$web_redirect_comment
$web_redirect
      websecure:
        nodePort: 30443
      vpn:
        # Internal entrypoint for VPN/LAN-only routes. The public router does
        # not forward this NodePort; the host firewall only allows the LAN and
        # the WireGuard gateway. The route's IPAllowList is the second layer.
        port: 9443
        exposedPort: 9443
        nodePort: 30444
        protocol: TCP
        expose:
          default: true
      gitssh:
        port: 2222
        exposedPort: 2222
        protocol: TCP
        nodePort: 30222
        expose:
          default: true
    additionalArguments:
$acme_block$proxy_block      - "--providers.file.directory=/etc/traefik/dynamic"
      - "--providers.file.watch=true"
    persistence:
      enabled: true
      size: 128Mi
      storageClass: local-path
    volumes:
      - name: identity-traefik
        mountPath: /etc/traefik/dynamic
        type: configMap
    podSecurityContext:
      fsGroup: 65532
      fsGroupChangePolicy: OnRootMismatch
    # HTTP-01 reaches Traefik through the Service; klipper-lb rejects (RST ->
    # "connection refused") while the pod has no ready endpoint. The stock probe
    # checks at 2s then every 10s, leaving a ~14s hole after a restart, and
    # ACME's startup attempt lands in it. Probe quickly so the endpoint exists
    # before the resolver runs.
    readinessProbe:
      initialDelaySeconds: 1
      periodSeconds: 2
      timeoutSeconds: 2
      failureThreshold: 1
    livenessProbe:
      initialDelaySeconds: 10
      periodSeconds: 10
      timeoutSeconds: 2
      failureThreshold: 3
    # The Traefik chart reads its rollout policy from updateStrategy (NOT
    # deployment.strategy). The /data volume is RWO, so a rolling update
    # deadlocks: the new pod cannot attach until the old one releases it, and
    # the old one is not removed until the new one is ready. Recreate removes
    # the old pod before creating the new one.
    updateStrategy:
      type: Recreate
    deployment:
      initContainers:
        - name: volume-permissions
          image: busybox:1.36.1
          command: ["sh", "-c", "touch /data/acme.json && chmod 600 /data/acme.json"]
          volumeMounts:
            - name: data
              mountPath: /data
EOF
  chmod 644 "$STATE_DIR/traefik-config.yaml"
}

render_all() {
  generate_secrets
  write_identity_values
  write_console_values
  write_recovery_values
  write_config_env
  write_traefik_config
}

# write_recovery_values renders the opt-in chart values.
write_recovery_values() {
  local enabled=false portal_entrypoint="websecure" portal_tls="true"
  recovery_enabled && enabled=true
  if external_proxy_enabled; then
    portal_entrypoint="web"
    portal_tls="false"
  fi
  cat > "$STATE_DIR/recovery-values.yml" <<EOF
enabled: $enabled
image:
  ref: "localhost/umkim-thin/recovery:$VERSION"
  pullPolicy: Never
namespace: $IDENTITY_NAMESPACE
identityNamespace: $IDENTITY_NAMESPACE
baseURL: "https://auth.$ZONE/recover"
portalHost: "auth.$ZONE"
path: /recover
recoveryGroup: recovery-users
state:
  storageClass: local-path
traefik:
  portalEntrypoint: $portal_entrypoint
  portalTLS: $portal_tls
EOF
  chmod 600 "$STATE_DIR/recovery-values.yml"
}

package_charts() {
  log "packaging charts into $DATA_DIR/chart-mirror"
  mkdir -p "$DATA_DIR/chart-mirror"
  local fresh before after
  fresh=$(mktemp)
  before=$(mktemp)
  after=$(mktemp)
  # Snapshot what is already there, so "fresh" ends up being only what this run
  # added. Listing the directory *after* packaging marked every existing tarball
  # as current and nothing could ever be pruned.
  find "$DATA_DIR/chart-mirror" -name '*.tgz' -printf '%f\n' 2>/dev/null | sort >"$before"
  # scripts/package-charts.sh packages the current version of every chart plus the
  # previous one from git history, so an upgrade can be rolled back offline
  # (docs/versioning-plan.md). install.sh used to package only the checked-out
  # version, which is why a rollback target was advertised by the catalog but had
  # no tarball.
  if ! HELM="$HELM" "$SCRIPT_DIR/scripts/package-charts.sh" "$DATA_DIR/chart-mirror" >&2; then
    rm -f "$before" "$after"
    die "packaging the charts failed"
  fi
  find "$DATA_DIR/chart-mirror" -name '*.tgz' -printf '%f\n' 2>/dev/null | sort >"$after"
  # What this run produced: the current and N-1 versions, plus the platform charts
  # (which the catalog never lists). Anything else is a superseded version and is
  # pruned unless the catalog still advertises it.
  comm -13 "$before" "$after" >"$fresh"
  rm -f "$before" "$after"
  prune_mirror "$fresh"
  rm -f "$fresh"
  info "$(find "$DATA_DIR/chart-mirror" -name '*.tgz' | wc -l) charts packaged"
}

# prune_mirror <keep-file> removes any *.tgz in the mirror that is neither in
# <keep-file> (just packaged) nor advertised by a catalog entry.
prune_mirror() {
  local fresh="$1" list keep
  list=$(mktemp)
  cat "$fresh" >>"$list"
  # The platform charts are installed by the installer, not the catalog, yet the
  # console resolves them from this mirror (UMKIM_THIN_IDENTITY_CHART etc.). They
  # are unchanged between most releases, so they are not in "fresh" either - keep
  # them.
  #
  # Keep only the version this tree packages, not every tarball whose name starts
  # with the chart: "identity-*" kept identity-0.1.12 for ever next to 0.1.13,
  # so the mirror grew by one file per platform-chart bump and the seed crept
  # toward the 1 MiB ConfigMap limit. The current version is the one the
  # installer resolves below, so that is the one to keep.
  for d in charts/identity charts/umkim-thin charts/wireguard-gateway charts/recovery; do
    [ -f "$d/Chart.yaml" ] || continue
    printf '%s-%s.tgz\n' "$(basename "$d")" \
      "$(sed -n 's/^version:[[:space:]]*//p' "$d/Chart.yaml" | head -1)" >>"$list"
  done
  # Never drop a platform tarball this run actually produced, even if the name is
  # unexpected (e.g. a rename): dropping it would break the install.
  for tgz in "$DATA_DIR"/chart-mirror/*.tgz; do
    [ -f "$tgz" ] || continue
    case "$(basename "$tgz")" in
      identity-*|umkim-thin-*|wireguard-gateway-*) grep -qxF "$(basename "$tgz")" "$fresh" && basename "$tgz" >>"$list" ;;
    esac
  done
  for f in catalog/*.yaml; do
    [ -f "$f" ] || continue
    python3 - "$f" >>"$list" <<'PY' || true
import sys, pathlib
try:
    import yaml
except Exception:
    sys.exit(0)
d = yaml.safe_load(open(sys.argv[1])) or {}
name = d.get("name") or pathlib.Path(sys.argv[1]).stem
ref = ((d.get("chart") or {}).get("ref") or "").rstrip("/")
chart = ref.split("/")[-1] if ref else name
c = d.get("chart") or {}
vers = {c.get("version")} | {v.get("version") for v in (c.get("versions") or [])}
for v in sorted(x for x in vers if x):
    print(f"{chart}-{v}.tgz")
PY
  done
  sort -u -o "$list" "$list"
  for tgz in "$DATA_DIR/chart-mirror"/*.tgz; do
    [ -f "$tgz" ] || continue
    keep=$(basename "$tgz")
    grep -qxF "$keep" "$list" || {
      info "pruning $keep (not packaged now and no catalog entry references it)"
      rm -f "$tgz"
    }
  done
  rm -f "$list"
}

build_or_import_image() {
  if [ -n "$IMAGE_TAR" ]; then
    [ -f "$IMAGE_TAR" ] || die "image archive not found: $IMAGE_TAR"
    log "importing $IMAGE_TAR into k3s"
    run /usr/local/bin/k3s ctr images import "$IMAGE_TAR"
    return 0
  fi
  if [ "$BUILD_IMAGE" -eq 0 ]; then
    info "using image $IMAGE"
    return 0
  fi
  log "building the console image (this can take a few minutes)"
  local builder=""
  if command -v podman >/dev/null 2>&1; then builder=podman
  elif command -v docker >/dev/null 2>&1; then builder=docker
  else
    info "installing podman"
    run dnf -y install podman >/dev/null
    builder=podman
  fi
  run "$builder" build \
    --build-arg "UMKIM_THIN_GIT_SHA=$(git rev-parse --short HEAD 2>/dev/null || echo novice)" \
    --build-arg "UMKIM_THIN_VERSION=$VERSION" \
    -t "$IMAGE" .
  if recovery_enabled && [ -f images/recovery-writer/Dockerfile ]; then
    log "building the password-recovery image"
    run "$builder" build -t "localhost/umkim-thin/recovery:$VERSION" \
      -f images/recovery-writer/Dockerfile .
    run "$builder" save --format docker-archive "localhost/umkim-thin/recovery:$VERSION" \
      | /usr/local/bin/k3s ctr images import -
  fi
  log "importing $IMAGE into k3s"
  if [ "$DRY_RUN" -eq 1 ]; then
    info "+ $builder save $IMAGE | k3s ctr images import -"
  else
    "$builder" save --format docker-archive "$IMAGE" | /usr/local/bin/k3s ctr images import -
  fi
}

install_storage_agent() {
  [ "$DRY_RUN" -eq 1 ] && return 0
  log "installing the host storage agent (single node)"
  run dnf -y install mdadm xfsprogs nfs-utils >/dev/null 2>&1 || warn "could not install storage packages"
  local builder="" tmp
  if command -v podman >/dev/null 2>&1; then builder=podman
  elif command -v docker >/dev/null 2>&1; then builder=docker
  fi
  if [ -n "$builder" ]; then
    tmp="umkim-thin-agent-extract-$$"
    if "$builder" create --name "$tmp" "$IMAGE" /bin/true >/dev/null 2>&1; then
      if "$builder" cp "$tmp:/usr/local/bin/umkim-thin" /usr/local/bin/umkim-thin >/dev/null 2>&1; then
        chmod 755 /usr/local/bin/umkim-thin
      else
        warn "could not extract the storage agent binary from the console image"
      fi
      "$builder" rm -f "$tmp" >/dev/null 2>&1 || true
    else
      warn "could not create a container to extract the storage agent binary"
    fi
  fi
  [ -x /usr/local/bin/umkim-thin ] || { warn "storage agent binary not installed; console storage stays unavailable"; return 0; }

  cat >/etc/systemd/system/umkim-thin-storage.service <<'UNIT'
[Unit]
Description=umkim-thin host storage agent
After=network-online.target
[Service]
Type=simple
ExecStart=/usr/local/bin/umkim-thin storage-agent --socket /run/umkim-thin/storage.sock --state /etc/umkim-thin/storage.yml
Restart=on-failure
RuntimeDirectory=umkim-thin
RuntimeDirectoryMode=0750
[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload >/dev/null 2>&1 || true
  # `enable --now` starts the service the first time, but on an upgrade it is
  # already running, so --now is a no-op: the process keeps the deleted inode of
  # the binary that was just replaced by this installer, and the host agent runs
  # the previous release's code until someone restarts it by hand. Restart
  # explicitly when the unit is already active.
  if systemctl is-active --quiet umkim-thin-storage.service; then
    run systemctl restart umkim-thin-storage.service >/dev/null 2>&1 || \
      warn "could not restart the storage agent"
  else
    run systemctl enable --now umkim-thin-storage.service >/dev/null 2>&1 || \
      warn "could not start the storage agent"
  fi
  # The console runs as UID 65532 and needs to traverse the socket directory.
  chown root:65532 /run/umkim-thin 2>/dev/null || true
  chmod 0750 /run/umkim-thin 2>/dev/null || true
  if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    firewall-cmd --permanent --zone=trusted --add-service=nfs >/dev/null 2>&1 || true
    firewall-cmd --reload >/dev/null 2>&1 || true
  fi
  info "storage agent: /run/umkim-thin/storage.sock"
}

seed_console() {
  log "seeding the console state"
  kubectl create namespace "$CONSOLE_NAMESPACE" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl create namespace "$WG_NAMESPACE" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  local seed_args=(
    --from-file=secrets.yml="$STATE_DIR/secrets.yml"
    --from-file=identity-values.yml="$STATE_DIR/identity-values.yml"
    --from-file=identity-apps.yml="$STATE_DIR/identity-apps.yml"
    --from-file=console-session-key="$STATE_DIR/console-session-key"
    --from-file=authelia-oidc-hmac="$STATE_DIR/authelia-oidc-hmac"
    --from-file=authelia-oidc-key.pem="$STATE_DIR/authelia-oidc-key.pem"
  )
  local f
  for f in invites.json wg-clients.json apps-state.json console-localadmin-password; do
    [ -f "$STATE_DIR/$f" ] && seed_args+=(--from-file="$f=$STATE_DIR/$f")
  done
  kubectl -n "$CONSOLE_NAMESPACE" create secret generic umkim-thin-secrets \
    "${seed_args[@]}" --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  kubectl -n "$CONSOLE_NAMESPACE" create configmap umkim-thin-config \
    --from-file=config.env="$STATE_DIR/config.env" \
    --dry-run=client -o yaml | kubectl apply -f - >/dev/null
  local tarfile
  tarfile=$(mktemp)
  tar cf "$tarfile" -C "$DATA_DIR/chart-mirror" .
  # Replace rather than apply: `apply` stores the whole object (including this
  # tar, base64 in the annotation) in last-applied-configuration, which doubles
  # the payload against the 256 KiB annotation cap for no benefit -- nothing else
  # manages this ConfigMap. Create first, then replace in place so the volume
  # mount keeps its name.
  local doc
  doc=$(kubectl -n "$CONSOLE_NAMESPACE" create configmap umkim-thin-mirror \
    --from-file=mirror.tar="$tarfile" \
    --dry-run=client -o yaml)
  if ! printf '%s' "$doc" | kubectl -n "$CONSOLE_NAMESPACE" replace -f - >/dev/null 2>&1; then
    printf '%s' "$doc" | kubectl -n "$CONSOLE_NAMESPACE" create -f - >/dev/null
  fi
  rm -f "$tarfile"
}

install_identity() {
  log "installing the identity stack (LLDAP + Authelia)"
  local apps="$STATE_DIR/identity-apps.yml"
  # The console owns the app OIDC clients and writes them to its PVC. Preserve
  # them across a re-run: without this file the identity upgrade drops OIDC and
  # every OIDC app fails at the issuer with a 404.
  if kubectl -n "$CONSOLE_NAMESPACE" get deploy umkim-thin-console >/dev/null 2>&1; then
    if kubectl -n "$CONSOLE_NAMESPACE" exec deploy/umkim-thin-console -- \
         cat /data/identity-apps.yml >"$apps.tmp" 2>/dev/null && [ -s "$apps.tmp" ]; then
      mv "$apps.tmp" "$apps"
      chmod 600 "$apps"
    else
      rm -f "$apps.tmp"
    fi
  fi
  local args=(--values "$STATE_DIR/identity-values.yml")
  [ -s "$apps" ] && args+=(--values "$apps")
  run "$HELM" upgrade --install identity charts/identity \
    --namespace "$IDENTITY_NAMESPACE" --create-namespace \
    --kubeconfig /etc/rancher/k3s/k3s.yaml \
    "${args[@]}" \
    --wait --timeout 10m
}

install_vpn_dns() {
  [ "$DRY_RUN" -eq 1 ] && return 0
  [ -n "$ZONE" ] || return 0
  local cm tmp
  cm=$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}' 2>/dev/null || true)
  [ -n "$cm" ] || { warn "coredns ConfigMap not found; VPN DNS not installed"; return 0; }
  if printf '%s' "$cm" | grep -q "vpn.$ZONE:53"; then
    info "VPN DNS zone vpn.$ZONE already present"
    return 0
  fi
  tmp=$(mktemp)
  {
    printf '%s

' "$cm"
    printf 'vpn.%s:53 {
' "$ZONE"
    printf '    errors
    cache 30
'
    printf '    template IN A vpn.%s {
' "$ZONE"
    printf '        match "^.*\\.vpn\\.%s\\.$"
' "$(printf '%s' "$ZONE" | sed 's/\./\\./g')"
    printf '        answer "{{ .Name }} 60 IN A %s"
' "$WG_SERVER_IP"
    printf '    }
'
    printf '    template IN AAAA vpn.%s {
' "$ZONE"
    printf '        match "^.*\\.vpn\\.%s\\.$"
' "$(printf '%s' "$ZONE" | sed 's/\./\\./g')"
    printf '        rcode NXDOMAIN
'
    printf '    }
}
'
  } > "$tmp"
  if kubectl -n kube-system create configmap coredns --from-file=Corefile="$tmp" --dry-run=client -o yaml | kubectl apply -f - >/dev/null; then
    info "VPN DNS zone vpn.$ZONE -> $WG_SERVER_IP"
  else
    warn "could not update CoreDNS for the VPN DNS zone"
  fi
  rm -f "$tmp"
}

apply_traefik() {
  log "configuring Traefik (ACME + the identity middleware)"
  run kubectl apply -f "$STATE_DIR/traefik-config.yaml"
  if [ "$DRY_RUN" -eq 0 ]; then
    kubectl -n kube-system rollout status deploy/traefik --timeout=300s >/dev/null
  fi
  validate_traefik
}

# A router that forwards WAN 80/443 to the pinned NodePorts cannot work if
# Traefik picked different ports. Fail here instead of leaving the site refused
# and, worse, burning ACME failed-authorization limits on a hidden mismatch.
validate_traefik() {
  [ "$DRY_RUN" -eq 1 ] && return 0
  local i ports
  for i in $(seq 1 30); do
    ports=$(kubectl -n kube-system get svc traefik \
      -o jsonpath='{range .spec.ports[*]}{.port}:{.nodePort}{" "}{end}' 2>/dev/null || true)
    case "$ports" in
      *"80:30080"*"443:30443"*) info "traefik ports: $ports"; return 0 ;;
    esac
    sleep 2
  done
  die "traefik service ports are '${ports:-unknown}', expected 80:30080 and 443:30443; check the router mapping and the HelmChartConfig"
}

prepare_backup_root() {
  [ "$DRY_RUN" -eq 1 ] && return 0
  install -d -o 65532 -g 65532 -m 0750 "$BACKUP_ROOT" || \
    die "could not create the backup root $BACKUP_ROOT (the console mounts it at /backups)"
  info "backup root: $BACKUP_ROOT"
}

recovery_bool() {
  case "$(printf '%s' "${PASSWORD_RECOVERY:-}" | tr '[:upper:]' '[:lower:]')" in
    true|1|yes|on) printf 'true' ;;
    *) printf 'false' ;;
  esac
}

recovery_enabled() {
  case "$(printf '%s' "${PASSWORD_RECOVERY:-}" | tr '[:upper:]' '[:lower:]')" in
    true|1|yes|on) return 0 ;;
  esac
  return 1
}

install_recovery() {
  recovery_enabled || return 0
  log "installing password recovery"
  # The recovery chart mounts the SMTP Secret in the identity namespace.
  if ! kubectl -n "$IDENTITY_NAMESPACE" get secret umkim-thin-smtp >/dev/null 2>&1; then
    die "password recovery needs the SMTP Secret umkim-thin-smtp in $IDENTITY_NAMESPACE; create it first (docs/account-mail.md)"
  fi
  run "$HELM" upgrade --install recovery charts/recovery \
    --namespace "$IDENTITY_NAMESPACE" \
    --kubeconfig /etc/rancher/k3s/k3s.yaml \
    --values "$STATE_DIR/recovery-values.yml" \
    --wait --timeout 5m
  # The image tag does not change on a rebuild, so Helm does not roll the pod.
  # Force one so the newly imported image is actually in use (the same trap the
  # console had: the release looks upgraded while the old process keeps running).
  if [ "$DRY_RUN" -eq 0 ] && kubectl -n "$IDENTITY_NAMESPACE" get deploy recovery >/dev/null 2>&1; then
    kubectl -n "$IDENTITY_NAMESPACE" rollout restart deploy/recovery >/dev/null
    kubectl -n "$IDENTITY_NAMESPACE" rollout status deploy/recovery --timeout=300s >/dev/null
  fi
}

install_console() {
  log "installing the console"
  run "$HELM" upgrade --install umkim-thin charts/umkim-thin \
    --namespace "$CONSOLE_NAMESPACE" --create-namespace \
    --kubeconfig /etc/rancher/k3s/k3s.yaml \
    --values "$STATE_DIR/console-values.yml" \
    --wait --timeout 5m
  # The image tag and the chart spec do not change on a rebuild, so Helm will
  # not roll the pod. Force one so the new image and the re-seeded chart mirror
  # are actually picked up (the seed init extracts the mirror on start).
  if [ "$DRY_RUN" -eq 0 ] &&
     kubectl -n "$CONSOLE_NAMESPACE" get deploy umkim-thin-console >/dev/null 2>&1; then
    kubectl -n "$CONSOLE_NAMESPACE" rollout restart deploy/umkim-thin-console >/dev/null
    kubectl -n "$CONSOLE_NAMESPACE" rollout status deploy/umkim-thin-console --timeout=300s >/dev/null
  fi
}

open_firewall() {
  if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
    log "opening 80/443, Traefik NodePorts, ${WG_PORT}/udp and the cluster ports in firewalld"
    local p
    for p in 80/tcp 443/tcp 2222/tcp 30080/tcp 30222/tcp 30443/tcp 30444/tcp "$WG_PORT"/udp 8472/udp 10250/tcp; do
      run firewall-cmd --permanent --add-port="$p" >/dev/null || warn "could not open $p"
    done
    run firewall-cmd --permanent --add-service=ssh >/dev/null || true
    run firewall-cmd --permanent --add-masquerade >/dev/null || true
    run firewall-cmd --permanent --zone=trusted --add-source=10.42.0.0/16 >/dev/null || true
    run firewall-cmd --permanent --zone=trusted --add-source=10.43.0.0/16 >/dev/null || true
    run firewall-cmd --permanent --zone=trusted --add-source="$WG_SUBNET" >/dev/null || true
    run firewall-cmd --permanent --zone=trusted --add-source="$LAN_CIDR" >/dev/null || true
    run firewall-cmd --reload >/dev/null || warn "firewalld reload failed"
    return 0
  fi
  info "firewalld is not running; no host firewall to configure"
}

print_summary() {
  local admin localpass wgline=""
  admin=$(secret_value secret_lldap_admin_password 2>/dev/null || true)
  localpass=$(secret_value secret_console_localadmin_password 2>/dev/null || true)
  if [ -n "$WG_ENDPOINT" ]; then
    wgline=$(printf '  WireGuard  %s  (optional; install the gateway from the catalog)' "$(wg_endpoint_host_port "$WG_ENDPOINT")")
  fi
  local bkline=""
  if [ -n "$BACKUP_NFS" ]; then
    bkline=$(printf '  Backups    %s  (selectable in the console)' "$BACKUP_NFS")
  fi
  cat <<EOF

============================================================================
umkim-thin is installed.

  Portal     https://auth.$ZONE
  Console    https://console.$ZONE
  Home       https://home.$ZONE
  Directory  https://lldap.$ZONE  (admin / the password below)
  Breakglass localadmin / (the password printed by the installer)
$wgline
$bkline

EOF
  if [ "$QUIET" -eq 0 ] && [ "$RENDER_ONLY" -eq 0 ] && [ -t 1 ]; then
    printf '  Admin password:      %s\n' "${admin:-see $STATE_DIR/secrets.yml}"
    printf '  Breakglass password: %s\n' "${localpass:-see $STATE_DIR/secrets.yml}"
    cat <<EOF

  Save these now. They are also in $STATE_DIR/secrets.yml (mode 0600).
  The console is behind Authelia: sign in to the portal first, then the console.
  Next: docs/quickstart/02-first-login.md
============================================================================
EOF
  else
    cat <<EOF
  Secrets: $STATE_DIR/secrets.yml
  Next:    docs/quickstart/02-first-login.md
============================================================================
EOF
  fi
  cat <<EOF
  Show the directory admin password later:
    sudo sed -n 's/^secret_lldap_admin_password: "\\(.*\\)"/\\1/p' $STATE_DIR/secrets.yml
  Show the console breakglass password:
    sudo sed -n 's/^secret_console_localadmin_password: "\\(.*\\)"/\\1/p' $STATE_DIR/secrets.yml
============================================================================
EOF
}

do_backup() {
  need_root
  have_k3s || die "k3s is not installed"
  local dir="${OUT:-/var/backups/umkim-thin}"
  local stamp
  stamp=$(date +%Y%m%d-%H%M%S)
  mkdir -p "$dir"
  chmod 700 "$dir"
  log "saving an etcd snapshot"
  if ! /usr/local/bin/k3s etcd-snapshot save --name "umkim-thin-$stamp"; then
    warn "etcd snapshot failed (a sqlite-backed k3s cannot take one); archiving the datastore instead"
    tar czf "$dir/k3s-db-$stamp.tgz" -C /var/lib/rancher/k3s/server db
    chmod 600 "$dir/k3s-db-$stamp.tgz"
  fi
  log "archiving the console and identity state"
  tar czf "$dir/umkim-thin-state-$stamp.tgz" -C "$STATE_DIR" .
  chmod 600 "$dir"/*.tgz
  # Cluster mode keeps the runtime state (identity-apps.yml, invites.json,
  # apps-state.json, wg-clients.json, and the mutable secrets.yml) on the
  # console's PVC, not on the host. Stream it out through the pod.
  if kubectl -n "$CONSOLE_NAMESPACE" get deploy umkim-thin-console >/dev/null 2>&1; then
    if kubectl -n "$CONSOLE_NAMESPACE" exec deploy/umkim-thin-console --          tar czf - -C /data . > "$dir/console-data-$stamp.tgz" 2>/dev/null; then
      chmod 600 "$dir/console-data-$stamp.tgz"
    else
      warn "could not archive the console PVC; the etcd snapshot and host state are still valid"
      rm -f "$dir/console-data-$stamp.tgz"
    fi
  fi
  cp -f /var/lib/rancher/k3s/server/db/snapshots/umkim-thin-"$stamp"* "$dir"/ 2>/dev/null || true
  chmod 600 "$dir"/* 2>/dev/null || true
  cat <<EOF

Backup written to $dir:
  - etcd snapshot (the cluster state)
  - umkim-thin-state-$stamp.tgz (the host seed: secrets, values, keys)
  - console-data-$stamp.tgz (the console PVC: invites, app state, WireGuard state)

Application data lives in PersistentVolumeClaims. This backup does NOT copy it:
snapshot the VM (or use your storage's volume snapshots) for Nextcloud photos,
Immich, Paperless and the media stack. See docs/quickstart/06-backup.md.
EOF
}

do_doctor() {
  if [ -z "$ZONE" ] && [ -r "$STATE_DIR/config.env" ]; then
    ZONE=$(sed -n 's/^UMKIM_THIN_ZONE=//p' "$STATE_DIR/config.env" | head -1)
  fi
  local fails=0
  section() { printf '\n== %s ==\n' "$*"; }
  ok()  { printf '  ok    %s\n' "$*"; }
  bad() { printf '  FAIL  %s\n' "$*"; fails=$((fails + 1)); }

  section "host"
  if have_k3s; then ok "k3s is installed"; else bad "k3s is not installed"; fi
  if [ -r /etc/rancher/k3s/k3s.yaml ]; then ok "kubeconfig is readable"; else bad "kubeconfig is missing"; fi

  section "cluster"
  if kubectl get nodes >/dev/null 2>&1; then
    ok "the API answers"
    while read -r name status rest; do
      [ -z "$name" ] && continue
      case "$status" in
        Ready) ok "node $name is Ready" ;;
        *)     bad "node $name is $status" ;;
      esac
    done < <(kubectl get nodes --no-headers 2>/dev/null)
  else
    bad "cannot reach the Kubernetes API"
  fi

  section "workloads"
  if kubectl -n "$IDENTITY_NAMESPACE" get pods >/dev/null 2>&1; then
    while read -r name ready rest; do
      [ -z "$name" ] && continue
      case "$rest" in
        Completed*|Succeeded*) continue ;;
      esac
      if [ "${ready%%/*}" = "${ready##*/}" ]; then
        ok "identity/$name is ready"
      else
        bad "identity/$name is $ready"
      fi
    done < <(kubectl -n "$IDENTITY_NAMESPACE" get pods --no-headers 2>/dev/null)
  else
    bad "the identity namespace is missing"
  fi
  if kubectl -n "$CONSOLE_NAMESPACE" get deploy umkim-thin-console >/dev/null 2>&1; then
    ok "the console deployment exists"
  else
    bad "the console deployment is missing"
  fi
  if kubectl -n servarr get job servarr-bootstrap >/dev/null 2>&1; then
    local bootstrap_failed
    bootstrap_failed=$(kubectl -n servarr get job servarr-bootstrap \
      -o jsonpath='{.status.conditions[?(@.type=="Failed")].status}' 2>/dev/null)
    if [ "$bootstrap_failed" = "True" ]; then
      bad "the media stack bootstrap failed (console: Applications -> Run setup)"
    else
      ok "the media stack bootstrap is not in a failed state"
    fi
  fi

  # Storage faults are silent: the pods stay Running and serve I/O errors from
  # their data volumes. Longhorn only leaves a volume faulted until an operator
  # salvages it (auto-salvage is off on purpose), so report it here.
  section "storage"
  if kubectl -n longhorn-system get volumes.longhorn.io >/dev/null 2>&1; then
    local vols name rob total=0 faulted=0 degraded=0
    vols=$(kubectl -n longhorn-system get volumes.longhorn.io \
      -o jsonpath='{range .items[*]}{.metadata.name} {.status.robustness}{"\n"}{end}' 2>/dev/null)
    while read -r name rob; do
      [ -z "$name" ] && continue
      total=$((total + 1))
      case "$rob" in
        healthy) ;;
        degraded) degraded=$((degraded + 1)) ;;
        *) faulted=$((faulted + 1))
           bad "volume $name is ${rob:-unknown}; salvage it (docs/install.md, storage recovery)" ;;
      esac
    done <<<"$vols"
    if [ "$faulted" -eq 0 ]; then
      ok "$total Longhorn volumes, none faulted"
    fi
    if [ "$degraded" -gt 0 ]; then
      bad "$degraded volume(s) degraded (a replica has not rebuilt)"
    fi
  else
    info "Longhorn is not installed"
  fi

  # Prove the apps can actually read their data; a faulted volume serves EIO
  # while the container still reports Running.
  local io_bad="" io_ok=0
  for spec in "servarr:sonarr:sonarr:/config" "servarr:radarr:radarr:/config" \
              "mealie:mealie:mealie:/app/data" "paperless:paperless-web:paperless:/usr/src/paperless/data" \
              "nextcloud:nextcloud:nextcloud:/var/www/html" "gitea:gitea:gitea:/data" \
              "immich:immich-server:immich-server:/data" "vaultwarden:vaultwarden:vaultwarden:/data" \
              "homebox:homebox:homebox:/data" "actualbudget:actualbudget:actualbudget:/data"; do
    # One `local` per name: a single `local a=… b=${a…}` declares every name
    # first, so the second expansion reads an unset variable and `set -u`
    # aborts the whole doctor run ("r1: unbound variable").
    local nsp=${spec%%:*}
    local r1=${spec#*:}
    local dep=${r1%%:*}
    local r2=${r1#*:}
    local ctr=${r2%%:*}
    local path=${r2#*:}
    kubectl -n "$nsp" get deploy "$dep" >/dev/null 2>&1 || continue
    if kubectl -n "$nsp" exec "deploy/$dep" -c "$ctr" -- sh -c "ls '$path' >/dev/null 2>&1" >/dev/null 2>&1; then
      io_ok=$((io_ok + 1))
    else
      io_bad="$io_bad $dep"
    fi
  done
  if [ -n "$io_bad" ]; then
    bad "an app cannot read its data volume:$io_bad"
  elif [ "$io_ok" -gt 0 ]; then
    ok "$io_ok app data volumes readable"
  fi

  section "routes"
  if [ -z "$ZONE" ]; then
    bad "no zone in $STATE_DIR/config.env"
  else
    local h code hosts="auth.$ZONE console.$ZONE home.$ZONE"
    if kubectl -n "$IDENTITY_NAMESPACE" get ingress lldap-portal >/dev/null 2>&1; then
      hosts="$hosts lldap.$ZONE"
    fi
    for h in $hosts; do
      if getent ahostsv4 "$h" >/dev/null 2>&1; then
        ok "$h resolves"
      else
        bad "$h does not resolve"
      fi
      code=000
      if [ "${INSECURE:-0}" -eq 1 ]; then
        code=$(curl -ksS -o /dev/null -m 10 -w '%{http_code}' "https://$h/" 2>/dev/null) || code=000
      else
        code=$(curl -fsS -o /dev/null -m 10 -w '%{http_code}' "https://$h/" 2>/dev/null) || code=000
      fi
      # A lab/VPN host may not have a public hairpin; the node's own ingress is
      # still the right place to answer.
      if [ "$code" = "000" ]; then
        code=$(curl -ksS --resolve "$h:443:127.0.0.1" -o /dev/null -m 10 -w '%{http_code}' "https://$h/" 2>/dev/null) || code=000
      fi
      case "$code" in
        200|302|401|403) ok "https://$h/ -> $code" ;;
        *) bad "https://$h/ -> $code (DNS, firewall or certificate?)" ;;
      esac
    done
  fi

  section "helm"
  local helm_bin="${HELM:-/usr/local/bin/helm}"
  [ -x "$helm_bin" ] || helm_bin=$(command -v helm || true)
  if [ -n "$helm_bin" ] && [ -x "$helm_bin" ]; then
    local pending
    pending=$("$helm_bin" list -A --pending --kubeconfig /etc/rancher/k3s/k3s.yaml 2>/dev/null | tail -n +2)
    if [ -n "$pending" ]; then
      bad "a Helm release is pending: $pending (see docs/quickstart/07-upgrade.md)"
    else
      ok "no pending Helm releases"
    fi
  else
    info "helm not found; skipping the release check"
  fi

  section "storage"
  if kubectl get storageclass >/dev/null 2>&1; then
    while read -r name rest; do
      [ -z "$name" ] && continue
      ok "storage class $name"
    done < <(kubectl get storageclass --no-headers 2>/dev/null)
  else
    bad "cannot list storage classes"
  fi
  df -h /var | tail -1 | awk '{printf "  info  /var has %s free (%s used)\n", $4, $5}'

  section "backups"
  if [ -d /var/backups/umkim-thin ] && [ -n "$(ls -A /var/backups/umkim-thin 2>/dev/null)" ]; then
    ok "a backup directory exists"
  else
    bad "no backup found; run: sudo ./install.sh --backup"
  fi

  printf '\n'
  [ "$fails" -eq 0 ] && { echo "All checks passed."; return 0; }
  echo "$fails check(s) failed. See docs/quickstart/08-troubleshooting.md."
  return 1
}

do_uninstall() {
  local args=()
  [ "${ASSUME_YES:-0}" -eq 1 ] && args+=(--yes)
  [ "${PURGE_DATA:-0}" -eq 1 ] && args+=(--purge-data)
  [ "${DRY_RUN:-0}" -eq 1 ] && args+=(--dry-run)
  [ -x "$SCRIPT_DIR/teardown.sh" ] || die "teardown.sh is missing next to install.sh"
  exec bash "$SCRIPT_DIR/teardown.sh" "${args[@]}"
}

main() {
  case "$MODE" in
    backup) validate_inputs; do_backup; return 0 ;;
    doctor) validate_inputs; do_doctor; return $? ;;
    uninstall) validate_inputs; do_uninstall; return 0 ;;
  esac

  validate_inputs

  if [ "$RENDER_ONLY" -eq 1 ]; then
    OUT="${OUT:-$SCRIPT_DIR/.umkim-thin-render}"
    STATE_DIR="$OUT"
    mkdir -p "$STATE_DIR"
    render_all
    printf '\nRendered to %s:\n' "$OUT"
    ls -1 "$OUT"
    return 0
  fi

  [ "$DRY_RUN" -eq 1 ] || need_root
  preflight
  prepare_host
  if [ "$DRY_RUN" -eq 1 ]; then
    log "dry run: the plan is"
    info "install k3s, helm; package charts into $DATA_DIR/chart-mirror"
    info "generate secrets in $STATE_DIR (if absent)"
    info "install identity, apply the Traefik config, seed and install the console"
    info "print the portal and console URLs"
    return 0
  fi

  install_k3s
  install_helm
  open_firewall
  render_all
  package_charts
  build_or_import_image
  install_identity
  apply_traefik
  install_vpn_dns
  install_storage_agent
  prepare_backup_root
  seed_console
  install_console
  install_recovery
  print_summary
}

main "$@"
