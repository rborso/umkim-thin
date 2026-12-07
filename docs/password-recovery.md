# Password recovery: deployment and enablement

Status: single-node recovery is implemented and opt-in. An experimental
single-active HA deployment and graceful node-loss drill are documented in
[HA recovery](ha-password-recovery.md). It is not a generally validated HA
service. Read the security model before enabling either deployment.

Implementation: [`internal/recovery`](../internal/recovery) (state, policy,
directory), [`internal/recoveryhttp`](../internal/recoveryhttp) (public pages),
[`internal/recoverywriter`](../internal/recoverywriter) (socket-only writer),
and [`cmd/umkim-thin/recovery_cmd.go`](../cmd/umkim-thin/recovery_cmd.go).
The verification suite is [`ci/recovery-e2e.sh`](../ci/recovery-e2e.sh).

## Security model

The pinned LLDAP (0.6.3) gives a `lldap_password_manager` account write access to
**every non-admin user** — the test cluster confirmed it can reset a user outside
any group, and `svc-bind`, though it refuses `admin`. LLDAP groups do not narrow
this. The design therefore assumes:

- **The public front end holds no write credential.** It can check a password,
  read the directory, send mail, and mint tickets, but it cannot change a
  password.
- **A separate writer owns the manager credential.** It listens only on a Unix
  socket reachable by the front end, with no HTTP route and no Kubernetes API
  token. It consumes the ticket, rechecks the account against the live directory,
  and only then calls LLDAP's helper.
- **Eligibility is policy, not directory groups.** An account must have a
  *verified* recovery address, be in the operator's recovery group, and not be a
  configured admin or service identity. Changing an address un-verifies it and
  invalidates outstanding reset links.
- **A reset request needs username *and* the verified recovery address.** The
  message always goes to the stored verified address, never to the submitted
  one. All failures return the same page.
- **Residual risk.** If the writer itself is compromised, the credential can
  reset any non-admin user. Run the writer minimal, audit it, and rotate the
  credential. A hard per-account guarantee needs upstream LLDAP support or a
  different directory.

## Run the pieces

Both commands are modes of the same binary.

```bash
# Public pages: read-only directory credential, SMTP settings, no write path.
LLDAP_READ_PASSWORD='...' umkim-thin recovery-front \
  --addr 127.0.0.1:8090 \
  --base-url https://auth.example.com/recover \
  --path /recover \
  --lldap-url http://127.0.0.1:17170 \
  --lldap-user svc-recovery-read \
  --recovery-group recovery-users \
  --admin-names admin,localadmin \
  --service-names svc-bind,svc-recovery-read \
  --state /data/recovery.json \
  --smtp /run/umkim-thin-mail/smtp.json \
  --writer-socket /run/umkim-thin-recovery/writer.sock

# Writer: manager credential, socket only, no route.
LLDAP_READ_PASSWORD='...' LLDAP_WRITE_PASSWORD='...' umkim-thin recovery-writer \
  --socket /run/umkim-thin-recovery/writer.sock \
  --state /data/recovery.json \
  --lldap-url http://127.0.0.1:17170 \
  --lldap-user svc-recovery-read \
  --manager-user svc-recovery-write \
  --recovery-group recovery-users \
  --state /data/recovery.json
```

The front end and writer share `--state` through a file lock; both reload it on
every operation, so they agree without a network channel between them. Only
SHA-256 digests of link tokens are stored.

`--sink DIR` and `--allow-http` exist only for the test harness; never use them
in a deployment. In production the writer must run where
`/app/lldap_set_password` exists — i.e. an image that includes the helper, or an
in-process LLDAP integration. The `--kubectl` test bridge is not a production
design.

## Directory accounts

Create, once:

1. `svc-recovery-read` in `lldap_strict_readonly` — the front end and writer use
   it for lookups.
2. `svc-recovery-write` in `lldap_password_manager` — used only by the writer.
3. `recovery-users` — the operator-managed eligibility group.

Add ordinary users to `recovery-users`. Never add admins or service accounts;
the policy also denies them by name and by privileged group, but keep the
group correct anyway.

## What the test cluster proved

`ci/recovery-e2e.sh` on `thin-0` (repeat runs):

- Enrollment sends to the submitted address; a wrong password or an ineligible
  account sends nothing and returns the same generic page.
- The verification page does not consume the token on `GET`; the explicit
  `POST` confirms it; the link is single-use.
- A verified user resets successfully and the old password stops working; the
  reset link is single-use.
- A non-recovery-group user cannot enroll.
- A directory admin is refused **even when placed in the recovery group**.
- A reset request with the wrong email sends nothing.
- The directory admin password is unchanged.

Static checks: `go test -race ./...`, `go vet ./...`, `ci/static.sh` all pass.

## Before enabling on production

1. **Deploy the writer where the helper lives.** Package an image (or a
   sidecar) containing `lldap_set_password`, or replace the write path with an
   in-process integration. Do not ship the `kubectl` bridge.
2. **Restrict the socket.** The fsGroup/volume permissions must let the front
   end reach the writer socket and nothing else. No NetworkPolicy is needed for
   a Unix socket; there must be no TCP listener for the writer.
3. **Decide HA.** The state file needs a single shared volume with flock support
   (local/block storage, not NFS) or a write serialization layer. Today it is
   single-node; HA is unproven.
4. **Expose only the front end.** Route `/recover` under the portal host; do not
   route the writer. The portal must already be reachable by the user (public
   HTTPS or WireGuard).
5. **Send a real message.** Configure the console `umkim-thin-smtp` Secret (see
   [`account-mail.md`](account-mail.md)) and confirm one real delivery from the
   recovery front end.
6. **Protect state and logs.** Exclude the recovery state from public backups
   unless the archive is protected; it contains addresses and password-linked
   records. Backups without it force re-verification, which is the safe default.
7. **Manual fallback.** Verify LLDAP admin reset still works and document it.

## Seeing who has verified

**Console → Access → People** lists every directory account and its recovery
status (verified, unverified, none, or disabled when the chart is absent). It
reads the recovery state from the pod's internal-only status port and joins by
the directory UUID; see `docs/releases/0.3.32.md`.

## Enable, rollback, and user-facing behavior

Enable by deploying the two services and linking to them from the portal. Disable
by removing the route and stopping the services; stored enrollments can stay and
are inert. Deleting `recovery.json` forces every user to re-verify.

Users enroll at `/recover/enroll` (username, current password, email), confirm
the link, then use `/recover/reset` (username + verified email) to receive a
short-lived reset link. A reset changes the LLDAP password only; it does not
change app-local passwords (e.g. Nextcloud or Jellyfin local accounts) or the
console's emergency account, and existing app sessions may stay active.
