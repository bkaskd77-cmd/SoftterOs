import { test } from "node:test";
import assert from "node:assert/strict";
import { createQueueController, decodePage, decodeSession, loadSession, readPage, ReadError, type Page, type QueueState, type Session } from "./intake.ts";

const item = { enquiry_id: "ENQ-01001", state: "New", version: 1, destination: "Tromsø", traveller_count: 2, travel_start: "2025-06-01", travel_end: "2025-06-08" };
const session: Session = { csrf_token: "a".repeat(43), operation_owner: "a".repeat(64), scopes: [{ organization_id: "org-a", membership_id: "member-a", label: "A" }, { organization_id: "org-b", membership_id: "member-b", label: "B" }] };

test("minimal projection and historical/calendar boundary values", () => {
  assert.deepEqual(decodePage({ items: [item], next_after_enquiry_id: "ENQ-01001" }, 1, ""), { items: [item], next_after_enquiry_id: "ENQ-01001" });
  for (const dates of [[null, null], ["0001-01-01", "9999-12-31"], ["2000-02-29", "2000-02-29"]]) {
    const row = { ...item, travel_start: dates[0], travel_end: dates[1] };
    assert.deepEqual(decodePage({ items: [row], next_after_enquiry_id: null }, 25, "").items[0], row);
  }
  assert.deepEqual(decodePage({ items: [], next_after_enquiry_id: null }, 25, "ENQ-99999"), { items: [], next_after_enquiry_id: null });
});

test("unexpected protected fields, wrong states and malformed pages fail closed", () => {
  for (const row of [{ ...item, contact_email: "private@example.test" }, { ...item, state: "Under review" }, { ...item, version: 2 }, { ...item, traveller_count: 1.5 }, { ...item, traveller_count: 100 }, { ...item, destination: " padded" }, { ...item, travel_start: null }, { ...item, travel_end: "2025-02-29" }, { ...item, travel_start: "0000-01-01" }]) {
    assert.throws(() => decodePage({ items: [row], next_after_enquiry_id: null }, 25, ""), ReadError);
  }
  assert.throws(() => decodePage({ items: [item, item], next_after_enquiry_id: null }, 25, ""));
  assert.throws(() => decodePage({ items: [item], next_after_enquiry_id: null }, 25, "ENQ-01001"));
  assert.throws(() => decodePage({ items: [item], next_after_enquiry_id: "ENQ-01002" }, 1, ""));
  assert.throws(() => decodePage({ items: [item], next_after_enquiry_id: "ENQ-01001" }, 25, ""));
  assert.throws(() => decodePage({ items: [], next_after_enquiry_id: null, total: 0 }, 25, ""));
});

test("session selectors are bounded metadata without authority claims", () => {
  assert.deepEqual(decodeSession(session), session);
  assert.throws(() => decodeSession({ ...session, authorized: true }));
  assert.throws(() => decodeSession({ ...session, scopes: [session.scopes[0], session.scopes[0]] }));
  assert.throws(() => decodeSession({ ...session, scopes: [{ ...session.scopes[0], capabilities: ["enquiries.intake.read"] }] }));
});

function deferred<T>() { let resolve!: (value: T) => void; let reject!: (reason: unknown) => void; const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no; }); return { promise, resolve, reject }; }

test("scope change clears old data and ignores a late success despite ignored abort", async () => {
  const a = deferred<Page>(), b = deferred<Page>(); const states: QueueState[] = []; const signals: AbortSignal[] = [];
  const controller = createQueueController(value => states.push(value), (_session, scope, _limit, _after, signal) => { signals.push(signal); return scope.organization_id === "org-a" ? a.promise : b.promise; });
  const first = controller.load(session, session.scopes[0], 25, "");
  const second = controller.load(session, session.scopes[1], 25, "");
  assert.equal(signals[0].aborted, true); assert.deepEqual(states.at(-1), { status: "loading", page: null });
  const page = { items: [], next_after_enquiry_id: null };
  b.resolve(page); await second;
  a.resolve({ items: [{ ...item, state: "New", version: 1 }], next_after_enquiry_id: null }); await first;
  assert.deepEqual(states.at(-1), { status: "ready", page });
  assert.equal(states.filter(value => value.status === "ready").length, 1);
  controller.dispose();
});

test("late errors, failure state and disposal cannot restore previous information or retry", async () => {
  const old = deferred<Page>(); const states: QueueState[] = []; let calls = 0;
  const controller = createQueueController(value => states.push(value), async () => { calls++; if (calls === 1) return old.promise; throw new ReadError("denied"); });
  const first = controller.load(session, session.scopes[0], 25, "");
  await controller.load(session, session.scopes[1], 25, "");
  old.reject(new ReadError("failure")); await first;
  assert.deepEqual(states.at(-1), { status: "denied", page: null }); assert.equal(calls, 2);
  controller.clear(); assert.deepEqual(states.at(-1), { status: "loading", page: null });
  controller.dispose();
});

test("pagination forwards only the requested scope, limit and exclusive cursor", async () => {
  const seen: unknown[] = [];
  const controller = createQueueController(() => {}, async (_session, scope, limit, after) => { seen.push([scope, limit, after]); return { items: [], next_after_enquiry_id: null }; });
  await controller.load(session, session.scopes[0], 25, "ENQ-01025");
  await controller.load(session, session.scopes[0], 100, "");
  assert.deepEqual(seen, [[session.scopes[0], 25, "ENQ-01025"], [session.scopes[0], 100, ""]]);
  controller.dispose();
});

test("stalled reads and bootstrap have a finite deadline and never replay", async context => {
  context.mock.timers.enable({ apis: ["setTimeout"] });
  let calls = 0;
  const signals: AbortSignal[] = [];
  context.mock.method(globalThis, "fetch", (_path: string, init: RequestInit) => {
    calls++; signals.push(init.signal as AbortSignal);
    return new Promise<Response>(() => {}); // Deliberately ignores cancellation.
  });
  const pending = readPage(session, session.scopes[0], 25, "", new AbortController().signal);
  const rejected = assert.rejects(pending, ReadError);
  context.mock.timers.tick(35000);
  await rejected;
  assert.equal(signals[0].aborted, true);
  const bootstrap = loadSession("one-use-synthetic-token", new AbortController().signal);
  const bootstrapRejected = assert.rejects(bootstrap, ReadError);
  context.mock.timers.tick(35000);
  await bootstrapRejected;
  assert.equal(calls, 2);
  assert.equal(signals[1].aborted, true);
});
