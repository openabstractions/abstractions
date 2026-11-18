// Run with node monitor/app_state_reads_again_page_test.js. The app page
// (app_page_off.go with appStateScript) whose first /apps/rows answer fails
// asks once more for the moment the runtime's states hold the app, and then
// shows the switch. A row without this app asks in the same way. A later
// failed read keeps the row the page drew. No browser starts.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('vm'),assert=require('assert');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
const fields=new Map();
function node(){return {textContent:'',hidden:false,disabled:false,checked:false,dataset:{}}}
function el(id){if(!fields.has(id))fields.set(id,node());return fields.get(id)}
el('app-state').dataset.permissions='none';
el('app-page').dataset.name='example';el('app-page').dataset.title='Example';
const row={application:'example',title:'Example',page:true,line:'Turned off · Unknown publisher',button:'Turn on',act:'turn_on',running:true};
const asked=[];let fail=true,errors=0,waiting=null;
const context={Promise,el,location:{reload(){}},
 call:async(path)=>{asked.push(path);
  if(path==='/apps/rows'){if(fail)throw new Error('the runtime did not answer');return {served:true,yours:[],more:[]}}
  if(path==='/apps/rows?shows=example')return new Promise(done=>{waiting=()=>done({served:true,yours:[row],more:[]})});
  throw new Error('unexpected '+path)},
 oaSetStatus(){},oaShowError(){errors++}};
vm.createContext(context);
(async()=>{
 vm.runInContext(constant('app_page_off.go','appOffPageScript')+constant('app_page.go','appStateScript'),context);
 const settle=()=>new Promise(r=>setImmediate(r));await settle();
 assert.deepStrictEqual(asked,['/apps/rows','/apps/rows?shows=example'],'a failed read asks once more for the app');
 assert.strictEqual(errors,0,'the page shows no error while it waits');
 waiting();await settle();
 assert.strictEqual(el('app-switch-wrap').hidden,false,'the switch shows after the second answer');
 assert.strictEqual(el('app-state-line').textContent,'Example is turned off here');
 fail=false;asked.length=0;await context.appStateRead();await settle();
 assert.deepStrictEqual(asked,['/apps/rows','/apps/rows?shows=example'],'an answer without the app asks once more');
 await context.appStateRead();await settle();
 assert.strictEqual(asked.filter(p=>p.includes('shows')).length,1,'one wait at a time');
 assert.strictEqual(el('app-state-line').textContent,'Example is turned off here','the page keeps the row it drew');
 console.log('PASS: the app page reads the rows again after a failed or empty answer');
})().catch(e=>{console.error(e);process.exit(1)});
