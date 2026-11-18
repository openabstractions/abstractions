// MCP carrier/Promise glue. The facade native component owns the protocol.
import {nativeComponent} from './native.mjs';
import * as records from '../js/abstraction/facade/appmodel/index.mjs';
import * as applications from '../js/abstraction/facade/applications/index.mjs';
import * as registration from '../js/abstraction/facade/registration/index.mjs';
const [$callback,$pump,$accept,$flush,$dispose]=['callback','pump','accept','flush','dispose'].map(name=>Symbol.for('@openabstractions/facade appmodel '+name)); // undeclared plumbing shared with index.mjs
const canonical=new WeakMap();
function view(raw){const value=JSON.parse(raw);canonical.set(value,{raw:Buffer.from(raw),snapshot:JSON.stringify(value)});return value;}
function wire(message){const kept=canonical.get(message);if(!kept)throw new TypeError('MCP output must come from the native component');if(JSON.stringify(message)!==kept.snapshot)throw new TypeError('native MCP output changed before serialization');return kept.raw;}
export const protocolVersions=new Proxy([], {get:(_,key)=>{const values=JSON.parse(nativeComponent().protocolVersions());const value=values[key];return typeof value==='function'?value.bind(values):value;},ownKeys:()=>Reflect.ownKeys(JSON.parse(nativeComponent().protocolVersions())),getOwnPropertyDescriptor:(_,key)=>Reflect.getOwnPropertyDescriptor(JSON.parse(nativeComponent().protocolVersions()),key)});
export function hints(cls,idempotent=false){return JSON.parse(nativeComponent().annotations(cls,idempotent?1n:0n));}
export function toolResult(answer){const codec=answer.kind==='HostActivationResult'?applications:records;return view(nativeComponent().toolResult(answer.kind,Buffer.from(codec.toJson(answer.kind,answer.value))));}
export function toolList(app){const session=new McpSession(app,{name:'appmodel'});try{let answer;const ticket=app.native.requestId(app.handle);session.requests.set(ticket,{resolve:value=>{answer=value;},reject:error=>{throw error;}});app.native.sessionReceive(session.handle,ticket,Buffer.from('{"jsonrpc":"2.0","id":1,"method":"tools/list"}'));app[$pump]();if(!answer)throw new Error('native tool discovery did not complete');return answer.result.tools;}finally{session.close();session[$dispose]();}}
export class McpSession {
  constructor(app,{name='appmodel',version='0.0.0',activation}={},send=()=>{}){
    this.app=app;this.native=app.native;this.requests=new Map();this.send=send;this.retired=false;
    this.handle=this.native.sessionCreate(app.handle,name,version);app.sessions.add(this);
    try{if(activation){if(Object.keys(activation.handlers??{}).length!==activation.verbs.length)throw new TypeError('activation handlers differ from declarations');for(const verb of activation.verbs){const fn=activation.handlers?.[verb.name];if(typeof fn!=='function')throw new TypeError('missing activation callback');const token=app[$callback](fn);try{this.native.sessionActivation(this.handle,activation.application,Buffer.from(registration.toJson('ActivationVerb',verb)),token);}catch(error){app.callbacks.delete(token);throw error;}}}}catch(error){this.close();this[$dispose]();app[$pump]();throw error;}
  }
  receive(raw){
    if(typeof raw==='string')raw=Buffer.from(raw);
    if(!(raw instanceof Uint8Array))throw new TypeError('MCP input is UTF-8 bytes');
    const ticket=this.native.requestId(this.app.handle);
    return new Promise((resolve,reject)=>{
      this.requests.set(ticket,{resolve,reject});
      try {const responding=this.native.sessionReceive(this.handle,ticket,Buffer.from(raw));if(!responding){this.requests.delete(ticket);resolve(null);}this.app[$pump]();}
      catch(error){this.requests.delete(ticket);reject(error);}
    });
  }
  [$accept](event){return this.native.sessionAccept(this.handle,BigInt(event.kind),event.context,event.call,event.request,event.callback,event.bytes);}
  [$flush](){for(let output;(output=this.native.sessionNext(this.handle));){if(output.ticket){const pending=this.requests.get(output.ticket);if(!pending)throw new Error('unowned native MCP completion');this.requests.delete(output.ticket);pending.resolve(output.bytes.length?view(output.bytes):null);}else if(output.bytes.length)this.send(view(output.bytes));}}
  close(){if(!this.retired){this.native.sessionRetire(this.handle);this.retired=true;this[$flush]();}}
  [$dispose](){if(this.requests.size)throw new Error('native MCP callbacks remain owned');this.native.sessionDestroy(this.handle);this.app.sessions.delete(this);}
}
export function serveStdio(app,{name,version,input=process.stdin,output=process.stdout}={}){
  const session=new McpSession(app,{name,version},message=>output.write(Buffer.concat([wire(message),Buffer.from('\n')])));
  let held=Buffer.alloc(0),skipping=false;
  const send=message=>{if(message)session.send(message);};
  input.on('data',chunk=>{held=Buffer.concat([held,chunk]);for(let at;(at=held.indexOf(10))>=0;){const frame=held.subarray(0,at);held=held.subarray(at+1);if(skipping)skipping=false;else if(frame.length)session.receive(frame.length>1<<20?Buffer.from('{'):frame).then(send);}if(held.length>1<<20){if(!skipping)session.receive(Buffer.from('{')).then(send);skipping=true;held=Buffer.alloc(0);}});
  input.on('end',()=>session.close());return session;
}
export async function serveOwnedFrames(app,{name,version,frames,writeFrame,retire,activation}){
  if(typeof frames?.[Symbol.asyncIterator]!=='function'||typeof writeFrame!=='function'||typeof retire!=='function')throw new TypeError('native MCP requires frame I/O and retirement callbacks');
  let retired=false,failure,writes=Promise.resolve();
  const session=new McpSession(app,{name,version,activation},send);
  function stop(){if(!retired){retired=true;session.close();retire();}}
  function send(message){if(!message||retired)return;writes=writes.then(async()=>{if(retired)return;const raw=wire(message);if(raw.length>1<<20)throw new RangeError('native MCP complete reply exceeds bound');await writeFrame(raw);}).catch(error=>{failure??=error;stop();});}
  try{for await(const frame of frames){if(retired)break;if(!(frame instanceof Uint8Array)||frame.length>1<<20)throw new RangeError('native MCP frame exceeds bound or is not bytes');session.receive(frame).then(send).catch(error=>{failure??=error;stop();});}}
  catch(error){failure??=error;}finally{stop();}
  await writes;if(failure)throw failure;
}
