# Backups and restore

The console writes two kinds of backup, deliberately separate:

| Kind | Covers | Archive |
|---|---|---|
| **Data backup** | the console state, the app inventory and the selected app volumes as CSI snapshots and/or full file copies (`off`, `snapshot`, `auto`, `copy`, `both`) | `umkim-thin-<ts>.tar.gz`, plus `<archive>-data-<ns>-<pvc>.tar.gz` copies |
| **Platform backup** | the cluster itself: every Kubernetes object (including Secrets), the console and host state, and the platform volumes (LLDAP, Authelia, Traefik ACME) | `umkim-thin-<ts>-platform.tar.gz`, plus copies for the platform volumes |

A data backup cannot rebuild the cluster, and a platform backup does not contain
application data. Keep both.

## Schedule

Edit it in **Backups → Automatic backups**: enable or disable it, set the
interval, the retention and how volume data is captured (below). The console
saves it to `state/backup-schedule.json` on its PVC (a restart keeps it, and a
restore brings it back) and applies a change immediately — no restart and no
reinstall.

Automatic backups are **off by default**: the schedule editor starts unchecked,
and manual backups work without it. The installer's environment variables are
only the initial default, used until the console saves a schedule:

```env
UMKIM_THIN_BACKUP_DIR=/data/backups
UMKIM_THIN_BACKUP_KEEP=7              # archives kept; 0 keeps everything
UMKIM_THIN_BACKUP_INTERVAL=off        # off by default; "24h" enables
UMKIM_THIN_BACKUP_SNAPSHOTS=true      # create VolumeSnapshots
UMKIM_THIN_BACKUP_COMPRESSION=default # none | fastest | default | best
```

**Compression** applies to the metadata archive and the volume file copies:

| Preset | gzip level | Trade-off |
|---|---|---|
| `none` | 0 | gzip framing only; least CPU, largest files |
| `fastest` | 1 | low CPU, larger files |
| `default` | 6 | balanced |
| `best` | 9 | most CPU, smallest files |

The console's Backups form and `backup schedule --compression` set it; the
archive manifest records the preset so a restore can explain the producer.

The schedule runs inside the console process: one archive per interval, then a
prune to the configured keep. The next run is measured from the newest archive,
so a restart or a manual backup does not duplicate a run; with no archive at
all, enabling the schedule takes one promptly. There is no cron expression —
hours are the granularity; use the storage's own schedule for anything finer.

The CLI edits the same file; the console notices an external change within a
minute:

```bash
umkim-thin backup schedule                      # show
umkim-thin backup schedule --interval 12h       # enable, every 12h
umkim-thin backup schedule --interval off       # disable
umkim-thin backup schedule --keep 5 --data auto --compression fastest
```

The **Data** setting is one of:

| Mode | What it does |
|---|---|
| `off` | Metadata only: state, seed, app inventory. No volume data. |
| `snapshot` | A CSI `VolumeSnapshot` per volume; a warning when the storage cannot (NFS, local-path, no class). |
| `auto` | Snapshot where the storage supports it, **full file copy** for the rest. The default, so a schedule on local-path or plain NFS still captures the data. |
| `copy` | Always copy the volume contents into a `.tar.gz` (slow, but works on NFS and local-path). |
| `both` | Snapshot **and** full file copy of every volume. The snapshot is the fast in-place rollback; the copy is what restores a purged app. Use a shared target with room for the copies. |

## Where backups go

The console writes to one **target** at a time; pick it in **Backups → Target**
(the same setting is `backup schedule --target PATH`):

- **console** — the console PVC (`/data/backups`, `UMKIM_THIN_BACKUP_DIR`). The
  default.
- **mounted targets** — the installer mounts an NFS export under
  `/backups/<name>`: `install.sh --backup-nfs server:/absolute/path` adds `nfs`
  at `/backups/nfs`, and a re-run keeps it. The chart also accepts a `pvc` or
  `hostPath` target (`backupTargets` in the console values).
- **added targets** — **New target** creates a directory below the mounted
  `backupRoot` (`/backups`) and proves it by creating, writing, syncing and
  removing a probe file before the target is offered. The CLI equivalent is
  `umkim-thin backup targets add <name>`. A name is a lowercase DNS label; it
  cannot escape `/backups`.

For a single node the installer mounts a writable host root at `/backups`
(`/srv/umkim-thin/backups` by default). On HA the root must be shared by every
node that can run the console — NFS/Samba, or a shared RWX PVC. The chart
refuses `backupRoot.hostPath` when `ha: true`; the console also refuses to add a
target when the root is not shared. An existing `backup_nfs` is reused as the HA
root when no separate `backup_root_nfs` is configured.

The target must be writable by the console's UID (65532); the screen shows each
target's free space and refuses an unwritable one. Switching is immediate: the
archive list, retention and restores follow the selected target. Archives on
another target stay where they are — switch back to see them.

**Size** in the archive table is the whole backup: metadata archive + file
copies + the CSI driver's reported `restoreSize` for ready snapshots. The
tooltip breaks out the three parts. A snapshot implementation that does not
publish a restore size contributes no number; the Data column still shows each
file copy.

## Platform backup

**Backups → Platform backup…** (CLI: `umkim-thin backup platform`, API:
`POST /api/backups/platform`). It writes one archive with:

```text
platform/k8s-objects.yaml    every Kubernetes object as a List, sanitized for
                             re-apply (namespaces, CRDs, workloads, services,
                             ingress, configmaps, secrets, PVCs, RBAC,
                             Traefik/Helm CRs)
platform/README.txt          the rebuild checklist
state/                       the console PVC (state, secrets, per-app values)
seed/                        the host seed mounted into the console
<archive>-data-*.tar.gz      identity (LLDAP, Authelia) and Traefik ACME volumes
```

Transient objects (pods, events, endpoints, replicasets, leases) are omitted,
as are PersistentVolumes, Jobs and VolumeSnapshots: their controllers recreate
them. Server-assigned metadata, `status`, controller ownership, Service IPs and
PVC bindings are stripped so the export can be replayed. Helm release Secrets
are too large for client-side apply, so the restore uses server-side apply.

The object export is the API-level equivalent of an etcd dump; for a byte-exact
etcd snapshot use the host-side `install.sh --backup` (which also archives the
k3s datastore).

Restoring a platform archive is deliberately manual: the console restores
`state/` and `seed/` (like a data backup), but never applies the object export
or overwrites a volume. The checklist is:

1. install a fresh platform of the same version;
2. `kubectl apply --server-side --force-conflicts -f platform/k8s-objects.yaml`;
3. stop the identity stack and extract the volume copies into their PVCs;
4. `umkim-thin backup restore <archive> --apps`.

Platform archives use the same target and retention as data backups; the list
shows the kind.

## Full data copy

When the mode is `auto` (and the storage cannot snapshot) or `copy`, the console
copies each selected volume's files:

- It creates a short-lived pod in the app's namespace that mounts the PVC
  **read-only** (as root, because app data is often owned by another UID), streams
  `tar cf -` and is deleted afterwards. The console compresses the stream with
  the schedule's gzip level. The token is not mounted and the container root
  filesystem is read-only.
- The stream is written to `<archive>-data-<namespace>-<pvc>.tar.gz` next to
  the metadata archive, with a SHA-256 and size in the manifest. `backup verify`
  checks them; deleting or pruning the archive removes the copies too.
- The copy is **crash-consistent**, not application-consistent: a running
  database may write while it is copied. Stop the app for a clean copy.
- Before copying, the console measures the volume (`du`) and refuses a volume
  that would leave less than 2 GiB free on the backup filesystem. A full copy is
  a last resort, not a reason to fill the disk.

Extract a copy back into a volume with a helper pod that mounts the target PVC
read-write (stop the app first), copy the `.tar.gz` in, and `tar xzf` it at the
mount point. The console lists the copies in **Backups** (the Data column links
to each file) and never overwrites live data itself.

**Archives on the console PVC die with that PVC.** Copy them off the host
(`scp`, an NFS mount, or a backup agent), or select a mounted/added target that
lives on separate storage. On HA with Longhorn, the PVC itself is replicated;
that is redundancy, not a backup.

## Choosing what to back up

**Back up now** takes a full backup by default. Open **Choose apps and
volumes** to narrow it: tick the apps to record and the volumes to snapshot.
Ticking an app also ticks its volumes; a volume can also be selected on its own.

The selection means exactly this:

| Part | What the selection changes |
|---|---|
| App inventory | Only the selected releases are recorded in the manifest, so `restore --apps` reinstalls only those |
| Volume snapshots | Only the selected PVCs get a `VolumeSnapshot` |
| Console state | **Always archived whole.** It is small and global (invites, peers, app state); a filtered copy would restore a console that disagrees with itself |

Consequences worth knowing:

- Selecting apps but no volumes produces a metadata-only archive: fast, and
  useful before an upgrade.
- Selecting a volume the storage cannot snapshot (NFS, local-path) is a
  **warning**, not a failure: the archive is still written and names the
  volumes it does not cover. The console marks those volumes `no snapshot` and
  leaves them out of the default selection; back them up on the NFS server or
  with a VM snapshot.
- A partial archive still restores the **whole** console state. The data step
  only has snapshots for the volumes you selected.
- The nightly schedule always takes a full backup; selection is per run.

From the CLI:

```bash
umkim-thin backup scope                        # list apps and volumes
umkim-thin backup create                       # full
umkim-thin backup create --app immich --volume immich/immich-data
umkim-thin backup list                         # SCOPE: full or partial
```

The API is `GET /api/backups/scope` (the choices) and `POST /api/backups` with
`{"apps":["immich"],"volumes":["immich/immich-data"]}`. An empty body (or
`{"all":true}`) is a full backup; an explicit empty selection is rejected, so a
mistake cannot produce an archive that covers nothing.

## What one archive contains

```text
manifest.json                     schema, created, version, zone, app inventory,
                                  checksums, snapshot list, warnings, selection
state/                            the console PVC (minus backups/ and chart-mirror/)
state/invites.json                pending and redeemed invitations
state/apps-state.json             installed namespaces, route selections
state/wg-clients.json             WireGuard peers
state/identity-apps.yml           OIDC clients the console registered
state/apps/<app>-values.yaml      the exact Helm values each app was installed with
state/secrets.yml                 the generated secrets (copied to the PVC on boot)
state/identity-values.yml         identity stack values
seed/config.env                   the installer's console config (archived, not restored)
```

`chart-mirror/` is excluded: the installer re-packages it from the checkout, and
it is reproducible. App *values* are included — that is what makes a reinstall
possible.

## Restore

A restore is designed to bring an app back **whole**, not only its metadata:

1. **State and apps.** The console restores the archive's state and seed, then
   reinstalls catalog apps that are missing, at the chart version recorded in
   the manifest and using the archived `state/apps/<app>-values.yaml`. That
   keeps the app's credentials and storage choices aligned with its data. Apps
   that are already installed are left alone.
   - CLI: `--apps`
   - API: `POST /api/backups/{name}/restore` with `"apps": true` (the default;
     `"apps": false` opts out)
   - Console: **Backups → Restore** performs this automatically.
2. **Data.** Only after the app's PVCs exist, volumes are reverted:
   - a **file copy** is extracted into its PVC by a helper pod;
   - a **CSI snapshot** is restored into a temporary PVC, copied into the app's
     existing PVC, and the temporary claim is deleted. This keeps the source
     volume (and the snapshot) intact; deleting the app PVC instead would delete
     Longhorn's source volume.
   - Workloads that mount the volume are scaled to zero first and started
     afterwards. A DaemonSet, running Job or bare pod blocks the volume rather
     than writing under a live app.
   - CLI: `--data`; API: `"data": true`; Console: the data checkbox.

```bash
# in the console pod, or from the host with the same config
umkim-thin backup restore umkim-thin-20261102T030000Z.tar.gz --apps --data --confirm
```

Every restore writes a **safety archive** of the current state first, so a wrong
archive can be undone by restoring that one. For a platform archive,
`--platform` applies `platform/k8s-objects.yaml` with server-side apply. The full
rebuild sequence is in [`disaster-recovery.md`](disaster-recovery.md).

### Snapshot-only backups and purged apps

A `VolumeSnapshot` is namespaced with the app. Purging the app deletes the
snapshot object, so a **snapshot-only** backup can only be restored while the
app/PVC still exists (an in-place rollback). To restore a **purged app**, use
`copy` or `both`: the file copy is portable and survives namespace deletion.
The console reports this explicitly when a snapshot it recorded is no longer
available.

### Timeouts and storage

- A restore that reinstalls apps or copies a large volume can take many minutes.
  An external reverse proxy in front of the console must allow long reads (the
  lab proxy uses `proxy_read_timeout 1800s`). The console's own HTTP write
  timeout is 30 minutes.
- File copies need free space on the selected target; a copy refuses to leave
  less than 2 GiB. On HA the console PVC is only 2 GiB, so use a shared/NFS
  target for full copies of large app volumes.
- Copies are **crash-consistent**, not application-consistent: a running
  database may write while it is copied. Stop the app for a clean copy.

The console reads `secrets.yml` and the session key at startup; restart the
console pod after a restore that changes them (`kubectl -n umkim-thin rollout
restart deploy/umkim-thin-console`).

`seed/config.env` is archived for reference but **not** restored: the installer
owns it, and silently reverting a zone or storage class would be worse than
asking the operator to re-run the installer.

The generated secrets and identity files (`secrets.yml`, `identity-values.yml`,
`identity-apps.yml`) *are* restored — without the OIDC clients every OIDC app
fails at the issuer with a 404.

## Verify

`umkim-thin backup verify <name>` recomputes every checksum and drains the gzip
stream, so a truncated or flipped archive fails instead of restoring garbage.
The console's **Verify** action calls the same `Manager.Verify` through
`POST /api/backups/<name>/verify` and reports the checksum result without
restoring or mutating anything. A restore refuses an archive that does not
verify. `GET /api/backups` lists archives with their manifest;
`GET /api/backups/<name>/download` returns the archive.

## Retention and deletion

`KEEP` applies to archives; deleting an archive also deletes the snapshots it
recorded (best effort). The automatic schedule prunes to KEEP after a run; the
console's **Prune now** (`POST /api/backups/prune`) applies the same retention
immediately. `keep: 0` means keep everything, matching the schedule.

**Remove target** (`DELETE /api/backups/targets/{name}`) removes only an
**empty** directory below the backup root, only when it is not the selected
schedule target, and never recursively. Archives and probe files make it
refuse; the console target and path-like names are refused. This is for tidying
an added target, not for deleting archives. Snapshots are named
`ut-<timestamp>-<pvc>-<hash>`, so they are identifiable without the archive.

## Limitations

- **No remote target.** The archive directory is local. For offsite copies, sync
  `/data/backups` (or point `UMKIM_THIN_BACKUP_DIR` at an RWX class) and back up
  the snapshot storage separately.
- **Snapshots need a CSI driver that supports them.** The HA installer provides
  the standard snapshot API (`external-snapshotter` v8.7.0) and a
  `longhorn-snapshot` VolumeSnapshotClass (`parameters.type: snap`) for
  Longhorn's driver, so HA gets the data half out of the box. Only CSI-backed
  volumes can be snapshotted: PVCs on the external NFS class are skipped with a
  warning naming them — back those up on the NFS server. The single-node
  `local-path` provisioner is not a CSI driver either, so there the archive is
  metadata-only and the console says so. A cluster without a
  `VolumeSnapshotClass` still gets a valid archive.
- **No per-app restore.** A restore is console state + missing apps; restoring
  one app's data is the snapshot/PVC or extract-the-copy step above.
- **No encryption.** Archives are mode 0600 and contain secrets (`secrets.yml`,
  app values). Treat a copy like the cluster itself; encrypt it if it leaves the
  host.

## Drill

[`restore-drill.md`](restore-drill.md) is the full procedure, including the
etcd/cluster half that only the host-side `install.sh --backup` covers. Run it
once per release: a backup you have never restored is a hypothesis.
