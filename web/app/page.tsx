"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { createQueueController, loadSession, type QueueState, type Session } from "../lib/intake";
import CreationForm from "./creation-form";
import ReviewPanel, { useReviewWorkspace } from "./review-panel";
import AssignedSummary, { useAssignedSummary } from "./assigned-summary";

export default function Intake() {
  const [session, setSession] = useState<Session | null>(null);
  const [sessionState, setSessionState] = useState("loading");
  const [scopeIndex, setScopeIndex] = useState(0);
  const [limit, setLimit] = useState(25);
  const [after, setAfter] = useState("");
  const [queue, setQueue] = useState<QueueState>({ status: "loading", page: null });
  const controller = useRef<ReturnType<typeof createQueueController> | null>(null);
  const bootstrapAttempt = useRef<Promise<Session> | null>(null);
  const review = useReviewWorkspace(queue.status === "session" ? null : session, session ? session.scopes[scopeIndex] : null);
  const sessionRequired = useCallback(() => { controller.current?.clear(); setSession(null); setSessionState("unavailable"); }, []);
  const assigned = useAssignedSummary(queue.status === "session" ? null : session, session ? session.scopes[scopeIndex] : null, sessionRequired);

  useEffect(() => {
    // Strict-mode effect replay must not spend a one-use bootstrap token twice.
    if (!bootstrapAttempt.current) {
      const fragment = new URLSearchParams(window.location.hash.slice(1));
      const token = fragment.get("bootstrap");
      window.history.replaceState(null, "", window.location.pathname);
      bootstrapAttempt.current = loadSession(token, new AbortController().signal);
    }
    let live = true;
    bootstrapAttempt.current.then(value => { if (live) { setSession(value); setSessionState("ready"); } }).catch(() => { if (live) setSessionState("unavailable"); });
    return () => { live = false; };
  }, []);

  useEffect(() => {
    const current = createQueueController(setQueue); controller.current = current;
    return () => { current.dispose(); controller.current = null; };
  }, []);

  useEffect(() => {
    if (session) void controller.current?.load(session, session.scopes[scopeIndex], limit, after);
  }, [session, scopeIndex, limit, after]);

  function firstPage() {
    controller.current?.clear();
    if (after) setAfter("");
    else if (session) void controller.current?.load(session, session.scopes[scopeIndex], limit, "");
  }
  function nextPage() {
    const cursor = queue.page?.next_after_enquiry_id;
    if (cursor) { controller.current?.clear(); setAfter(cursor); }
  }
  function changeScope(index: number) {
    controller.current?.clear(); setAfter(""); setScopeIndex(index);
  }
  function changeLimit(value: number) {
    controller.current?.clear(); setAfter(""); setLimit(value);
  }
  const loading = sessionState === "loading" || queue.status === "loading";
  const disabled = !session || loading;
  function paging(position: string) {
    return <nav className="paging" aria-label={`Intake pagination ${position}`}><button onClick={firstPage} disabled={disabled}>First page</button><button onClick={nextPage} disabled={disabled || !queue.page?.next_after_enquiry_id}>Next page <span aria-hidden="true">→</span></button></nav>;
  }

  return <div className="app">
    <aside className="sidebar"><div className="brand"><span className="brand-mark" aria-hidden="true">S</span><span>SoftterOs<span className="brand-dot">.</span></span></div><div className="nav-label">WORKSPACE</div><div className="nav-item" aria-current="page"><span aria-hidden="true">▤</span> Enquiries</div><div className="sidebar-foot"><strong>Your next journey starts here.</strong><span>Local development only</span></div></aside>
    <div className="content"><header className="topbar"><label className="org-control">Active organization / membership<select aria-label="Active organization and membership" value={scopeIndex} disabled={!session} onChange={event => changeScope(Number(event.target.value))}>{session ? session.scopes.map((scope, index) => <option key={`${scope.organization_id}/${scope.membership_id}`} value={index}>{scope.label}</option>) : <option>Session required</option>}</select></label><span className="preview-label"><span className="preview-dot"/>SYNTHETIC DATA ONLY</span></header>
      <main><div className="page-heading"><div><div className="eyebrow">Operations / Enquiries</div><h1>Enquiries</h1><p>A clear starting point for every journey.</p></div></div>
        <div className="demo-notice"><strong>Local synthetic-data demo</strong><span>Connected to a disposable PostgreSQL database. Creation and intake have separate permissions; this is not production authentication.</span></div>
        <CreationForm session={queue.status === "session" ? null : session} scope={session ? session.scopes[scopeIndex] : null}/>
        <ReviewPanel review={review} onOpenSummary={assigned.open}/>
        <AssignedSummary workspace={assigned}/>
        <section className="queue" aria-labelledby="intake-heading"><div className="queue-title"><div><h2 id="intake-heading">Intake <span className="pill">New · unassigned</span></h2><p>Enquiries awaiting their first review.</p><details className="intake-help"><summary>How this demo intake works</summary><p>Each page is a fresh database snapshot, ordered by enquiry ID rather than creation time. Another reviewer can claim a displayed item. Refresh restarts browsing, including new IDs before your current cursor.</p><p>Intake access does not grant creation, review or assigned-summary access. No grants are created by this screen.</p></details></div><button onClick={firstPage} disabled={disabled}>↻ Refresh</button></div>
          <div className="queue-toolbar"><span>Enquiry ID · ascending</span><div className="queue-options"><label>Per page <select aria-label="Items per page" value={limit} disabled={!session} onChange={event => changeLimit(Number(event.target.value))}>{[25, 50, 100].map(value => <option key={value}>{value}</option>)}</select></label>{paging("above rows")}</div></div>
          <div aria-busy={loading} aria-live="polite">
            {sessionState === "unavailable" ? <div className="empty" role="alert"><h3>Demo session unavailable</h3><p>A valid, unexpired one-use demo launch credential is required. No enquiry information is shown.</p></div>
              : loading ? <div className="empty"><div className="loading-line"/><h3>Loading intake…</h3><p>Checking current access and the selected organization’s queue.</p></div>
              : queue.status === "session" ? <div className="empty" role="alert"><h3>Demo session expired</h3><p>No enquiry information is shown. The local demonstration must be started with a new session.</p></div>
              : queue.status === "denied" ? <div className="empty" role="alert"><h3>Intake is unavailable</h3><p>Current access does not allow this view in the selected organization and membership.</p></div>
              : queue.status === "failure" ? <div className="empty" role="alert"><h3>We couldn’t load intake</h3><p>No partial page is shown. Refresh to make a new read request.</p></div>
              : !queue.page?.items.length ? <div className="empty"><h3>No enquiries on this page</h3><p>No New, unassigned enquiries were available in this page snapshot. Refresh to restart browsing.</p></div>
              : <table><thead><tr><th>Enquiry</th><th>State</th><th>Destination</th><th>Travellers</th><th>Travel dates</th><th>Review</th></tr></thead><tbody>{queue.page.items.map(item => <tr key={item.enquiry_id}><td className="id">{item.enquiry_id}</td><td><span className="state">{item.state}</span><small>Version {item.version}</small></td><td className="destination">{item.destination}</td><td>{item.traveller_count}</td><td className="date">{item.travel_start ? <>{item.travel_start}<small>to {item.travel_end}</small></> : <span className="muted">Not set</span>}</td><td><button type="button" disabled={review.blocked} onClick={()=>review.select({enquiry_id:item.enquiry_id,expected_version:item.version})} aria-label={`Start review of ${item.enquiry_id}`}>Start Review</button></td></tr>)}</tbody></table>}
          </div><div className="queue-footer"><span>{queue.status === "ready" ? `${queue.page?.items.length ?? 0} items on this page · no total implied` : "Only authorized summaries are displayed"}</span>{paging("below rows")}</div>
        </section><footer className="page-footer">Synthetic fixtures · Separate permissions · Explicit review confirmation · No automatic retries</footer>
      </main>
    </div>
  </div>;
}
