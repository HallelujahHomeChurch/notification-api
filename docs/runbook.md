# Notification Production Runbook

This runbook covers the current `notification-api`, `notification-worker`,
PostgreSQL ledger/outbox, Azure Service Bus queue, Key Vault secrets, SMTP,
and Web Push providers. See [Production acceptance](#production-acceptance)
for the latest recorded evidence.

Delivery is at-least-once. Each delivery keeps one stable RFC `Message-ID`
across retries so downstream systems can best-effort deduplicate it, but SMTP
cannot atomically commit provider acceptance with the PostgreSQL ledger. A
lost final SMTP response is recorded as `acceptance_unknown` and retried to
avoid silently dropping account verification or password-reset email.

## Resources and safety rules

- Resource group: `alive`
- API Container App: `notification-api`
- Worker Container App: `notification-worker`
- Migration job: `notification-migrate`
- Queue: `notifications-email`
- Key Vault: dedicated `alive-notification-<stable-suffix>` vault
- Immutable image format:
  `alive.azurecr.io/alive/notification-api@sha256:<digest>`

Before changing production:

1. Freeze notification releases and record the incident/change identifier.
2. Record current API/worker image and latest ready revision.
3. Never print `DATABASE_URL`, SMTP/VAPID credentials, encryption/hash keys,
   notification targets, decrypted payloads, action URLs, or tokens.
4. Never replay an ambiguous delivery until provider-side evidence shows it
   was not accepted.
5. Use forward-only migrations. Never down-migrate production.

Discover the generated Service Bus namespace:

```bash
resource_group=alive
queue_name=notifications-email
namespace="$(
  az servicebus namespace list \
    --resource-group "${resource_group}" \
    --query "[?starts_with(name, 'alive-notifications-')].name | [0]" \
    --output tsv
)"
test -n "${namespace}"
```

## Incident triage

1. Confirm the affected template, time window, and whether the symptom is
   rejection, backlog, duplicate risk, or provider failure. Do not collect
   recipient addresses in the incident channel.
2. Check API and worker latest/ready revisions and immutable images.
3. Check API and worker readiness. `/ready` proves only local initialization
   and HTTP responsiveness. Inspect per-replica `dependency_health` heartbeats
   separately for DB and configured Dapr failures; missing logs are unknown,
   not healthy. Queue/provider clients are initialized before HTTP starts,
   but readiness does not send email or request Service Bus management access.
4. Check queue status, active-message count, and DLQ count.
5. Run the non-PII [database health queries](#database-health-queries).
6. Check provider error kind/operation and provider-side acceptance records.
7. Choose the narrowest containment:
   - reject only new intents with `NOTIFICATIONS_DISABLED`;
   - pause delivery by deactivating the worker revision and then setting the
     queue to `ReceiveDisabled`;
8. Reconcile provider acceptance before replaying any `sending`, `failed`, or
   `dead_lettered` delivery.

## Pause and resume

### Pause queue consumption

`ReceiveDisabled` stops receives but still permits the API outbox to publish.
It is the delivery pause control; it does not reject new notification intents.
Always deactivate the worker before changing the queue to `ReceiveDisabled`.
Azure Service Bus reports a disabled entity as a fatal receiver error; leaving
the worker active makes Container Apps restart it until the queue is active.

```bash
worker_revision="$(
  az containerapp show \
    --resource-group alive \
    --name notification-worker \
    --query properties.latestRevisionName \
    --output tsv
)"
az containerapp revision deactivate \
  --resource-group alive \
  --name notification-worker \
  --revision "${worker_revision}"

az servicebus queue update \
  --resource-group "${resource_group}" \
  --namespace-name "${namespace}" \
  --name "${queue_name}" \
  --status ReceiveDisabled \
  --output none

az servicebus queue show \
  --resource-group "${resource_group}" \
  --namespace-name "${namespace}" \
  --name "${queue_name}" \
  --query status \
  --output tsv
```

Do not run a release while the worker is intentionally deactivated.

### Resume queue consumption

Set the queue to `Active`, activate the saved worker revision, and watch queue
depth plus worker readiness:

```bash
az servicebus queue update \
  --resource-group "${resource_group}" \
  --namespace-name "${namespace}" \
  --name "${queue_name}" \
  --status Active \
  --output none

az containerapp revision activate \
  --resource-group alive \
  --name notification-worker \
  --revision "${worker_revision}"
```

### Reject new intents

`NOTIFICATIONS_DISABLED=true` makes `POST /priv/notifications/send` return
`503 NTF_DISABLED`. The check occurs before a new ledger intent is created.
Existing ledger rows, outbox publishing, queued deliveries, and worker
processing continue.

```bash
az containerapp update \
  --resource-group alive \
  --name notification-api \
  --set-env-vars NOTIFICATIONS_DISABLED=true \
  --output none

api_revision="$(
  az containerapp show \
    --resource-group alive \
    --name notification-api \
    --query properties.latestRevisionName \
    --output tsv
)"
az containerapp revision show \
  --resource-group alive \
  --name notification-api \
  --revision "${api_revision}" \
  --query 'properties.{a:active,h:healthState,p:provisioningState}' \
  --output yaml
```

Do not declare containment until this exact revision is active, healthy, and
provisioned. Verify its effective container environment contains
`NOTIFICATIONS_DISABLED=true`, then call `/priv/notifications/send` through an
allowlisted Dapr caller (`account-api` or `engagement-api`) and require
`503 NTF_DISABLED`. Do not use a direct ingress request or spoof
`Dapr-Caller-App-Id`.

This is not a full delivery stop. Use `ReceiveDisabled` when existing
notifications must not reach SMTP. The production release refuses to deploy
while this emergency override is `true`; re-enable it explicitly only after the
incident is resolved.

Re-enable new intents explicitly:

```bash
az containerapp update \
  --resource-group alive \
  --name notification-api \
  --set-env-vars NOTIFICATIONS_DISABLED=false \
  --output none
```

Repeat the exact revision readiness and effective-environment checks. Send one
approved acceptance intent through an allowlisted Dapr caller before declaring
the service re-enabled.

## Credential and secret rotation

Container Apps reference versionless Key Vault secret URLs. Perform rotations
under a change window and restart the affected ready revision after the new
secret version is available.

### PostgreSQL credential

1. Set `NOTIFICATIONS_DISABLED=true`, deactivate the worker, and then set the
   queue to `ReceiveDisabled`.
2. Rotate only the `notification` database role password on the shared server.
3. Build the new URL without logging it and write it to
   `notification-database-url` in the dedicated notification vault.
4. Restart the API revision and verify `/ready`.
5. Activate the worker revision and verify its readiness.
6. Resume the queue, then set `NOTIFICATIONS_DISABLED=false`.
7. Revoke the old credential if the database rotation mechanism allowed an
   overlap.

Never store the URL in shell history, CI variables, or the incident record.

### SMTP credential

1. Pause queue consumption.
2. Rotate the provider credential.
3. Update both `notification-smtp-username` and
   `notification-smtp-password` in the dedicated notification vault.
4. Restart the worker revision.
5. Set the queue to `Active` for a controlled acceptance, send one approved
   non-production recipient message, and inspect redacted logs.
6. Leave the queue active only when the acceptance succeeds; otherwise return
   it to `ReceiveDisabled`.

`/ready` does not connect to SMTP and cannot validate this rotation.

### VAPID private key

1. Pause queue consumption.
2. Generate and retain one matching VAPID public/private key pair.
3. Update `notification-vapid-private-key` in the dedicated vault and
   `VAPID_PUBLIC_KEY` in repository variables together.
4. Restart the worker revision and send one approved Web Push acceptance.
5. Resume the queue only after delivery succeeds.

Changing the VAPID key pair requires browsers to create new subscriptions;
routine rotations therefore keep the existing pair unless it is compromised.

### Encryption and hash keys

The expand migration adds `encryption_key_id` and `hash_key_id` with the
non-null default `legacy-v1`. Before running it, configure the current
`notification-data-encryption-key` and `notification-hash-key` values under
`legacy-v1` in `NOTIFICATION_ENCRYPTION_KEYS_JSON` and
`NOTIFICATION_HASH_KEYS_JSON`, and set both active key IDs to `legacy-v1`.
The legacy single-key environment variables remain a supported upgrade
fallback. While old and versioned settings coexist, each legacy value must
match the corresponding `legacy-v1` keyring entry exactly; startup rejects a
mismatch so rolling replicas cannot write incompatible data under one key ID.
The reviewed active IDs are committed in `infra/production-release.env`; every
plan and apply passes those values explicitly so routine releases cannot reset
a completed rotation.

Do not activate another key ID until the API, store, and worker are all wired
to persist and read key IDs. The keyring-aware release persists active IDs and
reads historical IDs before another key is activated.
Replacing only the old Key Vault values is unsafe:

- the worker needs the current encryption key for every non-purged queued
  payload;
- changing the hash key changes stored request/target hashes, idempotent replay
  comparison, and rate-limit buckets.

Keep every referenced key configured until a preflight confirms no retained
row depends on it. API startup checks retained hash-key references; worker
startup checks non-purged encryption-key references. Keep a previous hash key
configured for at least the longest rate-limit window (currently 24 hours), so
accepted requests continue incrementing both old and new buckets before
retirement. After activating a new key, rollback only to a keyring-aware image.
Keep sending disabled during an emergency reconciliation. Do not improvise a
secret-only rotation.

Managed identities do not have stored credentials to rotate.

## DLQ inspection and safe replay

The Service Bus body contains only `{"deliveryId":"<uuid>"}`. Inspect the DLQ
with Azure Portal Service Bus Explorer in non-locking **Peek** mode. Do not use
automatic resubmit: the old body references a terminal delivery and the worker
will dead-letter it again.

Replay prerequisites:

1. Set the queue to `ReceiveDisabled`, deactivate `notification-worker`, and
   verify that no worker revision is active.
2. Confirm the DLQ body contains one valid delivery ID.
3. Confirm the old database delivery is `failed` or `dead_lettered`.
4. Confirm the payload has not been purged.
5. Reconcile SMTP/provider acceptance. If acceptance is unknown, do not replay.
6. Generate new UUIDv4 values for `new_delivery_id` and `new_outbox_id`.

Run the following through a controlled `psql` session. It does not select or
print recipient, payload, idempotency, or resource data:

```sql
\set ON_ERROR_STOP on
\set old_delivery_id '00000000-0000-4000-8000-000000000001'
\set new_delivery_id '00000000-0000-4000-8000-000000000002'
\set new_outbox_id '00000000-0000-4000-8000-000000000003'

BEGIN;

WITH source AS (
    SELECT old.message_id, old.channel, old.endpoint_ref, old.provider
    FROM notification_deliveries AS old
    JOIN notification_messages AS message ON message.id = old.message_id
    WHERE old.id = :'old_delivery_id'::uuid
      AND old.status IN ('failed', 'dead_lettered')
      AND message.payload_purged_at IS NULL
    FOR UPDATE OF old, message
),
new_delivery AS (
    INSERT INTO notification_deliveries (
        id, message_id, channel, endpoint_ref, provider, status
    )
    SELECT
        :'new_delivery_id'::uuid,
        message_id,
        channel,
        endpoint_ref,
        provider,
        'queued'
    FROM source
    RETURNING id, message_id
),
message_reset AS (
    UPDATE notification_messages AS message
    SET status = 'queued',
        terminal_at = NULL,
        updated_at = clock_timestamp()
    FROM new_delivery
    WHERE message.id = new_delivery.message_id
    RETURNING message.id AS message_id
)
INSERT INTO notification_outbox (id, delivery_id, status)
SELECT :'new_outbox_id'::uuid, new_delivery.id, 'pending'
FROM new_delivery
JOIN message_reset USING (message_id);

SELECT 1 / CASE WHEN (
    SELECT count(*) = 1
    FROM notification_outbox AS outbox
    JOIN notification_deliveries AS replay
      ON replay.id = outbox.delivery_id
    JOIN notification_deliveries AS old
      ON old.id = :'old_delivery_id'::uuid
    WHERE outbox.id = :'new_outbox_id'::uuid
      AND replay.id = :'new_delivery_id'::uuid
      AND replay.status = 'queued'
      AND old.status IN ('failed', 'dead_lettered')
) THEN 1 ELSE 0 END AS replay_guard;

COMMIT;
```

The old delivery remains terminal. The message row is the aggregate current
state and is reset for the new delivery. The API outbox publishes a new broker
message using the new outbox UUID, preserving duplicate-detection semantics.

After the transaction commits:

1. Confirm the new outbox becomes `published`.
2. Keep the worker inactive and set the queue to `Active`.
3. In Service Bus Explorer, receive the exact old DLQ message in PeekLock mode,
   verify its delivery ID again, and **Complete** it immediately. Do not hold
   the two-minute lock while running SQL or investigating provider state.
4. Activate the saved worker revision.
5. Confirm the new delivery reaches one terminal state.
6. If any step is ambiguous, pause again; never create another replay blindly.

## Booking verification and review emails

Enable the private HTTPS listener before enabling the Operations sender. In the reviewed
credential-provisioning change, use `infra/booking-send-secret-access.bicep` for the
dedicated `notification-operations-send-token` secret. Its only readers are the
Notification API and Operations runtime managed identities. Use an independently
generated 32-byte hex value and pin the same version in both services. The
Notification release variable is `NOTIFICATION_OPERATIONS_SEND_SECRET_VERSION`.
Signed booking mail uses the authoritative Account UUID as `subjectAccountId` with resource type `resource_booking`. Anonymous bookings use `visitor_resource_booking` with no account subject. Account erasure blocks subsequent account deliveries across address changes. Unattributed historical intents accept identical retries under the original key.

The prelaunch envelope used `resource_booking` without an account subject. The worker defers these two Operations booking templates before rendering or provider access. A matching replay from the attributed producer can release the original receipt until its original expiry. Account cleanup reports `pending` with `legacy_booking_attribution_unresolved` while an unmatched receipt could belong to a changed mailbox. The hourly retention worker retires expired unmatched receipts in bounded batches. Retry the same cleanup key after reconciliation or expiry. Explicit visitor receipts, attributed bookings and other callers retain their existing policies. Roll out the compatible worker before enabling producer traffic, then verify there are no older consumers for this queue. No production backfill is required for a deployment that has never admitted the prelaunch templates.


An empty pin keeps booking admission disabled. The worker and migration job do
not need this credential.

Admission requires an email address, an opaque challenge or reservation UUID,
a stable `Idempotency-Key`, and the original `expiresAt`. For
`operations.booking-code`, send only the six-digit `code` payload. Send the borrower's
`decision` to `operations.booking-decision`. Send the designated manager's
`event`, `resourceName`, `startsAt` and `endsAt` to `operations.booking-manager`.
For both templates, `change_requested` needs the proposed `startsAt` and `endsAt`
and the still-valid `previousStartsAt` and `previousEndsAt`. Manager `rescheduled`
also needs both periods. See [the contract](openapi.yaml) for allowed events.
Do not include photos, notes or borrower names. The recipient address and template
fields use existing envelope encryption and terminal retention. Keep codes,
recipients and linkable identifiers out of diagnostics. Borrower notices use a
fixed first-party reservation lookup link. The verified guest re-enters their
email there. An optional test worker setting, `NOTIFICATION_BOOKING_TEST_PORTAL=true`,
selects the test domain.

Before activation, exercise all three templates through an isolated provider. Retry
the same committed event and verify its receipt/message ID remains stable. Provider
acceptance may be ambiguous with SMTP; follow existing reconciliation procedures.
For rollback, stop Operations dispatch first, preserve the original deadlines
and queued deliveries, then remove the Notification credential binding via the
release workflow. Restore the last approved versions before resuming dispatch.

## Annual fee notices

1. Deploy the worker that reads `operations.annual-fees` v1 and drain older
   replicas before the API admits this template. The normal release workflow
   enforces this order. Confirm the existing Operations private send credential
   binding without reading its value.
2. Enable `NOTIFICATION_ANNUAL_FEES_ENABLED` only on `notification-api` through
   the reviewed runtime manifest. Keep the separate registration pilot unchanged.
   Enable Operations dispatch last, after the verified Account contact projection
   and this API revision are available. Operations owns the recipient checks.
3. Check admission and provider outcomes separately. A 202 response records
   an intent. Only the application tracks member confirmation. On 429 respect
   Retry-After. Retry an ambiguous admission with the original request and key.
   If the verified address changed or the key conflicts, stop and reconcile.
   Never generate a replacement key to replay an uncertain send.
4. For rollback, stop Operations dispatch first and disable new annual fee
   admissions via the manifest. Accepted notices can still arrive. Keep the
   compatible worker until all accepted messages have settled or expired.
   The original absolute deadline and the 24-hour delivery cap remain in force.

## Message expiry and retention

Authentication messages expire before outbox publish and again before provider
delivery:

- booking code: 10 minutes, capped by the challenge deadline;
- booking decision and manager notices: 24 hours, capped by the original outbox deadline;
- email verification: 24 hours;
- password reset: 1 hour;
- OAuth account-link confirmation: 15 minutes;
- OAuth onboarding code v4: 30 minutes, capped by the caller's original absolute
  `expiresAt`. When `payload.expiresAt` is supplied it must match that deadline;
  email content displays the absolute UTC timestamp. Older callers may omit it
  and retain the 30-minute wording. Historical template versions remain immutable.

The migration backfills existing rows from their original `created_at` and
keeps a conservative 15-minute database default for rows written by a previous
runtime. The keyring-aware API writes the template TTL using the database
clock. Before relying on expiry enforcement, drain and deactivate every legacy
worker revision, then start only expiry-aware workers. After that gate, expired
messages become `dead_lettered` with delivery error code `expired` before a new
provider send.

Sensitive target and payload ciphertext is purged seven days after a terminal
state. Hashes, caller-scoped idempotency metadata, template version, status,
attempt timestamps, and provider receipt metadata are retained for 730 days,
then the message and indexed child rows are deleted in bounded batches. Rate
limit buckets are deleted after their own expiry.

## Database health queries

### Single onboarding email timeline

For an account onboarding incident, run `go run ./cmd/diagnose-notification` from
an approved host inside the production VNet, with a read-only `DATABASE_URL`
and the notification hash keyring in its normal configuration. Pass the known
recipient on standard input and a narrow UTC window with `-from` and `-to`
(RFC3339). Keep the email out of command arguments and shell history; do not
enable shell tracing.
The command returns up to 100 matching `account.oauth-onboarding-code` records
with opaque IDs, create/publish/SMTP-accepted times, outbox/delivery attempt
counts, status and error code. It does not return the recipient, code, token or
message body. The recipient hash is computed in memory using every configured
key version. Retain retired hash keys while their 730-day ledger metadata
remains relevant.

`queueSeconds` measures creation to first Service Bus publish. `smtpSeconds`
measures creation to worker-recorded SMTP acceptance; it does not establish
recipient server or inbox arrival. A missing `publishedAt` or `sentAt` is not
evidence of downstream delay: inspect status, attempts and error code first.
`providerMessageId` is the RFC Message-ID header set by our worker, not an ACS
recipient-delivery event ID.

Run with a secure connection and without shell tracing. These queries return
only counts, statuses, and ages:

```sql
SELECT status, count(*)
FROM notification_messages
GROUP BY status
ORDER BY status;

SELECT
    count(*) AS due_outbox,
    COALESCE(
        max(EXTRACT(EPOCH FROM (
            clock_timestamp() -
            CASE
                WHEN status = 'pending' THEN next_attempt_at
                ELSE lease_expires_at
            END
        ))),
        0
    )::bigint AS oldest_due_seconds
FROM notification_outbox
WHERE (status = 'pending' AND next_attempt_at <= clock_timestamp())
   OR (status = 'publishing' AND lease_expires_at <= clock_timestamp());

SELECT
    count(*) AS due_deliveries,
    COALESCE(
        max(EXTRACT(EPOCH FROM (clock_timestamp() - next_attempt_at))),
        0
    )::bigint AS oldest_due_seconds
FROM notification_deliveries
WHERE status = 'queued'
  AND next_attempt_at <= clock_timestamp();

WITH terminal AS (
    SELECT
        count(*) FILTER (WHERE status = 'sent') AS sent,
        count(*) FILTER (
            WHERE status IN ('failed', 'dead_lettered')
        ) AS failed
    FROM notification_deliveries
    WHERE updated_at >= clock_timestamp() - interval '15 minutes'
      AND status IN ('sent', 'failed', 'dead_lettered')
)
SELECT
    sent,
    failed,
    CASE
        WHEN sent + failed = 0 THEN 0
        ELSE round(100.0 * failed / (sent + failed), 2)
    END AS failure_percent
FROM terminal;
```

`GET /health` is process liveness. `GET /ready` performs a PostgreSQL ping with
a two-second timeout. Both API and worker expose these paths on port `8081`.
Service Bus and SMTP clients are initialized before the HTTP process starts;
readiness intentionally does not send email.

`notification_outbox_delayed age_seconds` measures overdue time since the scheduled
`next_attempt_at` or expired publishing lease, excluding intentional retry waits.

## Initial alert thresholds

These are starting thresholds, not code-enforced SLOs. Re-baseline after live
traffic exists.

| Signal | Warning | Critical |
| --- | --- | --- |
| API readiness | 1 failure | 2 consecutive minutes |
| API rate limited | more than 10 HTTP 429s in 5 minutes | investigate request, recipient, and template volume |
| Oldest due outbox row | 300 seconds | any repeated delayed event |
| Service Bus backlog | any message for 15 minutes | investigate worker/scaler |
| Service Bus DLQ | 1 message | any sustained growth |
| Provider failures | 50% of at least 20 attempts in 15 minutes | auth/TLS or acceptance-unknown immediately |
| Migration execution | n/a | Any non-`Succeeded` terminal result |

Worker scale-to-zero is normal. Do not alert on zero replicas alone. Sustained
active messages, KEDA check failures, restart count, and readiness provide the
actionable worker signal.

Also alert on a non-`Active` queue outside an approved maintenance window and
on an API/worker latest revision that is not the latest ready revision.

The API enforces recipient limits per caller/template/target of one message per
15-minute fixed window (3 minutes for `account.oauth-onboarding-code`) and five per
24 hours, plus `NOTIFICATION_TEMPLATE_DAILY_LIMIT` per caller/template/day
(default `1000`). Tune the template-wide limit from observed legitimate volume;
do not remove it to accommodate a burst. Booking codes use six requests per inbox per hour. Operations also spaces new challenges by one minute. Booking decisions use the template-wide ceiling and an idempotency key for each committed decision.

## Log redaction

Allowed operational identifiers are request ID, message ID, delivery ID,
outbox ID, template ID/version, state, attempt count, and provider error
kind/operation.

Never log:

- target email or SMTP envelope;
- decrypted subject/body or encrypted payload bytes;
- verification/reset URL or operation token;
- idempotency key or raw Service Bus body;
- database URL/password, SMTP username/password, or Key Vault secret value;
- encryption/hash key;
- PostgreSQL dump contents.

Do not enable shell tracing around secrets. Exported logs and SQL results must
be reviewed for these fields before attaching them to an incident.

## Immutable rollback

Rollback is allowed only when the previous binary is compatible with the
current forward schema. Prefer roll-forward when compatibility is uncertain.
Never delete `schema_migrations` rows or execute a down migration.

1. Select the exact previous digest image.
2. Deploy that image to `notification-migrate` with
   `deployRuntime=false provisionPermissions=false`.
3. Start one migration execution and require that exact execution to report
   `Succeeded`.
4. Only then deploy API and worker with
   `deployRuntime=true provisionPermissions=false`.
5. Require both latest ready revisions to use the exact rollback image and run
   the gateway Dapr `/ready` probe.

Use `infra/main.bicep` and the same parameter set/order as
`.github/workflows/release.yml`. Running the older image's migration command is
still forward-only; it does not undo migrations already applied by a newer
release.

During the dedicated-vault cutover, old shared-vault aliases remain in the
Container App configuration while new revisions use distinct `*-v2` aliases.
Do not remove the old aliases or shared-vault notification policies until a
rollback drill has succeeded and the approved rollback retention window has
ended.

## PostgreSQL PITR and disaster recovery

PostgreSQL is shared. Never point all clients at a restored server and never
restore the entire shared server over the source.

1. Keep the queue `ReceiveDisabled`, keep the worker deactivated, and set
   `NOTIFICATIONS_DISABLED=true`.
2. Restore the shared Azure PostgreSQL Flexible Server to a **new server** at
   the approved UTC restore time:

   ```bash
   az postgres flexible-server restore \
     --resource-group alive \
     --name <new-restore-server> \
     --source-server <shared-source-server> \
     --restore-time <ISO-8601-UTC>
   ```

3. From the new server, use `pg_dump --format=custom` for only the
   `notification` database. Store the dump as restricted sensitive data.
4. Create an empty recovery database owned by the `notification` role on the
   intended target server. Run `pg_restore --no-owner --no-acl` while connected
   as `notification`, or add `--role=notification` when the restore operator is
   allowed to `SET ROLE`. Do not overwrite another service database.
5. Verify that application schemas, tables, and sequences are owned by
   `notification`, and verify the role can select, insert, update, and use
   sequences before continuing.
6. Run forward notification migrations against the recovered database and
   execute the health queries.
7. Reconcile ledger, outbox, active queue, DLQ, and SMTP/provider acceptance
   records before changing `notification-database-url`.

Disaster-recovery sending remains disabled until all of the following are
resolved:

- every `sending` delivery is classified using provider evidence;
- pending/publishing outbox rows are matched to queue state;
- active and dead-letter queue delivery IDs are matched to database rows;
- any provider-accepted delivery is marked so it cannot be replayed;
- the restored database uses the matching encryption key.

`NOTIFICATIONS_DISABLED` alone does not stop existing work. Keep the queue
`ReceiveDisabled` and the worker deactivated throughout reconciliation. The
stored SMTP message ID is HHC's stable Internet `Message-ID`, not a provider
acceptance receipt. Use provider logs and the controlled time window; unknown
acceptance means no manual replay.

## Production acceptance

Status: **accepted in production on 2026-09-24**. Release run `35863500375`
deployed digest `sha256:b16ccd6bffb8c42eacb568dd2593ef77593116f592d2f7d08777da36400d6f74`.
After the operational drills, API revision `notification-api--0000040` and
worker revision `notification-worker--0000038` were latest, ready, running,
and using that digest; the queue was `Active` with no active messages.

- [x] Unit tests, PostgreSQL integration tests, and vet pass.
- [x] Bicep and release workflow static validation pass.
- [x] Dedicated notification vault is bootstrapped and
      `scripts/verify-secret-scope.sh` passes.
- [x] The `production` environment limits deployment to protected branches.
      The organization had one member at acceptance time, so the approved
      single-member exception omits a reviewer/self-review gate and retains
      administrator bypass.
- [x] What-if artifact was reviewed before production approval.
- [x] Migration-first digest workflow and exact image readiness gates pass live.
- [x] `SMTP_ADDR`, `SMTP_FROM`, and
      `SMTP_AUTHENTICATION_ENABLED` production repository variables are set.
- [x] Required SMTP, VAPID, and keyring secrets exist in the dedicated vault.
- [x] Production migration job succeeds on the hardened digest.
- [x] Production API and worker latest revisions become ready on that digest.
- [x] Gateway Dapr invocation of notification `/ready` returns the expected
      HTTP status and body.
- [x] Unauthorized Dapr callers are rejected in the deployed environment.
- [x] Real verification and password-reset emails are accepted by the
      production provider for an approved test recipient.
- [x] Logs are reviewed and contain no target, token, URL, payload, or secret.
- [x] Production ledger and broker evidence confirms SMTP and Web Push
      permanent failure, retry exhaustion/expiry, and DLQ behavior.
- [x] Queue pause/resume and `NOTIFICATIONS_DISABLED` are exercised. The
      kill-switch created no ledger intent; the resumed Account acceptance
      delivery increased `sent` from 101 to 102 with no due outbox or delivery.
- [x] The safe DLQ replay guard is exercised without duplicate provider send.
      The sole broker DLQ item had a terminal `permanent` delivery and purged
      payload, so the required reconciliation correctly refused replay before
      any mutation. A future eligible item must still follow the full replay
      procedure above.
- [x] All repo-managed alerts and ownership are deployed, and the configured
      action-group test notification was submitted successfully.
- [x] Rollback was migration-first tested on digest
      `sha256:74b6a33f4ad599a44fa05dbb8828828f7c622a8b64cc6a6601df65824de75b22`
      with gateway Dapr readiness, then roll-forward restored the accepted
      digest and repeated the readiness check.
- [ ] Shared-vault notification policies and old aliases are removed in a later
      approved cleanup release after the rollback retention window. This is an
      intentional post-acceptance cleanup item, not an Account cutover blocker.

Do not begin the production `account-api` cutover until every blocking item is
completed and recorded. The explicitly deferred shared-vault cleanup above is
non-blocking until its separately approved retention window ends.

## SMTP quota and acceptance safety rollout

This change requires a separately approved normal release. Deploy the additive migration, API and worker producer before an Engagement consumer that checks `safeToRetry`; never enable the new retry consumer first unless conservative refusal of legacy Email retries is intended. Capture the old revision and ensure no legacy worker revision remains active before claiming complete attempt evidence. Mixed writers/legacy messages remain unproven; rollback does not remove attempt history or authorize replay. No historical failed email is automatically requeued.

The shared budget is for this Notification database's SMTP provider. Other clients in the same ACS subscription can consume the same external quota. Confirm the actual minute/hour quotas before raising defaults; current hourly quota was read as 100 on 2026-10-18. Reserve settings protect transactional capacity from campaign sends. A quota wait creates a scheduled outbox retry and does not consume the general-error budget. Known SMTP throttling establishes a shared exponential cooldown with jitter; original expiry still bounds retries.

Before a campaign replay, reconcile the original Internet Message-ID with provider acceptance. `safeToRetry=false` or missing is never permission to resend. This includes legacy history, DATA transport uncertainty and abandoned/incomplete attempt starts. Do not use the generic SQL DLQ replay above for campaign messages: a terminal failed Engagement recipient will fail final eligibility. Use an approved safe recipient allow-list through Engagement, retaining consent, publication, expiry and entitlement checks. Reopening a generation changes the Internet Message-ID; that header does not guarantee deduplication. A provider support reconciliation does not by itself modify legacy safety flags. Any manually reviewed recovery requires a separate bounded preview/approval.

Per-attempt metadata is in `notification_email_attempts`: delivery/attempt IDs, timestamps, bulk classification, outcome, stage, SMTP/enhanced numeric codes. `started` is conservatively uncertain until a durable outcome exists. No raw response, target or payload belongs in logs/evidence.

### Template reader and writer release order

The release workflow updates the worker image first, verifies its ready image,
and waits for the previous worker replicas to drain before the API can persist
new template versions. If the API rollout fails after the reader is ready,
rollback restores the previous API and retains the compatible worker: it must
still settle messages already persisted with the new version.

Deploy Notification v4 support before Account supplies OAuth `payload.expiresAt`.
For a later manual rollback, restore the older Account payload contract before
rolling back Notification API. Keep a v4-capable worker until every v4 message is
terminal; do not restore a worker that cannot render persisted versions.

## SES preparation and rollback boundary

Before selecting SES, review the exact Entra issuer/audience/subject and dedicated
worker role policy using a real workload token without logging it. Trust only that
worker identity and approved sender/configuration set; never trust a tenant-wide
subject. Provision and verify sender authentication, authenticated feedback and
suppression, monitoring, regional production access and sufficient sending quota
separately. No application setting establishes any of these gates.

Validate the full temporary-credential path and required delivery/capacity tests
before provider cutover. Keep existing SMTP infrastructure and secrets available
for a reviewed rollback. Fence/drain sender workers and reconcile accepted/unknown
attempts before switching providers. Do not implement automatic fallback after a
timeout. Additive receipt columns may remain during rollback, but an old worker
must not recover SES attempts using synthetic SMTP message IDs; roll back by a
forward fix using the receipt-aware worker. Revoking Entra trust alone does not
invalidate already-issued STS credentials: fence workers and revoke AWS role
permissions/sessions as required by the incident.

## SES feedback operations

Owner: HHC platform maintainers; designated application contact is tracked in the
private rollout record. Keep `EMAIL_PROVIDER=smtp` and the SES configuration set
paused until the migration acceptance gates pass. Do not submit SES production
access by asserting an unmerged or unconfigured feedback consumer is operational.

SES → encrypted standard SNS topic → encrypted SQS → existing worker → PostgreSQL.
The worker uses the existing Azure identity and scoped STS role; it cannot publish,
purge queues, or read/delete the DLQ. Resource policies explicitly deny direct
publish/send, including same-account identities. Do not substitute arbitrary SQS
URLs or forward an HTTP body to this consumer. SNS signatures are not an HTTP
trust boundary here: the restricted queue and service-only policies are required.

Before enabling the listener, verify both queues, their redrive policy, the
non-raw subscription, exact SES destination, consumer IAM policy, encrypted
storage and the existing Azure action-group route. The worker checks queue ARN
and DLQ association at startup. Main-queue payload retention is four days and DLQ
retention fourteen days; SNS managed-endpoint retry can retain messages for up to
23 days before delivery exhaustion. These external copies can contain recipient
addresses, mail headers and unsubscribe tokens. Restrict operator access, never
copy raw bodies into logs/tickets, and include them in privacy/incident handling.
Database feedback metadata follows parent-message 730-day retention; local
technical blocks have no automatic expiry pending retention-policy approval.

- `ses_feedback_poll_failed`, `ses_feedback_persist_failed`,
  `ses_feedback_rejected`, `ses_feedback_health_failed`: investigate federation,
  IAM, schema, queue provenance/correlation, and provider format without logging
  raw payloads. Disable sending first if feedback safety cannot be maintained.
- `ses_feedback_dlq_nonempty`: emitted at least once per minute while the listener
  sees a backlog. Inspect only with approved restricted operator access. Repair
  the cause and use a reviewed replay procedure; the deny-direct-send policy
  intentionally prevents arbitrary re-injection. Never replay the original email.
- `ses_feedback_suppression_applied`: review a permanent bounce or complaint.
  The Azure feedback alert routes these markers to the existing action group.
  Inspect SES reputation metrics as well; pause campaigns if reputation degrades.
  No newsletter resubscribe, late delivery or provider rollback clears a block.

When rolling back, fence API admission and drain/stop send workers, reconcile
accepted/unknown receipts, then change API and worker provider configuration
through the normal release workflow. Pending provider-mismatched work goes to
DLQ for explicit review, never automatic cross-provider retry. Retain additive
schema and a receipt/suppression-aware binary; older binaries bypass these safety
checks. Keep feedback ingestion running for delayed SES events after switching
back to SMTP. Revoking Entra trust alone does not revoke issued STS credentials.

Local tests prove parsing, durable idempotency, HMAC suppression/rotation,
unknown-receipt reconciliation and no resurrection after Account erasure. They
do not prove AWS event delivery, the final alert receiver, or inbox arrival.
A future approved live test must prove all three before SES cutover. No test or
simulator email is authorized by this runbook.

## Exchange Online cutover gates

The [Exchange Online ADR](adr/0001-exchange-online-delivery-target.md) records the target. Complete the [readiness inventory](reviews/2026-11-10-notification-exchange-readiness.md), including mailbox, effective rights, daily recipient budget and compatible rollback revisions, before requesting a cutover preview.

1. Verify old status readers and release compatible readers before enabling optional receipt fields. Deploy the additive delivery schema and compatible worker with Graph dispatch disabled. Check SMTP and Web Push with isolated fixtures before requesting live acceptance.
2. Review the scoped worker identity, mailbox feedback reader, queue wake and repair, quota windows and mixed-version fencing. Keep the ACS hourly gate for ACS-pinned work and require Graph-specific budget settings only when Graph is enabled.
3. Under separate authorization, pause new email admission and dispatch, keep Web Push running, and drain in-flight email. Classify queued, accepted, uncertain and expired attempts. Keep accepted attempts closed. Allow re-pinning only for unexpired, provably unsubmitted or definitively rejected attempts covered by the approved preview.
4. Fence older workers from Graph-pinned deliveries. Run a canary with approved recipients before restoring transactional traffic. Resume bulk after feedback correlation and daily headroom are verified. Observe worker/queue health, retry delays, unknown outcomes and durable receipt recovery.
5. For rollback, pause and drain the affected email lane and restore a compatible worker and API pair through the release workflow. Keep additive schema and durable receipts. Keep bulk unknowns in reconciliation and bound transactional unknown retries to their pinned provider and original expiry.
6. Before retiring ACS, confirm that live, retryable, and in-flight ACS pins have drained and no deployment or rollback path still requires the resource. Use the observation window approved for the rollout. Retain historical receipt readers and review the exact resource deletion plan.

### Graph admission foundation

The additive Graph budget uses the existing fenced attempt ledger and a separate
budget row. For the single approved sender mailbox, it reserves at most 25
submissions in a rolling minute, with at most 20 for bulk, and applies a
configured rolling daily budget. The local foundation counts every candidate
recipient conservatively. ACS and SES retain their legacy minute and hourly
window and separate cooldown. A started or uncertain attempt consumes a Graph
reservation. An expired permit that is known to have reached no provider call
is deferred. An unrecorded finish retains a bounded in-flight hold.

The Graph adapter prepares MIME and the explicit managed-identity
token before reserving a permit. The worker checks the permit immediately
before the prepared HTTP POST. A 403 records a durable Graph-only configuration
halt. Any eventual operator reset requires evidence of repaired mailbox rights,
a reviewed preview and authorization. A restart alone cannot resume submissions.
Review worker and API controls independently before each change.

| Process | Reviewed configuration |
| --- | --- |
| Worker | `NOTIFICATION_GRAPH_WORKER_ENABLED=true`, `NOTIFICATION_GRAPH_SENDER_MAILBOX_ID`, `NOTIFICATION_GRAPH_WORKER_CLIENT_ID`, `NOTIFICATION_GRAPH_FROM`, optional `NOTIFICATION_GRAPH_FROM_NAME`, positive `NOTIFICATION_GRAPH_DAILY_BUDGET`, and optional smaller `NOTIFICATION_GRAPH_DAILY_RESERVE`. Keep the existing legacy `EMAIL_PROVIDER`. |
| API | Use `EMAIL_PROVIDER=graph-transactional` for transactional mail or `EMAIL_PROVIDER=graph` for all email. Set the same `NOTIFICATION_GRAPH_SENDER_MAILBOX_ID`. The API requires only the mailbox pin and rejects worker identity mode. |

Release the Graph-capable worker with its named identity before changing API
admission. In `graph-transactional` mode the API pins new transactional mail to
Graph and new bulk mail to SMTP. Keep the worker's legacy provider set to
`smtp` in this mode. Returning API admission to `smtp` affects new work.
Keep Graph dispatch available until existing Graph pins have drained or been
reconciled.

After bulk admission has moved and all SMTP/SES deliveries have drained, set
the worker's `EMAIL_PROVIDER=graph` with Graph dispatch enabled. This mode
starts without SMTP or SES credentials and continues Web Push delivery. Any
remaining legacy pin stays queued on its original provider until its expiry
or the legacy worker configuration is restored.

Set the worker's optional `NOTIFICATION_GRAPH_REPLY_TO` to a single monitored
support address. Keep `NOTIFICATION_GRAPH_FROM` and the mailbox pin on the
dedicated sender. During the canary, reply from Gmail and Outlook and confirm
that the support inbox receives both replies.

The worker routes each delivery by its persisted provider and validates the
exact mailbox before obtaining a token. Existing SMTP/SES pins retain their
provider and budget. Graph batch deliveries use the shared Graph budget and
retain the existing eligibility and technical suppression checks.

Confirm a producer-to-provider p95 of at most 10 seconds with 10,000 bulk
deliveries already queued and a Web Push lane present before enabling Graph bulk.
The existing FIFO route provides no transactional priority for messages already
in the broker. If the shared queue misses the fixture, review and rebase the
existing queue isolation proposal before changing topology. Confirm connection
headroom, queue ownership, and old/new worker fencing in a separate preview.

The adapter sends one base64 MIME POST to the immutable sender mailbox. A 202
means Graph accepted submission, with no provider message ID in the response.
Use the existing provider failure telemetry for Graph errors. A 429 applies
Retry-After, and ambiguous transport/server errors enter the existing
same-provider acceptance policy. [Graph sendMail](https://learn.microsoft.com/en-us/graph/api/user-sendmail?view=graph-rest-1.0) · [Graph throttling](https://learn.microsoft.com/en-us/graph/throttling)

### Graph feedback foundation

The source-only feedback consumer requires an already verified page from the
approved mailbox reader. It rechecks the durable delivery mailbox pin, Graph
attempt and recipient HMAC, then commits matched evidence with the
encrypted checkpoint, and deduplicates page replay. A stale checkpoint cannot
overwrite current state. A provider-expired cursor triggers one bounded resync
attempt per poll. Matching started or unknown attempts defer the whole page for
up to two minutes while acceptance can settle. Older unresolved attempts need
manual reconciliation and do not create feedback or suppression. After the
cursor advances, an authorized operator can reread the retained dedicated
mailbox for the bounded incident time window and compare the candidate with the
original attempt and provider message trace. Record only the sanitized
reconciliation result. Keep the shared cursor and the original send unchanged.
Manual evidence import requires a separately reviewed and authorized path. Delivery
metadata follows existing retention, and recipient
erasure prevents new evidence attribution. Encrypted cursors retain their key
reference until checkpoint retirement or rotation.

Graph polling stays disabled. Before wiring it, obtain separately approved
sanitized samples for authenticated hard bounce, temporary delay, redirected
recipient, duplicate/replay, and forged DSN. Verify which Graph mailbox,
message provenance, original submission and recipient fields are reliable.
Implement bounded parsing and host-bound delta reads only after those facts
are established with the scoped reader identity. The current store consumes
verified evidence only and writes no technical suppression. During an approved
cutover without automated feedback, use Exchange message trace for incident
reconciliation. A Graph 202 records acceptance and does not prove inbox delivery.

### Provider and reader compatibility

The Graph admission path stores the canonical mailbox ID with the
delivery. Idempotent requests retain their original provider and mailbox pins.
A prepared Graph worker checks the exact mailbox before token acquisition and
checks it again with the submission permit. A legacy worker that receives a
Graph-pinned message refuses submission and can dead-letter it. Rollout must
keep those messages away from old consumers. The pin check cannot replace
the queue fence or a drain.

The local pipeline covers the private send request, durable outbox, fake
broker/provider, accepted receipt recovery after a failing sent-state write,
caller-scoped status, Web Push separation and Account cleanup. Status evidence
remains off by default. Existing receipts remain readable. Effective configuration, live Service Bus
behavior, mailbox rights, feedback, fair queue latency and real delivery require
separate validation.

### Cutover evidence and rollback decisions

This checklist prepares a future change. Current release manifests leave Graph
admission and dispatch disabled.

- Record the approved change and test purpose. Capture the exact serving API and
  worker image/revision, effective SMTP/SES pins, pending and dead-lettered work,
  in-flight leases, active queue consumers and compatible rollback artifacts.
- Verify the Account and Engagement reader evidence and release compatible
  readers before enabling optional delivery evidence. Confirm migrations, exact
  mailbox and managed identities, scoped positive and negative access tests,
  sender alignment, actual approved daily budget, feedback recovery and scoped
  delivery correlation. Record the 10,000-bulk plus Web Push p95 result and
  mixed-revision connection budget. Leave the cutover pending while evidence is
  missing.
- For an authorized future pause, set `NOTIFICATION_EMAIL_PAUSED=true` on
  both the API and worker. The API rejects new email admission and returns the
  original result for a matching idempotent replay. Its dispatcher holds queued
  email while continuing expiration and Web Push.
  The worker returns already-brokered email to the durable outbox and restores
  any previously recorded acceptance. Verify the pause on every active revision,
  then record zero in-flight sends before classifying pending work. Verify
  that old workers cannot claim Graph-pinned work before the reviewed
  transition. Pin the approved sender mailbox for new Graph admissions.
- Run the authorized canary and verify durable acceptance, actual arrival and
  feedback independently. Restore transactional traffic first. Restore bulk
  after feedback, queue latency and external-recipient headroom pass.

| Delivery evidence at drain | Disposition |
| --- | --- |
| Accepted receipt, including a Graph 202 without message ID | Preserve the receipt and terminal state. |
| Started, incomplete or ambiguous bulk attempt | Hold for reconciliation without an automatic retry or provider change. |
| Ambiguous transactional attempt | Retain bounded retries on its existing provider and mailbox pin under the original expiry. |
| Eligible, unexpired, provably unsubmitted or definitively rejected | Permit a reviewed re-pin only after the approved dry run and current eligibility checks. |
| Expired, revoked or suppressed | Leave terminal and retain policy and receipt evidence. |

On rollback, pause the affected email lane and drain the active sender. Restore
only an API/worker pair that can read retained receipts and the current schema.
Keep unresolved Graph pins away from legacy consumers. Restore legacy admission
only after the reviewed routing fence and preserved pin evidence are verified.
Repeat private API, queue, worker and Web Push checks and record the actual
rollback revisions. Leave provider selection or optional status fields disabled
if their acceptance evidence is missing.

ACS retirement follows the reviewed resource preview after active and retryable
ACS pins have drained. Preserve historic receipts and record the replacement
rollback path before deleting the provider resources.
