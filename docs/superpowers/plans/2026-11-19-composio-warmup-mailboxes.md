# Composio Warmup Mailboxes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Connect one Composio project and import its active Gmail and Microsoft mail accounts as two-way, warmup-only partners in Warmbly's local pool.

**Architecture:** Extend the existing sealed inbox-vendor connection and import flow with a Composio discovery client. Store each Composio connected-account ID on its Warmbly mailbox, keep the public provider as `gmail` or `outlook`, and have workers call a node-authenticated backend mail broker so the Composio key never leaves the control plane. A small targeted polling loop admits only Warmbly-marked arrivals into the existing durable warmup pipeline; no general inbox sync is added.

**Tech Stack:** Go 1.24, PostgreSQL migrations, stdlib HTTP/JSON, existing Kafka worker events, React/TypeScript, TanStack Query, Docker Compose.

**Spec:** `docs/superpowers/specs/2026-11-19-composio-warmup-mailboxes-design.md`

## Global Constraints

- Preserve mailbox provider values exactly as `gmail` and `outlook`; Composio is a source/transport, not a provider.
- Store one organization-owned Composio API key in existing sealed vendor credentials; never return, log, or publish it to workers.
- Imported accounts are warmup-only: campaign limit `0`, warmup base `5`, increase `1`, maximum `10`, and no campaign or direct sending.
- Import only active Gmail/Google Workspace and Outlook/Microsoft 365 connected accounts; ignore all other Composio toolkits.
- Do not run historical/general inbox sync or charge the normal sync budget for Composio mailboxes.
- Use existing warmup tokens, durable arrival admission, reply scheduling, engagement, retention, and provider-aware pool selection.
- Add no dependency; use the Go standard library and existing project helpers.
- Keep migrations additive and rollback-safe with the previous v0.8.9 deployment.

## Review Focus

- A Composio project containing LinkedIn, duplicate email addresses, inactive accounts, and active mail accounts imports only unique active mail accounts — covered in Task 1 discovery/import tests.
- A forged node request naming another organization's mailbox cannot execute with its Composio key — covered in Task 2 broker authorization tests.
- Provider errors, 429s, invalid keys, and malformed Composio responses map to bounded retry or single-mailbox degradation without stopping native mailboxes — covered in Tasks 2 and 4.
- The same warmup message returned by multiple polls produces one durable arrival and consumes its token once — covered in Task 4 arrival idempotency tests.
- Composio mailboxes cannot enter explicit, tagged, fallback, direct-send, or test-send pools even if a stale client submits their IDs — covered in Task 5 server and UI tests.

---

### Task 1: Discover and import Composio mailboxes

**Files:**
- Create: `internal/pkg/mailvendor/composio.go`
- Create: `internal/pkg/mailvendor/composio_test.go`
- Create: `internal/infrastructure/db/migrations/000403_composio_mailboxes.up.sql`
- Create: `internal/infrastructure/db/migrations/000403_composio_mailboxes.down.sql`
- Modify: `internal/pkg/mailvendor/mailvendor.go`
- Modify: `internal/pkg/mailvendor/mailvendor_test.go`
- Modify: `internal/models/email.go`
- Modify: `internal/models/mailbox_import.go`
- Modify: `internal/repository/pg_email.go`
- Modify: `internal/app/email/service.go`
- Modify: `internal/app/email/loader.go`
- Modify: `internal/app/mailboximport/runner.go`
- Modify: `internal/app/mailboximport/mailboximport_test.go`
- Modify: `internal/app/vendorconn/service_test.go`

**Interfaces:**
- Produces: `mailvendor.VendorComposio`, `(*composio).Verify(context.Context) error`, `(*composio).List(context.Context) ([]mailvendor.Mailbox, error)`.
- Produces: `models.NewComposioAccount{Email, Name, Provider, MailHost, VendorConnectionID, ConnectedAccountID}`.
- Produces: `EmailRepository.NewComposioAccount(context.Context, string, models.NewComposioAccount) (*models.Email, *errx.Error)`.
- Produces: `Email.WarmupOnly() bool`, true only for a mailbox sourced from Composio.

- [ ] **Step 1: Write failing Composio discovery tests**

Test that the client sends the API key only in the authorization header, follows pagination, accepts only active Gmail and Outlook-family connected accounts, derives the mailbox address from the connected-account/profile payload, and rejects an empty or malformed response without leaking the key.

- [ ] **Step 2: Run the focused discovery tests**

Run: `go test ./internal/pkg/mailvendor -run 'TestComposio|TestCatalog'`

Expected: FAIL because Composio is not registered.

- [ ] **Step 3: Implement the minimal Composio discovery client**

Use the current official Composio v3 connected-accounts and tool-execution APIs through `net/http`; keep raw action slugs private to `composio.go`. `Credentials` returns `mailvendor.ErrUnsupported` because Composio never exports OAuth grants.

- [ ] **Step 4: Write failing import and persistence tests**

Test duplicate address and duplicate connected-account skipping, provider preservation, sealed connection linkage, campaign limit `0`, warmup `5/+1/10`, active warmup, and worker payload containing only connection/account IDs.

- [ ] **Step 5: Add the additive migration and warmup-only onboarding path**

Add `composio` to the vendor constraint and add an organization-scoped unique index over `(vendor_connection_id, vendor_mailbox_id)` for non-empty IDs. In the vendor import runner, branch only for `VendorComposio` and call `NewComposioAccount`; leave every existing vendor path unchanged.

- [ ] **Step 6: Run Task 1 tests and migration checks**

Run: `go test ./internal/pkg/mailvendor ./internal/app/vendorconn ./internal/app/mailboximport ./internal/app/email ./internal/repository`

Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/pkg/mailvendor internal/models internal/repository/pg_email.go internal/app/email internal/app/mailboximport internal/infrastructure/db/migrations/000403_composio_mailboxes.*.sql
git commit -m "feat: import composio warmup mailboxes"
```

### Task 2: Add the credential-isolating Composio mail broker

**Files:**
- Create: `internal/app/composiomail/service.go`
- Create: `internal/app/composiomail/client.go`
- Create: `internal/app/composiomail/service_test.go`
- Create: `internal/api/handler/internal_composio_mail.go`
- Create: `internal/repository/http_composio_mail.go`
- Create: `internal/repository/http_composio_mail_test.go`
- Modify: `internal/api/routes.go`
- Modify: `internal/api/handler/handler.go`
- Modify: `cmd/backend/main.go`
- Modify: `cmd/worker/main.go`

**Interfaces:**
- Produces: `composiomail.Service.Execute(ctx context.Context, mailboxID uuid.UUID, in models.ComposioMailRequest) (*models.ComposioMailResponse, *errx.Error)`.
- Produces: `repository.ComposioMailClient` with `Send`, `SearchWarmup`, `Act`, and `VerifyRemoval` methods.
- Consumes: the Task 1 vendor link and sealed `api_key`; callers provide only the Warmbly mailbox ID.

- [ ] **Step 1: Write failing broker authorization and mapping tests**

Cover node authentication, missing mailbox, non-Composio mailbox, invalid/missing vendor link, unsupported operation, Gmail/Outlook action mapping, API-key refusal, 429 retry metadata, and response-size limits.

- [ ] **Step 2: Run the focused broker tests**

Run: `go test ./internal/app/composiomail ./internal/repository ./internal/api/handler -run 'Composio'`

Expected: FAIL because the broker does not exist.

- [ ] **Step 3: Implement one narrow internal endpoint and HTTP worker client**

Add `POST /api/v1/internal/composio/mailboxes/:id/action` under the existing node-auth middleware. The service resolves the mailbox and organization itself, opens the vendor key in memory, validates the requested operation, executes the fixed provider action, limits response bodies, and returns normalized mail data/errors.

- [ ] **Step 4: Run Task 2 tests**

Run: `go test ./internal/app/composiomail ./internal/repository ./internal/api/handler`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/app/composiomail internal/api internal/repository/http_composio_mail* cmd/backend/main.go cmd/worker/main.go
git commit -m "feat: broker composio mail actions"
```

### Task 3: Send and engage through Composio on workers

**Files:**
- Modify: `internal/models/worker.go`
- Modify: `internal/models/event_variants.go`
- Modify: `internal/app/worker/service.go`
- Modify: `internal/app/worker/mailmanager/manager.go`
- Modify: `internal/app/worker/mailmanager/add_email.go`
- Modify: `internal/app/worker/wmail/wmail.go`
- Modify: `internal/app/worker/wmail/send.go`
- Create: `internal/app/worker/wmail/composio.go`
- Create: `internal/app/worker/wmail/composio_test.go`
- Modify: `internal/app/worker/event_warmup_action.go`
- Modify: `internal/app/worker/event_warmup_action_test.go`

**Interfaces:**
- Consumes: `repository.ComposioMailClient` from Task 2.
- Produces: `AddWorkerEmail.Composio *AddWorkerEmailComposioData` containing only the connected-account ID.
- Produces: `WMail.ComposioData` and Composio branches in `WMail.Send` and `WorkerService.handleWarmupAction`.

- [ ] **Step 1: Write failing send and action tests**

Test warmup send and reply preserve Message-ID/In-Reply-To/token headers; non-warmup send is refused; Gmail and Outlook results normalize provider/thread IDs; read/star/important/rescue/file/delete map correctly; unsupported provider capabilities are safe no-ops only for best-effort engagement.

- [ ] **Step 2: Run the focused worker tests**

Run: `go test ./internal/app/worker/wmail ./internal/app/worker -run 'Composio'`

Expected: FAIL because workers cannot load a Composio mailbox.

- [ ] **Step 3: Wire the broker client into mailbox loading and warmup execution**

Initialize a Composio-backed `WMail` without Gmail/Graph OAuth clients, skip native provider sync startup, allow only `SendRequest.IsWarmup`, and route the existing warmup actions through the broker.

- [ ] **Step 4: Run Task 3 tests and event schema test**

Run: `go test ./internal/app/worker/... ./internal/models -run 'Composio|EventSchema'`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/models internal/app/worker
git commit -m "feat: run warmup through composio"
```

### Task 4: Admit targeted Composio warmup arrivals

**Files:**
- Modify: `internal/app/worker/wmail/composio.go`
- Modify: `internal/app/worker/wmail/composio_test.go`
- Modify: `internal/app/worker/event_add_email.go`
- Modify: `internal/app/worker/wmail/admit.go`
- Modify: `internal/app/consumer/event_new_email.go`
- Modify: `internal/app/consumer/warmup_verification_live_test.go`

**Interfaces:**
- Consumes: `ComposioMailClient.SearchWarmup(ctx, mailboxID, cursor)` from Task 2.
- Produces: `WMail.StartComposioWarmupPoller(context.Context)` with a bounded interval and cursor.
- Produces: normalized `EmailMessageStoreData` carrying provider ID, RFC Message-ID, thread ID, folder/labels, sender, subject, body, and Warmbly verification header.

- [ ] **Step 1: Write failing poll/admission tests**

Test that polling requests only recent Warmbly-marked messages, bypasses normal sync budgets, maps spam/junk placement, durably admits one arrival, ignores ordinary mail, does not replay known provider IDs, and backs off on 429/transient failure without advancing the cursor.

- [ ] **Step 2: Run the focused tests**

Run: `go test ./internal/app/worker/wmail ./internal/app/consumer -run 'Composio|WarmupVerification'`

Expected: FAIL because Composio arrivals are not polled.

- [ ] **Step 3: Implement targeted polling through existing arrival admission**

Start the special poller only for Composio-backed mailboxes. Normalize returned messages and call the same `admit` path native sync uses; do not create unibox events for ordinary messages or update normal sync counters.

- [ ] **Step 4: Run Task 4 tests**

Run: `go test ./internal/app/worker/wmail ./internal/app/consumer`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/app/worker internal/app/consumer
git commit -m "feat: verify composio warmup arrivals"
```

### Task 5: Enforce warmup-only use everywhere

**Files:**
- Modify: `internal/repository/pg_email.go`
- Modify: `internal/repository/pg_campaign.go`
- Modify: `internal/repository/campaign_senders_test.go`
- Modify: `internal/app/compose/service.go`
- Modify: `internal/app/email/service.go`
- Modify: `web/src/components/app/campaigns/preferences/SenderSelector.tsx`
- Modify: `web/src/components/app/campaigns/preferences/SenderSelector.test.tsx`
- Modify: `web/src/components/app/unibox/compose/MailboxPicker.tsx`

**Interfaces:**
- Consumes: `Email.WarmupOnly()` and campaign limit `0` from Task 1.
- Produces: campaign pool queries and direct/test send guards that reject warmup-only mailboxes.

- [ ] **Step 1: Write failing server and UI exclusion tests**

Cover all-active, tag, explicit campaign, direct compose, test send, and picker paths. A stale explicit Composio ID must return a clear bad-request error rather than silently sending.

- [ ] **Step 2: Run the focused exclusion tests**

Run: `go test ./internal/repository ./internal/app/campaign ./internal/app/compose ./internal/app/email -run 'WarmupOnly|CampaignSender'`

Run: `cd web && pnpm test --run SenderSelector`

Expected: FAIL because warmup-only mailboxes are still selectable.

- [ ] **Step 3: Add the shared server guards and minimal picker filters**

Filter `campaign_limit <= 0` from campaign sender queries, validate explicit sender IDs in the transaction, refuse direct/test send from `WarmupOnly`, and hide those accounts only in cold/direct sender pickers. Keep them visible on Accounts and Warmup pages.

- [ ] **Step 4: Run Task 5 tests**

Run the commands from Step 2.

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/repository internal/app/campaign internal/app/compose internal/app/email web/src/components/app/campaigns web/src/components/app/unibox
git commit -m "fix: keep composio mailboxes warmup only"
```

### Task 6: Add the Composio Add Account flow and documentation

**Files:**
- Modify: `web/src/components/app/modals/AddEmailModal.tsx`
- Modify: `web/src/components/app/emails/import/vendors/VendorImportWizard.tsx`
- Modify: `web/src/components/app/emails/import/vendors/VendorAccountStep.tsx`
- Modify: `web/src/lib/api/models/app/emails/MailboxVendor.ts`
- Create: `web/src/components/app/emails/import/vendors/ComposioImport.test.tsx`
- Create: `docs/guides/composio-warmup.md`
- Modify: `docs/guides/warmup.md`

**Interfaces:**
- Consumes: existing `/emails/vendors` catalog/create/list/import APIs extended by Task 1.
- Produces: an Add Account `Composio` entry that opens the vendor wizard preselected to `composio`.

- [ ] **Step 1: Write the failing Composio flow test**

Test one API-key field, secret masking after save, active mail-account discovery, provider labels, select-all import, duplicate/unsupported result copy, and warmup-only `5 → 10` explanation.

- [ ] **Step 2: Run the focused web test**

Run: `cd web && pnpm test --run ComposioImport`

Expected: FAIL because the Add Account flow has no Composio entry.

- [ ] **Step 3: Add the minimal preselected vendor flow and docs**

Reuse the existing vendor wizard; do not create a second credential form or API client. Add only preselection, Composio-specific copy, and the warmup-only explanation.

- [ ] **Step 4: Run web verification**

Run: `cd web && pnpm typecheck && pnpm lint && pnpm test --run ComposioImport SenderSelector`

Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add web/src docs/guides
git commit -m "feat: add composio mailbox setup"
```

### Task 7: Verify and deploy safely

**Files:**
- Modify only if required: `/opt/warmbly/docker-compose.override.yml`

**Interfaces:**
- Consumes: Tasks 1–6 and the existing v0.8.9 Compose deployment.
- Produces: custom backend, worker, consumer, and web images with the current images retained as rollback targets.

- [ ] **Step 1: Run repository verification**

Run: `gofmt -w <changed-go-files> && make lint && go test ./internal/pkg/mailvendor ./internal/app/vendorconn ./internal/app/mailboximport ./internal/app/composiomail ./internal/app/email ./internal/app/worker/... ./internal/app/consumer ./internal/repository ./internal/api/handler`

Run: `cd web && pnpm typecheck && pnpm lint && pnpm test --run ComposioImport SenderSelector`

Expected: every command passes.

- [ ] **Step 2: Build versioned local images**

Build only the changed services with a `composio-warmup-<git-sha>` tag and record the current v0.8.9 image IDs before deployment.

- [ ] **Step 3: Apply migration and rolling deployment**

Deploy backend first, then consumer, worker, and web. Confirm all containers are healthy and existing Zoho warmup tasks continue without failures before importing a Composio account.

- [ ] **Step 4: Run the live smoke test**

In the UI, enter the Composio key, discover accounts, import one test Gmail or Outlook account, confirm its `5/+1/10` warmup-only settings, exchange one warmup message with an existing IMAP mailbox, verify token consumption and placement/action handling, and verify the normal sync budget did not increase.

- [ ] **Step 5: Commit deployment-only tracked changes if any**

```bash
git status --short
```

Expected: source branch clean; `/opt/warmbly` retains the prior image references for rollback.
