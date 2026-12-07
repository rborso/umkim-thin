# Optional email and verified password recovery

Status: **partially implemented**. [The operator-only SMTP check](account-mail.md),
console Email tab, and explicit disablement of native Authelia and bundled
LLDAP email resets are in place. Enrollment and self-service password reset
are not available. This plan does not add mailbox hosting, webmail, automatic
invite delivery, or email recovery for administrators.

The local source now includes an isolated recovery-address and challenge state
machine in `internal/recovery`. It is not connected to a user interface,
directory, mail delivery, or a public route and is not deployed. The caller
must enforce the account and privilege checks below. Its tests are not a
substitute for the live compatibility and security gates.

The same package contains a read-only LLDAP lookup adapter with HTTP fixture
tests. It is not yet wired to a service and has not been verified against the
pinned LLDAP image. LLDAP derives UUIDs from the username and creation time;
the delete/recreate uniqueness assumption still needs a real-image test.

Compatibility findings so far:

- The pinned Authelia 4.38.19 image accepts the rendered default-off
  configuration. Its router registers native reset handlers only when
  `disable` is false **and** `custom_url` is empty. Delegated mode still needs
  a live regression test.
- The pinned LLDAP image is v0.6.3 at revision
  `48a0a8d961f32bd8e3263b202053ce49a6c94781`. Its source exposes the user UUID
  via GraphQL and gives password managers read access to all accounts and
  password-write access to non-admin accounts, not just approved recovery
  accounts. The bundled chart disables its native email reset explicitly.
  Prove UUID replacement and permission boundaries with the actual image
  before using these primitives. External directories need their own policy.

## What users and operators see

The feature has three independent steps:

1. **Configure email delivery.** An operator selects any compatible SMTP service
   (Gmail, Zoho, an existing domain provider, or a local relay), mounts a
   dedicated sending credential, and sends a test message to an operator-chosen
   address. Configuring SMTP never enables recovery.
2. **Verify a recovery address.** A signed-in user opens **Account → Recovery
   email**, confirms their current password, and enters an address they can
   access independently of umkim-thin. They follow a verification link and
   explicitly confirm it. Enrollment can be enabled before reset, so users can
   verify their addresses while all resets still go through an operator.
3. **Enable password recovery.** An operator explicitly enables it after
   testing mail and the manual fallback. The portal offers **Forgot password?**
   to request a reset with username and verified email. The reset email goes only to the previously
   verified address. It changes the LLDAP password, not separate app passwords,
   the console's emergency credential, or MFA enrollment.

| Account status | Meaning | If the user forgets their password |
|---|---|---|
| No recovery email | Nothing explicitly enrolled; an existing profile email doesn't count | Manual reset |
| Unverified | An address was submitted but not confirmed | Manual reset |
| Verified | The user proved control of the current recovery address | Email reset if recovery is enabled and policy permits it |
| Recovery unavailable | Administrator, emergency account, service account, or other excluded user | Documented manual path only |

These are **recovery statuses**, not account types. No email is required to
accept an invitation, sign in, or use applications. Changing or removing an
address immediately disables recovery and invalidates outstanding reset links
for that account. A replacement must be verified before it can receive resets.

## Implementation decisions

### 1. Keep profile and recovery addresses separate

[`internal/identity/identity.go`](../internal/identity/identity.go) currently
takes an invitee's address, falls back to the invite address, and synthesizes
`username@zone` if neither exists. The result is stored in LLDAP. Authelia maps
LLDAP's `mail` attribute, and apps may use it via LDAP or OIDC. Neither a real-
looking value nor a user-entered address proves mailbox ownership.

Leave that profile field untouched. Store the authoritative recovery address
and its verification state in a separate, service-owned store. Do not copy
addresses from existing accounts or invites into that store automatically.
If the UI offers to reuse a profile address, the user must explicitly select
it, re-authenticate, and verify it like any other address. An edit through the
LLDAP UI or an OIDC profile sync must not change the recovery recipient.

Key records by the directory's stable account identifier, **not username or
email**. In the initial spike, prove that the pinned LLDAP image exposes an
identifier that changes when a username is deleted and recreated. Block release
if this property can't be established or provided safely. Use one recovery
address per account; don't impose cross-account uniqueness on recovery addresses
in v1. A shared inbox can recover every enrolled account that points to it; warn
users against enrolling one.

### 2. Make umkim-thin enforce recovery eligibility

The current [identity chart](../charts/identity/templates/_helpers.tpl) uses
Authelia's filesystem notifier. Do **not** make Authelia's native reset send to
the raw LDAP `mail` value. Instead, put enrollment and reset in a small
`account-recovery` service, built as a separate mode of the Go binary but
deployed separately from the admin console. Authelia remains the login portal.

- Off: explicitly disable native reset with
  `authentication_backend.password_reset.disable: true` and no `custom_url`.
- On: use the pinned Authelia version's `authentication_backend.password_reset.custom_url`
  to delegate to the recovery page. The 4.38.19 validator clears `disable` when
  a valid custom URL is configured; don't rely on both settings together.
  Prove with the pinned image that both native reset steps are unavailable in
  delegated mode, not merely hidden in the UI. If this fails, keep native
  reset disabled and link to recovery independently.
- Check current eligibility on enrollment, reset request, **and** immediately
  before password mutation. Require explicit membership in a dedicated,
  operator-managed recovery group. Exclude the configured directory admin,
  LLDAP admin and password-manager groups, the console emergency account, and
  service identities. Exclusions override membership; lookup errors deny.
  Operators must revoke eligibility before granting any additional privileged
  app roles that are not represented in the directory.
- Give the service no Kubernetes API token, `pods/exec`, broad Secret access,
  or directory-admin credential. Use the narrowest LLDAP password-management
  identity that the pinned release supports. Prove it cannot reset a directory
  administrator or change groups/account attributes. Treat its ability to
  change ordinary passwords as privileged access; document any rights LLDAP
  cannot narrow further. Do not reuse the console's admin/`kubectl exec` invite
  path. If a safe integration cannot be demonstrated, do not ship email reset.
- Independently verify whether the LLDAP UI or another platform component
  provides a competing reset path. Where a bundled component can mutate the
  same directory password through unverified mail, disable that path as well.

### 3. Separate delivery, enrollment, and reset configuration

Proposed install-time values (names are illustrative):

```yaml
accountRecovery:
  enrollmentEnabled: false
  resetEnabled: false
  publicBaseURL: https://auth.example.com
  smtp:
    enabled: false
    address: submission://smtp.gmail.com:587
    from: notifications@example.net
    existingSecret:
      name: account-recovery-smtp
      usernameKey: username
      passwordKey: password
```

Default all three switches off; reset requires enrollment and SMTP, and
enrollment requires SMTP. Validate the public HTTPS origin, sender, transport,
and Secret reference at rollout. Never derive links from the request's `Host`
or forwarding headers. Keep credential values out of Helm values and release
metadata, ConfigMaps, support exports, logs, status APIs and command arguments.
Mount only the named keys as read-only files. Document credential rotation
and what operators must reprovision after a rebuild.

Implement a small SMTP interface with a fake for tests. Support authenticated
STARTTLS on submission (normally 587) and implicit TLS (normally 465), with
certificate and hostname validation and no downgrade to plaintext. Bound
connections and sends. Accept a single address for From/To; reject header
injection and malformed values. Use plain-text templates with no third-party
images. Gmail app passwords and Zoho are examples, not special code paths.
Do not require direct-send port 25, new MX records, or a static home IP.

Start with a documented, operator-only test-send command plus a read-only
status summary (disabled, configured, or misconfigured; last test outcome).
Run the test send in the same workload configuration and network path as real
delivery. If adding a console button, use a separate authenticated management
interface and restrict the test destination to an operator-configured address.
Never expose a public test-send endpoint or allow a reset request to choose a
recipient. Distinguish SMTP acceptance from confirmed inbox delivery.

## Flows and storage

### Enrollment

Use the existing portal identity via a dedicated Authelia OIDC client for the
account screen. Validate issuer, audience, state, nonce, redirect URI and PKCE;
don't accept `Remote-User` as proof on these write endpoints. For address
changes, require a fresh credential check for the same directory identity;
an existing session alone is insufficient. Rate-limit that check. Where
fresh MFA can be verified reliably, require it for MFA-enabled accounts; otherwise
document the limitation and don't claim MFA was rechecked.

Atomically replace the previous verification state with `unverified` and advance
the record's generation when an address is changed or removed. Bind a
verification challenge to the account identifier, candidate address and
generation. `GET` only renders the verification screen; a deliberate `POST`
consumes the challenge. Require the authenticated account to match the
challenge, prompting sign-in first if needed. Resends use the same throttling
controls as new enrollments. Notify the old verified address of replacement or
removal on a best-effort basis, without including the new address or a token.

### Password reset

1. Public request accepts a username and recovery email. Both must match the
   same eligible account; the saved verified address, not the submitted value,
   is the only destination. Return the same status/body for
   known, unknown, unverified, blocked and rate-limited accounts; do not reveal
   a masked destination. Use a bounded background queue so SMTP or directory
   timing isn't observable from the response. Apply per-source, per-account and
   global budgets with bounded memory. Recovery throttling must not lock a user
   out of normal login. Trust forwarded client IPs only from configured proxies.
2. Resolve the current account and recheck policy before loading the verified
   address. Send only to that address. Keep a challenge valid for a short window
   (initial value: **20 minutes**; **24 hours** for address verification).
   Suppress repeat requests while a recent link is usable, so repeated requests
   cannot continuously invalidate a legitimate user's link.
3. Render the reset form on `GET`; mail scanners and link previews must not
   consume the token. Submit the new password and confirmation on `POST`.
   Check challenge purpose, expiry, generation, account identity and fresh
   privileges; atomically consume the challenge before the directory write,
   so concurrent submissions cannot both win. If the directory write fails or
   its outcome is uncertain, don't retry automatically or re-enable the token.
   Offer a fresh request and the manual fallback.
4. On success, invalidate remaining challenges for that account, send a
   token-free notification, and direct the user to sign in again. Test what
   Authelia and each supported app do with existing sessions and refresh
   tokens. Revoke sessions where a supported per-user mechanism exists;
   document what remains active instead of promising universal logout.

### Persistence, browser and logging safeguards

- Durable records contain account ID, pending or verified address, generation,
  and timestamps. Use a transactional single-writer store on a supported PVC
  (for example SQLite on local/block storage with one replica and `Recreate`
  rollouts). Validate HA rescheduling against Longhorn; don't assume that
  SQLite on a shared NFS mount has safe locking. No feature state is required
  for ordinary authentication.
- Generate opaque tokens with at least 256 bits of randomness; hold only token
  digests and associated challenge metadata in server state. Keep challenges
  ephemeral in v1, so a restart invalidates links and none can be revived from
  a backup. A send necessarily has the raw token briefly in memory.
  Document that rolling the service or rotating credentials may require a new
  link. Make supported restores disable recovery and clear verification state
  before bringing the routes back; require re-verification before reenabling.
  Don't replay backup configuration that reopens the reset route. Document
  the same steps for a manual cluster restore outside the supported tooling.
- Keep link tokens out of proxy logs, response headers, analytics and referrers.
  Prefer a URL fragment read by the first-party page, immediately clear it from
  the address bar, and submit it in a `POST` body. Keep it server-side across an
  OIDC sign-in using an ephemeral, session-bound flow; never include it in the
  OIDC redirect URI. Verify that common mail-client link rewriting preserves
  the flow. Use `Cache-Control: no-store`, `Referrer-Policy: no-referrer`, a
  restrictive CSP, secure cookies and CSRF/origin checks.
- Audit settings changes and recovery outcomes with timestamps and internal
  account references when necessary. Don't log passwords, tokens, full
  recipient addresses, request bodies, or unfiltered SMTP/directory errors.
  Keep the service non-root, with read-only root filesystem except its state
  mount, and narrow ingress/egress to the proxy, DNS, approved directory/issuer
  paths and configured SMTP route as supported by the deployment.

## Delivery milestones

1. **Compatibility spike and threat review.** Prove the Authelia delegation,
   stable LLDAP account identity, service credential boundaries, account
   re-authentication, and manual admin recovery. Record session revocation
   behavior. Do not expose a production reset endpoint from this milestone.
2. **Generic SMTP only.** Add transport, Secret handling, test-send tooling, TLS
   and rate-limit tests, and an operator setup guide. Recovery remains off.
3. **Verified-address enrollment.** Ship the authenticated account screen,
   persistent recovery records, verification, change notifications and
   privacy-safe status. Add a link from the Home launcher. No user list or
   ability for an operator to mark an unverified address as verified is needed
   in v1.
4. **Opt-in reset.** Add the dedicated routes and eligibility policy, and wire
   the portal link. Carry chart settings through `install.sh`, the Ansible
   identity role, and console-owned identity overlay reconciliation. Test that
   app install/upgrade, theme changes and platform upgrades neither drop the
   setting nor accidentally enable native reset. Keep the public routes limited
   to the recovery service; never proxy the admin console through them.
5. **Pilot, backup/restore and docs.** Document SMTP providers, split LAN/VPN
   reachability, operator enable/disable, manual recovery, and recovery after
   backup restore. Exercise the pilot on single-node and HA before calling
   both supported. Rollback hides the portal link, blocks reset routes and
   revokes pending challenges; leave the stored enrollment data intact unless
   the operator deliberately purges it.

## Release acceptance

- **Static/unit:** Add render tests to `ci/static.sh` for default-off behavior,
  invalid flag combinations, native reset disabled/delegated, a named Secret
  mount without credential values, and no service account token or console
  RBAC. Unit- and race-test generation changes, token purpose/expiry/replay,
  concurrent consume, directory and mail failures, CSRF, and policy checks.
- **Lab:** Use a local test SMTP sink for automated tests; no external mail
  account is required in the gate. A regular user verifies their address,
  requests reset, opens a single-use link, and signs into an LDAP/OIDC-backed
  app with the new password. Confirm the old password fails. Verify no mail
  or password change for an administrator, emergency identity, service account,
  unverified or placeholder account, deleted/recreated user, or a user promoted
  or removed from the recovery group after a link was issued.
- **Operational:** Verify failure and recovery with a wrong SMTP credential,
  a rejected TLS certificate, a restart, app and platform upgrades, and a
  restore from an earlier backup. Do a manual delivery check through at least
  one real SMTP provider. Verify the reset link from the intended client path
  (public HTTPS or WireGuard), and prove an admin can recover without SMTP,
  Authelia or the recovery service, following the host-side runbook.
