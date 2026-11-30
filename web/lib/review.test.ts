import { test } from "node:test";
import assert from "node:assert/strict";
import {createReviewController,decodeTarget,decodeOutcome,sendReview,journalKey,type Target,type Command,type Acknowledgement,type Outcome,type ReviewState,type Operation,type JournalStorage} from "./review.ts";
import {createCreationController,journalKey as creationKey,type CreationState} from "./creation.ts";
import type {Session} from "./intake.ts";

const session:Session={operation_owner:"a".repeat(64),csrf_token:"fixture-token-not-storage",scopes:[{organization_id:"org-a",membership_id:"member-a",label:"A"},{organization_id:"org-b",membership_id:"member-b",label:"B"}]};
const target:Target={enquiry_id:"ENQ-00001",expected_version:1};
const command:Command={organization_id:"org-a",membership_id:"member-a",request_key:"review-original",...target};
const ack:Acknowledgement={organization_id:"org-a",enquiry_id:"ENQ-00001",event_id:"event-review",state:"Under review",version:2,assignee_membership_id:"member-a",at:"2026-11-27T12:00:00.123456Z"};
const confirmed:Outcome={kind:"confirmed",acknowledgement:ack};
class Memory implements JournalStorage{
 values=new Map<string,string>();failRead=false;failWrite=false;failRemove=false;
 getItem(k:string){if(this.failRead)throw Error("blocked");return this.values.get(k)??null;}
 setItem(k:string,v:string){if(this.failWrite)throw Error("full");this.values.set(k,v);}
 removeItem(k:string){if(this.failRemove)throw Error("blocked");this.values.delete(k);}
}
function deferred<T>(){let resolve!:(v:T)=>void;const promise=new Promise<T>(yes=>resolve=yes);return{promise,resolve};}
function fixture(send:(s:Session,c:Command,r:boolean)=>Promise<Outcome>=async()=>({kind:"uncertain",code:"delivery_unknown"}),storage=new Memory()){
 let state:ReviewState;const commands:Command[]=[],modes:boolean[]=[];
 const controller=createReviewController(storage,v=>state=v,async(s,c,r)=>{commands.push(structuredClone(c));modes.push(r);return send(s,c,r);},()=>"review-original");
 controller.activate(session,session.scopes[0]);return{controller,storage,get state(){return state!;},commands,modes};
}
function record(status:Operation["status"]="uncertain"):Operation{return{owner:session.operation_owner,command,status};}
function seed(storage:Memory,records:unknown[]){storage.values.set(journalKey,JSON.stringify({version:1,records}));}
function current(f:{state:ReviewState}):ReviewState{return f.state;}

test("review target is exact New/version-1 selector, never assignee or grant claims",()=>{
 assert.deepEqual(decodeTarget(target),target);
 for(const bad of [{...target,expected_version:2},{...target,expected_version:"1"},{...target,enquiry_id:["ENQ-00001"]},{...target,grant_id:"forged"},{...target,assignee_membership_id:"other"},null])assert.throws(()=>decodeTarget(bad));
});
test("activation/restoration alone never submits; initial storage failures block review",async()=>{
 let calls=0;const storage=new Memory();const c=createReviewController(storage,()=>{},async()=>{calls++;return confirmed;});
 await c.submit(target);assert.equal(calls,0);
 for(const phase of ["read","write"]){const m=new Memory();m.failRead=phase==="read";m.failWrite=phase==="write";const f=fixture(undefined,m);await f.controller.submit(target);await f.controller.check();assert.equal(f.commands.length,0);assert.match(f.state.problem??"",/Recovery storage/);}
});
test("persist frozen target and key before dispatch; double callbacks cannot start twice",async()=>{
 const wait=deferred<Outcome>(),storage=new Memory();const f=fixture(async(_s,c,r)=>{assert.equal(r,false);assert.deepEqual(JSON.parse(storage.getItem(journalKey)!).records,[{owner:session.operation_owner,command:c,status:"submitting"}]);return wait.promise;},storage);
 const selected={...target};const pending=f.controller.submit(selected);selected.enquiry_id="ENQ-OTHER";await f.controller.submit(target);
 assert.equal(f.commands.length,1);assert.equal(f.state.busy,true);wait.resolve({kind:"uncertain",code:"delivery_unknown"});await pending;
 f.controller.clearResolved();await f.controller.submit(selected);assert.deepEqual(f.commands,[command]);assert.deepEqual(f.state.operation,record());
 const raw=storage.getItem(journalKey)!;assert(!raw.includes(session.csrf_token));assert(!raw.includes("fingerprint"));assert(!raw.includes("bootstrap"));
});
test("malformed journal primitive types, unsupported schemas and capacity fail visibly without overwrite",async()=>{
 const invalid=["bad",JSON.stringify({version:2,records:[]})," ".repeat(32769),JSON.stringify({version:1,records:[record(),record()]}),JSON.stringify({version:1,records:Array.from({length:17},(_,i)=>({...record(),command:{...command,organization_id:`org-${i}`}}))})];
 for(const status of [["uncertain"],["failed"],null,{},true,1,"resolved"])invalid.push(JSON.stringify({version:1,records:[{...record(),status}]}));
 for(const extra of [{...command,expected_version:2},{...command,expected_version:"1"},{...command,enquiry_id:null},{...command,actor_id:"forged"}])invalid.push(JSON.stringify({version:1,records:[{...record(),command:extra}]}));
 for(const raw of invalid){const m=new Memory();m.values.set(journalKey,raw);const f=fixture(undefined,m);assert(f.state.problem);await f.controller.submit(target);await f.controller.check();f.controller.clearResolved();assert.equal(f.commands.length,0);assert.equal(m.getItem(journalKey),raw);}
});
test("valid copied/reloaded statuses restore without replay; only Check sends original recovery",async()=>{
 for(const status of ["submitting","checking","uncertain","confirmed","failed"] as const){const m=new Memory();seed(m,[record(status)]);const f=fixture(async()=>confirmed,m);assert.equal(f.state.problem,null);assert.equal(f.commands.length,0);await f.controller.submit(target);assert.equal(f.commands.length,0);if(status!=="failed"){await f.controller.check();assert.deepEqual(f.commands,[command]);assert.deepEqual(f.modes,[true]);assert.deepEqual(f.state.acknowledgement,ack);}}
});
test("recovery denial, mismatch and absence never resolve uncertainty or permit replacement",async()=>{
 for(const code of ["review_denied","session_required","review_unconfirmed","review_mismatch","review_receipt_invalid","review_recovery_failed"]){const f=fixture(async()=>({kind:"uncertain",code}));await f.controller.submit(target);await f.controller.check();f.controller.clearResolved();await f.controller.submit({...target,enquiry_id:"replacement"});assert.deepEqual(f.commands,[command,command]);assert.deepEqual(f.modes,[false,true]);assert.deepEqual(f.state.operation,record());}
});
test("late result belongs only to its original identity/scope; session loss retains operation",async()=>{
 const wait=deferred<Outcome>();const f=fixture(async()=>wait.promise);const pending=f.controller.submit(target);f.controller.activate(session,session.scopes[1]);wait.resolve(confirmed);await pending;assert.equal(f.state.operation,null);assert.equal(f.state.acknowledgement,null);
 f.controller.activate({...session,operation_owner:"b".repeat(64)},session.scopes[0]);assert(f.state.problem);await f.controller.submit(target);await f.controller.check();assert.equal(f.commands.length,1);
 f.controller.activate(null,null);assert.equal(f.state.operation,null);f.controller.activate(session,session.scopes[0]);assert.deepEqual(f.state.acknowledgement,ack);
});
test("post-dispatch storage failure cannot downgrade confirmation or lose original recovery",async()=>{
 const m=new Memory();const f=fixture(async()=>{m.failWrite=true;return confirmed;},m);await f.controller.submit(target);assert(f.state.problem);assert.deepEqual(f.state.acknowledgement,ack);f.controller.clearResolved();await f.controller.submit(target);await f.controller.check();assert.deepEqual(f.modes,[false,true]);assert.deepEqual(f.state.acknowledgement,ack);
});
test("uncertain storage failure retains recovery; failed removal preserves confirmed outcome",async()=>{
 const m=new Memory();let first=true;const f=fixture(async()=>{m.failWrite=true;if(first){first=false;return{kind:"uncertain",code:"delivery_unknown"};}return confirmed;},m);
 await f.controller.submit(target);await f.controller.check();assert.deepEqual(f.state.acknowledgement,ack);assert.deepEqual(f.commands,[command,command]);
 const good=fixture(async()=>confirmed);await good.controller.submit(target);good.storage.failRemove=true;good.controller.clearResolved();assert(good.state.problem);assert.deepEqual(good.state.acknowledgement,ack);await good.controller.submit(target);assert.equal(good.commands.length,1);
});
test("only explicit clearing of confirmed or definitely failed review permits another selection",async()=>{
 for(const result of [confirmed,{kind:"definite",code:"review_conflict"}] as Outcome[]){const f=fixture(async()=>result);await f.controller.submit(target);await f.controller.submit(target);assert.equal(f.commands.length,1);f.controller.clearResolved();assert.equal(f.state.operation,null);assert.equal(f.storage.getItem(journalKey),null);}
});
test("another controller's journal and other owner records cannot be silently overwritten",async()=>{
 const f=fixture();f.storage.values.set(journalKey,"changed");await f.controller.submit(target);assert.equal(f.commands.length,0);assert(f.state.problem);
 const m=new Memory();seed(m,[{...record(),owner:"b".repeat(64)}]);const raw=m.getItem(journalKey);const other=fixture(undefined,m);await other.controller.submit(target);await other.controller.check();assert.equal(other.state.operation,null);assert(other.state.problem);assert.equal(m.getItem(journalKey),raw);
});
test("creation and review journals coexist without resolving, hiding or clearing each other",async()=>{
 const m=new Memory();let creationState:CreationState;const c=createCreationController(m,s=>creationState=s,async()=>({kind:"uncertain",code:"delivery_unknown"}),()=>"create-original");c.activate(session,session.scopes[0]);
 await c.submit({contact_name:"Synthetic",contact_email:"synthetic@example.test",destination:"Bergen",traveller_count:2,travel_start:"",travel_end:""});const original=m.getItem(creationKey);
 const r=fixture(async()=>confirmed,m);await r.controller.submit(target);assert.equal(m.getItem(creationKey),original);assert.equal(creationState!.operation?.status,"uncertain");assert.equal(creationState!.operation?.command.request_key,"create-original");
 r.controller.clearResolved();assert.equal(m.getItem(creationKey),original);assert.equal(m.getItem(journalKey),null);await c.check();assert.equal(creationState!.operation?.status,"uncertain");assert.equal(m.getItem(journalKey),null);
});
test("acknowledgement validates exact original target/assignee and historical fields",()=>{
 const body={acknowledgement:ack,request_id:"req-fresh"};for(const recovery of [false,true])assert.deepEqual(decodeOutcome(200,body,command,recovery),confirmed);
 for(const change of [{organization_id:"other"},{enquiry_id:"other"},{assignee_membership_id:"other"},{version:1},{state:"Qualified"},{at:"2026-11-27T12:00:00.1234567Z"},{contact_name:"private"}])assert.throws(()=>decodeOutcome(200,{...body,acknowledgement:{...ack,...change}},command,false));
 const error=(code:string)=>({error:{code},request_id:"req-fresh"});assert.equal(decodeOutcome(409,error("review_conflict"),command,false).kind,"definite");for(const [status,code] of [[503,"review_outcome_unknown"],[409,"review_request_used"]] as const)assert.equal(decodeOutcome(status,error(code),command,false).kind,"uncertain");
 for(const [status,code] of [[409,"review_unconfirmed"],[403,"review_denied"],[500,"review_receipt_invalid"],[503,"review_recovery_failed"],[409,"review_conflict"]] as const)assert.equal(decodeOutcome(status,error(code),command,true).kind,"uncertain");
});
test("strict media types and malformed responses preserve uncertain controller and block new targets",async context=>{
 let media:string|null="application/jsonp",status=503,body:unknown={error:{code:"review_failed"},request_id:"req-fresh"};const paths:string[]=[];
 context.mock.method(globalThis,"fetch",async(path:unknown)=>{paths.push(String(path));return new Response(new TextEncoder().encode(JSON.stringify(body)),{status,headers:media===null?{}:{"Content-Type":media}});});
 for(const value of [null,"","text/plain","application/jsonp","application/json; charset=latin1","application/json; x=y","application/json; charset=utf-8; charset=utf-8"]){media=value;status=503;body={error:{code:"review_failed"},request_id:"req-fresh"};const f=fixture(sendReview);await f.controller.submit(target);status=200;body={acknowledgement:ack,request_id:"req-fresh"};await f.controller.check();f.controller.clearResolved();await f.controller.submit({...target,enquiry_id:"other"});assert.deepEqual(f.state.operation,record());assert.equal(f.state.acknowledgement,null);assert.deepEqual(f.modes,[false,true]);}
 for(const value of ["application/json","Application/JSON; Charset=\"UTF-8\""]){media=value;assert.deepEqual(await sendReview(session,command,false),confirmed);assert.deepEqual(await sendReview(session,command,true),confirmed);}
 media="application/json";body={error:{code:"review_failed"},request_id:"req-fresh"};status=502;assert.equal((await sendReview(session,command,false)).kind,"uncertain");
 assert(paths.every(p=>p==="/api/enquiries/start-review"||p==="/api/enquiries/start-review-outcome"));
});
test("transport cancellation/deadline and network loss never retry the mutation",async context=>{
 context.mock.timers.enable({apis:["setTimeout"]});let calls=0;let signal:AbortSignal|undefined;
 context.mock.method(globalThis,"fetch",(_p:unknown,init:RequestInit)=>{calls++;signal=init.signal as AbortSignal;return new Promise<Response>(()=>{});});
 const pending=sendReview(session,command,false);context.mock.timers.tick(35000);assert.equal((await pending).kind,"uncertain");assert.equal(calls,1);assert.equal(signal?.aborted,true);
});
