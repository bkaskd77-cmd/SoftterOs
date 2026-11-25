# Proposed enquiry persistence design

**PROPOSED — requires review before implementation.**

**Bounded Step 2A status:** [Connection/transaction infrastructure](../internal/platform/postgres/README.md) now implements explicit bounded pgx pooling, `READ COMMITTED` scoped transactions and cleanup/outcome handling. It implements no enquiry storage command, authority-fence orchestration, freshness/expiry check, receipt recovery or external authentication. Only the infrastructure dependency exception and this bounded slice are approved; the broader proposal and remaining decisions below remain deferred.

**Separately authorized loading slice:** The [internal enquiry loader](../internal/modules/enquiries/postgres/README.md) reads one tenant enquiry and structural history/reference evidence in one statement and validates reconstruction through the domain snapshot contract. It enforces finite microsecond storage instants on decoding, without changing domain precision. It adds no workflow writes, business read operation, current authorization orchestration, receipt recovery, or approval of the broader proposed command semantics.

**Separately approved creation authorization prerequisite:** The [internal checker](../internal/modules/enquiries/postgres/CREATION_AUTHORIZATION.md) now implements actor-then-organization shared fences, post-lock membership/entitlement reads, mandatory current actor/request attestation and fresh action/final validity checks for `enquiries.create` only. This slice approves the documented command-before-revocation ordering under cooperating fences. Actor status remains trusted attestation (a coordinated test double in tests); entitlement deletion revokes capability and membership expiry ends that permission. No new status/expiry columns, identity provider, enquiry writes or reusable authorization proofs are introduced. Remaining command/receipt and production identity decisions stay proposed/deferred.

## Status, baseline, and scope

**Bounded manual creation status:** The [internal writer](../internal/modules/enquiries/postgres/FIRST_CREATION.md) implements manual creation in one fenced transaction using the approved version-1 fingerprint contract below. [Internal receipt recovery](../internal/modules/enquiries/postgres/FIRST_CREATION.md#read-only-receipt-recovery) can separately acknowledge an earlier committed manual creation under fresh creation authority. Both slices are for synthetic data.

**Bounded start-review status:** The [internal review starter](../internal/modules/enquiries/postgres/start_review.go) persists first-attempt self-assignment for synthetic data using the [approved start-review contract](#approved-first-attempt-start-review-contract). Qualification persistence, production identity and key management, and real data remain deferred.

This document proposes storage for only manual enquiry creation, starting review, and qualification. It does not approve implementation, dependencies, database installation, credentials, or a change to business policy. The reviewed baseline is `ed24609a8f57158ea7d7eeb590a5005ce4a94081` (`test: close enquiry authorization audit gaps`). At design start, local `main` and `origin/main` were synchronized and the working tree was clean; origin was `https://github.com/bkaskd77-cmd/SoftterOs.git`.

The [workflow](ENQUIRY_TO_DRAFT_ITINERARY_WORKFLOW.md), [tenancy model](TENANCY_AND_ACCESS_MODEL.md), [security guardrails](SECURITY_AND_AI_GUARDRAILS.md), [blueprint](PROJECT_BLUEPRINT.md), and [repository instructions](../AGENTS.md) remain authoritative. Existing Go business operations remain in-memory only; the separately authorized domain snapshot preparation is described below. Persistence Step 1 separately authorizes the [SQL-only foundation and disposable local tests](../db/README.md): tables, permissions/RLS, structural history/receipt checks and the fence-lock helper. The broader design remains PROPOSED; no Go adapter, dependency exception, application transaction coordinator, external authorization integration, or production operation is implemented or approved by that slice.

Preserve the modular monolith: the enquiry domain owns business invariants; platform authorization validates verified facts; the application coordinates one operation; a PostgreSQL adapter handles storage. Domain and authorization packages retain standard-library-only dependencies. No generic repository framework, event sourcing, separate service, queue, API, UI, AI integration, or new workflow operation is proposed.

| Command | Existing policy to preserve |
| --- | --- |
| Manual creation | Exact `enquiries.create`; owner and creator derive from verified context; `New`, unassigned, version 1. Historical travel dates remain valid. |
| Start review | Exact independent `enquiries.review`; authenticated human, same-organization membership and single-enquiry/action grant; `New` → `Under review`; atomically self-assign the acting membership; version 1 → 2. |
| Qualify | Exact independent `enquiries.qualify`; authenticated human, same-organization membership and grant; exact assigned membership; `Under review` → `Qualified`; retain assignment; version 2 → 3. |

Administrative status, possession of an ID, assignment alone, another membership, or the other capability supplies no authority. Skipping, repeating, cross-tenant transitions, reassignment, supervisor override, delegation, bulk operations, and AI-driven transitions remain denied. Qualification criteria and travel-date actionability are not newly defined here. Creation currently checks authenticated identity without the transition-specific `Human` test; storage must not silently change that policy or authorize an AI caller.

### Approved internal intake queue

`IntakeReader.ListIntake(ctx, ReadRequest, IntakePageRequest)` implements only the
[approved intake visibility and pagination policy](ENQUIRY_TO_DRAFT_ITINERARY_WORKFLOW.md#intake-queue-read).
The current effective `enquiries.intake.read` membership row authorizes all and
only the owning active organization's New/unassigned summaries. It grants no
workflow action or assigned read. Migration 005 only extends the entitlement
allowlist; no membership receives it automatically and no historical migration,
index, RLS policy or privilege changes.

Reuse bounded READ COMMITTED `WithTx`, transaction-local scope, shared actor then
organization fences, post-fence `ReadIdentity` attestation/current membership
facts, and fresh preflight/final database-time checks. Identity/policy writers
must continue to obey the exclusive-fence protocol. No facts become reusable
authority and no acknowledgement of a future delivery-time authorization is made.

One parameterized page statement selects only summary fields and internal owner
validation, using tenant/New/unassigned predicates, RLS, C-order comparison and
sorting, and limit+1. The existing tenant/ID primary key supplies ordering. It
does not take enquiry-row locks or combine row versions from multiple statements.
The cursor is never looked up. All selected rows, including lookahead, are checked;
iteration/decoding failures discard the complete page. Calendar dates stay calendar
values, including historical dates. Only confirmed transaction completion releases
the result. No business/event/receipt writes, retries or additional recovery path.

Concurrent claims may make returned summaries stale after the statement snapshot;
each subsequent page gets a new snapshot. New IDs before the cursor need a fresh
traversal. Final expiry failure returns no page, including when the query was empty.
Focused synthetic tests cover scope/field limits, pagination, both revocation
orderings, expiry/cancellation, late row failures and concurrent claims. Existing
test-only review-grant provisioning supports the creation/intake/review/read test;
it is not runnable demo tooling or production permission administration. Production
identity integration, upstream entitlement derivation, HTTP/UI and deployment
remain deferred. The recorded full-race validation incident below remains open.

## Proposed relational model

Names below are logical names, not migration DDL. Use separate identity/access and enquiry storage namespaces owned by the corresponding modules. The application may coordinate them in one database transaction without turning authorization into a business-data repository.

| Table | Proposed key, fields, and relationships |
| --- | --- |
| `actors` | Global `actor_id` primary key, with only the minimal identity reference needed for attribution. No organization column, contact profile, password, credential, or assumption of one organization per person. Authentication and human attestation remain trusted-adapter responsibilities. |
| `organizations` | `organization_id` primary key; minimal ownership anchor only. No new organization type or operational-capability policy. |
| `memberships` | Primary key `(organization_id, membership_id)`; `actor_id` references `actors`; organization references `organizations`; active/revoked flags and nonempty validity interval. Add unique `(organization_id, membership_id, actor_id)` for composite attribution references. No uniqueness on actor alone or on `(actor_id, organization_id)`; several memberships must remain distinguishable. Identity and organization bindings are immutable. |
| `membership_enquiry_capabilities` | Primary key `(organization_id, membership_id, capability)`; composite membership foreign key. Only the three exact capability strings in this slice. These are resolved effective entitlements, not role labels. Missing rows deny. They do not explain or invent the upstream policy that permits their issuance. |
| `enquiry_transition_grants` | Primary key `(organization_id, grant_id)`; actor, membership, enquiry, exact review/qualify capability, active/revoked flags, validity start/end. Composite references bind the membership/actor and enquiry to the same organization. Add a unique full binding `(organization_id, grant_id, enquiry_id, actor_id, membership_id, capability)` for audit references. A grant's identity, subject, resource, and action binding cannot be repurposed; changed bindings require another grant. |
| `actor_authority_fences`, `organization_authority_fences` | One row per actor or organization, with its referenced key and positive authority revision. These coordinate reads with trusted policy/identity changes as described below. They are technical synchronization records, not capabilities. Missing fence rows deny. |
| `enquiries` | Primary key `(organization_id, enquiry_id)`; contact name/email, destination, traveller count, nullable travel start/end, state, creator actor/membership, creation instant, nullable assignee membership, version, last-change instant. Creator triple references the membership/actor binding; assignee pair references a membership in the owning organization. State and assignment occupy the same row. |
| `enquiry_events` | Primary key `(organization_id, event_id)`; enquiry foreign key; unique `(organization_id, enquiry_id, resulting_version)`. Immutable success facts and technical envelope described below. No enquiry input payload. |
| `enquiry_command_receipts` | Proposed duplicate/commit-recovery support, requiring approval: primary key `(organization_id, membership_id, request_key)`; actor/member binding, exact command, target enquiry where applicable, expected version, protected request fingerprint, event/resulting-version reference, completion instant. References include organization; the event link also binds the enquiry and version. A committed receipt represents a committed outcome, never merely an accepted request. |

Global identity does not confer global access. All tables except global actor anchors/fences are scoped by their organization key. One actor can act through multiple independent memberships, including memberships in different organizations; checks always select exactly one. No collaboration or traveller-access tables are added. Historical creator/assignee references remain valid when a membership is later revoked; referential existence must not imply present authorization.

Use opaque `text` IDs with the existing ASCII grammar (1–128 characters, alphanumeric first, then alphanumeric, hyphen, or underscore), exact case-sensitive comparison, and deterministic collation for keys. Recommend server-generated random identifiers encoded within that grammar; approve the generator separately. Tenant-local composite uniqueness is sufficient: every lookup includes organization even if generated IDs happen to be globally unique. No caller-selected ownership or global lookup fallback is permitted.

Proposed constraints:

- Required fields are `NOT NULL`; optional date/assignee fields use explicit nullability, not empty or magic sentinel IDs. Foreign keys include tenant identity on both sides; creator and audit actor/member references use the full membership binding. No cascading deletion of business or audit evidence; use restrictive references until an approved retention design exists.
- `enquiries` accepts only the reachable combinations `New`/unassigned/version 1, `Under review`/assigned/version 2, and `Qualified`/assigned/version 3. Use `bigint` with those bounds and checked conversion to Go `uint64`. This models the current closed slice, not a permanent rule for future editing: another authorized operation requires revisiting the constraint. Reject unknown states/versions rather than guessing a forward-compatible interpretation.
- Preserve creator, owner, input, and creation instant across these two transitions. Runtime updates have column privileges only for state, assignee, version, and last-change instant. A narrow integrity trigger should reject skipped/repeated updates, assignment replacement, or version jumps even if an adapter issues incorrect DML. Go still decides authorization; database structural checks do not grant capabilities.
- Travel dates use `date`, both absent or both present, year 1–9999, start ≤ end. Reject infinity and values outside the Go range. Decode back to exact `YYYY-MM-DD`; never compare with action time. Validate the caller's original format in Go before binding a typed date: PostgreSQL's date parser is not a replacement for that validation.
- Mirror simple input bounds (name 120 characters, destination 200, email 254 bytes, traveller count 1–99). Reuse the complete Go checks for UTF-8, trimming, controls, email syntax, and date invariants on write and reconstruction; database length constraints alone are insufficient.
- Instants use finite `timestamptz`, valid nonzero Go range, with last change ≥ creation and nonempty inclusive-start/exclusive-end membership/grant intervals. PostgreSQL stores timestamp precision at microseconds; **propose** a microsecond persistence contract and reject higher-precision authority bounds rather than silently round or extend validity. Use a single representable action instant for domain and audit. Approval is required for this precision contract; existing nanosecond unit tests and in-memory semantics remain unchanged. PostgreSQL dates have no time of day and `timestamptz` preserves an instant, not an organization timezone. [PostgreSQL date/time types](https://www.postgresql.org/docs/18/datatype-datetime.html)

Use the primary/unique indexes above for command lookups and event uniqueness. Add indexes for referencing creator/assignee membership columns, grant-to-enquiry/member columns, receipt-to-event columns, and `memberships(actor_id, organization_id, membership_id)` where not already covered by a leftmost index prefix. The event version index also orders an enquiry's three events. Do not add speculative contact, search, analytics, or queue indexes. PostgreSQL does not automatically index the referencing side of a foreign key; composite foreign keys and unique targets enforce the proposed relationships. Cross-row integrity requires foreign keys or triggers, not a `CHECK` that queries other rows. [PostgreSQL constraints](https://www.postgresql.org/docs/18/ddl-constraints.html)

## Tenant isolation, roles, and pooled connections

Every adapter query, join, update, and receipt lookup must include the verified owning organization. Enquiry identifiers from a command are selectors only; the loaded row supplies authoritative ownership and state. Never inspect another tenant to explain a failed lookup. A missing, inaccessible, or foreign-tenant resource has the same safe external result.

Enable and force row-level security (RLS) on tenant tables, including memberships, capabilities, grants, fences, audit events, and receipts. Restrict the organization anchor to the selected organization too. Explicit `USING` and `WITH CHECK` policies bind ownership to verified transaction context; missing, empty, malformed, or inconsistent context denies. No policy permits changing ownership. Keep policies simple and do not treat them as a substitute for action/assignment checks. PostgreSQL RLS defaults to denial when enabled without a policy; table owners ordinarily bypass it, and superuser/`BYPASSRLS` roles bypass it even with forcing. Integrity checks bypass RLS and can reveal existence through raw errors, so sanitize constraint failures. RLS does not cover `TRUNCATE`. [PostgreSQL row security](https://www.postgresql.org/docs/18/ddl-rowsecurity.html)

| Database role boundary | Proposed privileges and exclusions |
| --- | --- |
| Runtime application | Non-owner login; `NOSUPERUSER`, `NOBYPASSRLS`, no role/database creation, no migration-role membership or `SET ROLE` route to it. Tenant-scoped necessary reads; enquiry insert and limited update; event insert only; narrow receipt writes. No delete/truncate, schema creation, policy changes, or authority-table writes. Audit reads are limited to internal consistency/recovery, not a user audit-browser permission. |
| Migration/owner | Separate credentials and execution path, never in the runtime pool. Own schema and reviewed migrations; capable of changing protections, therefore privileged and outside RLS tamper-resistance claims. |
| Trusted authority writer | Separate restricted path for synthetic fixtures initially and a later approved policy adapter. May update authority facts through the locking protocol; no enquiry or success-event mutation. This is a technical boundary, not approval of who may administer grants. |
| Fence-lock helper owner | Non-login, non-superuser, non-owner of business/authority tables, no `BYPASSRLS`; only the fence permissions needed by the narrowly scoped helper below. Runtime cannot assume this role. |

Provision explicit grants/default privileges so `PUBLIC`, inherited roles, or writable schemas cannot defeat this matrix. Global actor anchors/fences are not a browsable directory: scope their runtime access to the trusted authenticated actor, with identity-specific RLS or the narrow helper. An enquiry's historical actors can remain referenced without exposing their identity records. [PostgreSQL role attributes](https://www.postgresql.org/docs/18/sql-createrole.html)

For each operation, begin one transaction on one acquired connection. After trusted identity/organization selection, bind tenant and actor context with parameterized `set_config(..., true)` inside that transaction. Validate the bound values against the trusted adapter's values; membership/capabilities are loaded and checked, not inferred from settings. Never use session-level tenant settings or connection-string tenant defaults. All command queries use the same transaction handle, never pool-level query methods that could select another connection. Transaction-local settings end at commit/rollback; rolling back to a savepoint can undo settings, so do not introduce savepoint retries around context setup. [Configuration functions](https://www.postgresql.org/docs/18/functions-admin.html), [SET scope](https://www.postgresql.org/docs/18/sql-set.html)

Initialize pooled connections with no tenant context, detect/reject residual session context on acquisition, and release only after successful cleanup. Use bounded rollback cleanup even after request cancellation; discard a connection if cleanup or state verification fails. Test tenant A → tenant B → no-context reuse after success, errors, cancellation, and panic cleanup. A configurable tenant setting is not authentication: a compromised runtime credential or arbitrary SQL execution could set another tenant value. This proposal protects against omitted filters and normal adapter mistakes; it does not claim RLS defeats compromise of the trusted context-setting tier. Parameterized statements, restricted credentials, and an approved external trust boundary remain mandatory.

Both command/recovery and authority-writer paths must have finite, nonzero transaction, lock, statement, and idle-in-transaction limits, enforced before potentially blocking work. Use approved role/connection defaults plus transaction-scoped settings and an overall application deadline covering acquisition, retries, and commit. PostgreSQL 18 provides `transaction_timeout`, `lock_timeout`, `statement_timeout`, and `idle_in_transaction_session_timeout`; lock timeout applies per lock attempt, so it is not a total transaction budget. Set lock limits below statement limits and review transaction-timeout precedence over longer statement/idle limits. Concrete durations remain an implementation approval decision; do not silently disable limits for policy writers. [PostgreSQL timeout semantics](https://www.postgresql.org/docs/18/runtime-config-client.html)

On timeout, cancellation, or panic, stop command work and roll back with a fresh, independent, finite cleanup deadline rather than the already-canceled request context. Do not retain locks while retrying or awaiting user/network work. Finalize the transaction before pool release; on cleanup error, expired cleanup deadline, terminated session, or uncertain connection state, discard/close that connection instead of returning it for reuse. A lost commit acknowledgement still follows outcome-unknown recovery, not an assumption that cancellation rolled back. Authority writers acknowledge revocation only after a confirmed commit; an uncertain writer outcome must be reconciled. These requirements apply equally when a writer is waiting behind a command's shared authority locks.

## Validated domain reconstruction

The domain now provides `Enquiry.Snapshot()` and `enquiries.Restore(Snapshot)` as preparation for trusted future storage adapters. The snapshot copies all private domain state, including `lastChangedAt`; the enquiry remains immutable. This is in-memory reconstruction, not database persistence, a serialization protocol, or a new business operation. Do not expose it as a client/transport deserialization shortcut, use reflection/unsafe writes, or replay `New` with fabricated authorization to impersonate historical creation.

Restore checks identifier syntax, the existing input/date rules, nonzero instants in the existing UTC year range, reachable state/version/assignment combinations, and last-change ordering before constructing a private value. `New` requires version 1, no assignee, and last change equal to creation; `Under review` and `Qualified` require versions 2 and 3 respectively, a valid assignee ID, and last change at or after creation. It preserves exact nanosecond instants, represented in UTC, without applying the proposed PostgreSQL precision contract. Malformed or inconsistent snapshots return one safe error and no partial enquiry. The zero enquiry exports a zero snapshot, which restore rejects.

A future adapter must decode typed storage with explicit null handling and verify tenant-scoped owner/creator/membership/assignee references and matching event-chain evidence in its transaction. The domain cannot establish that a syntactically valid membership belongs to the supplied organization/actor, that a historical assignee or grant was authorized, or that a matching durable event exists. Step 1 tests SQL reference and event-chain constraints, but their integration with Go reconstruction and current authorization remains unimplemented; accepting a well-formed snapshot or structurally valid SQL row is not proof of storage provenance or historical authority. Unknown storage schema, missing evidence, and cross-table inconsistencies must fail at that future boundary, never be repaired by inventing state or attribution. Any PostgreSQL encoding/precision restriction belongs there, not in the current snapshot domain.

Restore preserves historical values, not current permission: a revoked creator membership does not invalidate their historical attribution. It creates no authorization proof or new success event and takes no current context/clock. `CreationAudit()` continues to return the preserved historical creation facts; calling it is not an audit emission. Detached transition audits are not stored inside `Enquiry` or its snapshot and must be preserved/verified separately by future persistence, not synthesized during restore. Current actions still require fresh authority. Snapshot/restore is an internal trusted-adapter boundary; future transport/AI code must not call it or supply its data. Focused tests cover all reachable states, exact timestamps, distinct identities, detached values, rejected snapshots, and normal authorization/version/time checks on restored enquiries.

## Current authority and concurrent revocation

**Recommendation requiring approval:** keep the current membership, effective enquiry capabilities, and direct transition-grant authority in the same PostgreSQL transaction domain as enquiry writes. A trusted identity adapter supplies authenticated actor and human attestation; the local test harness supplies synthetic attestations only. The tables are authoritative current policy records for the experiment, not a periodically refreshed cache claimed to be current. Policy derivation, organization operational rules, purpose/field restrictions, and grant-issuer eligibility remain undecided; fixtures must label these as assumed pre-resolved facts, not an implemented policy engine.

Coordinate policy changes using the fence rows:

1. A business transaction locks its actor fence, then organization fence, in shared mode, before reading authority. Retain locks until transaction end. Load membership/capability/grant facts after obtaining locks and revalidate identity attestation through the coordinated identity adapter; if any expected fence or authority record is absent, deny. For synthetic actor-revocation tests, the harness changes its identity attestation under the exclusive actor fence and the command rereads that fixture after obtaining its shared lock. This is a test double, not a session verifier or a production revocation ledger. An old `authz.Context`, its timestamp, or a matching cached revision is not a substitute for these reads.
2. Every trusted writer changing organization policy, membership, entitlement, grant, or upstream restriction takes an exclusive organization fence lock **before** modifying facts, increments its revision, and commits the change atomically. Actor/session revocation affecting all memberships must coordinate on the actor fence. Writers affecting both take actor then organization locks, with deterministic ordering for multiple keys. Never upgrade a business shared lock into a policy-writing operation.
3. A revocation committed first is observed and denies the operation. If the business transaction acquired its shared lock first, the writer waits; the command either commits before the revocation or rolls back. Once revocation is acknowledged committed, later commands cannot use pre-revocation facts. This ordering for in-flight operations needs explicit approval; it does not cancel an operation already ordered before revocation. A revision number documents the authority basis but provides no synchronization without the writer protocol.

PostgreSQL `FOR SHARE` blocks conflicting updates/exclusive row locks while permitting other shared readers. `FOR KEY SHARE` is insufficient for changes to non-key policy fields. Holding the organization fence trades some policy-update latency for an explicit, testable ordering without serializing all independent business reads. All writers must participate; uncoordinated external updates invalidate the guarantee. [PostgreSQL locking](https://www.postgresql.org/docs/18/explicit-locking.html)

Row-locking `SELECT` also requires an `UPDATE` privilege, so do not solve this by granting the runtime arbitrary authority writes. Propose one lock-only `SECURITY DEFINER` helper owned by the limited fence-lock role: validate exact actor/organization context, acquire the shared fence locks, return their revisions, and perform no authority mutation. Use fully qualified objects, a fixed trusted search path with temporary schema last, no dynamic SQL, no `PUBLIC` execution, and explicit runtime execute permission. Its owner remains subject to the relevant RLS. Review and adversarially test this small privileged interface before using it. [SELECT privileges](https://www.postgresql.org/docs/18/sql-select.html), [safe security-definer functions](https://www.postgresql.org/docs/18/sql-createfunction.html)

External credential/session revocation is a distinct boundary. A future identity/policy provider must either participate through a coordinated authoritative local revocation ledger with defined acknowledgement semantics, or provide another reviewed freshness/commit protocol. Polling, cached tokens, a network check just before `COMMIT`, and `SERIALIZABLE` on the local database alone cannot prevent an external revocation racing that commit. Until that contract is approved, use synthetic identities only and do not accept untrusted requests. No stale fallback is allowed when the required authority source is unavailable. Do not create session/credential storage or pick an identity provider in this slice.

## Transaction ownership and command ordering

The application owns one unit of work; infrastructure implements its transaction-bound operations. Repositories must not commit independently. Domain and authorization types must not import driver transactions. The current application constructors can receive a trusted operation clock, but their existing success values are only candidates until the persistence coordinator commits.

Recommend PostgreSQL `READ COMMITTED` with explicit authority/enquiry locks, conditional version writes, and the unique constraints above. Each command operates on one enquiry; no multi-resource predicate rule currently needs a broader isolation design. `READ COMMITTED` reads can see new committed data on successive statements; locking reads wait and return the updated row. Locks and conditions, not the isolation-level name alone, establish this proposal's guarantees. Reconsider `SERIALIZABLE` if a later approved rule depends on a set of resources; it still requires retry handling and does not verify external authority. [PostgreSQL transaction isolation](https://www.postgresql.org/docs/18/transaction-iso.html)

Proposed ordering for a new command:

1. Trusted entry code verifies identity and explicit organization selection; reject missing/malformed context before business reads. Treat request key, enquiry selector, expected version, and creation input as untrusted. Do not accept serialized contexts, grants, ownership, actor, assignee, or clocks. Start the transaction, set scoped context, take authority locks, and load current facts. Perform membership/action/scope checks before accessing contact data. For transitions, a current grant must bind the selector to this tenant/action; there is no unrestricted enquiry lookup. For creation, perform current preflight creation authorization and existing input validation before fingerprinting or reserving a receipt. Preflight authorization does not replace the fresh post-wait check below.
2. If receipt support is approved, reserve the scoped request key under its unique constraint using the current actor/membership and protected canonical fingerprint. Reservation is transaction-local and rolls back on failure; never commit a pending receipt. Resolve a competing receipt before locking an enquiry, in the same lock order for every command. Recover an existing committed result only through the separately approved protocol below.
3. For review/qualification, load `(verified organization, enquiry ID)` with a row lock. Fetch only the fields needed by the command. No row means a safe unavailable/unauthorized result. Verify its owner against active organization; reconstruct it through validation. For creation there is no existing row to load or assign.
4. After all potentially blocking locks, obtain a fresh trusted action instant. Recommend the database's `clock_timestamp()` for the future adapter, injected into the existing deterministic Go boundary. `now()`/`CURRENT_TIMESTAMP` represents transaction start and can be stale after waiting. Check inclusive/exclusive validity and current human/grant facts using this action instant. Never use travel dates, a client clock, or a previously issued proof. [PostgreSQL current-time functions](https://www.postgresql.org/docs/18/functions-datetime.html)
5. Run the exact Go authorization against the authoritative enquiry identifiers before exposing state/version diagnostics. Compare command expected version with the stored version, then invoke the existing domain transition. Creation retains authorization-before-input/ID-generation ordering and derives ownership from fresh context. Generate identifiers inside this authorized attempt; rollback may leave unused IDs but no business record. Any domain denial returns no persisted outcome.
6. Insert a new enquiry or conditionally update exactly one row constrained by tenant, ID, expected stored version, and appropriate prior state/assignment. Save state, assignment, version, and last-change instant together. Zero affected rows is a conflict/unavailable result, never a reason to overwrite or silently retry against a newer version. Only the resulting immutable domain value supplies changed fields.
7. Insert the matching success event and complete the receipt in the same transaction. Require exactly one event per resulting version, a contiguous history through that version (one, two, or three events respectively), and matching state/assignment/creator/time facts. Propose narrowly scoped deferred constraint triggers for this consistency, including rejection of a new version without an event, an event without its matching change, or an incomplete receipt. They enforce structural integrity, not duplicate the authorization engine. After all writes, explicitly execute pending deferred integrity checks before the final expiry check; `SET CONSTRAINTS ... IMMEDIATE` checks outstanding deferred constraints and constraint triggers at that point. Any failure rolls back all writes. Leave checks immediate and perform no further data writes that would add deferred work. [PostgreSQL constraint triggers](https://www.postgresql.org/docs/18/sql-createtrigger.html), [forcing deferred checks](https://www.postgresql.org/docs/18/sql-set-constraints.html)
8. After those integrity checks finish, immediately before commit, recheck time-based validity from the locked facts against a fresh server instant; if expiry occurred while waiting or checking integrity, roll back rather than use the old instant as freshness. Retain the original action instant in domain/audit facts. This extra conservative expiry check remains proposed persistence behavior. The authorization ordering point remains the action check under locks; neither a final clock check nor this design guarantees validity at an unknowable future commit/response wall-clock instant. Do no network/user/AI work while locks are held.
9. Commit, then return success. Do not emit an external success event or publish the candidate result before commit. A failed or ambiguous commit returns no claimed success; reconcile as below. Require durable PostgreSQL tables and normal synchronous commit/WAL durability settings for any durability claim, not unlogged tables or asynchronous acknowledgement. This does not promise backup, failover, or disaster recovery. [PostgreSQL asynchronous commit tradeoff](https://www.postgresql.org/docs/18/wal-async-commit.html)

## Concurrency, duplicate requests, retries, and errors

### Approved first-attempt creation fingerprint contract

The following version-1 contract applies to bounded synthetic-data manual
creation and its separate internal receipt recovery. Production key management
and real-data operation remain deferred.

Use standard-library HMAC-SHA-256 with an explicitly injected, exactly 32-byte
secret and store the complete 32-byte result. Reject missing or incorrectly sized
keys. Runtime code neither generates a key nor supplies a default. Never log the
key or canonical payload. Integration fixtures generate ephemeral random keys
and retain each fixture's key across attempts; fixed public keys are test vectors
only. Fingerprint version identifies the encoding, not a key version. Do not
silently change this version-1 encoding. Production key storage, rotation and
verification of retained receipts require a later contract.

Encode these fields in exactly this order. Prefix **every** field, including the
tag and literals, with its unsigned four-byte big-endian UTF-8 **byte** length:

1. Literal `softteros.enquiry.create.fingerprint.v1`.
2. Verified owning/active organization ID.
3. Verified actor ID.
4. Verified membership ID.
5. Scoped receipt request key.
6. Literal command `enquiry.created`.
7. Literal expected version `0`.
8. Validated contact name.
9. Validated contact email.
10. Validated destination.
11. Traveller count in decimal ASCII, without a sign or leading zeros.
12. Travel start.
13. Travel end.

Reject invalid UTF-8 and any field length exceeding 2^32-1; never replace or
truncate. Use the exact validated values persisted in the enquiry: no extra
trimming, case folding or Unicode normalization. Present dates are exact
`YYYY-MM-DD` calendar strings (years 0001–9999), without timezone conversion;
absent dates are empty strings. All six caller-controlled enquiry input fields
are covered. Generated enquiry/event IDs, all timestamps and per-attempt identity
attestation request IDs are excluded. The receipt key is distinct from that
attestation request ID.

Duplicate prevention uses the existing `(organization_id, membership_id,
request_key)` uniqueness constraint, never fingerprint uniqueness. Reserve the
key only after current authorization and input validation; after any reservation
wait, refresh action-time authorization before generating IDs or creating the
domain value. First-attempt creation rejects any already committed scoped key,
even for identical input. It returns no stored result. A
competing uncommitted reservation may block within the existing finite deadlines;
if its transaction rolls back, a waiting fully authorized attempt may become the
first committed creation. No automatic retry is performed. A fingerprint proves
neither authentication nor authorization.

Creation, its event and completed receipt must commit together. Execute deferred
integrity checks before the final fresh expiry check, preserve the original
action instant and return a candidate only after confirmed commit. Preserve
confirmed rollback, cleanup failure and unknown-commit distinctions; an uncertain
outcome must not be retried automatically or represented as successful creation.

### Approved first-attempt start-review contract

`ReviewStarter.StartReview` accepts the trusted actor and per-attempt request ID,
selected organization and membership, enquiry ID, expected version 1, and the
separate receipt key. The existing Go policy requires an attested human, current
membership and the exact `enquiries.review` entitlement. Resolve exactly one
active, unrevoked grant for the same organization, actor, membership, enquiry
and capability at current database time. Zero or multiple eligible grants deny
the command. Out-of-window, inactive, revoked and
nonmatching grants are excluded from the eligible set. Synthetic fixtures
represent pre-resolved purpose and field restrictions.

Use HMAC-SHA-256 with a dedicated, explicitly injected 32-byte review key and
store the full raw 32-byte MAC with `fingerprint_version = 1`. Frame every exact
UTF-8 field with its unsigned four-byte big-endian byte length. Reject invalid
UTF-8 or length overflow. Encode these fields in order.

1. Literal `softteros.enquiry.start_review.fingerprint.v1`.
2. Verified owning organization ID.
3. Attested actor ID.
4. Verified membership ID.
5. Request key.
6. Literal `enquiry.review_started`.
7. Grant-bound enquiry ID.
8. ASCII `1`.

Grant ID, authority revisions, per-attempt request ID, generated event ID,
timestamps and derived assignment are excluded. Record the actual grant and
revisions in the immutable event. The creation encoding is a separate contract.

Hold the shared actor then organization fences through completion. Reserve the
tenant/member/request key and bind the target before acquiring the enquiry row
lock. The reservation checks its membership binding and has no direct enquiry
foreign key. Both directions of the receipt–event binding are deferred. The
enquiry uses `FOR NO KEY UPDATE` to serialize claims, conflict with assigned
readers' `FOR SHARE`, and coexist with foreign-key key-share locks. Refresh
authorization after waits and use the same uniquely eligible grant through the
final expiry check.

The domain supplies the assignment, state, version and action time for the
conditional update and immutable event. Complete the matching receipt, run
`SET CONSTRAINTS ALL IMMEDIATE`, and recheck authority with fresh time before
commit. Only acknowledged commit returns the organization, enquiry and event
IDs, resulting state/version, assignee membership and action time. A used key
returns a duplicate error and no receipt data. Every error leaves the
acknowledgement empty. An unknown commit remains unresolved and review recovery
and automatic retries are outside this slice. Review adds no read entitlement.

### Approved internal start-review acknowledgement recovery

The separately authorized `ReviewStarter.Recover(ctx, request, enquiryID,
expectedVersion, originalRequestKey)` performs read-only historical recovery for
synthetic internal use. Supply expected version 1, the original enquiry/key, and
a fresh trusted actor/request binding. Reuse the same explicitly configured
32-byte review key and unchanged review-v1 encoding. No creation contract changes.

Require the original actor, owning active organization and membership, fresh
authenticated human attestation, current valid membership, the independent
`enquiries.review` entitlement and exactly one currently eligible matching review
grant. For a completed acknowledgement that grant must be the original grant in
the immutable review event. A replacement alone is insufficient. Expiry,
revocation, zero/multiple eligible grants and other-capability/admin substitutes
deny access. A valid historical record that fails current authority is not
corruption. Historical fence revisions need not equal current revisions.

Reuse shared actor then organization fences, post-lock attestation/facts, fresh
database time and the same-grant eligibility recheck after receipt processing.
Keep the fences through transaction completion. One narrow tenant-scoped statement
checks the original receipt, event and resource bindings without selecting private
enquiry contents or its current state/version/assignment. Verify command, actor,
membership, original grant, New/v1 to Under review/v2 self-assignment, and finite
microsecond action/completion instants. Compare the stored original MAC using
`hmac.Equal`; the fingerprint is neither authority nor a uniqueness key.

Only successful recovery-transaction completion returns `StartedReview`: original
organization/enquiry/event IDs, Under review, version 2, original assignee membership
and original action instant. Later qualification does not change these historical
values. Recovery never invokes StartReview, tests the current New/unassigned state,
generates IDs, writes records, retries or grants general enquiry-read access.

- `ErrReviewUnconfirmed`: no visible eligible receipt, including another scope,
  command or target; or a well-formed pending reservation with a matching MAC.
  Pending review metadata already binds its enquiry but has no event, resulting
  version, completion instant or joined original event/grant/assignee facts.
- `ErrReviewMismatch`: an eligible, structurally valid receipt has a different MAC.
- `ErrStored`: malformed metadata, partial completion, invalid event/resource
  bindings, unsupported encoding or invalid timestamps. A pending reservation's
  legitimate absence of completion fields is not corruption.
- Current authority denial/unavailability, query failures, cancellation and
  transaction/cleanup failures retain safe existing categories. Invalid selectors
  or an expected version other than 1 return `ErrSelector`.

Every error returns an empty acknowledgement. Absence, denial or an unsuccessful
recovery transaction never proves the original command rolled back or permits
re-execution. Review recovery tests cover real receipt visibility and reuse the
existing Unix-socket proxy for successful delivery, withheld successful COMMIT
reply and unforwarded COMMIT request. Independent connections check review and
creation records, backend exit, connection replacement and unchanged recovery
results. This is controlled local transport coverage, not production-network
certification. Pending/malformed decoder fixtures do not weaken SQL constraints.
Reassignment, production identity/authority administration, key storage/rotation,
receipt retention, real data, HTTP/UI and deployment remain separate work.

**Qualified development checkpoint — open validation incident:** The recovery
review passed; all eight new recovery integration groups passed in normal/race
modes, including controlled transport-failure coverage. The full race run failed
in the existing assigned-read expiry test
(`TestIntegrationAssignedEnquiryReadExpiry/after_reading_trip_fields`): expected
`ErrEnquiryUnavailable`, received `ErrEnquiryReadFailed` → `ErrStorage` → `ErrCleanup`.
Subsequent targeted executions passed, including the single instrumented
diagnostic, but the original cause remains unknown. No recovery defect or justified
code repair was identified; this does not establish that the original failure was
harmless or unrelated. Keep the incident open: revisit it if it recurs during
normally required validation or new correlated evidence appears, and explicitly
reassess it before production release. This checkpoint does not assert a clean
full-race suite or production readiness.

Two authorized reviewers can concurrently claim the same `New` enquiry, but only one may commit version 2 and self-assignment. The loser observes the committed version/state after waiting and fails; its receipt reservation and candidate event roll back. A lock timeout must not skip the row or choose an alternative assignee. Qualification rechecks the exact stored membership, not merely the same actor or a different membership belonging to that person. Stale expected versions are never refreshed automatically. A new request repeating an already completed transition remains invalid.

**Approved internal creation recovery:** A caller with fresh attestation and current `enquiries.create` authority through the original actor, organization and membership may recover only the historical acknowledgement for a matching manual creation. Use the original request key and exact creation input, the same configured key used for the version-1 MAC, and a separately attested request ID. Under the same authority fences, read and verify the eligible receipt and its immutable creation bindings in one statement, compare its stored MAC in constant time, and recheck validity before releasing receipt information. The acknowledgement contains the tenant, enquiry and event IDs, original action, resulting version and action instant. A receipt that is not visible leaves completion unconfirmed. This path performs no record writes and never retries the original command. See the [bounded recovery contract](../internal/modules/enquiries/postgres/FIRST_CREATION.md#read-only-receipt-recovery).

**Proposed command-recovery semantics require approval.** Recommend a scoped idempotency key plus receipt for all three commands, especially creation, which otherwise has no expected-version duplicate guard. The same key must identify the same actor, membership, command, selector, expected version, and exact validated creation input. Use a versioned keyed fingerprint to compare private input without storing it twice; no plain hash advertised as anonymization. Approve canonicalization, key management, and receipt lifetime before real data. Synthetic tests can use an ephemeral test key. The request key is never an authorization secret or resource ID.

A duplicate key with different command facts fails safely. Matching concurrent submissions converge on one committed event/receipt through uniqueness; after a winner rolls back, a new fully authorized attempt can proceed. On a matching committed receipt, do not rerun the domain transition, update timestamps, create another audit event, or return a later mutable enquiry as the old result. Recommend returning only a committed-command acknowledgement (tenant-scoped resource/event IDs, action, resulting version, original instant), expressly a recovered prior outcome. This is different from permitting repeated transitions and must be approved as a command contract. Do not infer business duplicates from contact email or similar input; that is deferred product policy.

Completed receipts are immutable. No update, upsert, or retry may rebind request identity (tenant, actor, membership, key, command, expected version), fingerprint, resource, event, outcome, or completion facts. Restrict technical writes to reserving and completing a receipt once within the original transaction; enforce immutability after completion, not just at the calling code. Receipt consistency checks must match the referenced event's tenant, actor, membership, action, resource, resulting version, and success outcome, including the command-to-action mapping. Deny mismatches rather than rewriting either record; retention remains separately deferred.

Recovery must reverify identity, selected organization, same membership/actor, current exact capability, and resource/action grant where required. After any blocking receipt resolution and consistency checks, recheck that current authority and inclusive-start/exclusive-end expiry using fresh trusted time immediately before returning the minimal acknowledgement, retaining the relevant authority locks until transaction completion. A pre-wait context or timestamp is insufficient; if intervening work blocks again, repeat the final check. It cannot use the old receipt's successful authorization as present permission. A now-revoked actor/member/grant receives no receipt details; an internal authorized reconciliation path may still establish whether a commit occurred. Recovery never reruns the transition or grants general read/audit access. Approval must explicitly bound command acknowledgement access; until then, no user-facing receipt read path or replay-success behavior is authorized. No cached full enquiry/contact response is proposed, and response-time checks do not guarantee authorization at an unknowable later delivery instant.

On a lost connection or timeout during `COMMIT`, the outcome may be unknown: do not claim rollback and do not resubmit with a new key. Use a fresh connection to the authoritative primary and the same scoped key under fresh authorization. If the original transaction is unresolved, wait within bounded limits or report outcome unknown. A missing receipt from one read is not proof that an in-flight transaction cannot later commit; a retry with the same key must serialize with it via uniqueness. A persisted receipt links to the matching committed event. If safe resolution is unavailable, preserve the uncertainty instead of guessing. This is at-most-one committed command per retained key, not a universal exactly-once delivery guarantee.

Retry only a complete transaction known to have aborted, with fresh authority/time/row loading, bounded attempts, and the original expected version/key. SQLSTATE `40001` and appropriate deadlock `40P01` are candidates; do not automatically retry denials, stale versions, malformed records, arbitrary uniqueness violations, or ambiguous commits. PostgreSQL requires retrying the whole transaction, not just the failing statement. [PostgreSQL serialization failure handling](https://www.postgresql.org/docs/18/mvcc-serialization-failure-handling.html)

Translate infrastructure errors into safe categories: unauthorized/unavailable resource, invalid input/transition, version conflict, temporary storage failure, integrity failure, and outcome unknown. Preserve existing domain sentinels internally. Never expose SQL, constraint values, connection strings, contacts, authority details, or another tenant's existence. Log a safe correlation ID/reason category under restricted diagnostics. Authorization must precede informative state/version errors. A denial or rollback leaves the entire enquiry, assignment, receipt, and success-event set unchanged; separate minimized denial telemetry is not a success event and must not be falsely rolled into the aborted transaction as durable evidence.

## Audit protection and minimized data

Store typed success events, not arbitrary JSON or text. Common fields: event ID, command/correlation ID, action, fixed success outcome/reason category, owning/active organization, enquiry, actor, membership, exact capability, action instant, resulting version, and relevant authority revisions. Both organizations must match for this slice. Creation records `enquiry.created`, `enquiries.create`, initial `New`, version 1, and no prior state/assignee or transition-grant ID; do not invent a grant for creation. Enrich the existing detached creation facts only with trusted envelope values and known initial-state facts.

Transitions retain every existing `TransitionAudit` field: previous/new states, previous/resulting versions, previous/resulting assignee, actor/member/grant/capability, organizations, enquiry, action, and instant. Bind transition grant evidence with the full immutable grant tuple, and enforce the event's actor/member/organization references. Event IDs/correlation IDs are generated or strictly validated technical values, never free-text excuses or credentials. Audit events do not contain contact names/emails, destinations, travel dates, passports, medical/payment information, tokens, request bodies, or AI prompts.

Constrain the event shape by exact action: creation has absent prior state/version/assignee and no transition grant; review has `New` → `Under review`, versions 1 → 2, no prior assignee, and the acting membership as new assignee; qualification has `Under review` → `Qualified`, versions 2 → 3, and the same acting membership in both assignee fields. Transition grant/binding fields must be non-null, so nullable foreign-key components cannot bypass their checks. Receipt completion requires an event and resource/resulting-version binding even for creation; a pending nullable reservation is never a valid committed receipt.

Runtime may append valid events in the command transaction but cannot update/delete them. The integrity checks above catch mismatched/omitted events; they do not prove that a compromised trusted runtime told the truth about authorization. Owners, privileged migrations, and database administrators remain powerful. Before real data, approve audit-reader authority, denied-action telemetry, operational access review, tamper detection/protection appropriate to the threat model, and backup/restore verification. No hash chain, external log service, retention period, or compliance claim is silently required or implemented here. Deletion/anonymization, legal holds, and receipt/key lifetime must be designed together without undermining audit accountability or keeping personal data indefinitely.

## Driver and narrowly scoped dependency proposal

Recommend `github.com/jackc/pgx/v5` with `pgxpool` in the PostgreSQL infrastructure adapter only. The upstream project recommends its native interface when PostgreSQL is the sole target and no library requires `database/sql`; `pgx/v5/stdlib` remains a reasonable alternative if standard `database/sql` interfaces become useful. The native option offers explicit PostgreSQL transaction/error/type handling; the alternative adds abstraction without removing the external driver requirement. Choose one pool, not both layered together. [Upstream pgx guidance](https://github.com/jackc/pgx)

Propose an exception limited to a reviewed, pinned pgx v5 release and its necessary transitive runtime modules. Domain, authorization, and their tests stay standard-library-only; application ports expose project/standard-library types. No ORM, migration framework, query generator, mocking framework, or unrelated package is included in this exception. The inspected upstream v5.10.0 module declares additional modules, so the exception cannot truthfully mean one dependency with no transitive code. Inventory the actual build graph, versions, licenses, and advisories before approval; distinguish runtime from upstream test dependencies. Select the then-supported patch after verification with required Go 1.27.3 and the approved PostgreSQL version. No dependency policy, `go.mod`, or `go.sum` changes are authorized by this proposal. [Upstream versioned module manifest](https://github.com/jackc/pgx/blob/v5.10.0/go.mod)

Use parameterized queries and explicit transaction methods. In the inspected pgxpool implementation, canceling the context used to begin a transaction does not automatically roll it back; implementation must always finalize it and safely release/discard its connection. Verify these details again against the pinned release. [Upstream pgxpool transaction behavior](https://github.com/jackc/pgx/blob/v5.10.0/pgxpool/pool.go)

Technical claims were checked against PostgreSQL 18 and upstream pgx documentation on 2026-10-28. Recommend a supported PostgreSQL 18 minor for the first local experiment; record the exact approved patch when implementing rather than installing an implicit latest version. PostgreSQL recommends current minor releases within a supported major. This document does not select hosting or require a container. [PostgreSQL version policy](https://www.postgresql.org/support/versioning/)

## Proposed local integration-test plan

After separate implementation/environment approval, use only a local disposable database, synthetic identities/grants, and contacts at reserved example domains. Verify an explicit local target and disposable database marker before setup or cleanup; never run fixtures against a shared/customer database. Use migration and runtime roles separately. Allocate independent test databases or isolated fixtures for concurrent tests; use barriers and actual separate connections rather than timing-only sleeps. Drop only the verified disposable resources after tests, including failed runs. Step 1 implements only the SQL subset documented in its reproduction guide; the remaining integration evidence below is still required before an adapter is complete.

| Area | Required evidence before considering the adapter complete |
| --- | --- |
| Round trips | Create, review, qualify; exact input, creator, owner, assignee, version, last-change and audit values after reload; multiple actors/memberships and one actor in multiple organizations. Historical dates, leap days, complete/ordered ranges, limits, null handling, and precision boundaries remain correct. |
| Tenant isolation | Run as the real runtime role: deliberately omit a query filter; absent/wrong/empty context; guessed IDs; joins; cross-tenant creator/assignee/grant/event/receipt references; immutable ownership. Include the isolated org-2 active/member versus org-1 grant/enquiry case. No cross-tenant data or raw constraint errors escape. |
| Roles and pooling | Runtime cannot become owner, bypass RLS, change policies/authority, update/delete audits, truncate, or create shadow objects. Verify helper scope/search-path protection. Reuse one connection across tenants and no-context operations after commit, rollback, cancellation, errors, and cleanup failure. |
| Bounded transactions and cleanup | Exercise finite transaction, lock, statement, and idle-in-transaction limits for command/recovery and authority-writer paths. Cancel during locks, statements, and commit; simulate a stalled client and a writer blocked by a command. Verify independent rollback deadlines, eventual lock release, no reuse of a failed/terminated/uncertain connection, safe pool reuse after verified cleanup, and outcome-unknown handling where commit was sent. |
| Competition and stale writes | Simultaneous review claims by different memberships: exactly one state/assignment/event commits, loser changes nothing. Qualification by another membership of the same actor fails. Stale/zero versions, direct/repeated/invalid transitions, and concurrent qualifications produce no duplicate events. |
| Authority freshness | Revoke membership, remove effective capability, revoke/change grant status, or invalidate actor authority while another connection waits. Exercise both fence acquisition orders; revocation-first denies, command-first finishes or rolls back before revocation acknowledges. Test absent fences, source failure, and newly built context using changed facts. |
| Expiry | Exact inclusive start/exclusive expiry for both membership and grant; expiry while waiting for the enquiry lock or deferred integrity checks; pending checks must finish before the final expiry check, which must roll back on expiry without rewriting the action instant. A stale pre-wait timestamp must not authorize. Test future adapter precision rejection without narrowing domain snapshots or extending a validity interval. |
| Corrupt storage | Constraint-level rejection of cross-tenant and malformed rows; isolated privileged fixture injection or decoded-record tests for conditions beyond SQL checks. Unknown states, wrong versions, invalid text/date/time, wrong identity binding, absent/mismatched audit chain, and last-change-before-creation fail restoration safely. Never relax the runtime role to create these fixtures. |
| Atomic failure | Force event insert failure after the candidate enquiry write; independently observe complete rollback of creation or transition, assignment, version, timestamp, receipt, and all events. Also fail receipt completion and deferred integrity checks. No success result escapes. |
| Duplicate and uncertain outcomes | Same key/same facts concurrently commits once; changed facts/key misuse fails; independent keys do not merge enquiries. Attempt every completed-receipt rebinding and event tenant/actor/member/action/resource/version/outcome mismatch: all fail without changing either record. Abort-before-commit can retry; drop acknowledgement after commit recovers only the prior minimal outcome. Expiry/revocation during blocking receipt resolution or before final recovery return denies details; recovery creates no transition or success event. Unresolved commit is not treated as rollback. |
| Safe retries and diagnostics | Force a known aborted deadlock/serialization failure and verify a full fresh attempt, original expected version, bounded failure, no partial event, no double assignment, and no private input/SQL/credentials in errors or logs. |

Keep the existing unit/authorization tests, race tests, vet, formatting, and diff checks. Database tests supplement rather than replace the mutation-proven authorization boundaries. Successful integration tests would validate a local synthetic-data adapter, not external identity verification, production operations, or all future workflows.

## Decisions and approval gates

Beyond the explicitly authorized SQL-only Step 1 experiment, recommendations remain proposals. No additional business capability, qualification threshold, organization policy, grant-administration authority, retention period, vendor, or traffic target is decided here.

| Before further local synthetic-data implementation | Recommendation and tradeoff requiring approval |
| --- | --- |
| Implementation boundary | Domain snapshots and the SQL-only Step 1 foundation are prepared. Authorize a separate later task for the Go transaction coordinator/adapter and remaining integration tests. Preserve existing policy and module direction. |
| Environment and driver exception | Local PostgreSQL 18.6 setup was separately approved. Approve and review a pinned pgx dependency graph before any driver/dependency change; Step 1 adds none. |
| Keys and representation | Step 1 tests composite tenant keys, closed schema states/versions and microsecond SQL storage. Generated application IDs and the future adapter's pre-binding precision contract still need approval. Rejecting unsupported storage precision narrows accepted storage facts, not domain values. |
| Authority experiment | Step 1 tests synthetic authority rows, revisions and the limited lock helper. Future coordinator/identity integration and cooperating-writer revocation ordering remain separate decisions; these SQL fixtures do not implement policy derivation or freshness. |
| In-flight authorization and expiry | Approve command-before-revocation ordering under locks and the final conservative expiry check. If revocation must cancel already in-flight operations or validity must hold at a different ordering point, resolve that requirement before coding. |
| Duplicate/commit recovery | First-attempt receipts and command-specific version-1 fingerprints are approved for internal synthetic creation and start-review. Only manual creation has approved recovery under fresh authority. Other recovery, user-facing access, production keys and receipt lifetime require separate approval. Unresolved completion must never trigger an automatic retry. |

Before accepting **untrusted requests**, separately approve and implement verified identity/session construction, authoritative policy/operational-capability and grant derivation/administration, coordinated revocation/freshness contract, server-side request/response and field controls, command-recovery authorization, scoped reads, bounded resource use, and safe denial telemetry. Synthetic fixtures cannot substitute for these. The existing human-only transition rule and AI prohibition remain mandatory; no AI integration is implied.

Before storing **real customer data**, additionally approve purposes/access for stored fields and audit readers; retention/deletion/anonymization and receipt lifetime; credential/key handling, encryption/residency requirements as applicable; privileged access controls; durable audit protection; backup/restore and incident procedures. Do not choose periods, hosting, compliance obligations, or legal-hold rules by inference. Qualification evidence and travel-date actionability need product decisions before a later workflow automates or relies on them; persistence must merely preserve the existing authorized human decisions.

Domain snapshots and SQL-only Step 1 do not authorize further application database implementation, external requests, customer data, deployment, or any deferred workflow. The broader persistence design remains PROPOSED and requires separate review before implementation.
