// Run with node monitor/rights_question_first_page_test.js; no browser or
// service is started. Covers the Permissions page opening with one waiting
// question while the saved permissions read is still held: the question and
// its Allow button appear and the button's request is sent before that read
// finishes.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('./panel_record_test_helper.js').vm,assert=require('assert');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
function node(tag='div'){return {tagName:tag.toUpperCase(),value:'',textContent:'',className:'',hidden:false,disabled:false,checked:false,attrs:{},children:[],listeners:{},dataset:{},style:{},get options(){return this.children},replaceChildren(...v){this.children=[...v]},append(...v){this.children.push(...v)},appendChild(v){this.children.push(v);return v},setAttribute(k,v){this.attrs[k]=String(v)},getAttribute(k){return Object.hasOwn(this.attrs,k)?this.attrs[k]:null},removeAttribute(k){delete this.attrs[k]},addEventListener(t,f){(this.listeners[t]??=[]).push(f)},querySelector(){return null},querySelectorAll(){return []}}}
const fields=new Map();
function el(id){if(!fields.has(id))fields.set(id,node(id.includes('select')||id==='rights-action'||id==='rights-permit'||id==='rights-scope'?'select':'div'));return fields.get(id)}
el('rights-grant').save=node('button');
const plain=constant('panel_shell.go','plainScript').split('<script>')[1].split('</script>')[0];
const page=fs.readFileSync(__dirname+'/rights_page.go','utf8').split('<script>')[1].split('</script>')[0].replace('` + serviceCommonScript + `',constant('service_page.go','serviceCommonScript'));
const ok=value=>({ok:true,json:async()=>value,text:async()=>JSON.stringify(value)});
let releaseRights;const rightsHeld=new Promise(resolve=>{releaseRights=resolve});
const writes=[];
const okPages={
 '/choices?cursor=':{Outcome:'page',Records:[],Shared:[],Next:'',Complete:true},
 '/rights/requests?cursor=':{outcome:'page',requests:[],complete:true},
 '/rights/answered':{outcome:'page',answers:[]},
 '/rights/assistant':{outcome:'page',revision:'r1',assistants:[],candidates:[],warning:{answers:[],staysWithYou:[],caution:'',ends:''}},
 '/rights/defaults':{Outcome:'page',Revision:'r1',Defaults:[],Agents:{Name:'agent-messages',Label:'Messages',On:true}},
 '/explore':{self:{account:'alice',program:'C:\\OA\\Panel.exe'},selfAccountName:'Alice',probes:[]},
};
const context={console,URLSearchParams,Date,location:{search:'?k=test'},localStorage:{length:0,key(){},getItem(){return null},setItem(){}},setTimeout(){return 0},clearTimeout(){},addEventListener(){},
 document:{getElementById:el,createElement:node,createTextNode:t=>({textContent:t}),documentElement:{dataset:{}},visibilityState:'visible',addEventListener(){}},
 fetch:async(path,opts={})=>{
  if(path==='/rights?cursor='||path.startsWith('/rights?cursor=')){await rightsHeld;return ok({Outcome:'page',Revision:'r1',Catalog:[],ActionPlain:{},Names:{},Rules:[],Definitions:[],Bundles:[],SelectorAvailable:false,Next:'',Complete:true})}
  if(path.startsWith('/rights/observe?'))return new Promise(()=>{});
  if(path==='/questions'||path.startsWith('/questions?')){
   if(!opts.body)return ok({Outcome:'page',Records:[{ID:'q1',Text:'Notes wants to read.',Options:['allow','refuse'],Option:''}],choices:{q1:[{label:'Allow',option:'allow'},{label:'Not now',option:'refuse'}]},Next:'',Complete:true});
   const action=JSON.parse(opts.body);writes.push(action);return ok({Outcome:'answered',Record:{ID:'q1',Key:'x',Option:action.option,Rule:{Action:'abstraction.storage/content.read',Resource:'f',Permit:true,Subject:{Account:'alice',Program:'C:\\Apps\\Notes\\notes.exe'}},ruleOutcome:'written'}})
  }
  if(path.startsWith('/apps/registrations'))return ok({outcome:'page',entries:[]});
  for(const [key,value] of Object.entries(okPages))if(path===key||path.startsWith(key))return ok(value);
  throw Error('unexpected '+path);
 }};
context.window=context;vm.createContext(context);
vm.runInContext(plain,context);
vm.runInContext(page,context);
async function until(predicate,what){for(let i=0;i<300;i++){if(predicate())return;await new Promise(resolve=>setImmediate(resolve))}throw Error('expected '+what)}
(async()=>{
 const question=el('questions-list').children[0];
 await until(()=>el('questions-list').children.length>0,'the question row before the saved permissions read');
 const box=el('questions-list').children[0];
 const controls=box.children[0].children[1].children;
 const allow=controls.find(button=>button.textContent==='Allow');
 assert(allow,'the question shows its Allow button before the saved permissions read finishes');
 const pressed=allow.onclick();
 await until(()=>writes.length===1,'the Allow request sent while the saved permissions read is held');
 assert.strictEqual(writes[0].action,'answer');
 assert.strictEqual(writes[0].id,'q1');
 assert.strictEqual(writes[0].option,'allow');
 releaseRights();
 await pressed;
 process.stdout.write('PASS: the question and its Allow button work before the saved permissions read finishes\n');
})().catch(error=>{console.error(error);process.exitCode=1});
