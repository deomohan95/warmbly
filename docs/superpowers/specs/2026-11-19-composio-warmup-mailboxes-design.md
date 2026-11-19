# Composio Warmup Mailboxes Design

## Goal

Let a workspace connect one Composio project, discover every active Gmail,
Google Workspace, Outlook, and Microsoft 365 connected account in it, and add
those accounts to Warmbly as warmup-only partners.

## Chosen approach

Warmbly will use Composio as a mailbox transport, not as an OAuth-token export.
The workspace enters one Composio API key in the Add Account flow. Warmbly
verifies and seals that key with its existing organization credential service,
lists active mail connections, and lets the user import all or selected accounts.

This is the only approach that provides one-time setup while keeping Composio's
OAuth tokens inside Composio. Connecting each Google or Microsoft account again
in Warmbly was rejected as the hassle this feature is intended to remove.
Discovery-only import was rejected because masked Composio OAuth tokens cannot
power Warmbly's native Gmail or Graph clients.

## Data model

- Reuse `mailbox_vendor_connections` for the organization-owned, encrypted
  Composio API key. Add `composio` to its vendor allow-list.
- Reuse `email_accounts.vendor_connection_id` and `vendor_mailbox_id` to link a
  Warmbly mailbox to the Composio connection and connected-account ID.
- Add one explicit mailbox transport/source value for Composio. The public mail
  provider remains `gmail` or `outlook`; no new inbox provider is introduced.
- Imported Composio mailboxes have campaign capacity `0`, warmup enabled, base
  `5`, daily increase `1`, maximum `10`, and the workspace's normal warmup
  schedule. They cannot be selected for campaign or direct sends.
- The existing organization transfer registration for vendor connections and
  email accounts carries the new rows. Secrets follow the existing include-
  secrets/reconnect behavior.

## Product flow

The Add Account picker gains a Composio option. The flow has three short steps:

1. Enter a Composio API key and save the connection securely.
2. Discover active Gmail and Outlook-family connected accounts. Ignore LinkedIn
   and every non-mail toolkit.
3. Import the selected accounts. Existing workspace addresses and already-linked
   Composio connected-account IDs are skipped and reported, not duplicated.

Re-entering a replacement key updates the same organization connection and
allows the existing mailbox links to recover without duplication.

## Runtime behavior

Workers continue to own warmup execution. For Composio-backed mailboxes they use
a narrow, authenticated backend broker so the API key never reaches a worker.
The broker exposes only the mail operations required by warmup:

- send a warmup message or reply;
- find a specific expected Warmbly warmup message/token;
- report its provider folder/labels when available;
- rescue it from spam/junk, mark read, important, or starred when supported;
- delete or verify removal for retention.

Targeted lookup produces the same durable arrival event used by native mailbox
sync, so token consumption, placement evidence, reply scheduling, engagement,
retention, reciprocity, and pool reachability keep using the existing warmup
engine. Composio mailboxes do not run historical or general inbox sync and do
not consume the normal sync budget.

The existing pool pairing remains authoritative. Its current provider-aware
ranking can use the preserved `gmail` and `outlook` values to add diversity
without a separate Composio pool.

## Failure and security behavior

- The API key is encrypted at rest, is never returned by APIs, and is never
  logged or placed on the worker event bus.
- Backend broker routes validate organization, mailbox, connection, provider,
  connected-account ID, and the exact permitted action before calling Composio.
- A failed or revoked Composio connection marks only its linked mailboxes
  degraded/paused. Native Zoho, Gmail, Outlook, and SMTP/IMAP mailboxes continue.
- Rate limits and transient Composio failures use the existing bounded retry and
  giveback paths. Permanent authentication failures require replacing the key.

## Non-goals

- Campaign or one-to-one sending from Composio mailboxes.
- Full inbox history, unibox import, continuous mailbox sync, or complete mailbox
  health scoring for Composio accounts.
- Importing LinkedIn or generic Composio toolkits.
- Building a generic third-party transport framework beyond the exact Gmail and
  Outlook warmup operations required here.

## Verification

Tests must prove provider filtering, duplicate skipping, sealed-key handling,
campaign exclusion, broker authorization, action mapping for both providers,
targeted arrival admission, and failure isolation. A deployment smoke test must
connect a Composio project, discover accounts, import one test account, exchange
a warmup message with an existing IMAP mailbox, and confirm token consumption
without increasing normal sync usage.
