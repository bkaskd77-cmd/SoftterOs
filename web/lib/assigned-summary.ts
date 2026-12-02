import type { Scope, Session } from "./intake.ts";

export type Summary = {
  enquiry_id: string; state: "Under review" | "Qualified"; version: 2 | 3;
  destination: string; traveller_count: number; travel_start: string | null; travel_end: string | null;
};
// This public owner marker partitions local views; it is never read authority.
export type SummaryTarget = { owner: string; organization_id: string; membership_id: string; enquiry_id: string };
export type SummaryState = { status: "closed" | "loading" | "ready" | "unavailable" | "session" | "failure"; target: SummaryTarget | null; summary: Summary | null };
type Failure = "unavailable" | "session" | "failure";
export class SummaryReadError extends Error {
  readonly kind: Failure;
  constructor(kind: Failure) { super(kind); this.kind = kind; }
}
export const responseByteLimit = 8192;
const id = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;
function identifier(value: unknown): value is string { return typeof value === "string" && id.test(value); }
function exact(value: unknown, keys: string[]): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new SummaryReadError("failure");
  const record = value as Record<string, unknown>;
  if (Object.keys(record).length !== keys.length || keys.some(key => !Object.hasOwn(record, key))) throw new SummaryReadError("failure");
  return record;
}
function calendar(value: unknown): value is string {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
  const [year, month, day] = value.split("-").map(Number);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  return year >= 1 && month >= 1 && month <= 12 && day >= 1 && day <= [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31][month - 1];
}
function validTarget(value: SummaryTarget): boolean {
  return typeof value.owner === "string" && /^[a-f0-9]{64}$/.test(value.owner) && identifier(value.organization_id) && identifier(value.membership_id) && identifier(value.enquiry_id);
}
export function decodeSummary(value: unknown, enquiryID: string): Summary {
  const v = exact(value, ["summary", "request_id"]);
  if (!identifier(v.request_id)) throw new SummaryReadError("failure");
  const summary = exact(v.summary, ["enquiry_id", "state", "version", "destination", "traveller_count", "travel_start", "travel_end"]);
  if (!identifier(summary.enquiry_id) || summary.enquiry_id !== enquiryID ||
      !((summary.state === "Under review" && summary.version === 2) || (summary.state === "Qualified" && summary.version === 3)) ||
      typeof summary.destination !== "string" || !summary.destination || summary.destination.trim() !== summary.destination ||
      !summary.destination.isWellFormed() || Array.from(summary.destination).length > 200 || /[\p{Cc}\u2028\u2029]/u.test(summary.destination) ||
      typeof summary.traveller_count !== "number" || !Number.isInteger(summary.traveller_count) || summary.traveller_count < 1 || summary.traveller_count > 99) throw new SummaryReadError("failure");
  if (!(summary.travel_start === null && summary.travel_end === null) &&
      !(calendar(summary.travel_start) && calendar(summary.travel_end) && summary.travel_start <= summary.travel_end)) throw new SummaryReadError("failure");
  return summary as Summary;
}
function decodeFailure(status: number, value: unknown): never {
  const body = exact(value, ["error", "request_id"]), error = exact(body.error, ["code"]);
  if (typeof body.request_id !== "string" || (body.request_id !== "" && !identifier(body.request_id)) || typeof error.code !== "string") throw new SummaryReadError("failure");
  if (status === 401 && error.code === "session_required") throw new SummaryReadError("session");
  if (status === 404 && error.code === "enquiry_unavailable") throw new SummaryReadError("unavailable");
  // All operational, malformed and request-protection outcomes disclose no view.
  throw new SummaryReadError("failure");
}

export async function readAssignedSummary(session: Session, target: SummaryTarget, signal: AbortSignal): Promise<Summary> {
  if (!validTarget(target)) throw new SummaryReadError("failure");
  const controller = new AbortController();
  let timer: ReturnType<typeof setTimeout> | undefined;
  let rejectCancellation: (reason: SummaryReadError) => void = () => {};
  const cancelled = new Promise<never>((_resolve, reject) => { rejectCancellation = reject; });
  const cancel = () => { controller.abort(); rejectCancellation(new SummaryReadError("failure")); };
  signal.addEventListener("abort", cancel, { once: true });
  const work = async (): Promise<Summary> => {
    if (signal.aborted) throw new SummaryReadError("failure");
    const query = new URLSearchParams({ organization_id: target.organization_id, membership_id: target.membership_id, enquiry_id: target.enquiry_id });
    const response = await fetch(`/api/enquiries/assigned-summary?${query}`, { method: "GET", credentials: "same-origin", cache: "no-store", redirect: "error", signal: controller.signal, headers: { "X-SoftterOs-Demo": "1", "X-SoftterOs-CSRF": session.csrf_token } });
    if (!/^[\t ]*application\/json(?:[\t ]*;[\t ]*charset[\t ]*=[\t ]*(?:utf-8|"utf-8"))?[\t ]*$/i.test(response.headers.get("Content-Type") ?? "") || !response.body) throw new SummaryReadError("failure");
    const reader = response.body.getReader(), chunks: Uint8Array[] = [];
    let size = 0;
    const stopBody = () => { void reader.cancel().catch(() => {}); };
    controller.signal.addEventListener("abort", stopBody, { once: true });
    try {
      if (controller.signal.aborted) throw new SummaryReadError("failure");
      for (;;) {
        const chunk = await reader.read();
        if (chunk.done) break;
        size += chunk.value.byteLength;
        if (size > responseByteLimit) throw new SummaryReadError("failure");
        chunks.push(chunk.value);
      }
    } finally {
      controller.signal.removeEventListener("abort", stopBody);
      void reader.cancel().catch(() => {}); reader.releaseLock();
    }
    const bytes = new Uint8Array(size); let offset = 0;
    for (const chunk of chunks) { bytes.set(chunk, offset); offset += chunk.byteLength; }
    const value: unknown = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
    if (response.status !== 200) return decodeFailure(response.status, value);
    return decodeSummary(value, target.enquiry_id);
  };
  try {
    return await Promise.race([work(), cancelled, new Promise<never>((_resolve, reject) => {
      timer = setTimeout(() => { controller.abort(); reject(new SummaryReadError("failure")); }, 35000);
    })]);
  } catch (error) { throw error instanceof SummaryReadError ? error : new SummaryReadError("failure"); }
  finally { clearTimeout(timer); signal.removeEventListener("abort", cancel); controller.abort(); }
}

const closed = (): SummaryState => ({ status: "closed", target: null, summary: null });
// Independent, memory-only state. No operation journal or mutation collaborator.
export function createAssignedSummaryController(publish: (state: SummaryState) => void, read = readAssignedSummary) {
  let active: { session: Session; scope: Scope } | null = null;
  let target: SummaryTarget | null = null, generation = 0, pending: AbortController | null = null;
  const emit = (state: SummaryState) => publish(structuredClone(state));
  function invalidate() { generation++; pending?.abort(); pending = null; target = null; }
  async function load(selection: SummaryTarget) {
    const context = active;
    if (!context || !validTarget(selection) || selection.owner !== context.session.operation_owner || selection.organization_id !== context.scope.organization_id || selection.membership_id !== context.scope.membership_id) return;
    invalidate(); const mine = generation, chosen = structuredClone(selection), controller = new AbortController();
    pending = controller; target = chosen;
    emit({ status: "loading", target: chosen, summary: null });
    const current = () => mine === generation && active === context && target === chosen && !controller.signal.aborted;
    try {
      const summary = await read(structuredClone(context.session), structuredClone(chosen), controller.signal);
      if (current()) emit({ status: "ready", target: chosen, summary });
    } catch (error) {
      if (current()) emit({ status: error instanceof SummaryReadError ? error.kind : "failure", target: chosen, summary: null });
    } finally { if (current()) pending = null; }
  }
  return {
    activate(session: Session | null, scope: Scope | null) { invalidate(); active = session && scope ? { session: structuredClone(session), scope: structuredClone(scope) } : null; emit(closed()); },
    open: load,
    async refresh() { if (target) await load(target); },
    close() { invalidate(); emit(closed()); },
    dispose() { invalidate(); active = null; },
  };
}
