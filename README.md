# notification-api

Internal notification delivery service for HHC account, engagement and resource booking workflows.

## Local Development

Run PostgreSQL migrations, then start the API and worker as separate processes:

Set `MIGRATION_DATABASE_URL` to the dedicated local `notification_migrate` login with CONNECTION LIMIT 1, migration ownership and no administrative role flags.

```bash
cp .env.example .env
set -a && source .env && set +a
DATABASE_URL="$MIGRATION_DATABASE_URL" go run ./cmd/notification migrate
go run ./cmd/notification api
go run ./cmd/notification worker
```

The durable runtime requires PostgreSQL and Service Bus. For local development,
use the Azure Service Bus emulator through `SERVICEBUS_CONNECTION_STRING`.
Worker mode also requires SMTP and VAPID configuration; there is no log-only
delivery fallback.

## Azure Queue Mode

Production uses managed identity:

```bash
QUEUE_DRIVER=servicebus
SERVICEBUS_NAMESPACE='alive-notifications.servicebus.windows.net'
SERVICEBUS_QUEUE_NAME=notifications-email
```

Development can instead set `SERVICEBUS_CONNECTION_STRING`. The API requires
send permission and the worker requires receive permission.

## Family invitations

The Account-only `account.family-invitation` email uses an empty payload and
a fixed link to the signed-in family list. The account resource and subject
both identify the recipient. Delivery expires after 24 hours or at the
invitation deadline, whichever comes first. Deploy the reader before Account.

## Runtime Modes

```text
notification-api api
notification-api worker
notification-api migrate
```

`api` serves the private HTTP API and runs outbox/retention loops. `worker`
consumes PeekLock deliveries and serves private health endpoints. `migrate`
runs embedded PostgreSQL migrations once and exits.

Configuration is validated per command:

- `migrate`: `DATABASE_URL`
- `api`: database, encryption/hash keys, allowed callers, and Service Bus
- `worker`: database, encryption key, Service Bus, SMTP, VAPID settings, and the
  dedicated 32-byte hex `NOTIFICATION_WORKER_ELIGIBILITY_TOKEN` for the
  Engagement eligibility HTTPS request

Production always rejects the development caller header and Service Bus
connection strings; managed identity uses `SERVICEBUS_NAMESPACE`.

Email delivery is at-least-once. Retries reuse a stable Internet `Message-ID`,
while the PostgreSQL idempotency key prevents duplicate notification intents.
SMTP does not provide an exactly-once delivery guarantee.

Web Push uses `engagement.web-push`, a `web_push` target containing serialized
`PushSubscription` JSON, and a payload with `title`, `body`, and optional
`actionUrl`. HTTP 404/410 permanently invalidate the endpoint; HTTP 429 and
5xx responses use the existing durable retry policy.

## Engagement status over private HTTPS

The API starts a second listener on port 8082 only when
`NOTIFICATION_ENGAGEMENT_STATUS_TOKEN` is set to a dedicated 32-byte credential
encoded as hex. Private HTTPS terminates at internal ingress for that port.
The listener serves only authenticated `GET /priv/notifications/{messageId}`
for `engagement-api`. Keep Dapr on port 8081 for enqueue, cleanup, and existing
status callers. Ordinary releases leave the second listener disabled.

## Booking email over private HTTPS

Operations sends booking verification codes, borrower notices and manager alerts to
the private `POST /priv/notifications/send` listener. It authenticates with
`X-HHC-Notification-Operations-Token`. The three [transactional templates](docs/openapi.yaml)
use `operations.booking-code` for a six-digit code, `operations.booking-decision` for
the borrower's status or reminder, and `operations.booking-manager` for a designated
manager's resource and time details. A pending reschedule shows both the original
reservation and the requested time. The receipt leads to the member and guest
reservation lookup at [My reservations](https://booking.alive.org.tw/reservations).
Signed booking mail uses the authoritative Account UUID as `subjectAccountId` with resource type `resource_booking`. Anonymous bookings use `visitor_resource_booking` with no account subject. Account erasure blocks subsequent account deliveries across address changes. Unattributed historical intents accept identical retries under the original key.

Set `NOTIFICATION_BOOKING_TEST_PORTAL=true` on a test worker to use
[the test portal](https://booking-test.alive.org.tw/reservations).

## Registration verification and member notices

Email admission for the registration pilot defaults to off. Keep
`NOTIFICATION_REGISTRATION_MAIL_ENABLED` off until a worker supporting both
[registration templates](docs/openapi.yaml) is serving and a separate activation
is approved. Only Operations can enqueue via the existing private HTTPS send
credential. Enable Operations dispatch last. Stop it first for rollback and
disable new admissions. Existing intents keep their expiry and remain eligible
until terminal or expired. Drain before retiring a compatible worker.

A guest receives an opaque one-time proof bound to a single draft. The member
notice points to My registrations without naming an event or a participant.
Never log the request body, mailbox, proof or receipt. A 202 receipt confirms
admission only. Validate provider and inbox behavior separately.

## Annual fee notices

`operations.annual-fees` v1 accepts email only through the existing Operations
private HTTPS send credential. The API gate `NOTIFICATION_ANNUAL_FEES_ENABLED`
defaults to false. The runtime manifest enables it on `notification-api` alone.
The pilot gate `NOTIFICATION_REGISTRATION_MAIL_ENABLED` remains independent.

Operations checks the current publication, recipient eligibility, confirmation
state and verified address. Send the receiving Account UUID as `subjectAccountId`
and a distinct delivery UUID as the `event_registration` resource ID. The only
payload field is `notice`, either `published` or `reminder`. Fixed zh-Hant and en
text directs the recipient to review their statement in My registrations.
The email contains no participant names, amounts, event names, links or payment
instructions. A 202 receipt records admission only. The member confirms in the
signed-in application.

Preserve the original address, payload, locale, IDs, idempotency key and
`expiresAt` on retry. The deadline is capped at 24 hours. The standard
per-recipient, per-template and provider quotas apply to both notice kinds.
See [activation and recovery](docs/runbook.md#annual-fee-notices).

## API

Internal endpoint:

```http
POST /priv/notifications/send
Dapr-Caller-App-Id: account-api
Idempotency-Key: account.verify-email:<operation-id>
Content-Type: application/json
```

```json
{
  "templateId": "account.verify-email",
  "channel": "email",
  "target": {
    "type": "email",
    "address": "user@example.com"
  },
  "locale": "zh-Hant",
  "payload": {
    "verifyUrl": "https://account.alive.org.tw/verify-email?token=..."
  },
  "resource": {
    "type": "account",
    "id": "user-id"
  }
}
```

See `docs/openapi.yaml` for the complete private contract.

Web Push example:

```json
{
  "templateId": "engagement.web-push",
  "channel": "web_push",
  "target": {
    "type": "web_push",
    "address": "{\"endpoint\":\"https://push.example/...\",\"keys\":{\"p256dh\":\"...\",\"auth\":\"...\"}}"
  },
  "locale": "zh-Hant",
  "payload": {
    "title": "最新消息",
    "body": "教會近況與重要公告",
    "actionUrl": "https://www.alive.org.tw/zh-Hant/news"
  },
  "resource": {"type": "campaign", "id": "campaign-id"}
}
```

## Production Operations

See the [production runbook](docs/runbook.md) for incident triage, queue and
kill-switch controls, credential rotation, DLQ replay, rollback, PostgreSQL
PITR/DR, alerts, and log-redaction requirements.

The [production acceptance checklist](docs/runbook.md#production-acceptance)
is the release gate for the notification dependency. Do not begin the
production `account-api` cutover until that checklist is complete. Static and
local verification do not constitute live acceptance.

## Checks

```bash
go test ./...
go vet ./...
go build ./cmd/notification
docker build -t notification-api:local .
```

## Application logging

`LOG_LEVEL=debug|info|warn|error` defaults to `info`; invalid values stop
startup. This controls application slog and default standard-log output.
Persisted audit records remain independent of this setting.

Provider success/failure events use their existing dedicated logger at every
application level: the live provider failure ratio still requires both counts.

## SMTP quotas and acceptance safety

All production SMTP workers reserve a shared PostgreSQL quota slot before sending. Defaults are 20 attempts/minute and the verified ACS quota of 100 attempts/hour, with 5/minute and 20/hour reserved for non-campaign messages. `SMTP_EMAILS_PER_MINUTE`, `SMTP_EMAILS_PER_HOUR`, `SMTP_TRANSACTIONAL_RESERVE_PER_MINUTE`, and `SMTP_TRANSACTIONAL_RESERVE_PER_HOUR` override these validated values; minute defaults are conservative and are not a claim about the actual ACS minute quota. Windows count provider starts, including rejected and unknown attempts, conservatively. Capacity unavailable and provider-wide cooldowns defer through the existing outbox, without consuming the five-general-failure budget or blocking Web Push. Original message expiry remains authoritative.

Each Email claim records sanitized attempt outcomes; no target, content or raw SMTP response is copied. Campaign sends stop on unknown/incomplete acceptance for reconciliation; account messages retain the existing at-least-once retry policy. Accepted-attempt evidence recovers a failed receipt write without sending again. Attempt rows cascade with the parent delivery under existing 730-day message retention.

The existing caller-scoped status GET adds `safeToRetry`. Only complete, retained, unexpired, definitively rejected Email history can return true; legacy, accepted, ambiguous or incomplete history returns false. Missing fields must be treated as false by consumers. No historical failures are replayed by this migration or worker change.

### SES transport foundation (cutover disabled)

SMTP remains the default. The worker can select `EMAIL_PROVIDER=ses` with
`SES_REGION`, `SES_ROLE_ARN`, `AZURE_CLIENT_ID`, `SES_ENTRA_TOKEN_SCOPE`,
`SES_FROM`, and `SES_CONFIGURATION_SET`. These are non-secret identifiers.
SES mode does not require SMTP configuration. It uses only the named Azure
managed identity, exchanges its scoped Entra token with regional STS, and caches
short-lived AWS credentials. AWS profiles, environment access keys and human
SSO sessions are not credential fallbacks. SES SMTP credentials are not used.

The SES client makes one API attempt per durable worker attempt. Credential
acquisition failures happen before submission; a transport failure after invoking
SES is conservatively acceptance-unknown. There is no automatic SMTP failover.
The existing ambiguous-acceptance policy still applies. SES acceptance means
queued by the provider, not delivered to an inbox. Raw MIME retains application
headers, but SES may replace Message-ID; the actual SES receipt and a non-personal
`hhc_delivery_id` message tag support later feedback correlation.

Migration 007 adds provider receipts to the email-attempt ledger. Existing SMTP
rows retain their legacy recovery representation. A process crash after recording
SES acceptance restores the actual receipt without sending again. Never replay
uncertain sends or run old SMTP workers against SES traffic during rollback;
fence and drain workers, reconcile uncertain attempts, then explicitly select the
previous provider through the normal release workflow.

This foundation does not provision trust, sender/DKIM, configuration sets or
feedback ingestion, raise quotas, change queue priority, activate SES, or enable
login verification. Those controls and live delivery acceptance remain required
before production cutover. Existing conservative pacing settings are unchanged;
selecting SES alone does not meet campaign/OTP throughput targets.

### SES feedback and technical suppression (activation disabled)

With `SES_FEEDBACK_QUEUE_URL`, `SES_FEEDBACK_DLQ_URL`, `SES_FEEDBACK_TOPIC_ARN`
and the federation settings present, the existing worker also consumes a private
SNS-to-SQS feedback queue. This can run while `EMAIL_PROVIDER=smtp`; blank
feedback settings preserve current startup. Both API and worker must use the
same provider selection because each intent pins its provider when created.

Migration 008 adds minimal event metadata, address HMAC blocks and retained-key
target aliases. The consumer validates the queue/account/topic/configuration-set
and matches the real SES receipt or a reserved uncertain SES attempt before
committing feedback. Only committed events are deleted; errors reach the DLQ.
Duplicate events are idempotent, conflicting duplicate IDs are rejected, and a
late delivery event does not remove a complaint or permanent-bounce block.
Unknown acceptance is reconciled without replaying the email.

Technical blocks apply to every Email template and both providers, independently
of newsletter consent. Temporary bounces do not create permanent blocks. HMAC
aliases preserve blocks across key rotation; key retirement fails while references
remain. Explicit verified Account erasure clears local matching HMACs; late
feedback cannot recreate erased identity data. SES-side suppression is separate.
No public callback, full provider payload or recipient address is stored in the
feedback ledger. See [feedback operations](docs/runbook.md#ses-feedback-operations).

The resource PR and runtime configuration must be reviewed and released before
these controls can be described as operational. This change does not enable SES,
change pacing or implement the deferred login-security features.

The migration Job now references `notification-migrate-database-url`, role `notification_migrate` (cap1).
API and persistent-worker credentials stay separate. This configuration is a
pending dependency: provision the capped login/secret and its narrow identity
read permission with Job admission paused before release. No credentials or
role assignments were created here; see azure-infra PR144 for the operator
preview and inventory verification.

## Release image handoff

PR CI builds and scans one `linux/amd64` image, then retains its image and governance
artifacts for seven-day release admission. The production Verify job admits a
complete successful CI run for the merged tree, validating the PR association,
synthetic parents and immutable artifact IDs. The plan job loads the scanned
image, checks the archive/commit/platform identities, pushes it to ACR and
verifies the immutable registry manifest config digest before planning.
If matching evidence is unavailable, run CI on the exact main commit before
retrying production release.

The release retains immutable image identity evidence before reading live state.
Recovery of a verified publication that failed at state capture checks the
original release receipt, source and exact registry digest. Releases using the
previous same-run image format retain their existing recovery path.
Migration, worker rollout, health gates and rollback remain in the release flow.

CI executes integration packages serially (`go test -p 1`): migration fixtures
share a database-wide advisory lock even when their schemas differ. This keeps
the existing lock deadline assertions meaningful; all cases still run once.

## Application health and dependency diagnostics

Application liveness/readiness describes the initialized HTTP process, not remote
dependency availability. Startup validation remains mandatory; shutdown uses the
existing HTTP drain and owned worker cancellation/join. A DB, Redis or Dapr outage
does not make a responsive initialized API unready. Actual business requests
retain their existing authorization, durability and fail-closed behavior.

An independent runtime worker checks each dependency with its own two-second
deadline, once per 30-second cycle without overlapping probes. In API mode it
emits an initial sample, outcome changes and a five-minute heartbeat (including
unchanged failures). It emits
`dependency_health` with `dependency`, `outcome` and `elapsed_ms`; no raw errors,
DSNs, tokens or response bodies are logged. Outcomes are `ok`, `deadline`,
`cancelled` and `unavailable`. DB is monitored in every serving mode.
The retired Dapr sidecar is no longer probed.

Keep `LOG_LEVEL=info` to retain baseline/recovery heartbeats; dependency failures
are Warn. `dependency_monitor_stopped` records the worker exit. Alert on a missing
API per-replica heartbeat for more than six minutes while the replica is expected to
serve; silence is unknown, not healthy. These logs complement request/trace and
platform sidecar lifecycle evidence and never determine AP probe responses.
Alert deployment and production acceptance remain separate from this source change.

## HTTP diagnostic correlation

API responses and request context share a single `X-HHC-Request-ID`: one supplied
ASCII `[A-Za-z0-9._:-]{1,128}` value, or a generated 128-bit random ID for missing,
duplicate or invalid input. Only one valid lowercase version-00 `traceparent`
with nonzero trace/span IDs and flags `00`/`01` enters diagnostic context.
Supplied headers remain
unchanged for independent audit-provenance validation; diagnostic IDs never
establish caller identity or replace required supplied audit evidence.

Standalone worker dependency logging retains its existing 30-second events;
its missing-heartbeat threshold remains 90 seconds. API monitoring silence beyond
six minutes (five-minute heartbeat plus sampling/ingestion allowance) is unknown,
not healthy. LOG_LEVEL filtering remains unchanged; retain info for heartbeats.

## Immutable image scan evidence

PR CI scans the built image once into Trivy JSON before artifact export. The same validated report gates fixable High/Critical vulnerabilities and
summarizes unfixed findings. High/Critical secrets also block without printing
matched content. Malformed reports, wrong image/version and scanner failures block.
The pinned scanner, vulnerability DB metadata, source dependency scan and image scan remain. Exact CI artifact identity and post-push image identity bind
the scan gate to the published bytes. No checks across different commits or
artifacts are removed.

Runtime templates reference platform-owned resources as `existing`: `apiIdentity`, `workerIdentity`, `migrateIdentity`, `serviceBus`, `emailQueue`.
Provision these through azure-infra before initial service deployment; routine
service releases do not create or overwrite them. Existing identity IDs and
secret references stay unchanged. Explicit permission-bootstrap flags still
control their existing role-assignment scope; this change does not grant access.

Release acceptance uses ACA metadata for the exact new immutable API/worker revision: latest=ready, active, Healthy, Running/Provisioned, and full traffic ownership where ingress exists. No Azure exec or private HTTP probe is used. Metadata/channel failure or timeout fails the release as verification_unavailable without automatic rollback; only confirmed unhealthy candidate evidence triggers recovery. An uncertain write result is also unverified. Recovery retains an already-ready compatible worker reader, and does not reverse migrations or app-scoped configuration. This proves platform rollout health, not real provider delivery.

## Application tracing

The existing `OTEL_EXPORTER_OTLP_ENDPOINT` enables OTLP/gRPC export; absent endpoint leaves request handling and validated propagation available without export. No new credential is required. `OTEL_TRACES_SAMPLER_ARG` controls new-root sampling (default `0.01`, maximum `0.1`); sampled remote parents pass the local probability sampler while keeping their trace ID, remote unsampled parents stay unsampled, and local child spans retain their parent decision. This probability is not a hard ingestion quota, and remote trace trees may be partial. Export uses bounded batches and shutdown, and failures leave application behavior unchanged.

Application HTTP spans record only normalized method and status, excluding health probes. The existing validated diagnostic request ID is added as `hhc.request_id` only when it is exactly 32 lowercase hex characters, allowing Gateway log joins for API-created root traces without exporting arbitrary supplied strings. Internal local Dapr client spans propagate the active application span; URLs, bodies, identities, credentials and error descriptions are not span attributes. Release identity uses `RELEASE`, then `CONTAINER_APP_REVISION`. API and background spans require separate live ingestion acceptance after release.

Queue publishing creates a producer span and adds only W3C `traceparent` transport metadata. Consumers start a new trace linked to that producer, while preserving message IDs, payloads, claims and settlement. The durable HTTP-to-outbox boundary does not persist the original API trace; this change does not claim that missing edge. Worker resources use `notification-worker`.

Services using the same Go trace-ID ratio sampler and rate make the same decision for a shared trace ID; crossing multiple such services does not multiply the sampling probabilities. Next.js Sentry independently samples 1% of requests, so its overlap with a Go 1% trace-ID sample is approximately 0.01% in expectation, not a guarantee of a complete chain.

Caller-selected trace IDs that fall in the selected hash range can force 100% sampling for those requests. The platform coordinator owns quota review in the next cost phase; no hard ingestion quota is promised before that review.

### Failure diagnostics and sampling

Private ingress honors the edge's sampled/unsampled trace decision; new roots retain
the existing bounded sampling rate. The public edge must own sampling admission.
Server and internal-client failures (HTTP 400+, transport/body errors, handler
panics) and operations taking at least two seconds emit fixed-field diagnostics
independently of span sampling. Trace/span IDs join the records when a valid span
context exists; URLs, headers, error text and business payloads are omitted.
SDK exporter errors are counted cumulatively with at most one safe log per minute.
These logs are best-effort operational evidence, not durable audit or tail sampling;
process crashes, sink failure and SDK queue loss can still lose evidence.


Runtime PostgreSQL diagnostics retain failed or >=250ms connection establishment,
session reset, and `db_query_lifecycle` outcomes without SQL, arguments or raw
errors. Query lifecycle includes result consumption/closure, not only PostgreSQL
execution time. Runtime-owned 15s global pool-pressure records report wait deltas
or >=90% in-use occupancy and flush at shutdown. Global counters cannot assign a wait to an individual request.
Migrations retain unwrapped driver connections.

Runtime sessions use `CONTAINER_APP_REVISION` as PostgreSQL `application_name`:
ASCII names <=63 bytes are exact; longer names use first46 bytes plus a hyphen and
the first16 hex digits of SHA-256. Nonprintable/non-ASCII names use `revision-`
plus that hash. Without the Azure variable, configured application names remain
unchanged. This identifies new revision sessions; it does not identify legacy
untagged sessions or prove a rollout has drained them.

## Runtime environment updates

Edit `infra/runtime-env.json` for runtime-only configuration. Values use
`{"value":"20"}`, existing secret bindings use `{"secretRef":"name"}`, and
`null` removes a variable. Never put secret values in this file. `RELEASE` is reserved for
immutable artifact identity and cannot be overridden or removed in this manifest. Keep owned keys
and use null for removal; a key deletion is rejected before deployment.

A manifest-only PR skips application verification. After merge, a lightweight routing job selects a serialized
configuration job that reconciles owned env using the complete serving template; it
runs no build, scan, migration, or smoke suite. Existing deployment enablement
and identity boundaries remain in force. Mixed source/config changes use the
ordinary release, which reads this same manifest. Configuration does not create
missing resources or start Jobs. Build-time variables still require a build.

Normal releases load the latest merged runtime manifest under the release lock
before preview and deployment. The workflow records its Git blob separately from
the immutable application image source, so an older queued release cannot restore
old settings. Mixed changes follow the existing owner release path filters;
when the other paths do not trigger an owner release, the env job owns deployment.

Runtime configuration recovery: revert the manifest values in a reviewed PR and
use the same environment-only release. For an authorized emergency, use this
repository's existing healthy-revision rollback, then reconcile the manifest
before the next release. Application images and database migrations keep their
existing recovery contracts; configuration rollback never down-migrates data.

Pure Markdown-only changes (`**/*.md`) do not trigger automatic release workflows.
Non-Markdown configuration and mixed source changes retain their existing gates.
PRs retain the required `verify` check; Markdown-only PRs use classification only.

### Optional email delivery evidence

`NOTIFICATION_STATUS_DELIVERY_EVIDENCE` defaults to false. Leave it disabled
until the caller compatibility checks pass and activation is approved.
When enabled, the existing caller-scoped status GET can include
`providerAcceptedAt` and `deliveryOutcome`. The former records provider
submission acceptance. The latter is `unknown`, `delivered` or `bounced` and
reflects only recorded evidence. The status enum, retry policy and send
response keep their current meanings. Provider request identifiers stay
internal. Migration 009 is additive and runs before the new binaries.
