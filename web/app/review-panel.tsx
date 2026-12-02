"use client";

import { useEffect, useRef, useState } from "react";
import type { Scope, Session } from "../lib/intake";
import { createReviewController, decodeTarget, type JournalStorage, type ReviewState, type Target } from "../lib/review";
import type { SummaryTarget } from "../lib/assigned-summary";

const initial:ReviewState={operation:null,acknowledgement:null,problem:null,message:"",busy:false};

export function useReviewWorkspace(session:Session|null,scope:Scope|null){
  const [state,setState]=useState<ReviewState>(initial),[published,setPublished]=useState("");
  const [selection,setSelection]=useState<{binding:string;target:Target}|null>(null);
  const binding=session&&scope?`${session.operation_owner}/${scope.organization_id}/${scope.membership_id}`:"";
  const active=useRef("");const controller=useRef<ReturnType<typeof createReviewController>|null>(null);
  useEffect(()=>{
    if(!controller.current){
      const storage:JournalStorage={getItem:k=>window.sessionStorage.getItem(k),setItem:(k,v)=>window.sessionStorage.setItem(k,v),removeItem:k=>window.sessionStorage.removeItem(k)};
      controller.current=createReviewController(storage,value=>{setState(value);setPublished(active.current);});
    }
    active.current=binding;setSelection(null);controller.current.activate(session,scope);
  },[session,scope,binding]);
  // A matching publication proves restoration and activation finished. Render
  // nothing from the old scope while waiting for that publication.
  const ready=!!session&&!!scope&&published===binding;
  const view=ready?state:initial;
  const selected=ready&&selection?.binding===binding?selection.target:null;
  const blocked=!ready||!!view.problem||!!view.operation;
  return {ready,blocked,view,selected,
    select(target:Target){if(!blocked)setSelection({binding,target:decodeTarget(target)});},
    cancel(){setSelection(null);},
    confirm(){if(!blocked&&selected){const frozen={...selected};setSelection(null);void controller.current?.submit(frozen);}},
    check(){if(ready)void controller.current?.check();},
    clear(){if(ready)controller.current?.clearResolved();},
  };
}

export default function ReviewPanel({review,onOpenSummary}:{review:ReturnType<typeof useReviewWorkspace>;onOpenSummary:(target:SummaryTarget,source:HTMLButtonElement)=>void}){
  const focus=useRef<HTMLButtonElement>(null);
  useEffect(()=>{if(review.selected)focus.current?.focus();},[review.selected]);
  const {view,selected}=review,op=view.operation,confirmed=op?.status==="confirmed";
  return <section className="creation-panel" aria-labelledby="review-heading">
    <h2 id="review-heading">Start review and check outcomes</h2>
    <p>Review requires its own current entitlement and exactly one eligible grant for this enquiry. Starting review assigns your acting membership; it grants no assigned-summary access.</p>
    <p className="journal-notice">Synthetic-only, separate per-tab review journal: at most 16 scopes, one retained operation per scope. Not confidential or durable; tabs are not coordinated. Creation recovery remains separate.</p>
    {view.problem&&<p role="alert" className="creation-alert">{view.problem}{confirmed?" The confirmed review remains successful.":""}</p>}
    {selected&&<div className="review-confirmation" role="group" aria-label="Confirm start review">
      <strong>Start review of {selected.enquiry_id}?</strong><p>This requests New/version 1 → Under review/version 2 and self-assignment to your active membership. The displayed row may be stale; the server checks current authority and state.</p>
      <button ref={focus} type="button" onClick={review.confirm} disabled={review.blocked}>Confirm Start Review once</button> <button type="button" onClick={review.cancel}>Cancel</button>
    </div>}
    {op&&<div className="operation-status" aria-live="polite">
      <strong>{confirmed?"Review confirmed":op.status==="failed"?"Review did not commit":view.busy?(op.status==="submitting"?"Starting review once…":"Checking original review…"):"Review outcome unconfirmed"}</strong>
      <p>{view.message||"The original review target, version and request key are retained. Checking never starts review again."}</p>
      <p>Original enquiry: <strong>{op.command.enquiry_id}</strong> · expected version {op.command.expected_version}</p><p className="operation-key">Original request: {op.command.request_key}</p>
      {view.acknowledgement&&<p>Historical result: Under review · version 2 · {view.acknowledgement.at}. This is not a statement of current state.</p>}
      {confirmed&&view.acknowledgement&&<button type="button" disabled={!review.ready} onClick={event=>onOpenSummary({owner:op.owner,organization_id:op.command.organization_id,membership_id:op.command.membership_id,enquiry_id:view.acknowledgement!.enquiry_id},event.currentTarget)}>Open assigned summary</button>}
      {op.status!=="failed"&&<button type="button" onClick={review.check} disabled={!review.ready||view.busy}>Check review outcome</button>}
      {(confirmed||op.status==="failed")&&<button type="button" onClick={review.clear} disabled={view.busy||!!view.problem}>Clear resolved review</button>}
      {confirmed&&<p>Refresh intake separately. A disappearing row is not proof of your review, and a denied or failed refresh does not undo this confirmation.</p>}
    </div>}
    {!op&&view.message&&<p role="alert">{view.message}</p>}
  </section>;
}
