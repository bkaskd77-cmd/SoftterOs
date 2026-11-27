import { test } from "node:test";
import assert from "node:assert/strict";
import { createCreationController, decodeInput, decodeOutcome, journalKey, sendCreation, type Acknowledgement, type Command, type CreationState, type Input, type JournalStorage, type Operation, type Outcome } from "./creation.ts";
import type { Session } from "./intake.ts";

const input:Input={contact_name:"Synthetic Åsa",contact_email:"åsa+demo@example.test",destination:"Tromsø",traveller_count:2,travel_start:"0001-01-01",travel_end:"2025-06-01"};
const session:Session={operation_owner:"a".repeat(64),csrf_token:"secret-csrf-never-store",scopes:[{organization_id:"org-a",membership_id:"member-a",label:"A"},{organization_id:"org-b",membership_id:"member-b",label:"B"}]};
const command:Command={organization_id:"org-a",membership_id:"member-a",request_key:"create-original",input};
const ack:Acknowledgement={organization_id:"org-a",enquiry_id:"enquiry-1",event_id:"event-1",action:"enquiry.created",version:1,at:"2026-11-26T10:00:00.123456Z"};
const confirmed:Outcome={kind:"confirmed",acknowledgement:ack};
class Memory implements JournalStorage {
  values=new Map<string,string>(); writes=0; reads=0; failRead=false; failWrite=false; failRemove=false;
  getItem(key:string){this.reads++;if(this.failRead)throw Error("blocked");return this.values.get(key)??null;}
  setItem(key:string,value:string){if(this.failWrite)throw Error("full");this.writes++;this.values.set(key,value);}
  removeItem(key:string){if(this.failRemove)throw Error("blocked");this.values.delete(key);}
}
function deferred<T>(){let resolve!:(v:T)=>void;const promise=new Promise<T>(yes=>resolve=yes);return{promise,resolve};}
function fixture(send: (s:Session,c:Command,r:boolean)=>Promise<Outcome>=async()=>({kind:"uncertain",code:"delivery_unknown"}),storage=new Memory()){
  let state:CreationState;let calls=0;const modes:boolean[]=[],commands:Command[]=[];
  const controller=createCreationController(storage,v=>state=v,async(s,c,r)=>{calls++;modes.push(r);commands.push(structuredClone(c));return send(s,c,r);},()=>"create-original");
  controller.activate(session,session.scopes[0]);return{controller,storage,get state(){return state!;},get calls(){return calls;},modes,commands};
}
function seed(storage:Memory,records:Operation[]){storage.values.set(journalKey,JSON.stringify({version:1,records}));}
function current(f:{state:CreationState}):CreationState{return f.state;}

test("input keeps Unicode, historical dates and calendar endpoints without normalization",()=>{
  assert.deepEqual(decodeInput(input),input);
  for(const email of ["o'neil+trip@example.test","\"a<b\"@example.test","旅行@example.test"]){assert.equal(decodeInput({...input,contact_email:email}).contact_email,email);}
  assert.deepEqual(decodeInput({...input,travel_end:"9999-12-31"}).travel_end,"9999-12-31");
  for(const change of [{contact_name:" padded"},{destination:"\ud800"},{traveller_count:0},{traveller_count:1.5},{travel_start:"2025-02-29"},{travel_start:"0000-01-01"},{travel_end:""},{travel_start:"2026-01-01"},{actor_id:"forged"}])assert.throws(()=>decodeInput({...input,...change}));
});
test("journal persisted before dispatch, frozen values and synchronous duplicate blocking",async()=>{
  const wait=deferred<Outcome>();const storage=new Memory();
  const f=fixture(async(_s,c,recovery)=>{assert.equal(recovery,false);const saved=JSON.parse(storage.getItem(journalKey)!);assert.deepEqual(saved.records[0].command,c);return wait.promise;},storage);
  const draft={...input};const pending=f.controller.submit(draft);draft.destination="Changed";
  await f.controller.submit(input);assert.equal(f.calls,1);assert.equal(f.state.busy,true);assert.equal(f.state.operation?.command.input.destination,"Tromsø");
  wait.resolve({kind:"uncertain",code:"delivery_unknown"});await pending;
  await f.controller.submit(input);assert.equal(f.calls,1);assert.equal(f.state.operation?.status,"uncertain");
  const serialized=storage.getItem(journalKey)!;assert(!serialized.includes(session.csrf_token));assert(!serialized.includes("bootstrap"));assert(!serialized.includes("fingerprint"));
  assert.deepEqual(Object.keys(JSON.parse(serialized).records[0]).sort(),["command","owner","status"]);
});
test("initial storage failure or a failed pre-dispatch write never sends Create",async()=>{
  for(const phase of ["read","write"]){const storage=new Memory();storage.failRead=phase==="read";storage.failWrite=phase==="write";const f=fixture(undefined,storage);await f.controller.submit(input);assert.equal(f.calls,0);assert(f.state.problem);await f.controller.submit(input);assert.equal(f.calls,0);}
});
test("corrupt, unsupported, duplicate, oversized and invalid records visibly block replacement",async()=>{
  const record={owner:session.operation_owner,command,status:"uncertain"};
  for(const raw of ["broken",JSON.stringify({version:2,records:[]}),JSON.stringify({version:1,records:[record,record]})," ".repeat(131073),JSON.stringify({version:1,records:[{...record,command:{...command,actor_id:"forged"}}]}),JSON.stringify({version:1,records:[{...record,secret:"bad"}]}),JSON.stringify({version:1,records:[{...record,status:"resolved"}]})]){
    const storage=new Memory();storage.values.set(journalKey,raw);const f=fixture(undefined,storage);assert(f.state.problem);await f.controller.submit(input);assert.equal(f.calls,0);assert.equal(storage.getItem(journalKey),raw);
  }
});
test("non-string and unsupported journal statuses preserve the corrupt record and block all dispatch",async()=>{
  const invalid:unknown[]=[["uncertain"],["failed"],[],{}, {status:"uncertain"},null,undefined,true,false,0,1,"","resolved","UNCERTAIN"," uncertain "];
  for(const status of invalid){
    const raw=JSON.stringify({version:1,records:[{owner:session.operation_owner,command,status}]});
    const storage=new Memory();storage.values.set(journalKey,raw);storage.values.set("unrelated","preserve");
    const f=fixture(undefined,storage);
    assert.match(f.state.problem??"",/^Recovery storage is unavailable or changed\./,raw);
    assert.equal(f.state.operation,null);assert.equal(f.state.acknowledgement,null);
    await f.controller.submit(input);await f.controller.check();f.controller.editAgain();
    f.controller.activate(session,session.scopes[0]);await f.controller.submit(input);await f.controller.check();
    assert.equal(f.calls,0);assert.deepEqual(f.modes,[]);assert.equal(storage.writes,0);
    assert.equal(storage.getItem(journalKey),raw);assert.equal(storage.getItem("unrelated"),"preserve");
    assert.match(f.state.problem??"",/^Recovery storage is unavailable or changed\./);
  }
});

test("all valid primitive journal statuses restore without dispatch or loss of identity",async()=>{
  for(const status of ["submitting","checking","uncertain","confirmed","failed"] as const){
    const storage=new Memory();seed(storage,[{owner:session.operation_owner,command,status}]);
    const raw=storage.getItem(journalKey);const f=fixture(undefined,storage);
    assert.equal(f.state.problem,null);assert.equal(f.calls,0);
    assert.deepEqual(f.state.operation,{owner:session.operation_owner,command,status:status==="submitting"||status==="checking"?"uncertain":status});
    await f.controller.submit({...input,destination:"replacement"});
    assert.equal(f.calls,0);assert.equal(storage.getItem(journalKey),raw);
  }
});

test("reload, mount and copied in-flight records restore uncertain and only explicit Check calls recovery",async()=>{
  for(const status of ["submitting","checking","uncertain"] as const){
    const storage=new Memory();seed(storage,[{owner:session.operation_owner,command,status}]);const f=fixture(async()=>confirmed,storage);
    f.controller.activate(session,session.scopes[0]);assert.equal(f.calls,0);assert.equal(f.state.operation?.status,"uncertain");
    await f.controller.submit(input);assert.equal(f.calls,0);await f.controller.check();assert.deepEqual(f.modes,[true]);assert.deepEqual(f.commands,[command]);assert.deepEqual(f.state.acknowledgement,ack);
  }
});
test("unconfirmed and denied recovery preserve the original key/payload and block replacement",async()=>{
  for(const code of ["creation_unconfirmed","creation_denied","session_required","creation_mismatch","recovery_failed","creation_receipt_invalid"]){
    const f=fixture(async()=>({kind:"uncertain",code}));await f.controller.submit(input);await f.controller.check();await f.controller.submit({...input,destination:"replacement"});
    assert.equal(f.calls,2);assert.deepEqual(f.modes,[false,true]);assert.deepEqual(f.commands,[command,command]);assert.equal(f.state.operation?.status,"uncertain");
  }
});
test("late original success is retained without populating another organization or identity",async()=>{
  const wait=deferred<Outcome>();const f=fixture(async()=>wait.promise);const pending=f.controller.submit(input);
  f.controller.activate(session,session.scopes[1]);assert.equal(f.state.operation,null);wait.resolve(confirmed);await pending;
  assert.equal(f.state.acknowledgement,null);assert.equal(f.state.operation,null);
  f.controller.activate({...session,operation_owner:"b".repeat(64)},session.scopes[0]);assert.equal(f.state.operation,null);assert(f.state.problem);await f.controller.check();await f.controller.submit(input);assert.equal(f.calls,1);
  f.controller.activate(session,session.scopes[0]);assert.deepEqual(f.state.acknowledgement,ack);assert.equal(current(f).operation?.status,"confirmed");
});
test("another identity/run journal is neither displayed, rebound nor overwritten",async()=>{
  const storage=new Memory();seed(storage,[{owner:"b".repeat(64),command,status:"uncertain"}]);const before=storage.getItem(journalKey);const f=fixture(undefined,storage);
  assert.equal(f.state.operation,null);assert(f.state.problem);await f.controller.submit(input);await f.controller.check();assert.equal(f.calls,0);assert.equal(storage.getItem(journalKey),before);
});
test("post-dispatch update failure preserves confirmation and blocks replacement without losing recovery",async()=>{
  const storage=new Memory();const f=fixture(async()=>{storage.failWrite=true;return confirmed;},storage);
  await f.controller.submit(input);assert.equal(f.state.operation?.status,"confirmed");assert.deepEqual(f.state.acknowledgement,ack);assert(f.state.problem);
  await f.controller.submit(input);f.controller.editAgain();assert.equal(f.calls,1);assert.deepEqual(f.state.acknowledgement,ack);
  await f.controller.check();assert.equal(f.calls,2);assert.deepEqual(f.modes,[false,true]);assert.deepEqual(f.state.acknowledgement,ack);
});
test("post-dispatch uncertain storage failure still permits checking that exact operation",async()=>{
  const storage=new Memory();let n=0;const f=fixture(async()=>{storage.failWrite=true;return ++n===1?{kind:"uncertain",code:"delivery_unknown"}:confirmed;},storage);
  await f.controller.submit(input);await f.controller.check();assert.deepEqual(f.commands,[command,command]);assert.deepEqual(f.state.acknowledgement,ack);assert(f.state.problem);
});
test("failed resolved-record removal cannot hide confirmation or clear unrelated browser storage",async()=>{
  const storage=new Memory();storage.values.set("unrelated","preserve");const f=fixture(async()=>confirmed,storage);await f.controller.submit(input);storage.failRemove=true;f.controller.editAgain();
  assert.deepEqual(f.state.acknowledgement,ack);assert.equal(f.state.operation?.status,"confirmed");assert(f.state.problem);assert.equal(storage.getItem("unrelated"),"preserve");await f.controller.submit(input);assert.equal(f.calls,1);
});
test("only explicit editing after proven non-commit or confirmed success removes this feature's record",async()=>{
  const storage=new Memory();storage.values.set("unrelated","preserve");const f=fixture(async()=>({kind:"definite",code:"invalid_enquiry"}),storage);await f.controller.submit(input);
  assert.equal(f.state.operation?.status,"failed");await f.controller.submit(input);assert.equal(f.calls,1);f.controller.editAgain();assert.equal(f.state.operation,null);assert.equal(storage.getItem(journalKey),null);assert.equal(storage.getItem("unrelated"),"preserve");
});
test("journal changed by another controller cannot be silently overwritten",async()=>{
  const f=fixture();f.storage.values.set(journalKey,"corrupt");await f.controller.submit(input);assert.equal(f.calls,0);assert(f.state.problem);assert.equal(f.storage.getItem(journalKey),"corrupt");
});
test("operation statuses and error envelopes require matching endpoint/status/body",()=>{
  const body={acknowledgement:ack,request_id:"req-fresh"};assert.deepEqual(decodeOutcome(201,body,command,false),confirmed);assert.deepEqual(decodeOutcome(200,body,command,true),confirmed);
  for(const value of [{...body,contact_name:"private"},{...body,acknowledgement:{...ack,organization_id:"org-b"}},{...body,acknowledgement:{...ack,version:2}},{...body,acknowledgement:{...ack,at:"2026-11-26T10:00:00.1234567Z"}},{...body,request_id:null}])assert.throws(()=>decodeOutcome(201,value,command,false));
  assert.throws(()=>decodeOutcome(200,body,command,false));
  const error=(code:string)=>({error:{code},request_id:"req-fresh"});
  assert.deepEqual(decodeOutcome(503,error("creation_failed"),command,false),{kind:"definite",code:"creation_failed"});
  for(const [status,code] of [[503,"creation_outcome_unknown"],[409,"creation_request_used"]] as const)assert.equal(decodeOutcome(status,error(code),command,false).kind,"uncertain");
  for(const [status,code] of [[403,"creation_denied"],[409,"creation_unconfirmed"],[409,"creation_mismatch"],[503,"recovery_failed"]] as const)assert.equal(decodeOutcome(status,error(code),command,true).kind,"uncertain");
  assert.throws(()=>decodeOutcome(500,error("creation_failed"),command,false));assert.throws(()=>decodeOutcome(503,{...error("creation_failed"),acknowledgement:ack},command,false));
});
test("network loss, malformed/truncated/oversized responses are uncertainty without replay",async context=>{
  let calls=0;let response:()=>Promise<Response>=async()=>{throw Error("network");};
  context.mock.method(globalThis,"fetch",async()=>{calls++;return response();});
  for(const make of [async()=>{throw Error("network");},async()=>new Response("broken",{status:201,headers:{"Content-Type":"application/json"}}),async()=>new Response("x".repeat(4097),{status:503,headers:{"Content-Type":"application/json"}}),async()=>new Response(JSON.stringify({error:{code:"creation_failed"},request_id:""}),{status:502,headers:{"Content-Type":"application/json"}})]){
    response=make;assert.deepEqual(await sendCreation(session,command,false),{kind:"uncertain",code:"delivery_unknown"});
  }
  assert.equal(calls,4);
});
test("exact JSON response types and supported UTF-8 variations retain endpoint-specific outcomes",async context=>{
  let mediaType="",status=201,body:unknown;
  context.mock.method(globalThis,"fetch",async()=>new Response(JSON.stringify(body),{status,headers:{"Content-Type":mediaType}}));
  for(const value of ["application/json","application/json; charset=utf-8","Application/JSON; Charset=UTF-8","application/json;charset=\"utf-8\"","\tAPPLICATION/JSON \t; CHARSET = \"UTF-8\"\t"]){
    mediaType=value;
    for(const recovery of [false,true]){
      status=recovery?200:201;body={acknowledgement:ack,request_id:"req-fresh"};
      assert.deepEqual(await sendCreation(session,command,recovery),confirmed,value);
      status=503;body={error:{code:"creation_failed"},request_id:"req-fresh"};
      assert.deepEqual(await sendCreation(session,command,recovery),{kind:recovery?"uncertain":"definite",code:"creation_failed"},value);
    }
  }
});

test("invalid response types preserve controller uncertainty and original identity without replacement",async context=>{
  let mediaType:string|null=null,status=503,body:unknown;
  const requests:{path:unknown;command:Command}[]=[];
  context.mock.method(globalThis,"fetch",async(path:unknown,init:RequestInit)=>{
    requests.push({path,command:JSON.parse(init.body as string)});
    // Byte bodies do not synthesize a Content-Type for the missing-header case.
    return new Response(new TextEncoder().encode(JSON.stringify(body)),{status,headers:mediaType===null?{}:{"Content-Type":mediaType}});
  });
  const invalid=[null,"","text/plain","application/jsonp","application/json-patch+json","xapplication/json","application/json, text/plain","application /json","application/json;","application/json; charset","application/json; charset=","application/json; charset=\"utf-8","application/json; charset=iso-8859-1","application/json; profile=demo","application/json; charset=utf-8; profile=demo","application/json; charset=utf-8; charset=utf-8"];
  for(const value of invalid){
    mediaType=value;requests.length=0;status=503;body={error:{code:"creation_failed"},request_id:"req-fresh"};
    const f=fixture(sendCreation);
    async function remainsUncertain(calls:number){
      assert.equal(f.state.operation?.status,"uncertain",String(value));assert.equal(f.state.acknowledgement,null);assert.equal(f.state.problem,null);
      assert.match(f.state.message,/delivery_unknown/);
      assert.deepEqual(f.state.operation,{owner:session.operation_owner,command,status:"uncertain"});
      const raw=f.storage.getItem(journalKey);
      f.controller.editAgain();await f.controller.submit({...input,destination:"replacement"});
      assert.equal(f.calls,calls);assert.equal(requests.length,calls);assert.equal(f.storage.getItem(journalKey),raw);
      assert.deepEqual(JSON.parse(raw!).records,[{owner:session.operation_owner,command,status:"uncertain"}]);
    }
    await f.controller.submit(input);await remainsUncertain(1);
    // Invalid media types cannot confirm recovery, even with a valid success body.
    status=200;body={acknowledgement:ack,request_id:"req-fresh"};
    await f.controller.check();await remainsUncertain(2);
    // Nor can a recovery error establish that the original creation rolled back.
    status=503;body={error:{code:"creation_failed"},request_id:"req-fresh"};
    await f.controller.check();await remainsUncertain(3);
    assert.deepEqual(f.modes,[false,true,true]);assert.deepEqual(f.commands,[command,command,command]);
    assert.deepEqual(requests,[{path:"/api/enquiries",command},{path:"/api/enquiries/creation-outcome",command},{path:"/api/enquiries/creation-outcome",command}]);
  }
});

test("finite transport deadline preserves uncertainty and sends once",async context=>{
  context.mock.timers.enable({apis:["setTimeout"]});let calls=0;let signal:AbortSignal|null=null;
  context.mock.method(globalThis,"fetch",(_path:unknown,init:RequestInit)=>{calls++;signal=init.signal as AbortSignal;return new Promise<Response>(()=>{});});
  const pending=sendCreation(session,command,false);context.mock.timers.tick(35000);assert.equal((await pending).kind,"uncertain");assert.equal(calls,1);assert.equal((signal as unknown as AbortSignal).aborted,true);
});
test("scope activation/expiry and unrelated intake failures do not resolve or lose an operation",async()=>{
  const f=fixture();await f.controller.submit(input);f.controller.activate(null,null);assert.equal(f.state.operation,null);await f.controller.check();assert.equal(f.calls,1);
  f.controller.activate(session,session.scopes[0]);assert.equal(current(f).operation?.command.request_key,"create-original");assert.equal(current(f).operation?.status,"uncertain");await f.controller.check();assert.equal(f.calls,2);
});
test("one unresolved per scope permits independent scope operations without shared authority",async()=>{
  const f=fixture();await f.controller.submit(input);f.controller.activate(session,session.scopes[1]);await f.controller.submit({...input,destination:"Bergen"});assert.equal(f.calls,2);
  assert.equal(f.commands[1].organization_id,"org-b");assert.equal(f.commands[1].membership_id,"member-b");f.controller.activate(session,session.scopes[0]);assert.equal(f.state.operation?.command.input.destination,"Tromsø");
});
