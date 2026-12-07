# identity

LLDAP directory + Authelia forward-auth, OIDC and invitations for the apps in
the cluster.

- LLDAP (LDAP directory) is deployed as its own container.
- Authelia provides the portal, forward-auth middleware, OIDC provider and
  session/regulation policy.
- Valkey stores Authelia sessions, so an Authelia restart for an app's OIDC or
  public-path change does not sign every portal user out.
- nginx serves the public invitation page and proxies redemption to the console.

## License

The **chart source** is Apache-2.0, part of umkim-thin.

The deployed components keep their upstream licenses:

| Component | License |
|---|---|
| LLDAP | GPL-3.0 |
| Authelia | Apache-2.0 |
| Valkey | BSD-3-Clause |
| nginx | BSD-2-Clause |

The chart renders Kubernetes objects; it does not vendor or relicense LLDAP,
Authelia, Valkey or nginx. See [`../../docs/licenses.md`](../../docs/licenses.md) and
[`../../NOTICE`](../../NOTICE).

## Values

The chart refuses to render without `lldap.baseDN`, `lldap.adminPassword`,
`lldap.jwtSecret`, an Authelia portal host and the console endpoint used for
invite redemption. The installer renders those values from the cluster's site
variables; do not hand-write secrets into a values file in Git.

`authelia.theme` is `dark` by default; the supported values are `dark`,
`light`, `grey` and `auto`. The console stores its choice in the separate
`identity-settings.yml` and passes it as the last values layer, so it does not
touch the installer-owned `identity-values.yml`.

### Optional TOTP MFA

`authelia.mfa.mode` is `off` by default (`off`, `optional` or `required`) and
`authelia.mfa.requiredGroup` is `mfa-required`.

- `off` renders no `totp:` block and no second-factor rule.
- `optional` renders `totp:` and adds a `two_factor` rule for the
  `mfa-required` group before every protected rule. For a host that is
  restricted to tenant groups, the rule is emitted once per tenant with an
  **AND** subject (`[[group:mfa-required, group:<tenant>]]`); a flat subject
  list is OR and would let any MFA user past the tenant allowlist.
- `required` uses `two_factor` on every protected route and on all OIDC
  clients. `bypass` public paths (share links, native API endpoints) stay
  unchanged.

TOTP secrets are encrypted with `authelia.storageEncryptionKey`. Keep that key
across backup/restore and rotation, or enrolled devices cannot be verified.
Enabling enforcement does not revoke already-issued one-factor sessions; they
remain until they expire.

The optional mode's per-user switch is directory membership. Authelia offers
enrolment at `https://<portal>/settings/two-factor-authentication`; it cannot
write an LDAP group, so the console adds enrolled users to `mfa-required` (and
offers an explicit opt-in and an admin reset). The console also records a
deliberate opt-out in `mfa-excluded`, which the chart ignores; it exists so a
background reconcile does not re-add someone an administrator opted out. Native
clients that go straight to `/api/oidc/authorization` still complete at
`one_factor`; per-client `two_factor` would apply to every user of that client,
not only the group.
