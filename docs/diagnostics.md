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
| Identity | checks LLDAP/Authelia/Valkey pods are Running (completed Jobs are ignored) |
| Nodes | checks every Kubernetes node is Ready |
| Longhorn | reads `volumes.longhorn.io` when the CRD is present and warns on non-healthy robustness |

`GET /api/diagnostics` caches the result for 60 seconds; `?refresh=1` runs it
again. The UI's **Run checks** button always refreshes.

## Limits

- DNS and TLS are tested from **inside the console pod**, not from an operator
  workstation. A host behind a split-horizon DNS or a proxy that only serves
  the public address can legitimately warn.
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
- The check is not a substitute for a restore drill or a backup verified off
  the host.

## CLI and API

- UI: **Overview → Diagnostics → Run checks**.
- API: `GET /api/diagnostics` (admin session; same console auth as the UI).
- Host-level checks: `sudo ./install.sh --doctor`.
