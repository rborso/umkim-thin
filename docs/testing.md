# Testing taxonomy

The test names describe **purpose** first and **technology** second. "E2E" is the
tier that runs against a real deployment; it is not a synonym for every test in
that tier.

| Layer | Name | What it proves | Entry point |
|---|---|---|---|
| Tier 1 | **Static checks** | The tree builds, is formatted/vetted, unit-tested, and its charts/manifests render. Includes Helm lint/template, the catalog contract render, gitleaks (when installed) and Ansible syntax. Run manually before a PR or merge; there is no hosted CI workflow. | `./ci/static.sh` |
| Tier 1 | **Unit tests** | Go packages behave correctly, including `TestCatalogChartsRender`, which renders each catalog entry with the console's values against its pinned chart. They are part of `ci/static.sh`, not a separate lab stage. | `go test ./...` |
| Tier 2 | **Platform conformance** | The provisioned cluster is healthy: nodes, storage classes/PVCs, identity secrets, network policy, TLS, the storage agent and WireGuard. | `ci/assert.sh` / `tests/e2e/run.sh platform` |
| Tier 2 | **Acceptance gate** | The deployment meets its required contract: route/auth challenge, TLS, console, and every installed app accepts a directory login. Gating. | `tests/e2e/run.sh acceptance` |
| Tier 2 | **Functional user journeys** | A user or client can complete a real workflow. Informational, reported in full. | `tests/e2e/run.sh journeys` |
| Tier 2 | **Backup and restore** | The console creates an archive, verifies it, lists it, restores it (state unchanged) and the console stays healthy. | `ci/backup-check.sh single|ha` |
| Tier 2 | **Upgrade** | Re-runs the documented platform upgrade, then asserts the console rolled, the state survived, the new config landed and every app is ready. The app-chart N-1 path runs when the mirror carries the older tarball. | `ci/upgrade-check.sh single|ha` |
| Tier 2 | **Uninstall keeps data** | Uninstalls an app *without* purge and proves the data claim, the generated credential Secret, its bytes and a reinstall all survive. `purge` still deletes the namespace. | `ci/uninstall-check.sh single|ha` |
| Tier 2 | **Existing-installation run** | The same platform, acceptance and optional journey checks run against an installation that is already deployed; no reset, provisioning or app install. | `ci/test-existing.sh single|ha` |
| Tier 2 | **Migration / upgrade tests** | Existing single-node installer state moved to the console PVC intact. | `tests/e2e/run.sh migration` |
| Tier 2 | **Security checks** | No secrets in the tree, logs or ConfigMaps; secret/security invariants. Split between static checks and platform conformance. | `ci/static.sh`, `ci/assert.sh` |

## Why not "functionality testing"?

Use **functional testing** (not "functionality testing") when talking about
*what* is tested, and **E2E** when talking about *where* it runs. A test can be
both. In this repo the deep workflows are called **functional user journeys**
because they simulate a user/client across several components.

Do not label every Tier 2 test "E2E" — that hides the difference between a
gating contract check, a platform health check, and an informational workflow.

## Acceptance gate

`tests/playwright`:

| Spec | Category | Covers |
|---|---|---|
| `apps.spec.ts` | acceptance | route reachability, auth challenge, public-path exemptions, authenticated reachability |
| `ai.spec.ts` | acceptance | AI stack model list, completion shape, per-user key lifecycle, cookie-less bearer client, tenant answer |
| `auth.spec.ts` | acceptance | regular tenant login: Gitea/Jellyfin/Nextcloud LDAP, Immich/Paperless/SparkyFitness/Actual Budget/HomeBox/BookStack/Vikunja OIDC, Gitea SSH |
| `tls.spec.ts` | acceptance | the edge serves a real certificate for every route |
| `console.spec.ts` | acceptance | browser login through Authelia + console, Applications page, Backups tab + `/api/backups`, `/api/status`, CSP/HSTS, anonymous API refusal |
| `home.spec.ts` | acceptance | authenticated read-only home page and `/api/home`; no admin fields |
| `lib.spec.ts` | acceptance | a token adapter that does not exist fails loudly instead of returning an empty token |

The gate is run by `ci/e2e.sh` with `npx playwright test apps.spec.ts
ai.spec.ts auth.spec.ts tls.spec.ts console.spec.ts home.spec.ts lib.spec.ts
journeys/tenant.spec.ts`. `tests/e2e/run.sh acceptance` currently omits
`ai.spec.ts`, `lib.spec.ts` and the tenant journey; that is a known runner
inconsistency, not a policy choice.

`journeys/tenant.spec.ts` is in the gate rather than the informational journey
run. `auth.spec.ts` only proves a directory user can *authenticate*, and the
client journeys run as each app's own admin, which exists whatever the directory
mapping does; neither catches "signs in but can do nothing". The tenant spec is
the one place a **freshly invited regular user** is required to perform an
ordinary action in each app.

## Functional user journeys

The per-app inventory is [journeys.md](journeys.md): one section per app, the
implemented specs and exactly what each asserts, the install targets, and the
planned P0/P1/P2 backlog for full coverage. This file keeps the taxonomy; the
journey document keeps the per-app detail.

`tests/playwright/journeys/` is informational by default (`playwright test
journeys --workers=1`); `ci/extended.sh` makes it fatal with
`JOURNEYS_GATING=1`. The exception is `journeys/tenant.spec.ts`, which is always
in the gate. Journeys run serially because OCR/indexing is sensitive to
concurrent load. Cross-app checks such as Mealie → SparkyFitness are opt-in with
`--integrations`.

## Fault injection

`ci/faults.sh` breaks a target on purpose and waits for it to heal, so a cluster
that returns `Ready` but has lost data or a volume fails the run:

| Scenario | What it does |
|---|---|
| `--k3s-restart` / `--k3s-crash` | Restart (or `SIGKILL`) the k3s service on a node whose VM stays up. This is the failure that faulted the Longhorn volumes in November: the restart killed the node's iSCSI sessions. A VM power-off does not reproduce it. |
| `--vip` (HA) | Power off the node carrying the control-plane VIP. |
| `--reboot` | Gracefully reboot each node, then hard-reset the first. |
| `--full-stop` | Stop the whole cluster (gracefully, or `--full-stop-hard`). |

After every fault it waits for the API, the nodes, the pods, the app endpoints,
the data markers (`ci/markers.sh`) and — where Longhorn is present — every
replica in sync. Run `create` markers first: `./ci/markers.sh create single`.

## Tier 2 runner

`tests/e2e/run.sh` accepts one category:

```sh
TARGET=ha tests/e2e/run.sh acceptance
TARGET=ha tests/e2e/run.sh journeys
TARGET=ha tests/e2e/run.sh platform
TARGET=single tests/e2e/run.sh migration
TARGET=ha tests/e2e/run.sh gate      # acceptance + platform (+ migration on single)
TARGET=ha tests/e2e/run.sh all       # gate + journeys (journeys informational)
```

`ci/e2e.sh` runs the same categories: provision, install apps, platform
conformance, acceptance gate, then the informational user journeys.

## Testing an existing installation (manual)

Use this when the cluster already exists (single or HA) and you do **not** want a
runner to reset it, provision it, or install/upgrade apps:

```sh
# default env: deploy/provision-single.env / deploy/provision-ha.env
./ci/test-existing.sh single
./ci/test-existing.sh ha --env deploy/provision-ha.env --pin

# also run the informational journeys and their media fixture
./ci/test-existing.sh single --journeys
./ci/test-existing.sh ha --env deploy/provision-ha.env --pin --journeys
# cross-app checks are opt-in
./ci/test-existing.sh ha --env deploy/provision-ha.env --pin --integrations
```

What it does:

1. Reads the target env and discovers **installed catalog releases from Helm**;
   apps that are not installed are omitted instead of being treated as failures.
   It also discovers the existing Ingress hosts; it does not call `reset.sh`,
   `provision.sh`, or the app installer.
2. Runs `ci/assert.sh` platform conformance. For an existing installation the
   console restart is disabled by default (`--with-restart` re-enables it) and
   the WireGuard app-install fallback is disabled. The remaining checks are
   read-only or create/remove only `ci-*` test resources.
3. Creates one temporary `ci-portal-<run-id>` tenant, runs the acceptance gate
   (`apps.spec.ts auth.spec.ts tls.spec.ts console.spec.ts home.spec.ts
   journeys/tenant.spec.ts`), and
   runs the optional journeys serially. `--integrations` also enables the
   cross-app journey (Mealie → SparkyFitness). Temporary directory test accounts,
   Gitea test users, SSH keys and repositories are removed by
   `ci/cleanup-ci.sh`; the per-run media fixture and its Radarr root folder are
   removed as well. `--no-cleanup` leaves the accounts for inspection.
4. Writes reports under `tests/reports/<target>/<run-id>/` (gitignored):
   `summary.md`, `summary.json`, `gate.json`, `gate.xml`, `gate.log`,
   `platform.log`, `html/index.html`, `artifacts/`, and `journeys.json` when
   journeys were requested.

HA DNS often points at a public address that does not hairpin from the lab
runner; `--pin` resolves the discovered app hosts (including Collabora and any
Ingress hosts) to the target VIP. No hosted CI workflow invokes any of this:
the lab tiers remain a deliberate manual run because the runner holds the
credentials.

## Dev target sizing

The `dev-single` VPS (8 GiB RAM) runs **nine** `ci_apps` - every app except the
servarr stack - plus identity, the console and Collabora. The servarr stack was
removed from this target because it was the largest tenant (~2 GiB of requests on
its own) and is not exercised here; it stays on the HA target, which has three
8 GiB nodes in the same lab.

With servarr installed the node sat at ~99% of memory requests (6940Mi of ~7000Mi
allocatable), which is not just tight: nothing else could be scheduled. The
identity reconcile Job could not get 32Mi, so it stayed `active` for 30 hours and,
because its CronJob is `concurrencyPolicy: Forbid`, blocked every later run.
Removing servarr took the node to ~69% (4892Mi) and the reconcile completes again.

Provisioning disables swap (k3s expects it off and the playbook comments the
fstab entry), so there is no overflow buffer. When a run needs more headroom, give
the target more RAM rather than dropping another app from the coverage set; the
servarr stack is covered on HA, so the coverage set as a whole is unchanged. Do
not run two deep targets against the same VPS.

