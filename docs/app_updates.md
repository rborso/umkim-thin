# Upstream version audit — 2026-11-16

Read-only audit of the catalog, the `charts/apps` submodule and the live HA dev
cluster, followed by the applied upgrades. Sources: GitHub Releases API, the
Docker Hub / GHCR tag APIs, the catalog entries, `charts/apps/*/Chart.yaml` and
`values.yaml`, and `helm list` / `kubectl` on ha-dev.

## Applied in v0.3.8

| App | Chart | Was | Now |
|---|---|---|---|
| Gitea | **0.1.22** | 28.3.0 | **28.4.0** |
| Immich | **0.1.12** | 3.3.5 | **3.4.1** |
| Mealie | **0.1.6** | 3.30.0 | **3.31.0** (plus the Recreate fix) |
| Nextcloud | **0.1.21** | 35.0.2 | **35.0.3** |
| Paperless-ngx | **0.1.14** | 3.4.1 | **3.4.2** |
| Servarr | **0.3.4** | see below | Radarr **7.0.3**, Sonarr 4.0.20 (ls5), Jellyfin 12.4 (ls59), Seerr **3.5.2** |
| SparkyFitness | **0.1.3** | 1.11.0 | **1.12.1** (plus the Recreate fix) |
| Identity | 0.1.12 | — | external-proxy support (unchanged apps) |

Already current, so untouched: Actual Budget 26.11.0 (0.1.2), HomeBox 0.27.1
(0.1.1), Vaultwarden 1.37.5 (0.1.2), WireGuard gateway 0.1.8. Prowlarr and
qBittorrent stayed on 2.7.0.5723 and 5.3.0; those are the newest stable tags.

Deliberately not taken: **Sonarr 5.0.0** (only pre-releases so far) and
**Prowlarr 3.0.x** (nightly/develop only **at the time**; 3.0.2.5780 became a
stable release later the same day, and 3.1.0.5799 was stable from 2026-11-23 —
see the 2026-12-09 update below).

## Fixed along the way: RWO workloads must recreate

`mealie` (both Deployments) and `sparkyfitness` postgres mounted a
ReadWriteOnce claim without `strategy: Recreate`. The first upgrade attempt
scheduled the new pod before the old one released the volume, so it hung in
`FailedAttachVolume` and the `--atomic` upgrade hit its deadline and rolled
back. Every other app chart already set it; these three now do too, and
`ci/static.sh` fails if a Deployment that mounts a claim loses it.

## ha-dev: pre-existing storage fault (found, not caused)

The Immich restart during the upgrade exposed a fault that had been latent
since **2026-11-09T00:56Z**:

- `k3s.service` on thin-ha-0 exited (`status=1/FAILURE`) under a 17–25 s etcd
  stall and was restarted by systemd 11 seconds later.
- The restart tore down the iSCSI sessions that back the Longhorn engines
  (`iscsid: Connection … is shutdown` on all three nodes), so the engine for
  each volume died mid-write and Longhorn marked **every replica** failed.
- Four volumes went `faulted`: `mealie-data`, `sonarr-config`, `radarr-config`,
  `immich-postgres`. With `auto-salvage=false` (deliberate lab safety) they stay
  faulted until an operator salvages them, so the apps kept running on the last
  attached state while their config directories returned `I/O error`.
- No data was lost: all three replicas of all four volumes still held their
  files on disk (91–620 MiB each).

Repair: the four volumes were salvaged through Longhorn's own API action
(`POST /v1/volumes/<name>?action=salvage` with the replica names — the
`salvageRequested` spec field does not exist in 1.6). All four are
`attached healthy` again, `sonarr`/`radarr` read `/config` and return 200 on
`/ping`, `immich` returns 200, and `mealie` reads its data directory.

Note for the lab: the 2026-11-02 data-copy backups on the NFS backup target
covered all four volumes and were intact, so recovery-from-backup was available
but unnecessary. The backup taken *after* the fault (2026-11-16) reports 23
snapshots for those volumes but cannot restore them, because Longhorn cannot
snapshot a faulted volume — worth remembering when reading `backup list`.

## Still open

- `auto-salvage` stays `false`. Salvaging by hand is the documented safety
  trade-off (a wrong replica must not become the truth automatically), but it
  means a k3s restart can leave volumes faulted until someone notices. A lab
  watchdog that alerts on `robustness != healthy` would catch this in minutes
  rather than days.

## 2026-12-09 update: catalog apps and sidecars

This update took every catalog app that the 2026-12-09 audit found behind its
upstream stable release, plus the sidecars those charts pin. The platform
components (Authelia, LLDAP, Traefik, Helm, Kaniko, identity nginx) are a
separate, tested bump and are **not** part of this change.

| App | Chart | Was | Now |
|---|---|---|---|
| Actual Budget | 0.1.4 | 26.11.0 | **26.12.0** |
| AI | 0.1.10 | LiteLLM 1.83.7, Open WebUI 0.13.4, llama.cpp `:server` (floating) | **LiteLLM v1.113.0**, **Open WebUI v0.14.0**, **llama.cpp b10088** |
| BookStack | 0.1.5 | 26.09.3, MariaDB `11.4` | **26.12 (20261208)**, **MariaDB 11.8.10** |
| Gitea | 0.1.24 | 28.4.0, Postgres 18.6, Valkey 9.1.3 | 28.4.0, **Postgres 18.7**, **Valkey 9.2.2** |
| Immich | 0.1.14 | 3.4.1, Valkey 9.1.3, Alpine 3.24.3 | **3.4.2**, **Valkey 9.2.2**, **Alpine 3.24.4** |
| Mealie | 0.1.8 | 3.31.0, Postgres 18.6, Alpine 3.24.3 | **3.32.0**, **Postgres 18.7**, **Alpine 3.24.4** |
| Nextcloud | 0.1.23 | 35.0.3, Collabora 26.04.5.2.1, Postgres 18.6, Valkey 9.1.3 | 35.0.3, **Collabora 26.04.6.2.1**, **Postgres 18.7**, **Valkey 9.2.2** |
| Paperless-ngx | 0.1.16 | 3.4.2, Postgres 18.6, Valkey 9.1.3, Alpine 3.24.3 | **3.5.1**, **Postgres 18.7**, **Valkey 9.2.2**, **Alpine 3.24.4** |
| Servarr | 0.3.10 | Prowlarr 2.7.0.5723-ls166, qBittorrent 5.3.0, Sonarr ls5, Radarr ls328, Jellyfin ls59 | **Prowlarr 3.1.0.5799-ls171**, **qBittorrent 5.3.1**, **Sonarr ls329**, **Radarr ls330**, **Jellyfin ls63** |
| SparkyFitness | 0.1.5 | 1.12.1, Postgres 18.6, Alpine 3.24.3 | **1.13.2**, **Postgres 18.7**, **Alpine 3.24.4** |
| Vikunja | 0.1.4 | 2.8.0, Postgres 18.6 | 2.8.0, **Postgres 18.7** |

Already current and untouched: HomeBox 0.27.1, Vaultwarden 1.37.5, Gitea
28.4.0, Nextcloud 35.0.3, Vikunja 2.8.0, Sonarr/Radarr/Jellyfin app versions
(only their container revisions moved), FlareSolverr 3.5.2, Seerr 3.5.2.

### Prowlarr 3.1 was correct to take now

The 2026-11-16 audit stayed on 2.7.0.5723 because 3.0.x was pre-release-only.
The release timeline shows why that reason expired:

| Release | Date | Channel |
|---|---|---|
| v3.0.0.5737 | 2026-11-02 | prerelease |
| v3.0.2.5777 | 2026-11-16 01:51 | prerelease |
| **v3.0.2.5780** | **2026-11-16 18:25** | **stable** |
| **v3.1.0.5799** | **2026-11-23** | **stable** |
| v3.2.0.5840 | 2026-12-07 | prerelease |

No bootstrap bug was ever recorded: the vendored bootstrap uses the same
`/api/v1` endpoints and forms-auth call it has used since the initial commit.
The bump is a **stability-channel** change, not a workaround removal. The
bootstrap path (forms auth, qBittorrent download client, FlareSolverr proxy,
Sonarr/Radarr apps and `ApplicationIndexerSync`) still has to be exercised on
both lab clusters before the entry is marked human-verified.

### Policy fixes

- `llama.cpp` no longer floats `:server`/`:server-cuda`; both are pinned to the
  **b10088** build (the newest stable build tag at audit time).
- MariaDB moves from the floating `11.4` minor tag to an exact **11.8.10**.
  MariaDB 11.8 is the current LTS line; a chart upgrade on an existing BookStack
  volume needs a tested `mariadb-upgrade` path.

### Verification status

The charts lint; the catalog advertises only the current + N-1 versions; and
`./ci/static.sh` passes.

All 13 catalog applications were installed, exercised and purged on the lab
single-node and HA clusters, one app at a time and in parallel on both, on
2026-12-09. Every per-app run finished with:

- platform conformance **PASS** (the lab's secrets-encryption and storage-class
  expectations are set in `local/ci-*.env`, and `ci/assert.sh` now treats a
  detached Longhorn volume as healthy, matching 0.3.42);
- application gate **PASS** (route/auth, directory login, TLS, console, home and
  the tenant journey);
- functional journeys **PASS** for the app (and its bundle components).

The per-app `verify.human` blocks now carry the 2026-12-09 date, the new chart
version and `targets: [single, ha]`.

Product fix surfaced by the lab, now in the tree:

- OIDC apps' `hostAliases` use `UMKIM_THIN_EXTERNAL_PROXY_ADDR` in
  external-proxy mode. `install.sh` derives it from the first trusted proxy IP
  (`--external-proxy-addr` overrides), the HA console template forwards
  `external_proxy_addr`, and `applyHostAliases` falls back to the first
  trusted IP for older installs. This removes the per-app runtime patch used
  during verification; the default is still Traefik's ClusterIP when no proxy
  address is available.

Environment/lab fixes that the product path does not need:


- The proxy nginx now listens on port 80 and redirects to HTTPS, so the *arr
  forms-auth `http://…/login` redirect works from the pinned lab hosts.
- The *arr `ExternalUrl` env/doc setting did not change the forms-auth redirect;
  the proxy port-80 redirect is what does.
- BookStack 26.12 defaults to the new Lexical editor; the existing UI journey
  speaks TinyMCE, so the lab set the supported `app-editor=wysiwyg` app setting.
  The new-editor UI journey is a follow-up.
- LiteLLM 1.113.0 needed a 2 Gi memory limit (it OOM-killed at 1 Gi); the AI
  chart is updated.
- Vikunja rate-limits repeated `/api/v1/login` calls; the shared Playwright login
  helper now honours `Retry-After` on a 429.
- The console spec accepts the legitimate `"mixed"` bundled+operator catalog
  source; the SillyTavern UI spec skips unless its GPU-lab host is configured.
- The dynamic app namespaces get the provisioner's default-deny ingress policy
  re-applied (the documented `netpol` step after installing apps); the
  cross-namespace assertion then passes.
- Gitea's SSH check uses `UMKIM_THIN_GITEA_SSH_HOST` (the node/VIP that serves
  `:30222`) rather than the HTTP proxy hostname.
- `ci/enable-servarr-bootstrap.sh` now imports the bootstrap image from a file
  over `CI_ON_JUMP=1`, skips re-imports, and separates the bootstrap image
  version from the chart version.

Not part of this change: the platform components (Authelia, LLDAP, Traefik,
Helm, Kaniko, identity nginx) remained behind upstream and were a separate,
tested platform bump. **v0.3.44** is that bump: Authelia 4.39.28, LLDAP v0.6.4,
Valkey 9.2.2, nginx 1.30.9, Alpine 3.25, Helm 3.22.2, kubectl 1.37.3, Kaniko
v1.24.0, Calico 3.33.1 and Longhorn 1.13.0 (stepped one minor at a time).
Traefik stays with the version k3s v1.37.3 ships (3.7.19); moving to 3.8.x
needs a separate decision to replace k3s's packaged addon.
