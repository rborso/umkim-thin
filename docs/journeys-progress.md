# Journey execution tracker

Status: **0.3.41 released (2026-12-08)** — every catalog app except Servarr (manual) and WireGuard (out of scope) was installed, exercised on single and HA, and purged. Backup/restore supports full copies, snapshots and whole-app restore. Both labs run `localhost/umkim-thin:0.3.41` and are at 0 apps.

This file is the resumable record of the app-by-app journey implementation and
lab verification. The plan itself is [`docs/journeys.md`](journeys.md); this file
records what has actually been done, what is installed, what passed, and what is
next. Update it after every app and every environment change.

## Scope decisions (2026-12-08)

| Item | Decision |
|---|---|
| WireGuard journeys | Out of scope on these two clusters. Not installed; proxy-only setup is deliberate. |
| GPU paths | Out of scope on these clusters. The GPU host is separate. |
| Servarr journeys | Out of scope: the owner tests the media stack manually. |
| Paperless mail | Out of scope (no IMAP account). |
| Platform recovery / ACME force | Out of scope: no recovery image/state; ACME stays read-only. |
| Public Gitea SSH | In scope via OpenWrt TCP forwards to the Traefik `gitssh` NodePort. |
| NFS on single | **Done** (see below); media class is now `umkim-thin-nfs` / RWX. |
| Backup lifecycle | Every app: data backup → purge → restore → P0 retest → delete archive. |
| Gating | P0 is the gating set; P1/P2 informational/nightly until the app is stable. |
| Git | No commit, no push. Work stays in the tree. |

## Environment baseline

| | Single | HA |
|---|---|---|
| Node(s) | `dev-thin-single` 172.16.10.101 | `dev-thin-ha1` .112, `dev-thin-ha3` .114, `dev-thin-ha4` .115 |
| Zone | `single.otthol.hu` | `ha.otthol.hu` |
| Console | `https://console.single.otthol.hu` | `https://console.ha.otthol.hu` |
| Config class | `local-path` | `longhorn-rwo` |
| Media class | `umkim-thin-nfs` (RWX, `Retain`, expansion on) | `longhorn-rwx` (RWX) |
| Apps installed | 0 | 0 |
| External proxy | `172.16.10.100:30443` (HTTPS), `:30080` (HTTP) | same |

### NFS on single (done 2026-12-08)

- `nfs-utils` present; `/srv/nfs/umkim-thin` exported to `172.16.10.0/24` and
  `10.244.0.0/16` (`rw,sync,no_subtree_check,no_root_squash`), `nfs-server`
  enabled and running.
- `nfs-subdir-external-provisioner` installed via Helm in namespace
  `nfs-provisioner`; StorageClass `umkim-thin-nfs`, provisioner
  `cluster.local/nfs-provisioner-nfs-subdir-external-provisioner`, RWX,
  `Retain`, `allowVolumeExpansion=true`.
- Verified with a 1 Gi PVC mounted by two pods: writer wrote `nfs-works`, the
  file was present on the export and readable; the test namespace/PV was
  removed.
- The console ConfigMap `umkim-thin-config` now has
  `UMKIM_THIN_STORAGE_MEDIA_CLASS=umkim-thin-nfs` and
  `UMKIM_THIN_STORAGE_MEDIA_ACCESS_MODE=ReadWriteMany`; the console rolled and
  `/api/settings/network` reports `mediaClass=umkim-thin-nfs`.
- Note: `deploy/provision-single.env` is stale (it targets `192.168.1.151`, not
  this lab) and was not used. Do not run it against the current lab until it is
  corrected.

### SSH forwards (needed from OpenWrt)

Traefik publishes `gitssh` as **NodePort 30222**; there is no host listener on
2222. Single `172.16.10.101:30222` is open. On HA the VIP is the target:
`172.16.10.90:30222` is open after Traefik's Service was switched to
`externalTrafficPolicy: Cluster` and the node IPs were added to its
`forwardedHeaders.trustedIPs` (otherwise the proxy path returns 400 because
NodePort traffic is SNATed to a node). The policy is set in the k3s
`HelmChartConfig` so a re-render keeps it.

| Public (WAN) | → Internal target | Cluster |
|---|---|---|
| TCP **2122** | `172.16.10.101:30222` | single |
| TCP **2222** | `172.16.10.90:30222` (VIP) | HA |

After these are live, Gitea tests use `UMKIM_THIN_GITEA_SSH_PORT=2122` (single)
and `2222` (HA). The chart advertises 2222 in clone URLs; on single that is
cosmetic only (tests connect with the explicit port). If the UI must show the
right port, set `gitea.ssh.advertisedPort=2122` for the single release.

### Proxy TLS for app hostnames (done 2026-12-08)

The lab proxy originally served only the platform hostnames, so app hosts could
not complete TLS. It now covers every app host with real certificates:

- `umkim-single` and `umkim-ha` were expanded (certbot webroot) to the platform
  hosts plus all app hosts: actual, mealie, homebox, sparkyfitness, vaultwarden,
  vikunja, bookstack, gitea, nextcloud, collabora, paperless, immich, chat,
  servarr, jellyfin, sonarr, radarr, prowlarr, qbittorrent.
- The nginx HTTP block serves ACME for all of them; the HTTPS blocks include
  them for both zones.
- nginx now also listens on **443** (in addition to 30443) so cluster pods can
  reach the real certificate and Authelia's discovery without pinning to
  Traefik's self-signed default certificate. This is what fixed Actual's OIDC
  "self-signed certificate" error.
- Backups: `/etc/nginx/nginx.conf.bak-20261208-120700` and
  `/etc/letsencrypt.bak-20261208-120700` on 172.16.10.100.
- `local/dev-thin-nginx.conf` is refreshed from the live proxy config.

**Important for OIDC apps**: the charts' `hostAliases` point at Traefik's
Service IP, which serves the self-signed default cert in external-proxy mode.
Any app that must fetch the issuer's discovery document needs its `auth.<zone>`
alias pointed at `172.16.10.100` (the proxy, now on 443), or the platform must
distribute the proper CA. Actual was patched lab-only; this should become a
platform/chart fix rather than a per-app patch.

## Per-app procedure (both clusters, one app at a time)

For each app:

1. Install on **single** through the console; wait for the install job; record
   the version and storage classes.
2. Run the app's P0 journeys on single; fix until green or explicitly skipped
   with a reason.
3. Data backup (`/api/backups` with the app's volumes) → purge the app →
   restore the backup → rerun the P0 journey → delete the backup archive.
4. Purge and verify the namespace/PVCs/secrets are gone.
5. Repeat 1–4 on **HA** (Longhorn RWO/RWX; backup uses snapshots).
6. Update the tracker and `docs/journeys.md` if the implemented set changed.
7. Final state: 0 apps on both; no `ci-*` resources; no leftover backups.

### Backups

- Use the console data backup with `auto` data mode: file copy on single
  (local-path/NFS), VolumeSnapshot on HA.
- Keep one archive at a time (`keep=1` for the run); delete after the retest.
- Before a backup, record `df -h`; abort if free space drops below 15%.
- Restore rolls the console/Authelia; retry transient 500s.

## App tracker

Status legend: `todo` / `installed` / `tests-written` / `green-single` /
`green-ha` / `backup-restore-single` / `backup-restore-ha` / `done`.

| App | Status | Spec | Notes |
|---|---|---|---|
| **Actual Budget** | **done (both clusters)** | `journeys/actualbudget.spec.ts` | 6 tests green on single and HA: login/token, budget lifecycle, account sync (upload/re-download/balance), categories/budget month, schedules/payees, UI budget list, export/import. Backup→purge→reinstall→restore→retest passed on both; archives removed. |
| Mealie | tests green both; purged | `journeys/mealie.spec.ts` | 3 API journeys + tenant SSO green on both. Backup drill deferred. Directory `admin` collides with Mealie's local admin; use a fresh tenant. |
| **HomeBox** | **tests green both; installed** | `journeys/homebox.spec.ts` | 2 API journeys (inventory create/search/photo/export, item move/quantity) + tenant SSO green on single and HA. Backup drill deferred. |
| **SparkyFitness** | **done (tests both); purged** | `journeys/sparkyfitness.spec.ts` | 8 tests green on single and HA: route/auth contract, food diary, measurements, dashboard, cookie-less API key. Tenant SSO now requires a real session. Backup drill deferred. |
| **Vaultwarden** | **done (tests both); purged** | `journeys/vaultwarden.spec.ts` | Baseline SSO/master-password/note journey green on both, then the same journey with a fresh invited tenant on both. Backup drill deferred. |
| **Vikunja** | **done (tests both); purged** | `journeys/vikunja*.spec.ts` | API, browser first-use and tenant SSO green on both in parallel. UI test still works through the page's API, not DOM clicks (known weakness). |
| **BookStack** | **done (tests both); purged** | `journeys/bookstack*.spec.ts` | Browser book/page/edit journey, form book create, tenant book create green on both in parallel. |
| **Gitea** | **done (tests both); purged** | `journeys/gitea*.spec.ts` | Directory LDAP, tenant repo, API repo/PR/merge/archive + release, and SSH clone/push green on both. SSH used public ports 2122 (single) / VIP 2222 (HA). |
| **Nextcloud** | **done (tests both); purged** | `journeys/nextcloud.spec.ts` | 7 client-protocol journeys + tenant write green on both: status/caps, 5 MiB chunks, ETag conflict, trash restore, password public link/assets, CalDAV, Collabora discovery. Data on NFS (single) / Longhorn RWX (HA). |
| **Paperless** | **done (tests both); purged** | `journeys/paperless.spec.ts` | Text-PDF consume, **real image-only OCR**, metadata/tags/correspondents and tenant SSO green on both. Data on NFS (single) / Longhorn RWX (HA). |
| **Immich** | **done (tests both); purged** | `journeys/immich.spec.ts` | Photo upload/thumbnail/original, album + public link + assets, API key (with portal session), and tenant album list with a fresh user green on both. ML off. **Gap:** the API key is not tested cookie-less; Immich's publicPaths are share-specific. |
| **AI** | **done (tests both); purged** | `journeys/ai.spec.ts` + `ai.spec.ts` | 6 tests green on both: model list, completion, tenant answer, per-user key lifecycle, cookie-less bearer client, UI-journey answer. CPU only. |
| Platform | todo | `journeys/platform.spec.ts` | MFA/SMTP/backup/lifecycle. |
| Cross-app | todo | Mealie → Sparky | Needs both installed at once. |
| Servarr | out of scope | — | Manually tested by the owner. |
| WireGuard | out of scope | — | Not installed. |

## First app: Actual Budget

**Install**: namespace `actualbudget` on **both** clusters; PVC
`actualbudget-data` 5 Gi (`local-path` on single, `longhorn-rwo` on HA);
chart 0.1.3 / app 26.11.0; install jobs done 2026-12-08 12:00 UTC (single) and
12:43 UTC (HA). The same `hostAliases → 172.16.10.100` and
`ACTUAL_OPENID_ENFORCE=true` patches were applied on both.

**Baseline**: the existing `journeys/actualbudget.spec.ts` sync journey now
passes first-attempt on both clusters (single 20.4 s, HA 19.2 s). The earlier
single failure was environmental (OIDC rollout/Actual login rate limit), not a
logic bug. Token capture still needs a cleaner wait before more tests are added.

**Lab-only fixes applied (not in the chart/catalog):**

- Deployment `hostAliases` for `actual.single.otthol.hu` and
  `auth.single.otthol.hu` point at `172.16.10.100` (the proxy) instead of
  Traefik's Service IP. This fixed `self-signed certificate` during OIDC
  discovery; the server then logged `OpenID configured!`.
- `ACTUAL_OPENID_ENFORCE=true` (catalog default is `false`). With the default,
  a fresh install lands on the server-password welcome page and OIDC is not
  offered until a password is set.
- A test-only server password was set during the welcome-page probe. Its value
  is deliberately not recorded here. OIDC is enforced, so password login is not
  used; it disappears when the PVC is purged.
- Actual rate-limits repeated login attempts (`Too many requests`); restarting
  the Deployment clears it. Tests must not hammer the login page.
- During OIDC debugging an env dump printed the Actual OIDC client secret to the
  session log (lab secret, not the repo). Rotate the `actualbudget` Authelia
  client secret when convenient; it is not needed for the tests.

**Result (2026-12-08): complete on both clusters.**

- `journeys/actualbudget.spec.ts` now holds all tests with **one** browser login
  per suite (splitting specs caused Actual's login rate limit). 6 passed on
  single and 6 on HA:
  login/token + portal cookie, budget lifecycle, account sync
  (upload/re-download/balance), categories/month budget, schedules/payees, UI
  budget list, export/import.
- Backup drill on both: marker budget created, data backup, purge, reinstall,
  restore data, marker found, full suite green, archives deleted.
- **Important HA finding**: the console restores only **file copies**. A
  snapshot-only backup (`dataMode=auto` on Longhorn) cannot be restored through
  `/api/backups/{name}/restore`; the drill must use `dataMode=copy` (or restore
  the Longhorn snapshot manually). The HA copy backup was written to the
  `replacement-drill` NFS target because the console PVC (2 Gi) cannot hold a
  5 Gi volume copy. The target was switched back to `/data/backups`; the two
  pre-existing platform archives on `replacement-drill` were left alone.
- Actual rate-limits repeated logins (`Too many requests`); restart the
  deployment before a suite run. One login per suite is deliberate.

## Backup/restore hardening (2026-12-08)

Implemented and verified:

- **`both` data mode** (`off`, `snapshot`, `auto`, `copy`, `both`): snapshots and
  full file copies of every volume. The snapshot is the fast in-place rollback;
  the copy is the portable disaster-recovery half.
- **Snapshot restore**: creates a temporary PVC from the snapshot, copies it into
  the app's existing PVC with a helper pod, then deletes the temporary claim.
  This preserves the source volume and snapshot (deleting the app PVC on
  Longhorn also deletes the source volume). Workloads are stopped and restarted.
  The helper pod also satisfies `WaitForFirstConsumer` binding.
- **Whole-app restore**: the API restore now defaults `apps: true`; missing
  releases are reinstalled from the archive's **`state/apps/<app>-values.yaml`**
  (chart version and generated credentials included) before data is restored.
  The CLI reordered `--apps` before `--data` and does the same.
- **UI/docs**: `both` option, restore semantics, and archived-values reinstall
  documented in `docs/backup.md` and `docs/console.md`; CLI usage updated.
- **Snapshot-only after purge**: a `VolumeSnapshot` is namespaced and dies with
  the app namespace. A snapshot-only backup can restore in place; a purged app
  needs `both` or `copy`. The restore reports this clearly.

Lab verification (console image `localhost/umkim-thin:dev`, latest build):

- **single, full copy**: backup → purge → one API restore → reinstalled
  `actualbudget` from archived values → file copy restored → marker found.
- **HA, snapshot**: snapshot-only backup → in-place restore → temporary PVC copy
  → marker found (source volume/snapshot preserved).
- **HA, both**: snapshot+copy backup → purge → API restore → reinstalled app +
  file-copy restore → marker found.
- Failures found and fixed along the way: snapshot namespace loss on purge,
  `WaitForFirstConsumer` deadlock, Longhorn source-volume deletion on PVC
  delete, nginx 5-minute 504 on multi-minute restores (lab now 1800s; production
  proxies need the same allowance).
- Test/debug residue (`z-actual-marker.spec.ts`, archives) removed; labs at 0
  apps; host pins/forwarder restored.
- Released as **v0.3.41** (commits `c6bd7a5`, `bfc07f4`, `51413fa`, `53e0604`); both labs were upgraded to the release image and report `umkim-thin 0.3.41`.

## Test harness notes

- Browser tests from the runner need **every app host** pinned to `127.0.0.1`
  and a TCP forwarder `443 → 172.16.10.100:30443` (no hairpin NAT); restore
  `/etc/hosts` afterwards. A missing pin sends the browser down the public
  OpenWrt path, where Authelia rejects RFC1918→public with
  "Rejected request from RFC1918 IP to public server address". That was a pin
  gap, not an Authelia policy bug; the policy config was restored unchanged.
- Use the per-target envs:
  single: `UMKIM_THIN_ZONE=single.otthol.hu`; HA: `ha.otthol.hu`.
  App hosts: `actual.<zone>`, `mealie.<zone>`, `homebox.<zone>`, etc.
- Portal/console admin: `admin`; passwords in each node's
  `/etc/umkim-thin/secrets.yml`. Never write secrets into this file.
- `UMKIM_THIN_APPS` must contain the installed app entries; the `ci/apps.json`
  manifest is the source.
- App admins/API keys come from the chart Secrets; export them per target, do
  not hardcode.
- Cleanup contract: every test leaves no `ci-*` repo/album/recipe/budget/etc.

## Log

| Date | What |
|---|---|
| 2026-12-08 | NFS on single implemented and verified (RWX two-pod write/read); console media class switched to `umkim-thin-nfs`. |
| 2026-12-08 | SSH forwards mapped: WAN 2122 → .101:30222 (single), WAN 2222 → .115:30222 (HA). Waiting on OpenWrt. |
| 2026-12-08 | Scope fixed: Servarr manual; WireGuard/GPU/Paperless mail/recovery/ACME-force out. |
| 2026-12-08 | First app chosen: Actual Budget. |
| 2026-12-08 | Proxy certs expanded to every app host for single and HA; nginx listens on 443 for cluster-internal OIDC discovery; config/certs backed up. |
| 2026-12-08 | Actual Budget installed on single (0.1.3 / 26.11.0, `actualbudget-data` on local-path). |
| 2026-12-08 | Actual OIDC fixed lab-only: hostAliases → proxy `172.16.10.100`, `ACTUAL_OPENID_ENFORCE=true`; server logs `OpenID configured!`. |
| 2026-12-08 | Actual Budget installed on HA (0.1.3 / 26.11.0, `actualbudget-data` on longhorn-rwo). Same OIDC lab-only patches applied. |
| 2026-12-08 | Actual baseline green on both: single 20.4 s, HA 19.2 s, first attempt. |
| 2026-12-08 | HA Traefik switched to `externalTrafficPolicy: Cluster` and node IPs trusted, so the VIP `:30222` SSH forward works; app proxy path still 302/200. |

## Next actions

1. Run the per-app backup drills with the new code (Actual is verified; use
   `both`/`copy` for whole-app restores and snapshot-only for in-place rollback).
   Mealie/HomeBox/Sparky/Vaultwarden/Vikunja/BookStack/Gitea/Nextcloud/
   Paperless/Immich/AI remain.
2. Clean the two `ui-vikunja-*` accounts per directory (console only deletes
   `ci-*`).
3. Close the gaps: cookie-less Immich API key, Vikunja UI DOM assertions,
   AI/Sparky/Nextcloud/Paperless browser UI, Vaultwarden organizations/TOTP/
   import-export, Mealie shopping list/UI, HomeBox labels/import, Sparky
   workouts, Paperless permissions/workflows, Immich ML.
4. Decide which new checks become catalog `checks`/gating versus informational.
3. Run the deferred backup drills (Mealie, HomeBox, and the rest) as a separate
   nightly pass; Actual is the completed reference drill.
2. Continue app-by-app: HomeBox, SparkyFitness, Vaultwarden, Vikunja, BookStack,
   Gitea, Nextcloud, Paperless, Immich, AI.
3. For every app, use the same drill: tests → file-copy backup → purge →
   reinstall → restore → retest → delete archives.
4. Fix the OIDC hostAlias/proxy issue at the platform/chart level instead of
   patching each app.

The runner currently has `/etc/hosts` pinned for
`actual.single.otthol.hu`/`auth.single.otthol.hu`/`console.single.otthol.hu` to
127.0.0.1 and a local 443→`172.16.10.100:30443` forwarder. Restore `/etc/hosts`
and stop the forwarder when the app batch is finished.
