export type Scope = { organization_id: string; membership_id: string; label: string };
export type Session = { scopes: Scope[]; csrf_token: string; operation_owner: string };
export type Item = {
  enquiry_id: string; state: "New"; version: 1; destination: string;
  traveller_count: number; travel_start: string | null; travel_end: string | null;
};
export type Page = { items: Item[]; next_after_enquiry_id: string | null };
export type Failure = "session" | "denied" | "failure";
export class ReadError extends Error { kind: Failure; constructor(kind: Failure) { super(kind); this.kind = kind; } }

const id = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;
function object(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new ReadError("failure");
  return value as Record<string, unknown>;
}
function exact(value: Record<string, unknown>, keys: string[]) {
  if (Object.keys(value).length !== keys.length || keys.some(key => !Object.hasOwn(value, key))) throw new ReadError("failure");
}
function identifier(value: unknown): value is string { return typeof value === "string" && id.test(value); }
function calendar(value: unknown): value is string {
  if (typeof value !== "string" || !/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
  const [year, month, day] = value.split("-").map(Number);
  const leap = year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0);
  const days = [31, leap ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31];
  return year >= 1 && year <= 9999 && month >= 1 && month <= 12 && day >= 1 && day <= days[month - 1];
}

export function decodeSession(value: unknown): Session {
  const v = object(value); exact(v, ["scopes", "csrf_token", "operation_owner"]);
  if (typeof v.operation_owner !== "string" || !/^[a-f0-9]{64}$/.test(v.operation_owner)) throw new ReadError("failure");
  if (typeof v.csrf_token !== "string" || !/^[A-Za-z0-9_-]{43}$/.test(v.csrf_token) || !Array.isArray(v.scopes) || v.scopes.length < 1 || v.scopes.length > 8) throw new ReadError("failure");
  const seen = new Set<string>();
  const scopes = v.scopes.map(input => {
    const scope = object(input); exact(scope, ["organization_id", "membership_id", "label"]);
    if (!identifier(scope.organization_id) || !identifier(scope.membership_id) || typeof scope.label !== "string" || !scope.label.trim() || scope.label.length > 120) throw new ReadError("failure");
    const key = `${scope.organization_id}/${scope.membership_id}`;
    if (seen.has(key)) throw new ReadError("failure"); seen.add(key);
    return { organization_id: scope.organization_id, membership_id: scope.membership_id, label: scope.label };
  });
  return { scopes, csrf_token: v.csrf_token, operation_owner: v.operation_owner };
}

export function decodePage(value: unknown, limit: number, after: string): Page {
  const v = object(value); exact(v, ["items", "next_after_enquiry_id"]);
  if (!Array.isArray(v.items) || v.items.length > limit) throw new ReadError("failure");
  let previous = after;
  const items = v.items.map(input => {
    const item = object(input);
    exact(item, ["enquiry_id", "state", "version", "destination", "traveller_count", "travel_start", "travel_end"]);
    if (!identifier(item.enquiry_id) || item.enquiry_id <= previous || item.state !== "New" || item.version !== 1 || typeof item.destination !== "string" || item.destination.length === 0 || item.destination.trim() !== item.destination || Array.from(item.destination).length > 200 || typeof item.traveller_count !== "number" || !Number.isInteger(item.traveller_count) || item.traveller_count < 1 || item.traveller_count > 99) throw new ReadError("failure");
    if (!(item.travel_start === null && item.travel_end === null) && !(calendar(item.travel_start) && calendar(item.travel_end) && item.travel_start <= item.travel_end)) throw new ReadError("failure");
    previous = item.enquiry_id;
    return item as Item;
  });
  const next = v.next_after_enquiry_id;
  if (next !== null && (!identifier(next) || items.length !== limit || next !== previous)) throw new ReadError("failure");
  return { items, next_after_enquiry_id: next as string | null };
}

async function responseValue(response: Response): Promise<unknown> {
  if (!response.ok) throw new ReadError(response.status === 401 ? "session" : response.status === 403 ? "denied" : "failure");
  const text = await response.text();
  if (text.length > 200000) throw new ReadError("failure");
  try { return JSON.parse(text); } catch { throw new ReadError("failure"); }
}

// A stalled local process must not leave the screen loading indefinitely. This
// is a single read deadline, never an automatic retry (including bootstrap).
async function fetchJSON(path: string, init: RequestInit): Promise<unknown> {
  const controller = new AbortController();
  const parent = init.signal;
  const cancel = () => controller.abort();
  if (parent?.aborted) cancel();
  else parent?.addEventListener("abort", cancel, { once: true });
  let timer: ReturnType<typeof setTimeout> | undefined;
  const deadline = new Promise<never>((_resolve, reject) => {
    timer = setTimeout(() => { controller.abort(); reject(new ReadError("failure")); }, 35000);
  });
  try {
    return await Promise.race([fetch(path, { ...init, signal: controller.signal }).then(responseValue), deadline]);
  } finally {
    clearTimeout(timer);
    parent?.removeEventListener("abort", cancel);
  }
}

export async function loadSession(bootstrap: string | null, signal: AbortSignal): Promise<Session> {
  const headers: Record<string, string> = { "X-SoftterOs-Demo": "1" };
  if (bootstrap !== null) headers["Content-Type"] = "application/json";
  return decodeSession(await fetchJSON("/api/demo/session", { method: bootstrap === null ? "GET" : "POST", credentials: "same-origin", cache: "no-store", redirect: "error", headers, signal, ...(bootstrap === null ? {} : { body: JSON.stringify({ bootstrap_token: bootstrap }) }) }));
}

export async function readPage(session: Session, scope: Scope, limit: number, after: string, signal: AbortSignal): Promise<Page> {
  const query = new URLSearchParams({ organization_id: scope.organization_id, membership_id: scope.membership_id, limit: String(limit), after_enquiry_id: after });
  const value = await fetchJSON(`/api/enquiries/intake?${query}`, { credentials: "same-origin", cache: "no-store", redirect: "error", signal, headers: { "X-SoftterOs-Demo": "1", "X-SoftterOs-CSRF": session.csrf_token } });
  return decodePage(value, limit, after);
}

export type QueueState = { status: "loading" | "ready" | Failure; page: Page | null };
// One generation owns the screen. Aborting alone is insufficient: a late result
// from an old organization must never publish, even if its fetch ignores abort.
export function createQueueController(publish: (state: QueueState) => void, read = readPage) {
  let generation = 0;
  let active: AbortController | null = null;
  return {
    clear() { generation++; active?.abort(); active = null; publish({ status: "loading", page: null }); },
    async load(session: Session, scope: Scope, limit: number, after: string) {
      const mine = ++generation; active?.abort(); const controller = new AbortController(); active = controller;
      publish({ status: "loading", page: null });
      try {
        const page = await read(session, scope, limit, after, controller.signal);
        if (mine === generation) publish({ status: "ready", page });
      } catch (error) {
        if (mine === generation) publish({ status: error instanceof ReadError ? error.kind : "failure", page: null });
      }
    },
    dispose() { generation++; active?.abort(); active = null; },
  };
}
