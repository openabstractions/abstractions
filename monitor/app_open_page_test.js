// Run with node monitor/app_open_page_test.js. Open reaches an app in one
// press from Setup's Open ComfyUI: the app page opened with open=1 opens the
// app once on arrival and drops the flag from the address. No browser or service starts.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('./panel_record_test_helper.js').vm,assert=require('assert');
const {assertPanelRules,}=require('./static/panel_rules.js');
const {allowlistedClasses}=require('./panel_fake_dom_test_helper.js');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
const plain=constant('panel_shell.go','plainScript').split('<script>')[1].split('</script>')[0];
function fakes(){
 const fields=new Map();
 function node(tag='div'){return {tag,tagName:tag.toUpperCase(),value:'',textContent:'',className:'',hidden:false,disabled:false,dataset:{},attrs:{},children:[],replaceChildren(...v){this.children=[...v]},append(...v){this.children.push(...v)},setAttribute(k,v){this.attrs[k]=String(v)},getAttribute(k){return k in this.attrs?this.attrs[k]:null},hasAttribute(k){return k in this.attrs},removeAttribute(k){delete this.attrs[k]},addEventListener(){},removeEventListener(){}}}
 function el(id){if(!fields.has(id))fields.set(id,node(id==='app-open'||id==='app-remove'?'button':'div'));return fields.get(id)}
 return {node,el};
}
const settle=async()=>{for(let i=0;i<20;i++)await new Promise(r=>setImmediate(r))};

(async()=>{
 // The app page with open=1 opens the app once and drops the flag.
 {
  const {node,el}=fakes(),actions=[],replaced=[];
  el('app-page').dataset={name:'comfyui',title:'ComfyUI',shown:'digest-1',defaults:''};
  el('app-open').textContent='Open';el('app-open').className='oa-primary';
  const context={console,URLSearchParams,AbortController,Date,location:{search:'?k=key&open=1',pathname:'/app/comfyui'},history:{replaceState(s,t,url){replaced.push(url)}},
   setTimeout(){return 0},clearTimeout(){},addEventListener(){},
   document:{getElementById:el,createElement:node,documentElement:{dataset:{}},visibilityState:'visible',addEventListener(){}},
   fetch:async(path,opts={})=>{
    if(path==='/app/comfyui/facts')return {ok:true,json:async()=>({outcome:'page',rulesOutcome:'page',callsOutcome:'page',rules:[],calls:[],defaults:[],running:actions.length>0})};
    if(path==='/app/comfyui/start'){actions.push(JSON.parse(opts.body));return {ok:true,json:async()=>({outcome:'ready',message:'ComfyUI is open.'})}}
    return new Promise(()=>{});
   }};
  context.window=context;vm.createContext(context);
  vm.runInContext(plain,context);
  vm.runInContext(constant('service_page.go','serviceCommonScript')+constant('app_page.go','appPageScript'),context);
  await context.appOpenedOnArrival;await settle();
  assert.deepStrictEqual(actions,[{confirm:true,shown:'digest-1'}],'open=1 opens the app once');
  assert.deepStrictEqual(replaced,['/app/comfyui?k=key'],'the flag leaves the address, so a reload opens nothing');
  assert.equal(el('app-open-status').textContent,'ComfyUI is open.');
  assert(el('app-open').disabled&&el('app-open').textContent==='Running');
 }
 console.log('PASS: Open on arrival with open=1');
})().catch(e=>{console.error(e);process.exitCode=1});
