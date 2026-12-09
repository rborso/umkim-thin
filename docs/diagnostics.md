# Diagnostics

The console's **Overview → Diagnostics** card runs read-only checks and reports
`ok`, `warn`, `fail` or `info` with a short hint. It never mutates the cluster,
never sends email, and never returns credentials.

## Checks

| Check | What it does |
|---|---|
| Kubernetes API | `GET /readyz` through the console's ServiceAccount |
| DNS | resolves the portal, console and home hostnames from the console pod |
| TLS | dials each host on 443 with SNI and reports the certificate subject and expiry; warns within 14 days |
| SMTP | reads the `umkim-thin-smtp` Secret and reports the transport/from; does not send |
| Storage | lists the cluster's StorageClasses |
| Backups | lists archives and warns when the newest is older than 7 days or there are none |
| Identity | checks LLDAP/Authelia/Valkey pods are Running; completed bootstrap/maintenance Jobs are reported separately, and anything Pending/Failed fails the check |
| Nodes | checks every Kubernetes node is Ready |
| CPU and memory | reads `kubectl top node` (k3s metrics-server) and compares each node's usage with its **allocatable** CPU/memory; warns at 80%, fails at 90%. Reports `info` when metrics-server is absent |
| Disk | reads the single-node storage agent's mounted filesystems, or Longhorn's per-node disk status on HA; warns at 85% used, fails at 95%. Reports `info` with no usage source |
| Longhorn | reads `volumes.longhorn.io` when the CRD is present and warns on an **attached** volume with non-healthy robustness. A detached volume reports robustness `unknown` by design and is ignored |

`GET /api/diagnostics` caches the result for 60 seconds; `?refresh=1` runs it
again. The UI's **Run checks** button always refreshes.

## Support bundle

**Download support bundle** (`POST /api/support-bundle`) builds a bounded
`tar.gz` with the diagnostics result, cluster/TLS status, installed-app status,
storage classes, sanitized settings, the retained audit/job JSONL and recent
namespace events. It never includes a Secret, kubeconfig or private key, and the
builder scrubs known seed/app secret values from every text payload before
writing the archive. The bundle is capped at 16 MiB uncompressed.

## History

The audit trail and finished-job history are appended to
`/data/audit.jsonl` and `/data/jobs.jsonl` (rotated, bounded) and primed back
into the API at startup, so **Overview → History** survives a console restart.
Values are still excluded from the audit detail by construction.

## Limits

- DNS and TLS are tested from **inside the console pod**, not from an operator
  workstation. Behind an external TLS proxy the console normally cannot use the
  public hostname (hairpin NAT is often off); set
  `UMKIM_THIN_EXTERNAL_PROXY_TLS_ADDR`/`UMKIM_THIN_EXTERNAL_PROXY_HTTP_ADDR` to
  the proxy's internal listeners so the check uses real SNI/Host against the
  same certificate. Without them, an unreachable public path is reported as
  `info`, not a certificate warning.
- TLS validates the certificate chain with the console image's CA bundle. A lab
  CA fallback or a staging certificate will warn; that is expected. The detail
  names the host, not a secret.
- Longhorn data needs the CRD read permission. The console chart grants
  read-only `longhorn.io` access for `volumes`, `replicas`, `nodes`, `engines`
  and `snapshots`; without Longhorn installed (or with the CRD unavailable) the
  check says `info`.
- The same read-only checks appear on **Overview → Nodes and storage** and
  **Certificates → Public TLS status**; those cards do not mutate anything.
- The console cannot see host-only state (chrony, SMART, libvirt, etcd
  internals). Those remain in the host runbooks and `install.sh --doctor`.
- CPU/memory/disk are instantaneous samples, not trends: the console keeps no
  history and raises no alert when it is not being watched.
- The check is not a substitute for a restore drill or a backup verified off
  the host.

## CLI and API

- UI: **Overview → Diagnostics → Run checks**.
- API: `GET /api/diagnostics` (admin session; same console auth as the UI).
- Host-level checks: `sudo ./install.sh --doctor`.
