# User journeys: coverage and plan

Status: **planning document**. The "Implemented today" statements were verified
against the specs and the runner on **2026-12-08**. Everything marked **Planned**
does not exist yet.

This is the single per-app reference for functional user journeys. The test
taxonomy (what "acceptance gate", "platform conformance" and "functional user
journey" mean) stays in [`docs/testing.md`](testing.md); this file is the
per-app inventory and backlog. The generated check status remains
[`docs/apps/testing.md`](apps/testing.md).

Execution status, environment changes and per-app results are tracked in
[`docs/journeys-progress.md`](journeys-progress.md).

### Lab execution scope (2026-12-08)

The two acceptance labs run this plan with these exclusions, recorded so a
"green" run is never mistaken for full product coverage:

| Excluded | Why |
|---|---|
| WireGuard journeys | Not installed; both labs are public-proxy-only. |
| GPU paths (AI-P2-02) | Neither lab has a GPU; the GPU host is separate. |
| Servarr journeys | The media stack is manually tested by the owner. |
| Paperless mail (PL-P2-03) | No IMAP account. |
| Recovery / ACME force (PF-P2-01/02) | No recovery image; ACME remains read-only by design. |

Public Gitea SSH is in scope through OpenWrt forwards to Traefik's `gitssh`
NodePort (public 2122 on single, 2222 on HA). NFS is provisioned on single so
its media class matches the HA shape.

## How to read this

**Implementation tiers**

| Marker | Meaning |
|---|---|
| **Implemented / gate** | Runs in the acceptance gate; a failure fails the run. |
| **Implemented / info** | Runs in the informational journey pass; reported but not fatal by default. `ci/extended.sh` sets `JOURNEYS_GATING=1`, which makes it fatal. |
| **Planned P0** | The core "a real user can do the thing" path. Deterministic, no internet or optional components; intended to become a gating per-app check. |
| **Planned P1** | Important secondary workflows: collaboration, protocols, integrations, permissions. Nightly/extended. |
| **Planned P2** | Edge cases, failure modes, optional components, lifecycle and security. Nightly or on-demand. |

**Modes**: `UI` (real browser), `API` (app REST/GraphQL with its own session or
token), `CLIENT` (a protocol a real client uses: WebDAV, CalDAV, SSH, WOPI,
OpenAI-compatible), `HARNESS` (shell, no browser).

**Dependencies**: every scenario lists the fixture it needs. A scenario that
needs an indexer, SMTP, ML models or a GPU is marked, so a target without them
reports it as skipped instead of failed.

**IDs** are `APP-Pn-nn` (`AB-P0-01`, `NC-P1-04`, …). A planned ID becomes a
`@check:<app>_<short_name>` tag when implemented.

## Current runner reality (needed to judge "full coverage")

- The intended gate is `apps.spec.ts ai.spec.ts auth.spec.ts tls.spec.ts
  console.spec.ts home.spec.ts lib.spec.ts journeys/tenant.spec.ts`.
- `ci/e2e.sh` runs exactly that, and `docs/testing.md` now lists the same set.
  `tests/e2e/run.sh acceptance` still omits `ai.spec.ts`, `lib.spec.ts` and
  `journeys/tenant.spec.ts`; **Phase 0 makes the runner use the same list.**
- Informational journeys run with `--workers=1`. Only the tenant journey carries
  `@check:` tags, so the other deep workflows are invisible to
  `catalog verify --strict` and to the generated app docs.
- Install sets today: single = gitea, nextcloud, immich, paperless, servarr;
  HA and dev-single = vikunja, wireguard; GPU = ai, vikunja, bookstack,
  wireguard. **mealie, sparkyfitness, actualbudget, homebox and vaultwarden are
  in no current install set**, so their journeys are skipped in practice.

## Coverage matrix

Counts are planned scenarios, not test functions. `Today` is the implemented
deep coverage (gate checks such as route/OIDC/tenant are not counted here).

| App | Today | Tier | Planned P0/P1/P2 | Installed today |
|---|---|---|---|---|
| actualbudget | 1 (sync) | info | 4 / 5 / 4 | **no** |
| ai | 1 (API chat) | info | 4 / 8 / 4 | gpu |
| bookstack | 2 (form + UI) | info | 5 / 7 / 5 | gpu |
| gitea | 2 (API repo/release) | info | 5 / 8 / 5 | single |
| homebox | 1 (inventory API) | info | 4 / 7 / 5 | **no** |
| immich | 3 (photo/album/key) | info | 5 / 9 / 6 | single |
| mealie | 3 (route only) | info | 6 / 7 / 5 | **no** |
| nextcloud | 7 (client protocols) | info | 5 / 8 / 6 | single |
| paperless | 2 (consume/metadata) | info | 5 / 8 / 6 | single |
| servarr | 3 (status/root/qbt) | info | 5 / 8 / 5 | single |
| sparkyfitness | 4 (route/health) | info | 4 / 7 / 6 | **no** |
| vaultwarden | 1 (SSO vault) | info | 5 / 8 / 5 | **no** |
| vikunja | 2 (API + "UI") | info | 5 / 7 / 5 | ha/dev/gpu |
| wireguard | 2 harness checks | gate (harness) | 3 / 4 / 4 | single/ha |
| platform (console/identity) | mixed | gate | 5 / 6 / 5 | all |
| cross-app | 1 (Mealie→Sparky) | info | 2 / 3 / 2 | opt-in |

## Phases

**Phase 0 — make the plan true (no new app installs).**
1. One authoritative gate list, used by `ci/e2e.sh`, `tests/e2e/run.sh`,
   `internal/catalog.GatingSuites` and `docs/testing.md`.
2. Fix the install matrix: every catalog app installed on at least one target
   (split single/HA/GPU by memory). Mealie, SparkyFitness, Actual Budget,
   HomeBox and Vaultwarden must run somewhere.
3. Remove the tracked debug probes `pb18.spec.ts` and `pb19.spec.ts`.
4. Add journey tags (`@check:` or a `verify.journeys` list) so the generated
   app docs name the deep workflows; do not let an informational check flip an
   app's `auto-tested` badge.
5. Correct the headers/docs that overclaim (servarr Jellyfin, BookStack page,
   Paperless OCR, Immich automation client, Vikunja/AI "a person sees it").
6. Give every journey a cleanup path.

**Phase 1 — P0 core per app.** First deterministic path: UI where the app is
browser-first, otherwise the client protocol. These become the gating subset
(no OCR, no inference, no internet).

**Phase 2 — P1.** Collaboration, protocols, imports, secondary objects.

**Phase 3 — P2.** Permissions, failure/recovery, optional components, lifecycle,
security.

**Definition of done for an app**: at least one P0 path gated; a second tenant
can perform it; cleanup leaves no named resources; the generated app doc names
the workflow; the check works on both single and HA (or explains the target
difference).

## Shared fixtures

- `tenant-a` / `tenant-b`: two invited regular users in `default-tenant`, for
  sharing, permissions and isolation.
- `app-admin`: the chart's bootstrap account (already exported by the runner).
- `pdf-text`, `pdf-scan`: a text PDF and an image-only PDF with the same marker
  for Paperless OCR.
- `photo`, `photo-2`, `video`: valid PNG/JPEG/MP4 with distinguishable bytes.
- `file-tree`: a directory uploaded via WebDAV with unicode names and a large
  file.
- `torrent`: a local `.torrent` (or a synthetic paused entry) for qBittorrent.
- `media-fixture`: a small playable video placed on the shared media volume.
- `smtp-sink`: a local SMTP listener for invite/reset/notification checks.
- `webhook-sink`: an HTTP listener for Gitea/BookStack/Radarr notifications.
- `wg-client`: a WireGuard network namespace on the runner.
- Optional: Prowlarr indexer + internet (live download), Immich ML, AI
  embeddings, GPU, second cluster (federated sharing).

**Cleanup contract**: every scenario creates names prefixed `ci-<run>-<app>`
and removes them in a `finally` block; buckets/volumes/uploads are deleted even
when an assertion fails. A target must end with no `ci-*` apps, repos, budgets,
albums, recipes, users, projects, books, documents, shares or tunnels.

---

## Actual Budget

**Facts**: OIDC (oauth2 flow, auto-create on first login); browser PWA plus the
official sync client; sync server on `:5006`; local-first budgets. No bank sync.
Data volume `actualbudget-data`.

**Implemented today (info)**: one browser+client journey — OIDC token capture
from IndexedDB, create budget/account/transaction through `@actual-app/api`,
explicit upload, sync, download into a second client directory, verify the
transaction survived. No UI assertion, no tenant write.

**Planned**

- **AB-P0-01 — Budget through the UI.** Login, create a budget, create an
  account and a transaction in the web UI, reload, assert both render with the
  right amounts. Suggested tag `actualbudget_ui_budget`.
- **AB-P0-02 — Server round trip.** Keep the existing sync journey, but assert
  the created budget appears in a fresh server listing and in the UI of a second
  browser context.
- **AB-P0-03 — File lifecycle.** Rename, close, delete a budget; assert the list
  updates and the deleted file is gone from the server.
- **AB-P0-04 — Multi-device sync.** Two contexts for the same user; add a
  transaction in A, sync, assert B receives it; edit in B, assert A converges.
- **AB-P1-01 — Accounts and transfers.** On-budget/off-budget/closed accounts, a
  transfer between them, reconciled balance.
- **AB-P1-02 — Categories and budget amounts.** Create a category group and
  category, assign a budget amount, add a transaction, assert the remaining
  balance and rollover.
- **AB-P1-03 — Payees and rules.** Create a rule (rename/categorise by payee),
  add a matching transaction, assert the rule applied; rename a payee updates
  history.
- **AB-P1-04 — Schedules.** Create a recurring schedule, advance a date, post
  the occurrence, assert the transaction and next date.
- **AB-P1-05 — Reports.** Net-worth/cash-flow report reflects the transactions
  of the run (UI numbers, not only API).
- **AB-P2-01 — Import.** Import a small QIF/OFX/CSV fixture; assert mapping,
  duplicate rejection and payee creation.
- **AB-P2-02 — Sync encryption.** Set an encryption password, verify a second
  client must unlock; wrong password is refused; right password downloads.
- **AB-P2-03 — Offline then reconnect.** Edit offline, reconnect, assert the
  server converged and no duplicate rows.
- **AB-P2-04 — Export and re-import.** Export the budget file, import it into a
  fresh data directory, assert accounts/transactions match.

**Cleanup/risks**: delete budget by `id` + `cloudFileId` (the current journey
does); do not leave temp dirs. The UI token lives in IndexedDB, so readiness
must poll storage, not just the URL.

## AI stack

**Facts**: Open WebUI behind OIDC; LiteLLM gateway; llama.cpp backends (CPU by
default, GPU opt-in); per-user API keys; `/api/v1/*` bearer endpoints exempt
from forward-auth by exact path. Backend volumes + WebUI 2 Gi.

**Implemented today (info + gate)**: gate checks for model list, completion
shape, per-user key mint/use/revoke, cookie-less bearer client, tenant answer;
one informational journey that calls `/api/chat/completions` from an SSO page.
No chat UI test.

**Planned**

- **AI-P0-01 — Chat through the UI.** Sign in, open a new chat, send a short
  prompt, receive a streamed answer, reload and find the conversation; delete it.
  Suggested tag `ai_ui_chat`.
- **AI-P0-02 — Model selection.** Switch between the published model(s), assert
  the response metadata names the selected model; an unknown model returns a
  clean error, not a hang.
- **AI-P0-03 — Conversation isolation.** Two tenants; A's chats are not listed
  or openable by B; admin-only settings are not reachable by a tenant.
- **AI-P0-04 — Key lifecycle end to end.** Keep the gate checks; add revoke →
  401, invalid key → 401, and a key from a second user cannot read the first
  user's chats through `/api/v1`.
- **AI-P1-01 — Regenerate/stop/edit.** Regenerate an answer, stop mid-stream,
  edit a user message and continue; assert state and usage.
- **AI-P1-02 — Conversation organisation.** Folders/tags/pinned chats, search,
  archive, delete; survives reload.
- **AI-P1-03 — Prompt templates.** Create a template, start a chat from it,
  assert the system prompt is applied.
- **AI-P1-04 — Streaming and errors.** Assert SSE chunks end with `[DONE]`,
  a backend timeout returns an error event, and a client disconnect frees the
  request.
- **AI-P1-05 — Gateway API.** `/api/v1/models`, non-stream and stream
  completions, a malformed body, unsupported model; bearer only, cookie-less.
- **AI-P1-06 — Embeddings.** Only when an embedding backend is configured:
  `/api/v1/embeddings` returns vectors and dimensions.
- **AI-P1-07 — File/RAG.** Only when an embedding model + RAG are configured:
  upload a text file, ask about it, assert the answer cites it.
- **AI-P1-08 — Multi-backend routing.** With two backends: both models listed,
  each request served by its owning backend (verify from logs/metrics), parallel
  requests do not cross.
- **AI-P2-01 — Admin model change.** Through the console: add a model, change
  context/parallel/GPU, restart, assert the gateway publishes it and it answers.
- **AI-P2-02 — GPU path.** On a GPU target: `--n-gpu-layers` and
  `nvidia.com/gpu` present; CPU target requests no GPU.
- **AI-P2-03 — Usage and limits.** Token usage is recorded per user; a
  concurrency/rate limit returns a documented response.
- **AI-P2-04 — Backup/restore.** WebUI conversations, keys and backend volumes
  survive a restore.

**Cleanup/risks**: inference is slow and non-deterministic; assert shape/usage,
never text. Delete chats/keys; do not download models in a P0 test.

## BookStack

**Facts**: OIDC only (password login disabled under `AUTH_METHOD=oidc`);
registration role Admin by default; API tokens; TinyMCE editor; MariaDB.

**Implemented today (info)**: form journey creates a book and checks the index;
UI journey creates a book, a page through the draft editor, edits through
TinyMCE, reloads and confirms the edit replaced the draft, and checks the shelf.
No cleanup, no permissions, no chapters/revisions/search.

**Planned**

- **BS-P0-01 — Chapters and pages.** In the UI: book → chapter → page; move a
  page between chapters; delete to the recycle bin and restore. Suggested tag
  `bookstack_ui_structure`.
- **BS-P0-02 — Revisions.** Edit a page twice, open the revision list, restore
  the first version, assert the content and the "edited by" metadata.
- **BS-P0-03 — Search.** Full-text search finds a body-only marker; filter by
  tag; a viewer sees the result, a non-member does not.
- **BS-P0-04 — Draft visibility.** Save a draft; it is not visible to another
  user; publish; it becomes visible.
- **BS-P0-05 — Roles and permissions.** Create Viewer/Editor roles; a second
  tenant with Viewer reads but cannot create; Editor creates but cannot delete
  another user's content; admin can. This must include the OIDC registration
  role actually granted (it is Admin today).
- **BS-P1-01 — Shelves.** Create a shelf, add/order books, view as a second
  user, remove a book.
- **BS-P1-02 — Attachments.** Upload a file to a page, download it byte-equal,
  delete it; a non-editor cannot attach.
- **BS-P1-03 — Images.** Upload an image into page content; assert it renders
  from the served URL without a portal redirect.
- **BS-P1-04 — Comments.** Add, edit, delete a comment; assert author and time.
- **BS-P1-05 — Exports.** Export a page and a book as HTML/PDF/Markdown; the
  exported bytes contain the content.
- **BS-P1-06 — API token.** Token CRUD for books/chapters/pages, search, and a
  read-only token cannot write; revoked token 401.
- **BS-P1-07 — Recycle bin.** Delete/restore a page/book; permanent delete;
  retention setting if exposed.
- **BS-P2-01 — Audit log.** Admin export/log lists page create/edit/delete with
  the actor (if the built-in log is enabled).
- **BS-P2-02 — Sanitisation.** A page containing a script/`onerror` payload is
  stored but not executed when viewed or exported.
- **BS-P2-03 — Localisation.** The UI works with a Hungarian browser locale;
  tests use stable IDs, not English labels.
- **BS-P2-04 — Backup/restore.** Books, pages, images and attachments survive a
  restore; the DB and data volumes agree.
- **BS-P2-05 — Cross-tenant isolation.** A book in one tenant/household is not
  listed or readable by another.

**Cleanup/risks**: BookStack has no per-user delete API for all objects; cleanup
needs an admin/API token. The current tests leave books/pages behind. The editor
is TinyMCE in an iframe: use `setContent`, never `.value` or `fill`.

## Gitea

**Facts**: OIDC web login + LDAP accounts; SSH on `:2222` via Traefik TCP;
`requireSigninView=true`; registration off; repo creation limit 10; LDAP can
sync `sshPublicKey`, but a user-added key is the normal path.

**Implemented today (info + gate)**: API repo branch/commit/PR/merge/archive and
release+asset; admin SSH clone/push in the gate; tenant creates a repo through
the API. No browser UI, no issues/wiki/orgs/permissions/SSH as tenant.

**Planned**

- **GT-P0-01 — Repository through the UI.** Login with OIDC, create a repo,
  create a file in the web editor, commit, view history, branch, open a PR,
  merge, delete. Suggested tag `gitea_ui_repository`.
- **GT-P0-02 — Tenant SSH.** A regular tenant adds an SSH key, clones over
  `:2222`, commits, pushes, and the commit is visible in the API/UI; delete the
  key and assert the push fails.
- **GT-P0-03 — HTTPS git with a token.** Create a scoped token, clone/push over
  HTTPS, revoke the token, assert authentication fails.
- **GT-P0-04 — Issues.** Create an issue, label, assign to a second user,
  comment, close, reopen; filter by label/assignee.
- **GT-P0-05 — Pull request review.** A second user requests changes and
  approves; merge is blocked until approval; merge; delete the branch.
- **GT-P1-01 — Organisation and teams.** Create an org, a team with read/write/
  admin, add a tenant, verify repo permissions per team; remove the member.
- **GT-P1-02 — Branch protection.** Require PR + approval on `main`; direct push
  is refused; an approved PR merges.
- **GT-P1-03 — Merge conflict.** Two branches edit the same line; the PR reports
  a conflict; resolve and merge.
- **GT-P1-04 — Release lifecycle.** Draft release, attach two assets, publish,
  download both byte-equal, edit notes, delete.
- **GT-P1-05 — Wiki.** Create a wiki page, edit, clone the wiki repo over git,
  push, and see the change in the UI.
- **GT-P1-06 — Webhooks.** Create a webhook to the sink; push/issue events
  arrive with the expected payload; delete.
- **GT-P1-07 — LFS.** Track a binary with Git LFS, push, clone, assert content
  and pointer; if LFS is disabled, assert the documented failure.
- **GT-P1-08 — Repo transfer/rename.** Rename, transfer to the org, archive;
  old URL redirects, archived repo is read-only.
- **GT-P2-01 — Private visibility.** A private repo is not listed/readable by a
  second tenant; an anonymous request is challenged (requireSigninView).
- **GT-P2-02 — Creation limit.** The 10-repo limit returns a clear error on the
  11th; delete one and create again.
- **GT-P2-03 — Web editor security.** Commit message/HTML content is escaped;
  no script executes in the file view.
- **GT-P2-04 — Backup/restore.** Repos, issues, PRs, releases, keys and LFS
  survive a restore.
- **GT-P2-05 — Upgrade.** Chart N-1 → N keeps repos and the SSH port.

**Cleanup/risks**: delete repos, orgs, tokens, keys and webhooks in `finally`;
SSH tests need a temp key and `known_hosts=/dev/null`. Do not depend on LDAP
`sshPublicKey` being populated.

## HomeBox

**Facts**: OIDC (own provider, auto-launch off), local login as breakglass;
single-household inventory; attachments on disk; CSV import/export; labels.

**Implemented today (info)**: API creates location/tag/item, attaches a PNG,
reads back name/tag/attachment, finds it by search, sees it in the CSV export,
deletes. No UI, no update/move/maintenance/loans/import.

**Planned**

- **HB-P0-01 — Inventory through the UI.** Create a location, an item with a
  photo, edit the item, move it, delete it; assert thumbnails and search.
  Suggested tag `homebox_ui_inventory`.
- **HB-P0-02 — Quantity and location tree.** Nested locations, quantity changes,
  duplicate an item, move a subtree; counts update.
- **HB-P0-03 — Attachments.** Multiple files, primary photo selection, download
  byte-equal, delete; a missing file does not break the item.
- **HB-P0-04 — Labels/QR.** Generate a label/PDF for an item and a location; the
  QR target resolves to the item (or the documented public URL).
- **HB-P1-01 — Maintenance.** Schedule maintenance, complete it, assert next due
  and history.
- **HB-P1-02 — Warranty.** Set purchase/warranty dates; filter by expiring/expired.
- **HB-P1-03 — Loans.** Lend to a contact with a due date, mark returned; item
  status and history update.
- **HB-P1-04 — Custom fields and entity types.** Create a type with fields, use
  it on an item, filter by the field.
- **HB-P1-05 — CSV import/export.** Import a fixture with locations/items,
  assert mapping and duplicate handling; export includes the new fields.
- **HB-P1-06 — Tags and search.** Tag filters, pagination, sorting, search by
  serial/name/description.
- **HB-P1-07 — User/household access.** A second tenant sees the same household
  inventory (or, if HomeBox isolates users, assert isolation — confirm the model
  before writing the test).
- **HB-P2-01 — API key.** If HomeBox exposes a token, use it from a cookie-less
  client; revoke and assert 401.
- **HB-P2-02 — Import edge cases.** Malformed CSV returns row errors, not a
  partial silent import; a huge file is bounded.
- **HB-P2-03 — Backup/restore.** DB + uploaded attachments survive a restore.
- **HB-P2-04 — Security.** Anonymous API is denied; registration is off; OIDC
  is the only web path; uploaded files are not executable.
- **HB-P2-05 — Localisation/units.** Dates and currency follow the user/browser
  setting; labels render in the selected language.

**Cleanup/risks**: HomeBox has no bulk delete; delete children before parents.
Confirm whether users share one inventory before asserting isolation.

## Immich

**Facts**: OIDC (native `app.immich:///oauth-callback` too); public share paths
are exempt from forward-auth; ML is **off by default** (no faces/smart search
unless enabled); media on `mediaClass`; metadata DB on `configClass`.

**Implemented today (info)**: API upload → thumbnail → original byte compare;
album + anonymous public link (assets/timeline/config) + private API stays
gated; API key used with `x-api-key` but still inside a portal session. No UI,
no cookie-less key, no trash/search/video/permissions.

**Planned**

- **IM-P0-01 — Library through the UI.** Login, upload a photo, see it in the
  timeline, open the viewer, download the original; reload and it is still
  there. Suggested tag `immich_ui_library`.
- **IM-P0-02 — Cookie-less API key.** Mint a key, use it from a fresh
  `request.newContext()` with no portal cookie for upload/read/download; revoke
  and assert 401. This is the class of failure the AI bearer check caught.
- **IM-P0-03 — Album lifecycle.** Create/rename/delete an album, add/remove
  assets, assert counts; a second user's album is not visible.
- **IM-P0-04 — Shared album.** Share with a second user (viewer/editor), assert
  access and that removal revokes it.
- **IM-P0-05 — Public link controls.** Password, expiry, download enable/disable,
  wrong password refused, expired link refused, disabling the link 404s.
- **IM-P1-01 — Trash and restore.** Delete asset → trash → restore → permanent
  delete; album/timeline counts follow.
- **IM-P1-02 — Favorites/archive.** Mark, filter, unmark; survives reload.
- **IM-P1-03 — Metadata search.** Date/camera/location filters and pagination
  (no ML required).
- **IM-P1-04 — EXIF and map.** Upload with GPS EXIF; assert map markers and
  reverse geocode (if the endpoint is configured).
- **IM-P1-05 — Duplicate upload.** Same bytes twice: duplicate detection/skip
  behaviour (job may need time), no duplicate storage.
- **IM-P1-06 — Video.** Upload a small MP4, assert thumbnail/playback/stream
  and range requests.
- **IM-P1-07 — Tags/collections.** Create a tag and a collection, add assets,
  filter, remove.
- **IM-P1-08 — Admin and quota.** Create a user, set a quota, upload past it,
  assert refusal; disable the user and assert login/session refusal.
- **IM-P1-09 — User isolation.** Tenant A cannot list/read B's assets by ID or
  via search/album endpoints.
- **IM-P2-01 — ML features.** Only with `machineLearning.enabled`: smart search,
  faces/people merge/hide, CLIP status; without ML, the UI hides them.
- **IM-P2-02 — Jobs.** Trigger thumbnail/metadata jobs, assert the queue clears
  and failures are visible; no stuck job after a restart.
- **IM-P2-03 — Storage template.** Enable a rename template, upload, assert the
  file path on the volume and the DB agree; sidecar if enabled.
- **IM-P2-04 — Backup/restore.** DB + media survive; thumbnails can regenerate.
- **IM-P2-05 — OIDC edge cases.** Auto-register on first login, email match,
  password login disabled after SSO (if configured), mobile redirect URI.
- **IM-P2-06 — Public-path regression.** A new private endpoint added under
  `/api/...` must not become anonymous; assert a representative allow/deny set.

**Cleanup/risks**: delete assets/albums/keys and any share links; uploads are
durable, so use unique names. ML tests must skip cleanly when disabled.

## Mealie

**Facts**: OIDC (auto-redirect off); local breakglass admin; recipe manager with
households, meal planner, shopping lists, cookbooks, tags/categories/tools.
SMTP is not configured by the chart, so invitation e-mail is out of scope.

**Implemented today (info)**: route challenge, authenticated `startup-info`
< 500, anonymous API not 200. No recipe or planner coverage except the opt-in
Mealie→Sparky provider test. **Not installed on any current target.**

**Planned**

- **ME-P0-01 — Recipe through the UI.** Login with OIDC, create a recipe with
  name, servings, ingredients (quantity/unit/food), instructions and times;
  save, open, edit, delete. Suggested tag `mealie_ui_recipe`.
- **ME-P0-02 — Recipe image.** Upload a photo, assert the thumbnail on the list
  and detail pages; replace and delete.
- **ME-P0-03 — Search and filters.** Search by name/ingredient, filter by tag,
  category and tool; pagination and sorting.
- **ME-P0-04 — Meal planner.** Add the recipe to a date/meal, view the week,
  remove it, assert persistence after reload.
- **ME-P0-05 — Shopping list.** Add recipe ingredients, check items off, edit
  quantities, create a second list; persist.
- **ME-P0-06 — Deterministic import.** Import a recipe from an uploaded
  HTML/JSON fixture (no internet), assert parsed fields; malformed input is
  rejected.
- **ME-P1-01 — Tags/categories/tools.** CRUD and assign/unassign; filters follow.
- **ME-P1-02 — Cookbooks.** Create, add/remove recipes, share/public flag.
- **ME-P1-03 — Households/groups.** Admin creates a second user/password; both
  see the household's recipes; a second household cannot see them.
- **ME-P1-04 — Scaling and units.** Change servings, assert quantities scale;
  switch units where supported.
- **ME-P1-05 — Favorites and ratings.** Favorite/make-again; filter; persists.
- **ME-P1-06 — API token.** Mint, use cookie-less for recipe CRUD, revoke → 401.
- **ME-P1-07 — API recipe contract.** Create/read/update/delete via
  `/api/recipes`, assert the returned fields match what the UI shows.
- **ME-P2-01 — URL import.** Opt-in with network: import a known public recipe
  page, assert title/ingredients.
- **ME-P2-02 — Public share.** If enabled: a public recipe link works without a
  session and is not redirected to the portal; disabling it 404s.
- **ME-P2-03 — Backup/restore.** Recipes, images, planner and users survive.
- **ME-P2-04 — Security.** Anonymous API denied; signup off; uploaded HTML is
  not executed in the recipe view.
- **ME-P2-05 — Localisation.** Metric/imperial and date formats; stable IDs in
  tests.

**Cleanup/risks**: delete recipes, lists, cookbooks and uploads; users are
household-scoped. Meal planner/shopping endpoints are version-sensitive; add a
contract check.

## Nextcloud

**Facts**: forward-auth + LDAP accounts; public share/client paths exempt;
desktop/mobile clients use Basic/app passwords; Collabora enabled with its own
route; CalDAV works (the current suite uses it). The Calendar/Contacts web apps
are assumed enabled for the UI scenarios — confirm on the target before
implementing them.

**Implemented today (info + gate)**: status/capabilities; chunked upload byte
compare; stale ETag 412 then retry; trash restore; password share with anon
assets/API/private-route redirects; CalDAV create/read/delete; Collabora WOPI
discovery. Tenant uploads a file. **No browser UI, no editor save, no versions.**

**Planned**

- **NC-P0-01 — Files through the UI.** Login via portal/LDAP, create a folder,
  upload, rename, download byte-equal, delete, restore from trash.
  Suggested tag `nextcloud_ui_files`.
- **NC-P0-02 — Sharing through the UI.** Share a file with tenant B (read-only
  and edit), assert B sees it; create a link with password/expiry, open it
  anonymously, download; revoke.
- **NC-P0-03 — Collabora edit/save.** Open a `.odt` in the browser, edit and
  save, close, reopen and read the text; a second user's concurrent edit is
  merged or reported, not silently lost. This is the part WOPI discovery does
  not prove.
- **NC-P0-04 — Versions.** Edit a file twice, open Versions, restore the older
  one, download and compare bytes.
- **NC-P0-05 — Desktop client semantics.** ETag conflict (exists), app password
  creation and use, quota refusal (507), and a resumed chunked upload after an
  interrupted chunk.
- **NC-P1-01 — Calendar in the UI.** Create an event with recurrence, timezone
  and reminder; view week/month; read it back over CalDAV.
- **NC-P1-02 — Shared calendar.** Share with tenant B; B sees/edits; public
  calendar link works without a session; unshare revokes.
- **NC-P1-03 — Contacts.** Create an address book and a contact via CardDAV and
  the UI (if the Contacts app is enabled); search; delete.
- **NC-P1-04 — Search/favorites.** Full-text/name search, recent files and
  favorites; filters.
- **NC-P1-05 — Group sharing.** Share a folder with a directory group; both
  members see it; removing a member revokes the mount.
- **NC-P1-06 — Public-link protections.** Wrong password, expiry, read-only
  edit attempt, hide-download, delete the share.
- **NC-P1-07 — Apps and theming.** The public share renders its CSS/JS/fonts
  without a portal redirect; the theme change is visible to a new session.
- **NC-P1-08 — Large file/resume.** A >5 MiB file in chunks, an interrupted
  upload retried, and the assembled bytes match.
- **NC-P2-01 — OIDC user_oidc mode.** Only if the chart is switched from LDAP:
  login, provisioning, group mapping; otherwise assert it is off.
- **NC-P2-02 — File locking.** WebDAV LOCK prevents a concurrent write; unlock
  allows it; a stale lock is recoverable.
- **NC-P2-03 — External storage.** If configured: mount, read/write, quota.
- **NC-P2-04 — Backup/restore.** Files, versions, trash, calendar and contacts
  survive; the DB and data volume agree.
- **NC-P2-05 — Localisation.** Unicode filenames, RTL text and a Hungarian
  browser locale.
- **NC-P2-06 — Security regression.** Private `/index.php/apps/*` stays behind
  the portal; WOPI/share/public paths remain exempt only where required.

**Cleanup/risks**: delete files, shares, calendars and events; today's tests
leave `/ci` and `ci-cal-*`. Collabora can take minutes to warm up.

## Paperless-ngx

**Facts**: OIDC with auto-signup into `sso-users` (view/add/change/delete
permissions); consume folder; OCR `eng`; tags/correspondents/types/storage
paths/saved views/custom fields/notes/workflows; media 20 Gi on `mediaClass`.

**Implemented today (info)**: consume a **text-layer** PDF, wait for the task,
search the marker, assert content/page count, preview/thumb/original; tag +
correspondent + filter. No real OCR, no UI, no permissions/versions/trash.

**Planned**

- **PL-P0-01 — Real OCR.** Upload an image-only PDF/PNG with a printed marker;
  OCR extracts it, search finds it, content contains it, page count and preview
  are right. Suggested tag `paperless_real_ocr`.
- **PL-P0-02 — Document through the UI.** Login via SSO, upload, see the task
  complete, open the document, edit title/tags/correspondent/type, save, search.
- **PL-P0-03 — Metadata round trip.** Tags, correspondent, document type,
  storage path and custom field applied via API and visible in the UI; filters
  by each.
- **PL-P0-04 — Bulk edit.** Select three documents, add a tag and a
  correspondent in one action, assert all three changed.
- **PL-P0-05 — Search and saved views.** Full-text + combined filters; save a
  view, reopen it, assert the same result set.
- **PL-P1-01 — Notes.** Add/edit/delete a note on a document; it persists and
  is searchable.
- **PL-P1-02 — Versions.** Upload a new version, assert the version list,
  download each and compare bytes; promote/keep.
- **PL-P1-03 — Trash.** Delete → trash → restore → empty; search excludes
  trashed documents.
- **PL-P1-04 — Consume folder.** Drop a file into the consume PVC (via a Job or
  exec), assert it is consumed and the source removed.
- **PL-P1-05 — Duplicate detection.** Upload the same checksum twice; assert the
  configured behaviour and no duplicate document.
- **PL-P1-06 — Share links.** Create a public share link with expiry; anonymous
  download works without the portal; expired/disabled is refused.
- **PL-P1-07 — Permissions.** A second tenant in `sso-users` can add/see their
  own documents; cannot change/delete the admin's; an outsider sees neither.
- **PL-P1-08 — API token.** Create a token, use it cookie-less for CRUD, revoke
  → 401; DRF permissions match the UI.
- **PL-P2-01 — Workflows.** A rule matching the marker sets a tag/correspondent
  on consume; disable the rule and assert it stops.
- **PL-P2-02 — Barcode split.** A PDF with two barcodes yields two documents
  with the right titles (if barcode support is enabled).
- **PL-P2-03 — Mail.** Only with a configured IMAP/SMTP sink: a mail rule
  consumes an attachment and the notification is delivered.
- **PL-P2-04 — Export.** Original/archive/PDF-A exports and the export
  directory; bytes open and match.
- **PL-P2-05 — Backup/restore.** DB, media, consume and export volumes survive;
  the search index rebuilds.
- **PL-P2-06 — OCR language.** A non-English pack, if installed, extracts the
  right text; without it the document is handled per configuration.

**Cleanup/risks**: delete documents, tags, correspondents, types, custom fields,
shares and notes. OCR tests are CPU-heavy; keep them out of the fast gate.

## Servarr stack

**Facts**: six routes (Seerr, Jellyfin, Sonarr, Radarr, Prowlarr, qBittorrent);
Jellyfin LDAP + Seerr auth through Jellyfin; shared media volume; config
volumes are RWO, media RWX; bootstrap seeds API keys, qBittorrent limits and
Jellyfin library scan; indexers are operator-supplied.

**Implemented today (info)**: *arr status per API key; Radarr root folder on the
shared volume + accessibility; qBittorrent version (200/403). **No Jellyfin
test, no request/download/import pipeline, despite the file header.**

**Planned**

- **SV-P0-01 — Jellyfin library.** Tenant logs in with LDAP, lists libraries,
  triggers a scan, and the media fixture appears with the right name/metadata;
  playback info/stream returns bytes; a second user cannot administer.
  Suggested tag `servarr_jellyfin_library`.
- **SV-P0-02 — Seerr request.** Tenant signs into Seerr through Jellyfin,
  requests a movie, gets auto-approved (default), the request is visible and
  Radarr receives the movie with the configured profile/root.
- **SV-P0-03 — Radarr/Sonarr add.** Add a movie/series via API with root folder
  and quality profile; assert monitored, queue command, and a clean delete.
- **SV-P0-04 — qBittorrent client.** Log in with the WebUI password, add a
  paused synthetic torrent, assert category/limits/save path, pause/resume,
  delete.
- **SV-P0-05 — Import pipeline (deterministic).** Place a completed media file
  in the download path/media volume; run a manual import in Radarr; assert
  `hasFile`, the renamed path, and Jellyfin sees it after a scan.
- **SV-P1-01 — Prowlarr.** Add an indexer definition (test credentials), test
  it, sync apps, assert Sonarr/Radarr list it. Mark network-optional.
- **SV-P1-02 — Live download.** Opt-in with a reachable indexer: grab a release
  to qBittorrent, progress > 0, import, Jellyfin scan, Seerr status
  `MEDIA_AVAILABLE`.
- **SV-P1-03 — Quality and renaming.** Quality profile/cutoff, custom format,
  rename template; assert the imported file name and upgrade decision.
- **SV-P1-04 — Notifications.** Webhook to the sink for grab/import/health;
  payloads contain the expected event; delete.
- **SV-P1-05 — Jellyfin users.** LDAP user vs admin: library visibility,
  playback progress, password change refusal (LDAP), disabled user.
- **SV-P1-06 — Seerr policies.** Auto-approve vs manual, quota/4K permissions,
  request cancel/delete; non-admin cannot change server settings.
- **SV-P1-07 — qBittorrent limits/stalled handling.** Apply
  `maxActiveTorrents/Downloads/Uploads`; a stalled (0-seed) torrent does not
  hold the only slot; new downloads start (the November bug).
- **SV-P1-08 — Storage modes.** On HA: config RWO on Longhorn, media RWX NFS;
  SQLite has no lock errors under concurrent API calls.
- **SV-P2-01 — Backup/restore.** All app configs and the media volume survive;
  API keys still match; Jellyfin library still points at the files.
- **SV-P2-02 — Upgrade.** Chart N-1 → N keeps requests, indexers, libraries and
  qBittorrent limits; the bootstrap does not rotate API keys.
- **SV-P2-03 — Security.** Every route is challenged; API keys are not exposed
  in the UI/HTML; qBittorrent requires its password; Seerr non-admin cannot
  reach Radarr/Prowlarr ports.
- **SV-P2-04 — HA failover.** Move the VIP/restart a node mid-request; the
  stack recovers, requests keep their state.
- **SV-P2-05 — FlareSolverr.** A Cloudflare-protected indexer definition uses
  the proxy; a failing proxy reports a clean error.

**Cleanup/risks**: delete requests/movies/series, torrents, root folders,
indexers, webhooks and media fixtures. Live download needs internet and a legal
indexer; keep it opt-in.

## SparkyFitness

**Facts**: OIDC; `disableEmailLogin=true`; `adminEmail` gets the admin panel;
Android uses a generated API key; Mealie/Tandoor/Norish providers (private
network allowed); Postgres + uploads 5 Gi + backup 2 Gi.

**Implemented today (info)**: route challenge, shell/health, OIDC settings show
`authelia`, anonymous health denied. No diary/workout/measurements/UI.
**Not installed on any current target.**

**Planned**

- **SP-P0-01 — Food diary.** Login, search the food database, add a food to
  breakfast/lunch/dinner with servings, assert calories/macros recalculated,
  edit/remove, reload. Suggested tag `sparkyfitness_food_diary`.
- **SP-P0-02 — Workout.** Log an exercise/workout with duration/sets/weight,
  assert calories and history; edit/delete.
- **SP-P0-03 — Measurements.** Log weight/body measurements, assert chart,
  history and latest value.
- **SP-P0-04 — Dashboard.** Today's calories/macros, workouts and water/steps
  reflect the entries.
- **SP-P1-01 — Goals.** Set calorie/macro/weight goals; dashboard progress and
  over/under state.
- **SP-P1-02 — Custom food.** Create a food with macros, use it in the diary,
  edit/delete.
- **SP-P1-03 — Water/steps.** Log water and steps; daily totals and history.
- **SP-P1-04 — Reports.** Weekly/monthly nutrition and workout summary;
  export/print if exposed.
- **SP-P1-05 — Mealie provider.** Add the provider as a tenant, search a Mealie
  recipe, import it to the diary; wrong URL fails cleanly.
- **SP-P1-06 — Android/API key.** Generate a key, use it cookie-less for the
  documented endpoints, revoke → 401.
- **SP-P1-07 — User isolation.** Tenant B cannot read A's diary, measurements
  or workouts; admin panel is admin-only.
- **SP-P2-01 — Barcode/OpenFoodFacts.** Opt-in with network: search a barcode,
  import the product.
- **SP-P2-02 — Progress photos.** Upload, gallery, delete; storage on the
  uploads volume.
- **SP-P2-03 — Admin panel.** Admin sees users/settings; a non-admin gets 403;
  changing `adminEmail` moves the panel.
- **SP-P2-04 — Backup/restore.** DB, uploads and backup volume survive.
- **SP-P2-05 — Localisation/units.** Metric/imperial, date and number formats.
- **SP-P2-06 — Security.** Anonymous API denied; e-mail login disabled; private
  provider URLs do not become an SSRF pivot (allow-list behaviour).

**Cleanup/risks**: delete diary entries, workouts, custom foods and providers;
the Mealie provider is global state — restore it or leave it documented.
Confirm the exact API paths in the running version before writing P0.

## Vaultwarden

**Facts**: SSO-only (local password/signup disabled by the catalog); master
password and vault keys stay client-side; admin token; organizations,
collections, attachments, Send, TOTP, import/export. SMTP is not configured, so
e-mail 2FA/recovery is out of scope.

**Implemented today (info)**: SSO + master password setup + encrypted note,
then a second SSO session unlocks and shows the item. Uses the directory admin,
not a fresh tenant; English labels. **Not installed on any current target.**

**Planned**

- **VW-P0-01 — Fresh tenant vault.** Invite a tenant, first SSO login, set a
  master password, create login/note/card/identity items, lock/unlock, verify
  all types. Suggested tag `vaultwarden_tenant_vault`.
- **VW-P0-02 — Second device sync.** A second browser context SSO+unlocks and
  sees the item; an edit in A appears in B after sync.
- **VW-P0-03 — Folders and favorites.** Create folders, move items, favorite and
  filter; persists after reload.
- **VW-P0-04 — Item edit/delete.** Change password/URI/notes, assert history,
  delete and assert it is gone from both sessions.
- **VW-P0-05 — Browser/API client.** Use the Bitwarden-compatible API (or the
  official CLI) with the derived key: list items, create, delete; wrong master
  password is refused. Mark CLI optional.
- **VW-P1-01 — Organization and collection.** Create an org, a collection,
  share an item with a second user, assert read/write/manage permissions;
  remove the member.
- **VW-P1-02 — Attachments.** Upload/download/delete a small attachment;
  over-limit is refused cleanly.
- **VW-P1-03 — Send.** Create a text/file Send with expiry and max access;
  open it anonymously; expiry/delete stops access.
- **VW-P1-04 — TOTP.** Add a TOTP secret, assert the generated code matches a
  reference; enable TOTP 2FA on login, use a recovery code.
- **VW-P1-05 — Import/export.** Export the vault, import into a fresh account,
  assert items/folders match; encrypted export requires the password.
- **VW-P1-06 — Password history.** Change the master password, rekey, assert
  the old password fails and the vault still decrypts.
- **VW-P1-07 — Admin panel.** Admin token lists users, disables/deletes one;
  the disabled user cannot sign in; the token is not exposed in the UI.
- **VW-P1-08 — Sessions/devices.** List sessions, revoke one; the revoked
  session is logged out.
- **VW-P2-01 — SSO edge cases.** Unknown e-mail, email mismatch, disabled user,
  re-login after the Authelia session expires.
- **VW-P2-02 — Backup/restore.** SQLite DB, attachments and RSA keys survive;
  existing clients still decrypt.
- **VW-P2-03 — Security.** No local login/signup; admin token not in logs;
  vault data is encrypted at rest; rate limiting on login.
- **VW-P2-04 — Emergency access.** If supported: grant, accept, takeover after
  the wait; revoke.
- **VW-P2-05 — Localisation.** Non-English labels; tests use stable IDs.

**Cleanup/risks**: delete items, orgs, collections, Sends and test users; the
master password is stable per run so a retry can unlock an existing account.

## Vikunja

**Facts**: OIDC auto-register; local breakglass admin but **no instance admin**
(free tier); projects, tasks, labels, kanban buckets, views, comments,
attachments, sharing, CalDAV, API tokens.

**Implemented today (info)**: API project/task/done/due round trip; a "UI"
journey that gets the OIDC token and then performs all work through the app API
from the page, asserting after reload through the API. No DOM assertion.

**Planned**

- **VK-P0-01 — First use through the UI.** Login, create a project in the UI,
  add a task with due date/priority/assignee, tick it off with the checkbox,
  reload, assert the DOM shows the project/task and the completed state.
  Suggested tag `vikunja_ui_first_use`.
- **VK-P0-02 — Views.** Switch list/kanban/gantt/table/calendar; the task
  appears in each; move it between kanban buckets.
- **VK-P0-03 — Labels.** Create labels, assign several, filter by label; remove.
- **VK-P0-04 — Subtasks.** Add a subtask, complete it, assert parent progress;
  delete.
- **VK-P0-05 — Comments and attachments.** Comment, edit/delete; upload an
  attachment, download byte-equal, delete.
- **VK-P1-01 — Sharing.** Share the project with tenant B (read/write/admin),
  assert each permission; revoke.
- **VK-P1-02 — Teams.** If the free tier exposes teams: create, add members,
  share; otherwise document the limitation and skip.
- **VK-P1-03 — Reminders.** Set a reminder date; assert it is stored and
  surfaced (no mailer assumption).
- **VK-P1-04 — Recurring tasks.** Set a repeat rule, complete the task, assert
  the next occurrence date.
- **VK-P1-05 — Saved filters.** Create a filter, apply it, assert the task set;
  persists across reload.
- **VK-P1-06 — Quick add.** Use the quick-add syntax for project/label/due date;
  assert the parsed task.
- **VK-P1-07 — CalDAV.** Create a task over CalDAV, assert it appears in
  Vikunja; update/complete round trip.
- **VK-P2-01 — Token scopes.** Read-only token cannot write; expired/revoked
  token 401; per-project permission is enforced.
- **VK-P2-02 — Bulk operations.** Move several tasks, bulk-label, delete; undo
  if exposed.
- **VK-P2-03 — Import/duplicate.** Duplicate a project, import a fixture (if
  supported); assert structure.
- **VK-P2-04 — Backup/restore.** DB + attachments survive; CalDAV links still
  work.
- **VK-P2-05 — Security.** No registration; no instance admin; a tenant cannot
  read another's project by ID.

**Cleanup/risks**: delete projects (cascades tasks), attachments, labels and
shares. Do not assume Pro features.

## WireGuard gateway

**Facts**: UDP `51820`, hostNetwork, peers in `wireguard-peers`, console client
management, split DNS `vpn.<zone>`, trusted VPN routes.

**Implemented today (gate harness)**: `wireguard_tunnel_up` and
`client_reaches_app_route` in `ci/vpn-check.sh`.

**Planned**

- **WG-P0-01 — Client through the console.** Create a peer via the console/API,
  download the config, connect from a netns, assert handshake and an app fetch
  through the tunnel. Suggested tag `wireguard_console_peer`.
- **WG-P0-02 — Revoke.** Delete the peer, assert the tunnel drops and the same
  key cannot reconnect.
- **WG-P0-03 — DNS and split tunnel.** `app.<zone>` resolves to the gateway;
  public egress is unchanged; only trusted VPN routes go through.
- **WG-P1-01 — Multiple clients.** Two peers connect; distinct addresses;
  independent bandwidth/limits.
- **WG-P1-02 — Exposure policy.** Apps allowed `vpn` but not `public` (Sparky,
  Vaultwarden) are reachable through the tunnel and challenged/denied publicly.
- **WG-P1-03 — HA endpoint.** Move the VIP/restart the gateway node; the client
  reconnects and the app still works.
- **WG-P1-04 — Firewall.** Pod/node CIDRs are allowed; unrelated node ports are
  not.
- **WG-P2-01 — Key rotation.** Rotate the server key; old peers must re-handshake
  with the new config; no silent acceptance.
- **WG-P2-02 — MTU/large transfer.** A file download through the tunnel
  completes; no fragmentation hang.
- **WG-P2-03 — Leak test.** With the tunnel up, a direct public probe still
  fails for a `vpn`-only app.
- **WG-P2-04 — Secret handling.** Private keys never appear in API responses,
  logs or the support bundle.

**Cleanup/risks**: remove peers and netns; never leave a test tunnel up. The
runner needs root for `wg`/netns.

## Platform (console, identity, lifecycle)

This is not one app; it is the path every app depends on. The detailed console
API reference is [`docs/console.md`](console.md); the security/auth matrix is
[`docs/auth.md`](auth.md).

**Implemented today**: platform conformance (`ci/assert.sh`), invitation journey
(console invite → public accept → portal login), console browser/API checks
(`console.spec.ts`), home page checks, backup (`ci/backup-check.sh`), uninstall
keep/purge (`ci/uninstall-check.sh`), upgrade (`ci/upgrade-check.sh`), and the
P2 console operations (volumes, history, support bundle, secret/network
inventory).

**Planned**

- **PF-P0-01 — Invitation variants.** Expired invite, reused invite, revoked
  invite, duplicate username, weak password; each has a clear public error.
- **PF-P0-02 — MFA modes.** `off`, `optional`, `required`; `mfa-required` and
  `mfa-excluded` groups; TOTP enrollment, login, recovery code. Assert OIDC
  clients stay `one_factor` in optional mode.
- **PF-P0-03 — Tenant lifecycle.** Invite, sign in to every installed app, then
  disable/delete the user; assert new logins fail and existing app sessions are
  re-evaluated per the documented policy.
- **PF-P0-04 — Install → usable.** For each app: install through the console,
  wait for the job, then the app's P0 journey passes without manual steps.
- **PF-P0-05 — Console auth.** Anonymous API refused, session expiry, CSRF/
  origin on mutations, breakglass vs portal admin.
- **PF-P1-01 — App lifecycle.** Upgrade N-1 → N preserves data; uninstall keeps
  claims/secrets, reinstall reuses them; purge removes the namespace.
- **PF-P1-02 — Backup and restore.** Create, verify, list, restore; every
  installed app's marker data is unchanged after restore.
- **PF-P1-03 — SMTP.** Test send, invitation e-mail, password reset; failure is
  reported in diagnostics.
- **PF-P1-04 — Directory.** User/group create/rename/delete, membership changes,
  MFA group moves; cleanup of `ci-*` accounts.
- **PF-P1-05 — Storage and secrets.** Expand a config/media PVC (class
  permitting), inspect the secret inventory (never values), build a support
  bundle with no credentials.
- **PF-P1-06 — HA operations.** VIP move/node failure during an app request;
  the session and the app recover; audit/history survive a console restart.
- **PF-P2-01 — Recovery.** Enable/disable the installer-owned recovery path
  (blocked until the recovery image/state exists).
- **PF-P2-02 — ACME.** Read-only certificate status; staging renewal; never
  force-rotate `acme.json` from the console.
- **PF-P2-03 — Audit.** Every mutation is recorded with actor/action and no
  value; persisted across restart and included in the bundle.
- **PF-P2-04 — RBAC.** Only the admin role may mutate; a viewer (if added) is
  read-only; the home page exposes no admin fields.
- **PF-P2-05 — Localisation.** Console and portal render Hungarian; errors are
  translated consistently.

**Cleanup/risks**: never leave invites, test users or installed test apps;
restore `/etc/hosts` and proxy pins after runs.

## Cross-app journeys

**Implemented today (info, opt-in)**: Mealie recipe → console Mealie
integration → SparkyFitness provider search.

**Planned**

- **CA-P0-01 — Identity across the stack.** One invited tenant signs in and
  performs the P0 action in every installed app; no per-app account is created
  by hand.
- **CA-P0-02 — Install matrix.** Every catalog app installed on at least one
  target; the suite reports per-app skip reasons rather than silently skipping.
- **CA-P1-01 — Mealie → SparkyFitness.** Keep and deepen: import the recipe into
  the diary, assert calories/ingredients; remove the provider afterwards.
- **CA-P1-02 — Servarr → Jellyfin/Seerr.** Request in Seerr → Radarr → import →
  Jellyfin library/playback; the status is visible to the requester.
- **CA-P1-03 — Nextcloud → Collabora.** A document created in Nextcloud opens,
  edits and saves in Collabora, with version/trash behaviour intact.
- **CA-P2-01 — Backup/restore across apps.** Restore after data exists in every
  app; all P0 markers survive.
- **CA-P2-02 — Upgrade across apps.** Platform + chart N-1 upgrade; every P0
  journey still passes.

## Non-catalog (lab-only): SillyTavern

`tests/playwright/journeys/sillytavern-ui.spec.ts` covers a custom, non-catalog
deployment (`st.gpu.ha-dev.umkim.com` / `alkoto.gpu...`): portal sign-in, the
character pack renders, the world-info books are offered, the MCP client
extension is discovered, and the character builder serves its page. It is not in
`ci/apps.json`, so it is skipped everywhere except that host.

It is kept as a lab smoke test, not part of the catalog coverage plan. If it
becomes a catalogued app, it needs its own section here and the same P0/P1/P2
treatment as the rest.

---

## Execution policy

- **Fast gate (default)**: Phase 1 P0 scenarios that need no OCR, inference,
  indexer, SMTP, GPU or second cluster. One per app, plus the existing
  acceptance contract.
- **Nightly/extended**: the full journey suite (`JOURNEYS_GATING=1`), including
  P1. Keep `--workers=1` for OCR/indexing/media.
- **On demand**: P2, live download, ML, GPU, HA faults, federated sharing.
- **Reports**: every skip must state why (app not installed, optional feature
  off, network unavailable). A skip must never be indistinguishable from a
  pass.

## Open decisions

1. **Gating.** One P0 per app becomes the gating subset; P1/P2 stay nightly until
   the app is stable. (Decided.)
2. **Install matrix.** Apps are installed one at a time on both labs; the full
   set is never co-resident. (Decided; avoids single-node memory pressure.)
3. **SMTP.** Platform SMTP exists; app-level mail (Paperless IMAP, Mealie
   invites) stays out unless a sink/account is provided.
4. **Indexers.** Servarr is manual; no live download path on the labs.
5. **ML/GPU.** Immich ML may be enabled temporarily per test; AI GPU stays out.
6. **Federated sharing.** Not planned; no second cluster.

## Change log

- 2026-12-08: first consolidated version. Implemented sections verified against
  the specs; planned sections are the backlog.
