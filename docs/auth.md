# Authentication: portal, OIDC, LDAP, and Gitea SSH

## Layers

| Layer | What it does |
|---|---|
| **Authelia portal** | The SSO session and the OIDC provider (`https://auth.<zone>`); login pages are dark by default and the theme is changed in **Access → Login page appearance** |
| **Forward-auth** | Traefik asks Authelia before proxying. It gates a route but does **not** pass an identity to the app |
| **App identity** | The app's own session: OIDC, LDAP, or local |

Forward-auth alone never removes an app's login; the app must support OIDC or
trust a proxy identity header.

## Optional TOTP MFA

MFA belongs to the Authelia session, not to an app. It is configured in **Access
→ Two-factor authentication** with three modes:

| Mode | What is challenged |
|---|---|
| `off` (default) | nothing; no TOTP enrolment |
| `optional` | only members of the directory group `mfa-required` |
| `required` | every protected route and every OIDC client |

Users enrol at `https://auth.<zone>/settings/two-factor-authentication`. In
`optional`, a person can opt in from the home page; the console adds them to
`mfa-required`, and a reconcile loop catches enrolment done directly in the
portal. An administrator can turn enforcement off for a person (the console
records `mfa-excluded`, so the reconcile does not add them back) or reset a
lost authenticator. Resetting the device leaves the membership alone, so the
next login forces re-enrolment.

Authelia reads directory groups at login, not on every request. An opt-in or
opt-out therefore applies to the **next** session; the home page tells the user
to sign out and back in. Existing one-factor sessions are not revoked when a
mode changes.

Where the code is asked:

- **Browser:** at the portal, once per session, before any host whose exposure
  is `authelia` (public paths such as share links and token endpoints are
  exempt).
- **OIDC apps:** a browser that already passed forward-auth reuses the
  two-factor session; the client's `authorization_policy` does not downgrade it.
- **Native/API clients:** a client that calls `/api/oidc/authorization`
  directly (Immich's `app.immich://` flow, API-token apps) completes with one
  factor under `optional`. Setting the client to `two_factor` requires the code
  for **every** user of that client, not only `mfa-required` members. Native
  API transport through the app host is also subject to forward-auth, which is
  a pre-existing limitation; test the device before relying on it.
- **App-level logins (LDAP/local):** Gitea/Jellyfin/Nextcloud passwords are not
  TOTP; the route to them is what the portal protects.

Operational notes:

- `mfa-required` is the only directory group the console mutates through this
  API; it is not a generic RBAC editor.
- Enabling a mode does not revoke existing one-factor sessions; they remain
  until expiry. Enforcement applies to new authentications and to any request
  the new rules challenge.
- TOTP secrets are encrypted with `authelia.storageEncryptionKey`. Preserve
  that key across backup/restore, or enrolled devices cannot be verified.
- `localadmin` (console breakglass) is not an Authelia user and stays outside
  the portal, by design. The console's `/login` path also bypasses forward-auth;
  the rest of the console is gated.
- The identity chart refuses an unknown mode and a non-6/8-digit or non-SHA TOTP
  setting at render time.

## Current matrix

| App | App-level auth | Only an Authelia prompt? |
|---|---|---|
| Immich | OIDC (Authelia client) | **yes** |
| Paperless | OIDC (django-allauth → Authelia) | **yes** |
| SparkyFitness | OIDC (Authelia client) | **yes** |
| Actual Budget | OIDC (Authelia client) | **yes** |
| HomeBox | OIDC (Authelia client) | **yes** |
| Gitea | OIDC source **configured**; LDAP also enabled | not yet reliable for new users |
| Nextcloud | LDAP (`user_ldap`) | no; `user_oidc` is disabled (see below) |
| Jellyfin | LDAP plugin | no (native clients need direct auth) |
| Sonarr / Radarr / Prowlarr | local forms | no |
| qBittorrent | local WebUI password | no |
| Seerr | Jellyfin login (LDAP-backed) | no |
| Vaultwarden | OIDC SSO via Authelia (LLDAP users); the master password remains client-side for vault encryption | no |
| Console | own admin/breakglass login | no (deliberate) |
| Home | Authelia forward-auth only | **yes** |
| Local AI (Open WebUI) | OIDC (Authelia client) for the web UI; per-user API keys for clients | no |
| WireGuard | keys | n/a |

### The AI stack's API keys need a path exemption

A per-user API key exists so that **client software** can use the stack: an editor
plugin, a CLI, a phone app. Those send `Authorization: Bearer sk-...` and have no
browser session.

Forward-auth runs *before* the app, so an unexempted route answers the key with a
302 to the portal and the token never reaches the code that checks it. Verified on
the GPU host: a key minted by a non-admin was unusable from `curl` until the
catalog entry listed the bearer endpoints under `publicPaths`.

The exemption is by exact path, not `^/api/v1/`, because `/api/v1/auths/` returns
the signed-in user's profile and is only meaningful with a browser session:

```yaml
publicPaths:
  - "^/api/v1/models$"
  - "^/api/v1/chat/completions$"
  - "^/api/v1/auths/api_key$"
  ...
```

Open WebUI still authenticates every exempted request itself — the key is checked
against its own database — so this bypasses the portal layer, not the app's auth.
The same reasoning as Nextcloud's desktop/mobile endpoints. `internal/route` has a
test asserting both halves: the bearer endpoints are exempt and the profile
endpoint is not.

## Trusted networks (management and VPN)

The public route is `websecure` + Authelia for catalog apps, with the existing
token-only Collabora/WOPI route as the deliberate exception. A route may
additionally opt into trusted access with `route.trusted`:

| Path | Traefik routing | Authelia | App login |
|---|---|---|---|
| Public | `websecure` | yes | app login still applies |
| Management | high-priority `websecure` `ClientIP` route for the configured CIDRs | no | `route.appAuth` |
| VPN | same host on the internal `vpn` entrypoint; `vpn-only` source allowlist | no | `route.appAuth` |

`ClientIP` uses the TCP peer address. No `X-Forwarded-User`, `Remote-User` or
other request header is trusted, and the management route is never generated
for `exposure: public`.

### Behind an external TLS-terminating proxy

With `external_proxy=true` (installer `--external-proxy`, env
`UMKIM_THIN_EXTERNAL_PROXY`) a proxy in front of the cluster terminates TLS and
Traefik publishes plain HTTP:

- the *public* route becomes `web` + Authelia instead of `websecure`;
- no Ingress carries `tls`/`certresolver`, and Traefik runs no ACME;
- the management route still matches `ClientIP`, which is now the **proxy**, not
  the client, so it stops being a trustworthy client-network bypass — leave
  `trusted_management_cidrs` empty (or exclude the proxy) in this mode;
- the VPN path is unchanged: the gateway DNATs to the internal `vpn` entrypoint
  and Traefik still terminates that TLS leg.

The VPN path is the same public hostname, not a separate `.vpn.<zone>` name.
The WireGuard client DNS is the dedicated VPN DNS service (`10.43.200.53` by
default), which resolves only the opted-in app hosts to the gateway and
forwards everything else (`auth`, `console`, `home`, public names) to the node
resolver. The gateway DNATs the tunnel :443 to the internal `vpn` entrypoint;
the `vpn-only` allowlist still applies. The public certificate is reused
because the hostname is unchanged. The legacy `.vpn.<zone>` route remains
available as a compatibility fallback (`trusted.sameHost: false`).

Trusted access is on by default; turn the VPN path off with
`UMKIM_THIN_TRUSTED_ACCESS_ENABLED=false` (or `install.sh
--no-trusted-access`). The LAN/management path needs explicit CIDRs:

```text
UMKIM_THIN_TRUSTED_ACCESS_ENABLED=true
UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED=true
UMKIM_THIN_TRUSTED_MANAGEMENT_CIDRS=172.16.10.0/24
UMKIM_THIN_TRUSTED_MANAGEMENT_EXCLUDE_CIDRS=172.16.10.1/32
UMKIM_THIN_WG_SUBNET=192.168.168.0/24
```

`install.sh --trust-lan` fills the management CIDRs with the host's directly
attached private IPv4 subnets and adds the default gateway to the exclude
list. The management switch itself defaults off; enabling it without CIDRs is
a configuration error the installer avoids.

The exclude list is important when the public ingress/router masquerades
traffic to an address inside the management CIDR: without it, public requests
would look like management clients and bypass Authelia. Exclude the public NAT
address (or use a public path that preserves the real client source).

If the ingress path SNATs all traffic to a node address, `ClientIP` cannot
separate public from management at all. In that topology, set
`UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED=false` and use the VPN path (which
preserves the peer source) until management gets a dedicated source-preserving
entrypoint.

The VPN and management paths still need the app's own login. `route.appAuth`
records that login (`ldap`, `oidc`, `local`, `token`); `none` is rejected by the
catalog. Do not put LDAP on an app that does not support it. An optional
“Login with Authelia” is only an app-level OIDC flow for apps that support
OIDC; it is not a way to make the portal session authenticate an LDAP or token
app. The console has its own login and the home page has no app login, so both
stay out of the trusted bypass by default.

## Gitea SSH (dedicated port)

- Traefik has a **`gitssh` TCP entry point**: service port **2222**, NodePort
  **30222**. The Gitea chart publishes an `IngressRouteTCP` to the Gitea SSH
  Service (2222).
- Gitea advertises `ssh://git@gitea.<zone>:2222/<owner>/<repo>.git`
  (`gitea.ssh.advertisedPort`/`domain`).
- The single-node firewall opens **2222** and **30222**; the HA firewalld is
  off, and the VIP carries the service port.
- Both routers forward **2222** to the target.
- The gating Playwright suite adds a real SSH key to the Gitea admin, does a
  `git clone` **and** a `git push` over `ssh://git@<host>:2222`, and verifies
  the file through the API. On single the host is the public
  `gitea.test.example.com:2222` (through the router); on HA the runner pins the
  host to the VIP, so it validates the cluster port (the public router path is
  external and cannot be tested from the lab without hairpin).
- Authentication is public-key only; add the key in Gitea (or sync an
  `sshPublicKey` LDAP attribute). Authelia is not involved in SSH.

## OIDC status and limits

**Working:** Immich, Paperless, SparkyFitness, Actual Budget and HomeBox use
real OIDC clients against Authelia; one portal login, then the app signs itself
in. SparkyFitness registers its provider from the `SPARKY_FITNESS_OIDC_*`
environment on startup; the chart checks it in `/api/auth/settings`. Its admin
panel is granted to the account whose email matches
`SPARKY_FITNESS_ADMIN_EMAIL` (the catalog uses the directory admin address).
SparkyFitness uses the same create-user hook for local signup and OIDC
auto-registration, so `disableSignup` stays false. The catalog instead sets
`disableEmailLogin` to hide the local email/password login and signup form
while keeping OIDC onboarding working.

Actual Budget uses the OAuth2 flow and `/openid/callback`; the first OIDC login
owns the server. HomeBox uses `/api/v1/users/login/oidc/callback` and creates a
personal group on first OIDC login. Both are behind the portal by default, but
Actual's native clients need either the public or VPN exposure because the
Authelia forward-auth is browser-only.

**Gitea (partial):** the installer creates an Authelia client, the chart creates
an `openidConnect` auth source (discovery URL, scopes), and the login page shows
the provider. Gitea's OAuth2 **auto-registration for a brand-new directory user
does not complete** in this setup (the global `ENABLE_AUTO_REGISTRATION`,
`ALLOW_ONLY_EXTERNAL_REGISTRATION`, and a non-disabled registration form were
tried; the source-level `AutoRegister` is not exposed by the CLI and needs the
admin auth-source API/UI). The gate therefore keeps the Gitea **LDAP** and
**SSH** checks, not an OIDC login.

**Nextcloud (not available):** the chart has an optional `user_oidc` mode
(provider, combined CA bundle), but on Nextcloud 35 the app's
`/apps/user_oidc/login/<id>` route returns 404 from the web even though
`occ router:match` resolves it, and the discovery rejects the portal
certificate (`cURL error 60`) although a PHP cURL with the same CA bundle
succeeds. The catalog is back to `forward_auth` + LDAP and the optional chart
mode stays disabled; the HA `user_oidc` app was disabled. Do not advertise
Nextcloud OIDC until that app-side path is fixed.

## What "one login" would require

| App | Path | Caveat |
|---|---|---|
| Gitea | OIDC source with auto-registration (admin auth-source API), or a trusted `Remote-User` header | git clients still use keys/tokens |
| Nextcloud | `user_oidc` with a working app route and CA, or SAML | desktop/mobile clients use app passwords |
| Jellyfin | third-party SSO plugin for the web | native clients cannot use forward-auth/OIDC |
| Sonarr/Radarr/Prowlarr | `AuthenticationMethod=External` + a proxy-set identity header | not OIDC; single-user; strip client headers |
| qBittorrent | none | no OIDC/header auth; API/download clients need its password |
| Seerr | Jellyfin login (already directory-backed) | no generic OIDC in this stack |
