"use client";

import { useEffect, useRef, useState } from "react";
import type { Scope, Session } from "../lib/intake";
import { createAssignedSummaryController, type SummaryState, type SummaryTarget } from "../lib/assigned-summary";

const closed: SummaryState = { status: "closed", target: null, summary: null };

export function useAssignedSummary(session: Session | null, scope: Scope | null, onSessionRequired: () => void) {
  const binding = session && scope ? `${session.operation_owner}/${session.csrf_token}/${scope.organization_id}/${scope.membership_id}` : "";
  const active = useRef({ session, binding });
  const rendered = useRef({ session, binding }); rendered.current = { session, binding };
  const expired = useRef(onSessionRequired); expired.current = onSessionRequired;
  const opener = useRef<HTMLButtonElement | null>(null);
  const controller = useRef<ReturnType<typeof createAssignedSummaryController> | null>(null);
  const [publication, setPublication] = useState({ session: null as Session | null, binding: "", state: closed });
  const [sessionRequired, setSessionRequired] = useState(false);
  useEffect(() => {
    if (!controller.current) controller.current = createAssignedSummaryController(state => {
      // An older request can finish between rendering a new scope/session and
      // its activation effect. It must not invalidate that newer session.
      if (active.current.session !== rendered.current.session || active.current.binding !== rendered.current.binding) return;
      setPublication({ ...active.current, state });
      if (state.status === "session") { setSessionRequired(true); expired.current(); }
    });
    active.current = { session, binding };
    if (session) setSessionRequired(false);
    controller.current.activate(session, scope);
    return () => controller.current?.dispose();
  }, [session, scope, binding]);
  const ready = !!session && !!scope && publication.session === session && publication.binding === binding;
  // Render never exposes an old view while the activation effect is pending.
  const state: SummaryState = ready ? publication.state : !session && sessionRequired ? { status: "session", target: null, summary: null } : closed;
  return { state, ready,
    open(target: SummaryTarget, source: HTMLButtonElement) { if (ready) { opener.current = source; void controller.current?.open(target); } },
    refresh() { if (ready) void controller.current?.refresh(); },
    close() { setSessionRequired(false); controller.current?.close(); if (opener.current?.isConnected) opener.current.focus(); opener.current = null; },
  };
}

export default function AssignedSummary({ workspace }: { workspace: ReturnType<typeof useAssignedSummary> }) {
  const heading = useRef<HTMLHeadingElement>(null);
  const { state } = workspace, visible = state.status !== "closed", view = state.summary;
  useEffect(() => { if (visible) heading.current?.focus(); }, [visible, state.target?.enquiry_id]);
  if (!visible) return null;
  return <section className="creation-panel" aria-labelledby="assigned-summary-heading" aria-busy={state.status === "loading"} onKeyDown={event => { if (event.key === "Escape") { event.preventDefault(); workspace.close(); } }}>
    <h2 id="assigned-summary-heading" ref={heading} tabIndex={-1}>Assigned enquiry summary</h2>
    <p>This is a separately authorized current read. The review acknowledgement remains historical, regardless of this read’s outcome.</p>
    <div aria-live="polite">
      {state.status === "loading" ? <p role="status">Checking current assigned access…</p>
        : state.status === "unavailable" ? <p role="alert">The enquiry summary is unavailable for the current organization and membership.</p>
        : state.status === "session" ? <p role="alert">The demo session is unavailable. No summary is displayed.</p>
        : state.status === "failure" ? <p role="alert">We couldn’t retrieve the current summary. No previous or partial summary is shown. Refresh makes a new read request.</p>
        : view ? <dl><dt>Enquiry</dt><dd>{view.enquiry_id}</dd><dt>State / version</dt><dd>{view.state} · version {view.version}</dd><dt>Destination</dt><dd>{view.destination}</dd><dt>Travellers</dt><dd>{view.traveller_count}</dd><dt>Travel dates</dt><dd>{view.travel_start === null ? "Not set" : `${view.travel_start} to ${view.travel_end}`}</dd></dl> : null}
    </div>
    <button type="button" onClick={workspace.refresh} disabled={!workspace.ready || state.status === "loading" || state.status === "session"}>Refresh assigned summary</button>{" "}
    <button type="button" onClick={workspace.close}>Close summary</button>
    {view && <p>Current at this successful read. Changes in assignment or permissions are checked again on Refresh; this view does not grant workflow authority.</p>}
  </section>;
}
