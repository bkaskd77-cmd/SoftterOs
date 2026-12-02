import { test } from "node:test";
import assert from "node:assert/strict";
import { createAssignedSummaryController, decodeSummary, readAssignedSummary, responseByteLimit, SummaryReadError, type Summary, type SummaryState, type SummaryTarget } from "./assigned-summary.ts";
import { createCreationController, journalKey as creationKey, type CreationState } from "./creation.ts";
import { createReviewController, journalKey as reviewKey, type ReviewState } from "./review.ts";
import type { Session } from "./intake.ts";

const session: Session = { operation_owner: "a".repeat(64), csrf_token: "c".repeat(43), scopes: [
  { organization_id: "org-a", membership_id: "member-a", label: "A" },
  { organization_id: "org-b", membership_id: "member-b", label: "B" },
] };
const target: SummaryTarget = { owner: session.operation_owner, organization_id: "org-a", membership_id: "member-a", enquiry_id: "ENQ-00001" };
const summary: Summary = { enquiry_id: "ENQ-00001", state: "Under review", version: 2, destination: "Tromsø", traveller_count: 2, travel_start: "2020-02-29", travel_end: "2020-03-01" };
const response = (value: Summary = summary) => ({ summary: value, request_id: "req-assigned" });
const errorBody = (code: string) => ({ error: { code }, request_id: "req-assigned" });
function deferred<T>() { let resolve!: (value: T) => void; let reject!: (reason: unknown) => void; const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no; }); return { promise, resolve, reject }; }
function fixture(read: typeof readAssignedSummary = async () => summary) {
  let state: SummaryState = { status: "closed", target: null, summary: null };
  const calls: { session: Session; target: SummaryTarget; signal: AbortSignal }[] = [];
  const controller = createAssignedSummaryController(value => { state = value; }, async (session, target, signal) => {
    calls.push({ session, target, signal }); return read(session, target, signal);
  });
  controller.activate(session, session.scopes[0]);
  return { controller, calls, get state() { return state; } };
}

test("assigned projection validates both exact state/version pairs and calendar values", () => {
  for (const value of [summary, { ...summary, state: "Qualified" as const, version: 3 as const }, { ...summary, travel_start: null, travel_end: null }, { ...summary, destination: "山".repeat(200), traveller_count: 99, travel_start: "0001-01-01", travel_end: "9999-12-31" }]) {
    assert.deepEqual(decodeSummary(response(value), target.enquiry_id), value);
  }
  for (const change of [
    { enquiry_id: "ENQ-OTHER" }, { enquiry_id: ["ENQ-00001"] }, { state: "New", version: 1 }, { state: "Qualified", version: 2 }, { version: "2" },
    { destination: ["Tromsø"] }, { destination: " " }, { destination: " Bergen" }, { destination: "Bergen\n" }, { destination: "x".repeat(201) }, { destination: "\ud800" }, { destination: "A\u2028B" }, { destination: "A\u2029B" },
    { traveller_count: "2" }, { traveller_count: 0 }, { traveller_count: 100 }, { traveller_count: 1.5 }, { traveller_count: NaN },
    { travel_start: null }, { travel_start: ["2020-02-29"] }, { travel_start: "0000-01-01" }, { travel_start: "2023-02-29" }, { travel_start: "2020-03-02" },
    { travel_end: "2020-03-01T00:00:00Z" }, { contact_name: "excluded" }, { receipts: [] }, { grants: [] },
  ]) assert.throws(() => decodeSummary({ ...response(), summary: { ...summary, ...change } }, target.enquiry_id), SummaryReadError);
  for (const value of [null, [], { ...response(), request_id: ["req-assigned"] }, { ...response(), extra: true }]) assert.throws(() => decodeSummary(value, target.enquiry_id));
});

test("only explicit open/refresh reads, with frozen selectors and detached values", async () => {
  const f = fixture(); assert.equal(f.calls.length, 0); await f.controller.refresh(); assert.equal(f.calls.length, 0);
  const selected = { ...target }; const pending = f.controller.open(selected); selected.enquiry_id = "changed"; await pending;
  assert.deepEqual(f.calls[0].target, target); assert.deepEqual(f.state.summary, summary);
  f.state.summary!.destination = "caller changed copy";
  await f.controller.refresh(); assert.equal(f.state.summary!.destination, "Tromsø"); assert.equal(summary.destination, "Tromsø");
  assert.equal(f.calls.length, 2); f.controller.close(); assert.deepEqual(f.state, { status: "closed", target: null, summary: null });
  await f.controller.refresh(); assert.equal(f.calls.length, 2);
});

test("refresh clears fields before waiting and exposes no stale data on denial or failure", async () => {
  for (const kind of ["unavailable", "failure", "session"] as const) {
    const wait = deferred<Summary>(); let first = true;
    const f = fixture(async () => { if (first) { first = false; return summary; } return wait.promise; });
    await f.controller.open(target); const pending = f.controller.refresh(); assert.equal(f.state.status, "loading"); assert.equal(f.state.summary, null);
    wait.reject(new SummaryReadError(kind)); await pending; assert.equal(f.state.status, kind); assert.equal(f.state.summary, null);
  }
});

test("late results cannot cross scope, identity or same-owner replacement session", async () => {
  for (const replacement of [
    { session, scope: session.scopes[1] },
    { session: { ...session, operation_owner: "b".repeat(64) }, scope: session.scopes[0] },
    { session: { ...session, csrf_token: "d".repeat(43) }, scope: session.scopes[0] },
    { session: null, scope: null },
  ]) {
    const wait = deferred<Summary>(), f = fixture(async () => wait.promise);
    const pending = f.controller.open(target); f.controller.activate(replacement.session, replacement.scope);
    assert.equal(f.calls[0].signal.aborted, true); assert.equal(f.state.summary, null);
    wait.resolve(summary); await pending; assert.equal(f.state.status, "closed"); assert.equal(f.state.target, null); assert.equal(f.state.summary, null);
  }
});

test("late target and close/dispose results are ignored even when a collaborator ignores abort", async () => {
  const old = deferred<Summary>(), fresh = deferred<Summary>(); let calls = 0;
  const f = fixture(async () => (++calls === 1 ? old.promise : fresh.promise));
  const first = f.controller.open(target), second = f.controller.open({ ...target, enquiry_id: "ENQ-00002" });
  fresh.resolve({ ...summary, enquiry_id: "ENQ-00002" }); await second;
  old.resolve(summary); await first; assert.equal(f.state.summary!.enquiry_id, "ENQ-00002");
  for (const action of ["close", "dispose"] as const) {
    const wait = deferred<Summary>(), pendingFixture = fixture(async () => wait.promise);
    const pending = pendingFixture.controller.open(target); pendingFixture.controller[action]();
    const previous = structuredClone(pendingFixture.state); wait.resolve(summary); await pending;
    assert.deepEqual(pendingFixture.state, previous); assert.equal(pendingFixture.calls[0].signal.aborted, true);
  }
});

test("foreign acknowledgement selectors and activation without a live session never dispatch", async () => {
  const f = fixture();
  for (const change of [{ owner: "b".repeat(64) }, { organization_id: "org-b" }, { membership_id: "member-b" }, { enquiry_id: "bad id" }]) await f.controller.open({ ...target, ...change });
  assert.equal(f.calls.length, 0); f.controller.activate(null, null); await f.controller.open(target); assert.equal(f.calls.length, 0);
  f.controller.activate(session, session.scopes[0]); assert.equal(f.calls.length, 0);
});

test("transport is a protected GET with exact selectors, no authority claims or storage", async context => {
  context.mock.method(globalThis, "fetch", async (path: string | URL | Request, init: RequestInit) => {
    const url = new URL(String(path), "http://127.0.0.1"); assert.equal(url.pathname, "/api/enquiries/assigned-summary");
    assert.deepEqual([...url.searchParams], [["organization_id", "org-a"], ["membership_id", "member-a"], ["enquiry_id", "ENQ-00001"]]);
    assert.equal(init.method, "GET"); assert.equal(init.body, undefined); assert.equal(init.cache, "no-store"); assert.equal(init.credentials, "same-origin"); assert.equal(init.redirect, "error");
    assert.deepEqual(init.headers, { "X-SoftterOs-Demo": "1", "X-SoftterOs-CSRF": session.csrf_token });
    return new Response(JSON.stringify(response()), { headers: { "Content-Type": "Application/JSON; Charset=\"UTF-8\"" } });
  });
  assert.deepEqual(await readAssignedSummary(session, target, new AbortController().signal), summary);
});

test("strict media, body and status validation never returns a partial summary", async context => {
  let status = 200, body: unknown = response(), media: string | null = "application/json";
  context.mock.method(globalThis, "fetch", async () => new Response(JSON.stringify(body), { status, headers: media === null ? {} : { "Content-Type": media } }));
  for (const invalid of [null, "", "application/jsonp", "text/plain", "application/json; charset=latin1", "application/json; x=y", "application/json; charset=utf-8; charset=utf-8"]) {
    media = invalid; let first = true;
    const real = fixture(async (...args) => { if (first) { first = false; return summary; } return readAssignedSummary(...args); });
    await real.controller.open(target); assert.deepEqual(real.state.summary, summary);
    await real.controller.refresh(); assert.equal(real.state.status, "failure"); assert.equal(real.state.summary, null);
  }
  media = "application/json";
  for (const value of [{ ...response(), summary: { ...summary, enquiry_id: "ENQ-OTHER" } }, { ...response(), extra: true }, { summary, request_id: null }]) {
    body = value; await assert.rejects(readAssignedSummary(session, target, new AbortController().signal), SummaryReadError);
  }
  for (const [code, http, kind] of [["enquiry_unavailable", 404, "unavailable"], ["session_required", 401, "session"], ["request_rejected", 403, "failure"], ["enquiry_read_failed", 503, "failure"], ["invalid_request", 400, "failure"], ["method_not_allowed", 405, "failure"], ["enquiry_unavailable", 503, "failure"]] as const) {
    body = errorBody(code); status = http;
    await assert.rejects(readAssignedSummary(session, target, new AbortController().signal), (error: unknown) => error instanceof SummaryReadError && error.kind === kind);
  }
  status = 404; body = { ...errorBody("enquiry_unavailable"), summary };
  await assert.rejects(readAssignedSummary(session, target, new AbortController().signal), (error: unknown) => error instanceof SummaryReadError && error.kind === "failure");
});

test("fragmented UTF-8 is preserved and streamed bytes are bounded independently of Content-Length", async context => {
  const data = new TextEncoder().encode(JSON.stringify(response())); let bytes = data, claimed = "1", cancelled = false;
  context.mock.method(globalThis, "fetch", async () => {
    let offset = 0;
    return new Response(new ReadableStream<Uint8Array>({ pull(controller) { if (offset === bytes.length) controller.close(); else controller.enqueue(bytes.slice(offset, ++offset)); }, cancel() { cancelled = true; } }), { headers: { "Content-Type": "application/json", "Content-Length": claimed } });
  });
  assert.deepEqual(await readAssignedSummary(session, target, new AbortController().signal), summary);
  bytes = new Uint8Array(responseByteLimit + 2).fill(32); claimed = "0";
  await assert.rejects(readAssignedSummary(session, target, new AbortController().signal), SummaryReadError); assert.equal(cancelled, true);
  bytes = new Uint8Array([0xff]); await assert.rejects(readAssignedSummary(session, target, new AbortController().signal), SummaryReadError);
});

test("cancellation and deadline are bounded without replay, including a stalled body", async context => {
  context.mock.timers.enable({ apis: ["setTimeout"] }); let calls = 0, cancelledBody = false;
  context.mock.method(globalThis, "fetch", async () => { calls++; return new Response(new ReadableStream({ cancel() { cancelledBody = true; } }), { headers: { "Content-Type": "application/json" } }); });
  const signal = new AbortController(); const pending = readAssignedSummary(session, target, signal.signal); const rejection = assert.rejects(pending, SummaryReadError);
  await Promise.resolve(); signal.abort(); await rejection; assert.equal(calls, 1); assert.equal(cancelledBody, true);
  const second = readAssignedSummary(session, target, new AbortController().signal); const expired = assert.rejects(second, SummaryReadError);
  await Promise.resolve(); context.mock.timers.tick(35000); await expired; assert.equal(calls, 2);
  const already = new AbortController(); already.abort(); await assert.rejects(readAssignedSummary(session, target, already.signal), SummaryReadError); assert.equal(calls, 2);
});

test("a read cannot change creation/review acknowledgements, unresolved journals or recovery controls", async () => {
  const values = new Map<string, string>(); const storage = { getItem: (key: string) => values.get(key) ?? null, setItem: (key: string, value: string) => { values.set(key, value); }, removeItem: (key: string) => { values.delete(key); } };
  let creation: CreationState, review: ReviewState;
  const creator = createCreationController(storage, value => { creation = value; }, async () => ({ kind: "uncertain", code: "delivery_unknown" }), () => "creation-original");
  creator.activate(session, session.scopes[0]);
  await creator.submit({ contact_name: "Synthetic", contact_email: "synthetic@example.test", destination: "Bergen", traveller_count: 2, travel_start: "", travel_end: "" });
  const reviewer = createReviewController(storage, value => { review = value; }, async () => ({ kind: "confirmed", acknowledgement: { organization_id: "org-a", enquiry_id: target.enquiry_id, event_id: "event-review", state: "Under review", version: 2, assignee_membership_id: "member-a", at: "2026-12-01T12:00:00Z" } }), () => "review-original");
  reviewer.activate(session, session.scopes[0]); await reviewer.submit({ enquiry_id: target.enquiry_id, expected_version: 1 });
  const before = [...values], previousReview = structuredClone(review!), previousCreation = structuredClone(creation!);
  const f = fixture(async () => { throw new SummaryReadError("unavailable"); }); await f.controller.open(target); await f.controller.refresh(); f.controller.close();
  assert.deepEqual([...values], before); assert(values.has(creationKey)); assert(values.has(reviewKey)); assert.deepEqual(review!, previousReview); assert.deepEqual(creation!, previousCreation);
  await creator.check(); await reviewer.check(); assert.equal(creation!.operation!.status, "uncertain"); assert.equal(review!.operation!.status, "confirmed"); assert.deepEqual(review!.acknowledgement, previousReview.acknowledgement);
});
