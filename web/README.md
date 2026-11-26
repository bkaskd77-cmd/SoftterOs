# Local synthetic intake demonstration

This opt-in demonstration connects the Next.js/TypeScript static export to the
existing Go `IntakeReader.ListIntake` operation. It is not production identity,
permission administration, hosting, or a connection to real customer data.
The standalone `design/prototypes/enquiries.html` remains unchanged.

## Build and automated verification

The frontend uses the already installed Node 24.15.0, exact Next.js 16.4.6,
React/react-dom 19.3.0, TypeScript 7.0.2, and pinned type definitions. The lockfile
records necessary transitives. No frontend authentication/UI/state framework,
Go dependency change, external font, image download or Next.js runtime server
is needed. The output is static HTML/CSS/JS; Go serves only that bounded export.

From `web`, the automation runs `npm ci --ignore-scripts`, `npm run build`,
`npm run typecheck`, and `npm test`, with Next.js telemetry disabled. Build first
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

`GET /api/demo/session` returns only allowed selector labels and a session-bound
request-protection token. These selector pairs do not confer database authority.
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

The sole business endpoint is:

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
There is no persistent browser cache, automatic retry, polling, mutation route,
grant provisioning control or full enquiry detail view.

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
HTTP application exposes only intake reading and executes no business writes.

`softteros-demo-fixtures` is a separate executable, not an HTTP handler. It checks
the marked, empty target and absence of other clients, provisions new authority
anchors under the fence protocol, then closes privileged access. The existing
FirstCreator writes 57 Meridian and six Northline enquiries with synthetic
contacts and proper event/receipt chains through the restricted runtime login.
Its ephemeral fingerprint key is generated only in offline fixture setup; the
read-only application does not create or need a fingerprint key. The demo grants
intake authority explicitly to selected fixture memberships, includes denied,
expired and empty controls, and creates no review grants. Seed creation and
intake never implicitly grant review or assigned-read authority.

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

Later separately approved slices may expose creation/recovery, start-review/
recovery with independently provisioned scoped grants, and assigned-summary reads
with independent read authority. Original operation identity, payload and request
key must survive uncertainty; absent/unconfirmed receipts never permit replay.
Production identity, entitlement administration, key management, real data and
deployment remain deferred.

Technical references: [Next.js static export](https://nextjs.org/docs/app/guides/static-exports),
[installation requirements](https://nextjs.org/docs/app/getting-started/installation),
[PostgreSQL peer authentication](https://www.postgresql.org/docs/18/auth-peer.html).
