// Runs every registered Panel page script with fake answers, then each call
// damaged: missing field, unknown word, empty body, half body, HTTP 500.
// Usage: node panel_damaged_pages_test.js <manifest.json>; exit 1 on a failure.
// With --calls it only prints each page's first calls, one line per page:
// "calls <id> <JSON list of {method,url}>", for a caller that sends them to a
// real Panel handler.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'), path=require('path'), vm=require('vm');
const input=JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
const callsOnly=process.argv[3]==='--calls';
let activeErrors=[];
process.on('uncaughtException',e=>activeErrors.push('uncaught: '+String(e&&e.message||e)));
process.on('unhandledRejection',e=>activeErrors.push('unhandled: '+String(e&&e.message||e)));
const shell=fs.readFileSync(path.join(__dirname,'panel_shell.go'),'utf8');
const plainMarker='const plainScript = `';
const ps=shell.indexOf(plainMarker)+plainMarker.length;
const plain=shell.slice(ps,shell.indexOf(String.fromCharCode(96),ps)).split('<script>')[1].split('</script>')[0];
const records=fs.readFileSync(path.join(__dirname,'panel_records.go'),'utf8');
const rm='const panelRecordScript = `', rs=records.indexOf(rm)+rm.length;
const recordScript=records.slice(rs,records.indexOf('`',rs));
function goodValue(){return new Proxy(function(){}, {get(t,k){if(k===Symbol.toPrimitive||k==='toString')return ()=>'';if(k==='then')return undefined;if(k===Symbol.iterator)return function*(){};if(k==='length')return 0;if(k==='map'||k==='filter'||k==='slice'||k==='includes'||k==='some'||k==='find')return ()=>goodValue();if(k==='forEach')return ()=>{};if(k==='join')return ()=>'';if(k==='toLowerCase'||k==='trim'||k==='toString')return ()=>'';if(!(k in t))t[k]=goodValue();return t[k]},apply(){return goodValue()},has(){return true}})}
function goodObject(){const base={outcome:'page',Outcome:'page',complete:true,Complete:true,AtEnd:true,next:'',Next:'',next_cursor:'',NextCursor:'',cursor:'',Cursor:'',revision:'',Revision:'',state:'page',State:'page',total:0,count:0,len:0,rows:[],Rows:[],units:[],Units:[],items:[],Items:[],events:[],Events:[],snapshots:[],Snapshots:[],hosts:[],Hosts:[],rules:[],Rules:[],defaults:[],Defaults:[],records:[],Records:[],messages:[],Messages:[],questions:[],Questions:[],requests:[],Requests:[],resources:[],Resources:[],machines:[],Machines:[],providers:[],Providers:[],sections:[],Sections:[],integrations:[],Integrations:[],keys:[],Keys:[],applications:[],Applications:[],apps:[],Apps:[],faults:[],Faults:[],holders:[],Holders:[],names:[],Names:[],models:[],Models:[],entries:[],Entries:[],choices:[],Choices:[],completed:true,done:true,ok:true,remote:[],registries:[],declarations:[],plans:[],catalog:{},overview:{},providers:{Outcome:'page',outcome:'page',Hosts:[],hosts:[],Error:'',error:''},Value:'',value:'',why:'',reason:'',error:''};return new Proxy(base,{get(target,k){if(k in target)return target[k];if(k===Symbol.toPrimitive||k==='toString')return ()=>'';if(k==='then')return undefined;if(k===Symbol.iterator)return function*(){};if(k==='length')return 0;if(k==='map'||k==='filter'||k==='slice'||k==='includes'||k==='some'||k==='find')return ()=>[];if(k==='forEach')return ()=>{};return goodValue()}})}
function fakeNode(){const attrs={};const n={tagName:'DIV',id:'',value:'',textContent:'',innerHTML:'',className:'',title:'',checked:false,disabled:false,hidden:false,open:false,children:[],childNodes:[],options:[],dataset:{},style:{},attrs,listeners:{},classList:{add(){},remove(){},toggle(){},contains(){return false}},setAttribute(k,v){attrs[k]=String(v)},getAttribute(k){return attrs[k]},removeAttribute(k){delete attrs[k]},hasAttribute(k){return k in attrs},addEventListener(k,f){(n.listeners[k]??=[]).push(f)},removeEventListener(){},append(...v){n.children.push(...v)},prepend(...v){n.children.unshift(...v)},appendChild(v){n.children.push(v);return v},insertBefore(v){n.children.unshift(v);return v},replaceChildren(...v){n.children=[...v]},removeChild(v){n.children=n.children.filter(x=>x!==v);return v},remove(){},replaceWith(...v){},querySelector(){return fakeNode()},querySelectorAll(){return []},closest(){return null},contains(){return false},focus(){},blur(){},click(){},scrollIntoView(){},showModal(){},close(){},reset(){},select(){},setSelectionRange(){}};return n}
async function runPage(page){
 const errors=[]; activeErrors=errors;
 const logs=[];
 const calls=[];
 const sent=[];
 const frag=page.fragment;
 const scripts=[...frag.matchAll(/<script>([\s\S]*?)<\/script>/g)].map(m=>m[1]);
 let damaged=null; // {path, mode, index}
 const dom={};
 const document={
  getElementById(id){return dom[id]??(dom[id]=fakeNode())},
  createElement(){const n=fakeNode();n.click=()=>{};return n},
  createElementNS(){return fakeNode()},
  createTextNode(t){const n=fakeNode();n.textContent=t;return n},
  createDocumentFragment(){return fakeNode()},
  querySelector(){return fakeNode()},
  querySelectorAll(){return []},
  addEventListener(){},removeEventListener(){},
  body:fakeNode(),documentElement:fakeNode(),head:fakeNode(),
  visibilityState:'visible',hidden:false,readyState:'complete',title:'',
 };
 function responseFor(pathname){
  const mode=damaged&&damaged.path===pathname?damaged.mode:'good';
  if(mode==='500')return {ok:false,status:500,statusText:'Server Error',headers:{get:()=>''},text:async()=>'server error',json:async()=>{throw Error('500')}};
  if(mode==='empty')return {ok:true,status:200,headers:{get:()=>''},text:async()=>'',json:async()=>{throw SyntaxError('Unexpected end of JSON input')}};
  if(mode==='half')return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{"calls":[{"path":',json:async()=>{throw SyntaxError('Unexpected end of JSON input')}};
  return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{}',json:async()=>goodObject()};
 }
 async function fetch(pathname,options){
  const key=typeof pathname==='string'?pathname:(pathname&&pathname.url)||'/';
  calls.push(key.split('?')[0]);
  sent.push({method:String((options&&options.method)||'GET').toUpperCase(),url:key});
  if(waitingFetch(key,options))return new Promise(()=>{});
  return responseFor(key.split('?')[0]);
 }
 function waitingFetch(key,options){if(/wait_ms=[1-9]|wait=[1-9]|follow=1/.test(key))return true;try{const b=JSON.parse((options&&options.body)||'{}');if((Number(b.wait_ms)>0)||(Number(b.waitMs)>0))return true}catch(_){}return false}
 const storage={};
 const quiet={log(){},error(){},warn(){},info(){},debug(){}};
 const context={console:quiet,setTimeout,clearTimeout,setInterval:()=>0,clearInterval(){},queueMicrotask,
  Promise,JSON,Math,Number,String,Boolean,Array,Object,Date,Error,SyntaxError,URL,URLSearchParams,TextEncoder,TextDecoder,Map,Set,WeakMap,WeakSet,RegExp,Symbol,BigInt,Intl,
  document,location:{search:'?k=test-key',pathname:'/'+page.id,href:'http://panel.test/'+page.id,origin:'http://panel.test',reload(){}},navigator:{platform:'Windows',userAgent:'oa-test'},history:{pushState(){},replaceState(){}},
  localStorage:{getItem(k){return k in storage?storage[k]:null},setItem(k,v){storage[k]=String(v)},removeItem(k){delete storage[k]}},
  sessionStorage:{getItem(){return null},setItem(){},removeItem(){}},
  fetch,Headers:class{constructor(){}},Request:class{},Response:class{},
  XMLHttpRequest:undefined,window:undefined,
  requestAnimationFrame:(f)=>setTimeout(()=>f(0),0),cancelAnimationFrame(){},getComputedStyle:()=>({}),matchMedia:()=>({matches:false,addEventListener(){}}),
  addEventListener(){},removeEventListener(){},dispatchEvent(){},CustomEvent:class{constructor(){}},Event:class{constructor(){}},
  ResizeObserver:class{observe(){}},MutationObserver:class{observe(){} disconnect(){}},WebSocket:class{constructor(){}},
  oaReportPanelFailure:(call,cause)=>logs.push(String(call)+': '+String(cause)),
  alert(){},confirm:()=>false,prompt:()=>null,
  alert(){},confirm:()=>false,prompt:()=>null,
  AbortController:class{constructor(){this.signal={aborted:false,addEventListener(){},removeEventListener(){},throwIfAborted(){}}}abort(){this.signal.aborted=true}},AbortSignal:{abort(){return {aborted:true}}},Blob:class{},File:class extends Blob{},FormData:class{},performance:{now:()=>Date.now()},crypto:{randomUUID:()=>'00000000-0000-4000-8000-000000000000',getRandomValues:(a)=>{for(let i=0;i<a.length;i++)a[i]=0;return a}},btoa:(s)=>Buffer.from(s,'binary').toString('base64'),atob:(s)=>Buffer.from(s,'base64').toString('binary'),innerWidth:1280,innerHeight:800,devicePixelRatio:1,isSecureContext:true,scrollTo(){},DOMParser:class{parseFromString(){return {querySelectorAll(){return []},querySelector(){return null}}}},
 };
 context.window=context;
 vm.createContext(context);
 try{
  vm.runInContext(plain,context,{filename:'plainScript'});
  vm.runInContext(recordScript,context,{filename:'panelRecordScript'});
  // oaPanelRequest/Response from recordScript need oaRecords; decode not used for generic answers.
  const frag=page.fragment;

  for(const s of scripts)vm.runInContext(s,context,{filename:page.id+'.js'});
  await new Promise(r=>setTimeout(r,30));
 }catch(e){errors.push('load: '+String(e&&e.stack||e))}
 if(callsOnly){console.log('calls '+page.id+' '+JSON.stringify(sent));return {id:page.id,errors}}
 if(errors.length)return {id:page.id,errors,logs:logs.length,calls:calls.length};
 const unique=[...new Set(calls)];
 const failures=[];let counts=[];
 for(const target of unique){
  for(const mode of ['missing','unknown','bare','empty','half','500']){
   errors.length=0;logs.length=0;calls.length=0;activeErrors=errors;
   const ctx2=Object.assign({},context);
   // fresh context per damaged run
   const vars={}; const dom2={};
   const d2={...document,getElementById(id){return dom2[id]??(dom2[id]=fakeNode())}};
   const ctx=Object.assign(Object.create(null),context,{console:quiet,document:d2,location:{search:'?k=test-key',pathname:'/'+page.id,href:'http://panel.test/'+page.id,origin:'http://panel.test',reload(){}},localStorage:{getItem(k){return k in storage?storage[k]:null},setItem(k,v){storage[k]=String(v)},removeItem(k){delete storage[k]}},oaReportPanelFailure:(call,cause)=>logs.push(String(call)),setTimeout,clearTimeout});
   ctx.window=ctx; vm.createContext(ctx);
   try{
    vm.runInContext(plain,ctx,{filename:'plainScript'});
    vm.runInContext(recordScript,ctx,{filename:'panelRecordScript'});
    let calls2=[];
    ctx.fetch=async function(pathname,options){const key=typeof pathname==='string'?pathname:(pathname&&pathname.url)||'/';const base=key.split('?')[0];calls2.push(base);if(waitingFetch(key,options))return new Promise(()=>{});if(base!==target)return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{}',json:async()=>goodObject()};return responseFor2(mode);};
    function responseFor2(m){
     if(m==='500')return {ok:false,status:500,headers:{get:()=>''},text:async()=>'server error',json:async()=>{throw Error('500')}};
     if(m==='empty')return {ok:true,status:200,headers:{get:()=>''},text:async()=>'',json:async()=>{throw SyntaxError('empty body')}};
     if(m==='half')return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{"a":[',json:async()=>{throw SyntaxError('half body')}};
     if(m==='missing'){const o=goodObject();delete o.items;return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{}',json:async()=>o}}
     if(m==='bare')return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{}',json:async()=>({})};
     if(m==='unknown'){const o=goodObject();o.outcome='unknown-word';o.state='unknown-word';return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{}',json:async()=>o}}
     return {ok:true,status:200,headers:{get:()=>''},text:async()=>'{}',json:async()=>goodObject()};
    }
    for(const s of scripts)vm.runInContext(s,ctx,{filename:page.id+'.js'});
    await new Promise(r=>setTimeout(r,30));
   }catch(e){errors.push(mode+'@'+target+': '+String(e&&e.stack||e))}
   if(ctx.__errors&&ctx.__errors.length)errors.push(...ctx.__errors);
   // A missing or unknown answer reads as a plain sentence: no element
   // shows "undefined", "NaN" or "[object Object]".
   const seen=new Set(),walk=n=>{if(!n||typeof n!=='object'||seen.has(n))return;seen.add(n);const t=typeof n.textContent==='string'?n.textContent:'';if(/\bundefined\b|\bNaN\b|\[object Object\]/.test(t))errors.push(mode+'@'+target+': shows '+JSON.stringify(t.slice(0,120))+' in #'+(n.id||n.tagName));for(const c of n.children||[])walk(c)};for(const id in dom2)walk(dom2[id]);
   if(errors.length)failures.push({target,mode,errors:errors.slice(0,2),logs:logs.length});
   else if(logs.length>1)failures.push({target,mode,error:'more than one report: '+logs.length});
  }
 }
 return {id:page.id,failures};
}
(async()=>{
 const results=[];
 for(const page of input.pages){console.log('page '+page.id+' start');results.push(await runPage(page));}
 const bad=results.filter(r=>r.errors&&r.errors.length||r.failures&&r.failures.length);
 for(const r of results)console.log(r.id+': '+((r.errors&&r.errors.length)?'LOAD ERR '+r.errors[0]:(r.failures&&r.failures.length?('FAIL '+JSON.stringify(r.failures.slice(0,2))):'ok')));
 if(bad.length)process.exitCode=1; process.exit(bad.length?1:0);
})().catch(e=>{console.error(e);process.exitCode=1});