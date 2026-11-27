"use client";

import { useEffect, useRef, useState } from "react";
import type { Scope, Session } from "../lib/intake";
import { createCreationController, type CreationState, type Input, type JournalStorage } from "../lib/creation";

const emptyInput: Input = {contact_name:"",contact_email:"",destination:"",traveller_count:1,travel_start:"",travel_end:""};
const initial: CreationState = {operation:null,acknowledgement:null,problem:null,message:"",busy:false};

export default function CreationForm({session,scope}:{session:Session|null;scope:Scope|null}) {
  const [draft,setDraft]=useState<Input>(emptyInput),[state,setState]=useState<CreationState>(initial),[expanded,setExpanded]=useState(false);
  const controller=useRef<ReturnType<typeof createCreationController>|null>(null);
  const binding=scope&&session?`${session.operation_owner}/${scope.organization_id}/${scope.membership_id}`:"";
  const [publishedBinding,setPublishedBinding]=useState("");
  const activeBinding=useRef("");
  useEffect(()=>{
    if (!controller.current) {
      // Access itself can throw (blocked storage). Defer to the controller so
      // that this becomes a visible blocking problem, never an empty journal.
      const storage:JournalStorage={getItem:key=>window.sessionStorage.getItem(key),setItem:(key,value)=>window.sessionStorage.setItem(key,value),removeItem:key=>window.sessionStorage.removeItem(key)};
      controller.current=createCreationController(storage,value=>{setState(value);setPublishedBinding(activeBinding.current);});
    }
    activeBinding.current=binding;setDraft({...emptyInput});setExpanded(false);
    controller.current.activate(session,scope);
  },[session,scope,binding]);
  // Clear in render before effects run; old scope data must never flash.
  const view=publishedBinding===binding?state:initial;
  const op=view.operation, frozen=!!op, values=op?.command.input??draft;
  const disabled=!session||!scope||frozen||!!view.problem;
  function field(key:keyof Input,value:string) {setDraft(old=>({...old,[key]:key==="traveller_count"?Number(value):value}));}
  const confirmed=op?.status==="confirmed";
  return <section className="creation-panel" aria-labelledby="creation-heading">
    <div className="creation-heading"><div><h2 id="creation-heading">Manual enquiry</h2><p>Creation requires its own current permission. It grants no intake, review or assigned access.</p></div><button type="button" aria-expanded={expanded} aria-controls="creation-form" onClick={()=>setExpanded(v=>!v)} disabled={!session}>{expanded?"Hide form":"Create enquiry"}</button></div>
    <p className="journal-notice">Synthetic input only. This tab stores the original command for outcome checks; storage is neither confidential nor durable. Closing the tab, clearing storage or ending this demo run can prevent recovery. Separate tabs are not coordinated.</p>
    {view.problem&&<p role="alert" className="creation-alert">{view.problem}{confirmed?" The confirmed creation remains successful.":""}</p>}
    {op&&<div className="operation-status" aria-live="polite">
      <strong>{confirmed?"Creation confirmed":op.status==="failed"?"Creation did not commit":view.busy?(op.status==="submitting"?"Submitting once…":"Checking original outcome…"):"Creation outcome unconfirmed"}</strong>
      <p>{view.message || (confirmed?"The stored status records confirmed creation. Check outcome to retrieve its historical acknowledgement.":"The original command and request key are retained. Checking never resubmits creation.")}</p>
      {view.acknowledgement&&<p>Enquiry <strong>{view.acknowledgement.enquiry_id}</strong> · original creation version 1 · {view.acknowledgement.at}</p>}
      <p className="operation-key">Original request: {op.command.request_key}</p>
      {op.status!=="failed"&&<button type="button" onClick={()=>void controller.current?.check()} disabled={!session||view.busy}>Check outcome</button>}
      {(confirmed||op.status==="failed")&&<button type="button" onClick={()=>{controller.current?.editAgain();setDraft({...emptyInput});setExpanded(true);}} disabled={view.busy||!!view.problem}>{confirmed?"Start another enquiry":"Return to editing"}</button>}
      {confirmed&&<p>Intake refresh is separate. A denied or failed refresh does not undo this creation.</p>}
    </div>}
    {!op&&view.message&&<p role="alert">{view.message}</p>}
    {expanded&&<form id="creation-form" noValidate onSubmit={event=>{event.preventDefault();if(!disabled)void controller.current?.submit(draft);}}>
      <div className="creation-fields">
        <label>Contact name<input autoComplete="off" required value={values.contact_name} disabled={disabled} onChange={e=>field("contact_name",e.target.value)}/></label>
        <label>Contact email<input type="text" inputMode="email" autoComplete="off" required value={values.contact_email} disabled={disabled} onChange={e=>field("contact_email",e.target.value)}/></label>
        <label>Destination<input autoComplete="off" required value={values.destination} disabled={disabled} onChange={e=>field("destination",e.target.value)}/></label>
        <label>Travellers<input type="number" min={1} max={99} step={1} required value={values.traveller_count} disabled={disabled} onChange={e=>field("traveller_count",e.target.value)}/></label>
        <label>Travel start (optional)<input type="date" min="0001-01-01" max="9999-12-31" value={values.travel_start} disabled={disabled} onChange={e=>field("travel_start",e.target.value)}/></label>
        <label>Travel end (optional)<input type="date" min="0001-01-01" max="9999-12-31" value={values.travel_end} disabled={disabled} onChange={e=>field("travel_end",e.target.value)}/></label>
      </div><p>Use already-trimmed values. Name: 120 characters; destination: 200; email: 254 UTF-8 bytes. Both travel dates or neither; historical dates are accepted. Do not enter real personal data.</p>
      <button type="submit" disabled={disabled}>Create once</button>
    </form>}
  </section>;
}
