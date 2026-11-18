// Run with node monitor/apps_live_page_test.js. The Apps page while visible:
// Try again finds the fake runtime recovered and writes its sentence; the
// page's own timer checks again, and the sentence and the banner are the
// same elements as before (the S5 review rule).
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('./panel_record_test_helper.js').vm,assert=require('assert');
const {assertPanelRules}=require('./static/panel_rules.js');
const {assertLiveUpdateKeepsRow,allowlistedClasses}=require('./panel_fake_dom_test_helper.js');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
const fields=new Map();
function node(tag='div'){return {tag,tagName:tag.toUpperCase(),textContent:'',className:'',hidden:false,attrs:{},children:[],replaceChildren(...v){this.children=v},append(...v){this.children.push(...v)},setAttribute(k,v){this.attrs[k]=String(v)},getAttribute(k){return k in this.attrs?this.attrs[k]:null},removeAttribute(k){delete this.attrs[k]},addEventListener(){}}}
function el(id){if(!fields.has(id))fields.set(id,node(id==='apps-health-retry'?'button':'div'));return fields.get(id)}
let failing=true,checks=0;
const rows={yours:[{application:'notes',title:'Notes',line:'Connected'}],more:[]};
const timers=[];
const context={console,URLSearchParams,AbortController,location:{search:'?k=key'},setTimeout(fn){timers.push(fn);return timers.length},clearTimeout(){},
 document:{getElementById:el,createElement:node,documentElement:{dataset:{}},visibilityState:'visible',addEventListener(){}},
 fetch:async(path,opts={})=>{
  if(path==='/runtime'){checks++;return {ok:true,json:async()=>failing?{capabilities:[{name:'Work submission',contract:'abstraction.job/acceptance@1',status:'unavailable'}]}:{capabilities:[]}}}
  if(path==='/apps/rows')return {ok:true,json:async()=>rows};
  if(path==='/apps/removed')return {ok:true,json:async()=>({entries:[]})};
  throw Error('unexpected '+path);
 }};
context.window=context;vm.createContext(context);
vm.runInContext(constant('panel_shell.go','plainScript').split('<script>')[1].split('</script>')[0],context);
vm.runInContext(constant('service_page.go','serviceCommonScript')+constant('service_page.go','appsRowScript')+constant('service_page.go','appsPageScript'),context);
(async()=>{
 await context.appsArrived;
 assert.equal(context.document.documentElement.dataset.ready,'1');
 assert.equal(el('apps-health').hidden,false,'a failing service shows the banner');
 assert.equal(el('apps-yours').children.length,1,'Your apps shows the runtime\'s row');
 const timer=timers.find(fn=>String(fn).includes('appsCheckRuntime'));assert(timer,'the page checks again while visible');
 const before=checks;
 const {sentence}=await assertLiveUpdateKeepsRow({
  click:async()=>{failing=false;await el('apps-health-retry').onclick()},
  change:()=>{rows.yours[0].line='Running'},data:()=>rows,
  tick:timer,row:()=>el('apps-health'),status:()=>el('apps-health-status'),label:'Apps, health banner'});
 assert(/everything works\.$/.test(sentence),'Try again writes one sentence');assert.equal(checks,before+2,'the click and the timer checked the runtime');
 assert.equal(el('apps-health-label').textContent,'OpenAbstractions works again');
 assert.equal(el('apps-health').hidden,false,'the banner stays with its sentence after the reread');
 assertPanelRules({tagName:'MAIN',children:[{tagName:'SECTION',children:[el('apps-health')]}]},'Apps',{naming:true,allowClasses:allowlistedClasses('status')});
 context.appsRun.abort();
 console.log('PASS: Apps: Try again writes its sentence, the timer rereads, the sentence survives');
})().catch(e=>{console.error(e);process.exitCode=1});
