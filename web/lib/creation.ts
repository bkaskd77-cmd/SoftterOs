import type { Scope, Session } from "./intake.ts";

export type Input = { contact_name: string; contact_email: string; destination: string; traveller_count: number; travel_start: string; travel_end: string };
export type Command = { organization_id: string; membership_id: string; request_key: string; input: Input };
export type Acknowledgement = { organization_id: string; enquiry_id: string; event_id: string; action: "enquiry.created"; version: 1; at: string };
export type Outcome = { kind: "confirmed"; acknowledgement: Acknowledgement } | { kind: "definite" | "uncertain"; code: string };
type Status = "submitting" | "checking" | "uncertain" | "confirmed" | "failed";
export type Operation = { owner: string; command: Command; status: Status };
export type CreationState = { operation: Operation | null; acknowledgement: Acknowledgement | null; problem: string | null; message: string; busy: boolean };
export type JournalStorage = Pick<Storage, "getItem" | "setItem" | "removeItem">;
export const journalKey = "softteros.synthetic.creation.v1";
const id = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;
const ownerID = /^[a-f0-9]{64}$/;
const fields = ["contact_name", "contact_email", "destination", "traveller_count", "travel_start", "travel_end"];
function exact(value: unknown, keys: string[]): Record<string, unknown> {
  if (!value || typeof value !== "object" || Array.isArray(value)) throw new Error("Invalid representation");
  const v = value as Record<string, unknown>;
  if (Object.keys(v).length !== keys.length || keys.some(k => !Object.hasOwn(v, k))) throw new Error("Invalid representation");
  return v;
}
function identifier(value: unknown): value is string { return typeof value === "string" && id.test(value); }
function text(value: unknown, max: number): value is string {
  return typeof value === "string" && value.isWellFormed() && value.length > 0 && value.trim() === value && Array.from(value).length <= max && !/[\p{Cc}\u2028\u2029]/u.test(value);
}
function calendar(value: string): boolean {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(value)) return false;
  const [y,m,d] = value.split("-").map(Number), leap = y%4 === 0 && (y%100 !== 0 || y%400 === 0);
  return y >= 1 && m >= 1 && m <= 12 && d >= 1 && d <= [31,leap?29:28,31,30,31,30,31,31,30,31,30,31][m-1];
}
// Advisory bounds only. Go's existing net/mail/domain validation remains
// authoritative; do not narrow valid Unicode or quoted-address semantics here.
export function decodeInput(value: unknown): Input {
  const v = exact(value, fields);
  if (!text(v.contact_name,120) || !text(v.destination,200) || !text(v.contact_email,254) || new TextEncoder().encode(v.contact_email).length > 254 || /\s/u.test(v.contact_email) || !v.contact_email.includes("@") || typeof v.traveller_count !== "number" || !Number.isInteger(v.traveller_count) || v.traveller_count < 1 || v.traveller_count > 99 || typeof v.travel_start !== "string" || typeof v.travel_end !== "string") throw new Error("Check the required fields and limits.");
  if ((v.travel_start !== "" || v.travel_end !== "") && (!calendar(v.travel_start) || !calendar(v.travel_end) || v.travel_start > v.travel_end)) throw new Error("Supply both valid travel dates in order, or leave both empty.");
  return { contact_name:v.contact_name, contact_email:v.contact_email, destination:v.destination, traveller_count:v.traveller_count, travel_start:v.travel_start, travel_end:v.travel_end };
}
function decodeCommand(value: unknown): Command {
  const v = exact(value,["organization_id","membership_id","request_key","input"]);
  if (!identifier(v.organization_id) || !identifier(v.membership_id) || !identifier(v.request_key)) throw new Error("Invalid command");
  return { organization_id:v.organization_id, membership_id:v.membership_id, request_key:v.request_key, input:decodeInput(v.input) };
}
function decodeAck(value: unknown, org: string): Acknowledgement {
  const v = exact(value,["organization_id","enquiry_id","event_id","action","version","at"]);
  if (v.organization_id !== org || !identifier(v.enquiry_id) || !identifier(v.event_id) || v.action !== "enquiry.created" || v.version !== 1 || typeof v.at !== "string") throw new Error("Invalid acknowledgement");
  // PostgreSQL's exact microsecond range; no Date conversion/rounding of receipt time.
  const stamp = /^(\d{4}-\d{2}-\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,6}))?Z$/.exec(v.at);
  if (!stamp || !calendar(stamp[1]) || +stamp[2] > 23 || +stamp[3] > 59 || +stamp[4] > 59) throw new Error("Invalid acknowledgement instant");
  return v as Acknowledgement;
}

const definite: Record<string,number> = { invalid_request:400, payload_too_large:413, unsupported_media_type:415, invalid_enquiry:422, session_required:401, request_rejected:403, creation_denied:403, creation_failed:503 };
const recoveryErrors: Record<string,number> = { ...definite, creation_unconfirmed:409, creation_mismatch:409, creation_receipt_invalid:500, recovery_failed:503 };
export function decodeOutcome(status: number, value: unknown, command: Command, recovery: boolean): Outcome {
  if (status === (recovery ? 200 : 201)) {
    const v = exact(value,["acknowledgement","request_id"]);
    if (!identifier(v.request_id)) throw new Error("Invalid request correlation");
    return { kind:"confirmed", acknowledgement:decodeAck(v.acknowledgement,command.organization_id) };
  }
  const v = exact(value,["error","request_id"]), error = exact(v.error,["code"]);
  if (typeof v.request_id !== "string" || (v.request_id !== "" && !identifier(v.request_id)) || typeof error.code !== "string") throw new Error("Invalid error response");
  const code = error.code;
  if (recovery && recoveryErrors[code] === status) return { kind:"uncertain",code };
  if (!recovery && definite[code] === status) return { kind:"definite",code };
  if (!recovery && ((code === "creation_outcome_unknown" && status === 503) || (code === "creation_request_used" && status === 409))) return { kind:"uncertain",code };
  throw new Error("Unrecognized outcome");
}

export async function sendCreation(session: Session, command: Command, recovery: boolean): Promise<Outcome> {
  const controller = new AbortController(); let timer: ReturnType<typeof setTimeout> | undefined;
  const work = async (): Promise<Outcome> => {
    const response = await fetch(recovery ? "/api/enquiries/creation-outcome" : "/api/enquiries", { method:"POST", credentials:"same-origin", cache:"no-store", redirect:"error", signal:controller.signal, headers:{"Content-Type":"application/json", "X-SoftterOs-Demo":"1", "X-SoftterOs-CSRF":session.csrf_token}, body:JSON.stringify(command) });
    // Exact JSON media type, with only an optional UTF-8 charset parameter.
    if (!/^[\t ]*application\/json(?:[\t ]*;[\t ]*charset[\t ]*=[\t ]*(?:utf-8|"utf-8"))?[\t ]*$/i.test(response.headers.get("Content-Type") ?? "")) throw new Error("Invalid response type");
    // Bound both streamed bytes and waiting, including a stalled/oversized body.
    if (!response.body) throw new Error("Missing response");
    const reader = response.body.getReader(); const chunks: Uint8Array[] = []; let size = 0;
    try {
      for (;;) { const chunk = await reader.read(); if (chunk.done) break; size += chunk.value.byteLength; if (size > 4096) throw new Error("Oversized response"); chunks.push(chunk.value); }
    } finally { void reader.cancel().catch(() => {}); reader.releaseLock(); }
    const bytes = new Uint8Array(size); let offset=0; for (const chunk of chunks) { bytes.set(chunk,offset); offset+=chunk.length; }
    const value: unknown = JSON.parse(new TextDecoder("utf-8",{fatal:true}).decode(bytes));
    return decodeOutcome(response.status,value,command,recovery);
  };
  try {
    return await Promise.race([work(),new Promise<Outcome>(resolve => {timer=setTimeout(()=>{controller.abort();resolve({kind:"uncertain",code:"delivery_unknown"});},35000);})]);
  } catch { return {kind:"uncertain",code:"delivery_unknown"}; }
  finally {clearTimeout(timer);controller.abort();}
}

function decodeJournal(raw: string | null): Operation[] {
  if (raw === null) return [];
  if (raw.length > 131072) throw new Error("Journal too large");
  const v = exact(JSON.parse(raw),["version","records"]);
  if (v.version !== 1 || !Array.isArray(v.records) || v.records.length > 16) throw new Error("Unsupported journal");
  const seen = new Set<string>();
  return v.records.map(value => {
    const r = exact(value,["owner","command","status"]);
    if (typeof r.owner !== "string" || !ownerID.test(r.owner) || typeof r.status !== "string" || !["submitting","checking","uncertain","confirmed","failed"].includes(r.status)) throw new Error("Invalid journal record");
    const command = decodeCommand(r.command), key = `${r.owner}/${command.organization_id}/${command.membership_id}`;
    if (seen.has(key)) throw new Error("Duplicate scope record"); seen.add(key);
    return { owner:r.owner, command, status:r.status as Status };
  });
}
function scopeKey(owner: string, scope: Pick<Scope,"organization_id"|"membership_id">) { return `${owner}/${scope.organization_id}/${scope.membership_id}`; }
function clone<T>(value: T): T { return structuredClone(value); }
const storageProblem = "Recovery storage is unavailable or changed. No replacement creation is permitted; keep this tab and its original operation.";

// One controller outlives scope changes; its operations never become another
// screen's state. It does not issue commands on activation, restoration or mount.
export function createCreationController(storage: JournalStorage, publish: (state: CreationState) => void, send = sendCreation, newKey = () => `create_${crypto.randomUUID().replaceAll("-","")}`) {
  let records: Operation[] = [], loaded = false, snapshot: string | null = null, problem: string | null = null;
  let active: {session:Session;scope:Scope} | null = null;
  const acknowledgements = new Map<string,Acknowledgement>(), messages = new Map<string,string>(), busy = new Set<string>();
  function activeKey() { return active ? scopeKey(active.session.operation_owner,active.scope) : ""; }
  function emit() {
    const key=activeKey(), op=records.find(r=>scopeKey(r.owner,r.command)===key) ?? null;
    const foreign = active && records.some(r=>r.owner!==active!.session.operation_owner);
    publish({operation:op?clone(op):null,acknowledgement:acknowledgements.has(key)?clone(acknowledgements.get(key)!):null,problem:problem ?? (foreign ? "Recovery records belong to another identity or demo run. They cannot be displayed, rebound or replaced in this tab." : null),message:messages.get(key)??"",busy:busy.has(key)});
  }
  function load() {
    if (loaded) return; loaded=true;
    try { snapshot=storage.getItem(journalKey); records=decodeJournal(snapshot).map(r=>({...r,status:r.status==="submitting"||r.status==="checking"?"uncertain":r.status})); }
    catch {problem=storageProblem;}
  }
  function persist(next: Operation[]): boolean {
    try {
      if (storage.getItem(journalKey)!==snapshot) throw new Error("Journal changed outside this controller");
      const value=next.length ? JSON.stringify({version:1,records:next}) : null;
      if (value!==null) {decodeJournal(value);storage.setItem(journalKey,value);} else storage.removeItem(journalKey);
      snapshot=value;return true;
    } catch {problem=storageProblem;return false;}
  }
  async function perform(op: Operation, session: Session, recovery: boolean) {
    const key=scopeKey(op.owner,op.command);busy.add(key);emit();
    let outcome: Outcome;
    try { outcome=await send(session,clone(op.command),recovery); } catch {outcome={kind:"uncertain",code:"delivery_unknown"};}
    busy.delete(key);
    if (outcome.kind==="confirmed") {
      op.status="confirmed";acknowledgements.set(key,clone(outcome.acknowledgement));messages.set(key,"Creation confirmed. This acknowledgement describes the original creation only.");
    } else if (!recovery && outcome.kind==="definite") {
      op.status="failed";messages.set(key,`Creation did not commit (${outcome.code}). You may explicitly return to editing.`);
    } else {
      // Failure of a later read cannot revoke an already confirmed creation.
      if (op.status!=="confirmed" && !acknowledgements.has(key)) op.status="uncertain";
      messages.set(key,`Outcome check unresolved (${outcome.code}). Keep the original command and request key; do not create again.`);
    }
    persist(records);emit();
  }
  return {
    activate(session:Session|null,scope:Scope|null) { load();active=session&&scope?{session,scope}:null;emit(); },
    async submit(input: Input) {
      load();if (!active || problem || records.some(r=>r.owner!==active!.session.operation_owner) || records.some(r=>scopeKey(r.owner,r.command)===activeKey()) || records.length>=16) return;
      const key=activeKey(), session=active.session;
      let op:Operation;
      try {op={owner:session.operation_owner,command:decodeCommand({organization_id:active.scope.organization_id,membership_id:active.scope.membership_id,request_key:newKey(),input}),status:"submitting"};}
      catch {messages.set(key,"Check the required fields, lengths and travel-date range.");emit();return;}
      const next=[...records,op];
      if (!persist(next)) {emit();return;} // Durable-to-this-tab before any dispatch.
      records=next;await perform(op,session,false);
    },
    async check() {
      load();if (!active) return;
      const key=activeKey(), op=records.find(r=>scopeKey(r.owner,r.command)===key);
      if (!op || busy.has(key) || op.status==="failed") return;
      const wasConfirmed=op.status==="confirmed";
      if (!wasConfirmed) op.status="checking";
      // A storage problem must not hide the original in-memory recovery action.
      // Only Create requires a successful pre-dispatch journal write.
      persist(records);
      await perform(op,active.session,true);
    },
    editAgain() {
      const key=activeKey(),op=records.find(r=>scopeKey(r.owner,r.command)===key);
      if (problem || !op || busy.has(key) || (op.status!=="confirmed" && op.status!=="failed")) return;
      const next=records.filter(r=>r!==op);
      if (persist(next)) {records=next;acknowledgements.delete(key);messages.delete(key);} emit();
    },
  };
}
