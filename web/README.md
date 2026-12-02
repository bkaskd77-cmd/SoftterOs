# Local synthetic intake demonstration

This opt-in demonstration connects the Next.js/TypeScript static export to the
existing Go `IntakeReader.ListIntake`, `FirstCreator.Create` and read-only
`FirstCreator.Recover`, `ReviewStarter.StartReview`, `ReviewStarter.Recover` and
the current authorized `AssignedReader.GetEnquiry`
operations. It is not production identity,
permission administration, hosting, or a connection to real customer data.
The standalone `design/prototypes/enquiries.html` remains unchanged.

## Build and automated verification

The frontend uses the already installed Node 24.15.0, exact Next.js 16.4.6,
React/react-dom 19.3.0, TypeScript 7.0.2, and pinned type definitions. The lockfile
records necessary transitives. No frontend authentication/UI/state framework,
Go dependency change, external font, image download or Next.js runtime server
is needed. The output is static HTML/CSS/JS; Go serves only that bounded export.

From `web`, the automation runs `npm ci --ignore-scripts`, `npm run build`,
`npm run typecheck`, and `node --test lib/intake.test.ts lib/creation.test.ts lib/review.test.ts lib/assigned-summary.test.ts`,
with Next.js telemetry disabled. The existing `npm test` remains the intake-only
test command; the explicit four-file command includes both journals and the memory-only summary controller. Build first
on a fresh checkout: Next generates the route type declarations referenced by
`next-env.d.ts`. Generated assets, dependencies and incremental state are ignored
only inside `web`; they are never checkpoint files. Node's built-in test runner
exercises the TypeScript decoding and asynchronous page controller directly.

After task-specific execution approval, the non-root Ubuntu user `bkask` runs:

```text
python3 scripts/test-demo-intake.py
python3 scripts/demo-intake.py verify
```

`verify` creates one new cluster, applies migrations 001–005 unchanged, provisions
synthetic fixtures, builds the two Go entry points, runs normal/race Go suites
with the new real-login HTTP/PostgreSQL integration tests, runs vet, and performs
an actual loopback HTTP smoke check against the Go executable and static export.
Existing database suites require their own harness; when that environment is
absent they remain explicitly skipped, not described as fresh PostgreSQL passes.
Unchanged backend evidence can be reused after comparing the relevant hashes.

Routine verification is agent-driven with bounded commands, captured evidence
and cleanup, not a request for manual tests or screenshots. A Windows launcher
uses the supported per-command approval boundary and the established 20-second
Linux-readiness handshake. On a WSL launch timeout, stop further launches; no
automatic restart, alternate account, elevation or system recovery is authorized.

`python3 scripts/demo-intake.py serve` is the separate opt-in interactive mode.
It has a 30-minute maximum lifetime and performs the same owned-resource cleanup
on exit. A private `launch-url.txt` in its run directory contains a one-use URL;
the tool prints only its file path, not the credential. No browser is launched
automatically, including when the recorded browser restriction is in effect.

## Trust boundary and sessions

Only a private run configuration plus `--synthetic-demo` enables the server.
An explicit configured synthetic profile contains an actor and allowed
organization/membership selector pairs. Profiles are immutable for the run;
changing an actor fixture requires stopping the demo and invalidating its sessions.
There is no online identity-administration or provisioning endpoint.

A 32-byte random bootstrap credential expires within five minutes and is spent
once by `POST /api/demo/session`. It selects its server-configured profile, not
an actor supplied by the browser. The launch fragment is removed before exchange;
it is never sent in an HTTP query string or retained in browser storage. The
server stores only the bootstrap hash. Sessions use fresh random opaque values,
server memory, a fixed 30-minute expiry and host-only HttpOnly/SameSite=Strict
cookies. Secure cookies are deliberately unavailable on this explicit local
HTTP demonstration; this is not a production authentication recommendation.

`GET /api/demo/session` returns allowed selector labels, a session-bound
request-protection token, and `operation_owner`. This non-authoritative journal
partition is SHA-256 of `softteros.demo.operation-owner.v1/`, the random run ID,
`/`, and the immutable actor ID. It is stable for one run/identity across sessions,
different for other identities/runs, and is neither secret nor permission.
These selector pairs do not confer database authority.
The intake handler derives actor identity from the session, creates a fresh
server request ID, and installs a private request binding. After obtaining the
existing actor-then-organization fences, `ReadIdentity` checks that exact request,
current session and immutable synthetic profile again. Completed, cancelled,
foreign or expired request contexts cannot be reused as attestation. No caller
capability, actor ID, "authorized" flag or reusable authorization result is used.

This explicitly assumes a synthetic human profile; it does not authenticate a
real human or protect against a compromised OS account. Membership/entitlement
validity and authority remain current PostgreSQL facts checked by unchanged Go
policy, including the final fresh-time check. Read requests are also bounded by
session expiry. Identity-provider integration and coordinated production identity
revocation are still separate work.

## HTTP contract and display

The intake endpoint remains:

```text
GET /api/enquiries/intake?organization_id=meridian&membership_id=alex-meridian&limit=25&after_enquiry_id=ENQ-10025
```

Reject unknown/repeated query keys, missing or malformed selectors, invalid
cursor identifiers and invalid limits. Zero/omitted limit means 25; otherwise
accept 1–100. A cursor is an untrusted sorting boundary, never proof of existence.
The browser sends no actor, permission claims or request ID.

Success contains only `items` and `next_after_enquiry_id`. Each item contains
`enquiry_id`, `state`, `version`, `destination`, `traveller_count`, `travel_start`
and `travel_end`. Missing dates and absent continuation are JSON null. Dates
stay checked YYYY-MM-DD calendar strings, including historical dates and years
0001–9999, without timezone conversion. Only confirmed transaction completion
releases a page. No contact, identity, history, grant, receipt, fingerprint,
total count or partial error result is serialized.

| Result | HTTP / safe error code |
| --- | --- |
| Authorized page or empty page | 200, items array and nullable continuation |
| Invalid transport input | 400, `invalid_request` |
| Missing/expired session | 401, `session_required` |
| Invalid session scope or denied business access | 403, `intake_unavailable` |
| Invalid Host/Origin/request protection | 403, `request_rejected` |
| Operational, decoding, cancellation or completion failure | 503, `intake_failed` |

Error responses contain only `error.code` and a correlation `request_id`, empty
when no business request was bound. A disconnected caller may receive no response.
Internal diagnostics contain safe category/correlation values, never raw SQL,
credentials, cookies, bootstrap credentials, attestation or private payloads.

Go binds only the configured literal 127.0.0.1 origin. It rejects foreign Hosts,
foreign Origins and forwarded-host overrides; it supplies no CORS allowance.
API fetches require an explicit demo header and same-origin evidence; intake also
requires its session-bound CSRF header. Finite header/body/concurrency limits,
no-store responses, no-referrer policy, no directory listings, symlink rejection,
and a self-only CSP with hashes for build-generated inline scripts bound access.
The 20-second business budget is unchanged; the 35-second HTTP write budget
allows the existing independent database cleanup phases to complete.

The screen has loading, authorized-empty, denied, expired-session and operational
failure states. Scope/page-size changes and Refresh reset browsing. Top/bottom
pagination share state. Scope changes immediately clear old data; abort plus a
generation check rejects stale responses even if an old fetch ignores cancellation.
There is no persistent intake cache, automatic retry, polling, grant provisioning
control or full enquiry detail view. The narrowly scoped creation and review journals below
are the only browser-storage exceptions.

Pages retain the approved statement-snapshot semantics. Concurrent claims can
make a displayed page stale; later pages are new snapshots. A refresh starts
from the first available ID, including inserts behind the previous cursor.

## Separate database provisioning and exact cleanup

The runner uses installed PostgreSQL 18.6 and creates a new, non-root-owned
cluster under `/home/bkask/.local/share/softteros/intake-demo/<run-id>/`. Data,
socket, state and credential files are private. TCP is disabled; host connections
are explicitly rejected. A cluster-local exact peer map permits `bkask` to log
in as the generated restricted runtime role for only its generated database.
The application never connects as administrator and never uses SET ROLE.
Startup checks actual session/current user, nonprivileged attributes, absent
role memberships and the marked database identity. Existing RLS and permissions
are unchanged; the existing runtime role has bounded write privileges but this
HTTP application now exposes only intake reading, manual creation and read-only
creation recovery, start-review, review-outcome recovery and assigned-summary reading. It introduces no new database privilege or policy.

`softteros-demo-fixtures` is a separate executable, not an HTTP handler. It checks
the marked, empty target and absence of other clients, provisions new authority
anchors under the fence protocol, then closes privileged access. The existing
FirstCreator writes 57 Meridian and six Northline enquiries with synthetic
contacts and proper event/receipt chains through the restricted runtime login.
Its seeding fingerprint key is generated only in offline fixture setup. Separately,
the runner provisions an explicit random 32-byte `creation.key` once per demo run,
outside the repository with mode 0600. Reconfiguration never replaces it; the Go
startup reads and validates it, and injects the same key into Create/Recover. There
is no handler fallback, key in exported assets, or production key-management claim.
The demo grants
intake authority explicitly to selected fixture memberships, includes denied,
expired and empty controls. After seeding, the separate offline fixture process
explicitly grants `enquiries.review` to `alex-meridian` and `blair-northline` and
four exact grants: Alex for Meridian `ENQ-10055`, `ENQ-10056`, `ENQ-10057`; Blair
for Northline `ENQ-10006`. It acquires exclusive actor then organization fences
before these authority writes. The offline fixture separately gives `enquiries.read`
to `alex-meridian`; Blair remains a review-without-read control. No runtime request provisions a grant. Seed creation and
intake never implicitly grant review or assigned-read authority.

New isolated `capture` and `capture-other` organizations exercise creation without
changing the existing 57/6 intake fixtures. Alex has creation-only, separately
creation-plus-intake, and expired-creation memberships; Blair has a distinct
creation-only membership in the other organization. The existing intake-only
memberships cannot create. Provisioning remains offline, before serving. Neither
Create nor ListIntake grants a capability, assignment or review grant.

## Manual creation and outcome checking

Both endpoints require exact Origin and Host, the live session cookie,
`X-SoftterOs-Demo: 1`, and the session-bound `X-SoftterOs-CSRF` header:

```text
POST /api/enquiries
POST /api/enquiries/creation-outcome
```

The exact JSON shape is the same for both:

```json
{"organization_id":"capture","membership_id":"alex-create","request_key":"create_original_random_128_bit_key","input":{"contact_name":"Synthetic traveller","contact_email":"synthetic@example.test","destination":"Bergen","traveller_count":2,"travel_start":"2025-01-01","travel_end":"2025-01-08"}}
```

Only `application/json` (optionally `charset=utf-8`) is accepted, at most 16 KiB.
All fields are mandatory, including empty strings for absent dates. Unknown,
duplicate or case-aliased keys, nulls, trailing JSON, invalid UTF-8 and unpaired
surrogates are rejected without silent replacement. Selectors/key use the existing
128-byte identifier grammar. Go retains authoritative domain validation: already
trimmed name/destination at most 120/200 Unicode characters, email at most 254
UTF-8 bytes under the existing mail validator, count 1–99, and both valid ordered
calendar dates or neither. Historical dates and years 0001–9999 remain accepted.
No browser actor, capability, owner, state, assignment or timestamp is accepted.

The session supplies actor identity and a fresh per-attempt request ID; after
fencing, `Sessions.CurrentCreation` rechecks the exact live request/session.
FirstCreator owns all current authorization, atomic writes, final expiry checks
and transaction outcomes. The browser's original request key is distinct from
this fresh request ID. Recovery uses the original key and exact original input
with fresh authority, and performs no writes or creation calls.

201 Create / 200 Recover returns exactly `acknowledgement` and `request_id`.
The acknowledgement has `organization_id`, `enquiry_id`, `event_id`,
`action: "enquiry.created"`, `version: 1`, and `at` (the original UTC action instant,
with exact microseconds). It describes historical creation, never current state
or permission to read the enquiry. No input, fingerprint, full history or contacts
are echoed. Responses are no-store. A confirmed creation is not downgraded by a
later session check, delivery loss, browser-storage problem or failed intake refresh.

| Result | HTTP / code | Meaning for the original creation |
| --- | --- | --- |
| Rejected transport | 400 `invalid_request`, 413 `payload_too_large`, 415 `unsupported_media_type` | Create was not invoked |
| Domain input rejected | 422 `invalid_enquiry` | No commit, unless cleanup is unresolved |
| Session/protection/scope/authority denied | 401 `session_required`, 403 `request_rejected` or `creation_denied` | Create not invoked or confirmed rollback |
| Proven pre-commit failure/confirmed rollback | 503 `creation_failed` | Definite non-commit for this attempt |
| Used scoped key | 409 `creation_request_used` | Original completion remains to be checked; no replay |
| Unknown commit or unresolved cleanup | 503 `creation_outcome_unknown` | Keep the original operation; no automatic retry |
| Recovery absent/invisible/pending | 409 `creation_unconfirmed` | Not proof of rollback |
| Recovery payload mismatch | 409 `creation_mismatch` | Original operation remains unresolved |
| Recovery invalid stored representation | 500 `creation_receipt_invalid` | No acknowledgement |
| Recovery operational/completion/cleanup failure | 503 `recovery_failed` | Original operation remains unresolved |

Unknown commit and cleanup categories take precedence over wrapped denial/input
errors. Unrecognized creation errors are conservatively unknown. Recovery errors
of every kind, including denial, never prove the original write rolled back.
Browser code validates both status and exact body shape; missing, malformed,
oversized, cancelled, timed-out or lost responses retain uncertainty. Safe internal
diagnostics contain only category and attempt correlation, never submitted data.

### Synthetic per-tab recovery journal

The version-1 `sessionStorage` key `softteros.synthetic.creation.v1` contains only
`version` and up to 16 records (maximum 131072 characters). Each record is exactly
`owner`, `command` (scope, original request key and six input fields), and `status`.
No credentials, bootstrap/session/request-protection tokens, acknowledgement data
or fingerprint secrets are stored. This synthetic command includes synthetic
contact fields: storage is **not confidential and not durable recovery**.

Editing → submitting freezes an independently generated 128-bit request key and
input, writes the journal, and only then sends Create once. Failed initial storage
access/write prevents dispatch. Submitting disables duplicates immediately. Only
confirmed success or proven non-commit permits an explicit return to editing/new
operation; neither a generic HTTP error nor unconfirmed recovery permits one.
The original unresolved record cannot be overwritten by later notifications.

On mount/reload, validate the entire bounded journal, compare the current
server-issued owner/scope, and restore submitting/checking as uncertain. No mount,
restoration, copied record or scope change sends Create. Check outcome sends only
Recover. Other identities/runs are never silently rebound or displayed; unresolved
foreign records block replacement in that tab. Corrupt/unsupported/unreadable data
is a visible storage problem, not an empty journal. There is no automatic discard.

Scope/session changes hide other scopes immediately. A late result updates only
its original operation; it cannot populate the new active scope. After-dispatch
storage failures retain the in-memory operation/acknowledgement and visibly block
replacement. An original in-memory operation can still be checked read-only.
Failed resolved-record removal cannot erase confirmed success; only this feature's
records are removed, never unrelated storage. Ending the demo destroys its database
and key; a new run cannot recover an old record. Tab closure/clearing storage may
lose recovery material. Per-tab storage is not global cross-tab duplicate prevention.
Database scoped-key uniqueness still applies, and no automatic mutation retry exists.

The form remains available independently of intake access. No automatic intake
refresh is coupled to creation success; the separate Refresh control performs only
an intake read. Assigned-summary access is an independent explicit read described below.

## Explicit start-review and outcome checking

`POST /api/enquiries/start-review` and `POST /api/enquiries/start-review-outcome`
reuse the existing ReviewStarter operations directly. Both accept exactly:

```json
{"organization_id":"meridian","membership_id":"alex-meridian","enquiry_id":"ENQ-10057","expected_version":1,"request_key":"review_original_random_128_bit_key"}
```

The body is at most 2048 bytes of strict JSON, with the existing identifier
grammar and integer expected version 1. Reject unknown, duplicate, case-aliased,
null or incorrectly typed fields and invalid Unicode. Host, exact Origin, demo
header, live session and request token protections are unchanged. Actor and
per-attempt identity come from the server; assignee and grant selectors are not
accepted. `CurrentEnquiryReview` rechecks the live request/session under the
existing authority fences. ReviewStarter checks current independent review
entitlement and exactly one eligible matching grant. A completed recovery still
requires that original recorded grant; a replacement alone never suffices.

Both successful endpoints return HTTP 200 with `acknowledgement` and a fresh
`request_id`. The acknowledgement contains only `organization_id`, `enquiry_id`,
`event_id`, `state: "Under review"`, `version: 2`, `assignee_membership_id` and `at`.
It is the original historical result, not current enquiry details or read authority.
Every error has only the safe error code and attempt correlation, with no partial
acknowledgement. Responses are no-store. Confirmation is released only after the
existing application confirms transaction completion, with no later downgrade.

| Outcome | HTTP / code | Client treatment |
| --- | --- | --- |
| Invalid transport | 400 `invalid_request`, 413 `payload_too_large`, 415 `unsupported_media_type` | StartReview not invoked |
| Session / request protection / review authority denied | 401 `session_required`, 403 `request_rejected` or `review_denied` | Definite non-commit for a first attempt only |
| Authorized state/version conflict | 409 `review_conflict` | Confirmed rollback for this attempt |
| Already used scoped request key | 409 `review_request_used` | Uncertain; never replay |
| Proven pre-commit failure or confirmed rollback | 503 `review_failed` | Definite non-commit for this attempt |
| Unknown commit or unresolved cleanup | 503 `review_outcome_unknown` | Keep original operation; check only |
| Absent/invisible/pending recovery | 409 `review_unconfirmed` | Never proof of rollback |
| Recovery mismatch / invalid history | 409 `review_mismatch`, 500 `review_receipt_invalid` | Remain unresolved |
| Recovery operational/completion failure | 503 `review_recovery_failed` | Remain unresolved |

Uncertain completion/cleanup takes precedence over wrapped errors. Unrecognized
mutation errors are uncertain. Every recovery error, including denial, remains
unresolved. Client response validation checks the exact media type, status, field
shape, original enquiry, owning organization, assigned membership and timestamp.
Network loss, cancellation, invalid or oversized responses never permit replay.

The intake row's Start Review button opens an explicit inline confirmation.
Journal restoration and scope activation complete before that action is enabled.
Confirm freezes the original target/version/key and current owner/scope, persists
it, then dispatches once. A stale row still requires authoritative validation.
The separate `softteros.synthetic.review.v1` sessionStorage journal contains only
version 1 and records of `owner`, the five command fields, and a primitive status.
It is bounded to 32768 characters and 16 scope records, with one retained operation
per owner/organization/membership. No credential, request token, fingerprint key
or enquiry payload is stored. This is synthetic-only, per-tab, non-confidential,
non-durable storage, not cross-tab coordination or authorization.

Reload/remount never starts review. Submitting/checking restore as uncertain;
only explicit Check review outcome invokes recovery with the original command.
Corruption, unsupported types/versions, foreign owners and storage failures block
replacement and preserve existing bytes. A failed pre-dispatch write prevents
the command; post-dispatch failures retain its in-memory result and recovery.
Late replies remain bound to their original scope. The independent creation
journal is never rewritten or cleared by review; notifications cannot hide
either unresolved operation. Only explicit clearing of a confirmed/definitely
failed review removes its own record. Review confirmation survives intake
refresh failure. Refresh is a separate action, and a disappearing row does not
establish which actor claimed it.

The runner provisions a distinct private 32-byte `review.key` once per run and
injects it into both review methods; reconfiguration retains it. No handler key
fallback exists. Runtime database privileges, schema, backend policy, fingerprint
encoding and transaction infrastructure are unchanged. Newly created enquiries
get no review grant, and reviewing grants no `enquiries.read` access. There is
no HTTP grant administration or qualification integration.

Focused integration tests use real restricted login plus separately privileged,
fenced test fixtures/observations. Controlled review HTTP-response loss holds a
successful real handler/ReviewStarter/pgx response off the client, independently
observes one linked transition/event/receipt and unchanged original creation
facts, closes that connection and recovers without writes. This is local HTTP
delivery-loss coverage, not browser verification or new PostgreSQL COMMIT-fault
certification. Synthetic attestation and simulated unit completion outcomes
remain explicitly distinct from real production identity/transport behavior.

## Explicit assigned-enquiry summary

`GET /api/enquiries/assigned-summary` accepts exactly `organization_id`,
`membership_id` and `enquiry_id` query selectors. The query is at most 1024 bytes;
missing, duplicate (including encoded duplicates), unknown or malformed fields
and request bodies are rejected. No actor, grant, permission, assignee or receipt
claims are accepted. Existing session, Host, demo-header and CSRF protections
apply. A GET without Origin requires `Sec-Fetch-Site: same-origin`; a supplied
Origin must exactly match the configured loopback origin.

The handler directly calls `AssignedReader.GetEnquiry` using the existing
`Sessions.CurrentEnquiryRead` identity adapter and restricted database login.
Current independent `enquiries.read`, valid actor membership, owning organization,
exact current assignee and `Under review`/2 or `Qualified`/3 are checked by that
reader. Its actor-then-organization fences, shared enquiry lock and final expiry
gate remain unchanged. Reading requires neither intake nor review permission.
Review acknowledgement possession is never read authorization.

Success is HTTP 200 with only `summary` and a fresh `request_id`. The seven
summary fields are `enquiry_id`, `state`, `version`, `destination`,
`traveller_count`, `travel_start` and `travel_end`. Absent dates are both null;
present historical or future calendar dates remain YYYY-MM-DD strings without
timezone conversion. Contacts, identities, history, grants, receipts and
fingerprints are excluded. No result is released before successful transaction
completion or after observed session expiry.

| Outcome | HTTP / code |
| --- | --- |
| Invalid selectors/body | 400 `invalid_request` |
| Missing/expired session | 401 `session_required` |
| Host, Origin or request-token protection failure | 403 `request_rejected` |
| Missing/inaccessible enquiry or denied current business read | 404 `enquiry_unavailable` |
| Operational, cancellation, cleanup or completion failure | 503 `enquiry_read_failed` |
| Unsupported method | 405 `method_not_allowed` |

Every error contains only `error.code` and `request_id`, never a partial view;
operational failure takes precedence over a wrapped denial. Responses remain
no-store and internal diagnostics retain safe categories/correlation only.

Open assigned summary appears beside an actual validated review/recovery
acknowledgement. Its original owner/scope/enquiry selects a fresh read; there is
no assigned listing, search, automatic opening, polling or retry. A confirmed
journal status restored without an acknowledgement does not fabricate one;
the existing explicit review-outcome check can recover the historical result.
The inline panel has loading, ready, unavailable, session-required and failure
states, with explicit Refresh and Close. It is independent of intake success.

Summaries exist only in memory. Refresh first clears the old fields; any failure
leaves no stale/partial summary. Close, target/scope/identity/session changes and
observed access loss clear displayed data. Cancellation plus generation and
context/target checks prevents late responses from populating another view,
even if cancellation is ignored. A summary 401 invalidates the page session and
clears intake; it does not change any saved mutation outcome. Keyboard controls
retain visible focus, Close returns focus when its opener still exists, and
Escape closes the inline panel. Browser behavior remains unverified.

The client checks exact JSON media type with only optional UTF-8 charset,
primitive fields, identifier/target agreement, supported state/version pairs,
destination/count bounds and paired calendar dates. It reads at most 8192 UTF-8
response bytes while streaming, regardless of Content-Length, with a 35-second
deadline and no automatic retries. Neither journal is read, written or cleared by
the summary controller. Summary denial/failure never retracts a historical
acknowledgement or triggers creation/review again. A displayed summary is current
at its completed read; refresh checks authority again, not continuous revocation
delivery or production authentication.

New HTTP/PostgreSQL groups run through the isolated demo harness with actual
restricted runtime login and separate privileged synthetic fixture setup. Existing
assigned-reader authority/row-ordering/expiry/error tests belong to
`scripts/test-postgres-go.py` (optionally `--race`), not the demo environment.
Their skipped groups are not fresh passes. Reuse unchanged evidence explicitly;
do not reopen the unexplained historical assigned-read incident merely to obtain
a green result. No schema, driver, identity provider or new business mutation is
introduced by this panel.

Initialization and startup are inside interruption cleanup protection. The
unchanged lifecycle helper records and verifies the exact PostgreSQL launch,
closes the startup gate and uses process identity/pidfd ownership for shutdown.
The runner serializes demo invocations, records DDL intent before creation, and
checks original catalogs, OIDs, owner and markers before any object deletion.
Uncertain CREATE DATABASE completion requires the verified new owner and absence
from the baseline, not a matching name. Clients must settle before cleanup;
unresolved ownership, unexpected objects or active clients fail visibly.

Cleanup stops only this run's HTTP process and PostgreSQL instance, restores the
new cluster's initial catalogs, then removes only its inode-verified run directory.
Existing verification-cluster configuration, services and databases are untouched.
Evidence stays in a private `~/.cache/softteros-intake-demo-*` directory. The demo
parent directory and its lifecycle lock are retained for later invocations.

SIGKILL/machine crashes cannot guarantee cleanup. Retain the ownership evidence;
check exact cluster/process/directory identities before any separately approved
recovery. Do not delete by name prefix, terminate unrelated sessions, clear PID
files or reset WSL. Ambiguous cleanup is a blocker, not a success message.

## Scope and validation limitations

The browser security-policy restriction remains in force. Build, type, state and
HTTP tests are not evidence of visual layout, real keyboard/focus behavior or a
browser end-to-end pass. Do not rehost the standalone prototype or use an alternate
browser route to evade that restriction.

The historical assigned-read expiry race incident remains unexplained and open,
separately from browser access. Current successful checks neither explain it nor
establish production readiness. Unit completion-error coverage is simulated;
this milestone adds no general network-fault certification.

Original operation identity, payload and request
key must survive uncertainty; absent/unconfirmed receipts never permit replay.
Production identity, entitlement administration, key management, real data and
deployment remain deferred.

Creation HTTP tests use actual restricted database login, with separate test-only
privileged observations and coordinated revocation. The controlled lost-response
case executes the real handler/FirstCreator/pgx path, holds the successful HTTP
response away from the actual client, independently verifies exactly one linked
creation/event/completed receipt, then closes that HTTP connection. Fresh repeated
recovery confirms the original acknowledgement without writes. This covers local
HTTP delivery loss after an acknowledged database commit, not a new PostgreSQL
COMMIT-transport fault or general production-network certification. Existing
PostgreSQL COMMIT-loss evidence remains separate and unchanged. Browser-cookie,
visual, keyboard and real browser sessionStorage behavior remain unverified.

Technical references: [Next.js static export](https://nextjs.org/docs/app/guides/static-exports),
[installation requirements](https://nextjs.org/docs/app/getting-started/installation),
[PostgreSQL peer authentication](https://www.postgresql.org/docs/18/auth-peer.html).
