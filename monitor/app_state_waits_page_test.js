// Run with node monitor/app_state_waits_page_test.js. The page of an app that
// is turned off (app_page_off.go with appStateScript): the switch turns it on
// through Connect. While the row says a question waits, the page shows its
// sentence and asks for the rows once more, which the Panel answers when the
// question is over; when it ends without an answer that turns the app on, the
// sentence goes and nothing more is asked. When the app is on, the reduced page loads itself again once. No browser starts.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('vm'),assert=require('assert');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
const fields=new Map();
function node(){return {textContent:'',hidden:false,disabled:false,checked:false,dataset:{}}}
function el(id){if(!fields.has(id))fields.set(id,node());return fields.get(id)}
el('app-state').dataset.permissions='none';
el('app-page').dataset.name='example';el('app-page').dataset.title='Example';
const answer='Answer the question OpenAbstractions shows to finish connecting.';
let state='off',asking=false,status='',held=[],reloads=0;const posts=[];
const lines={off:{line:'Turned off · Unknown publisher',button:'Turn on',act:'turn_on',running:true},connected:{line:'Connected · Not running'}};
const rows=()=>({served:true,yours:[{application:'example',title:'Example',page:true,...lines[state],...(asking?{asking:answer}:{})}],more:[]});
const context={Promise,el,location:{reload(){reloads++}},
 call:async(path,body)=>{if(path==='/apps/rows')return rows();
  if(path==='/apps/rows?answered=example')return new Promise((done,fail)=>held.push({done:()=>done(rows()),fail}));
  if(!body||body.confirm!==true)throw new Error('one confirmed request is required');
  posts.push(path);asking=true;return {outcome:'applied',message:answer}},
 oaSetStatus:(id,s,text)=>{if(id==='app-state-status')status=text},oaShowError(){}};
vm.createContext(context);
(async()=>{
 vm.runInContext(constant('app_page_off.go','appOffPageScript')+constant('app_page.go','appStateScript'),context);
 const settle=()=>new Promise(r=>setImmediate(r));await settle();
 const sw=el('app-switch');
 assert.strictEqual(sw.checked,false);assert.strictEqual(el('app-state-line').textContent,'Example is turned off here');
 assert.strictEqual(el('app-state-caption').textContent,'It still runs, without its permissions. Turn it on to give them back.','no list, no "below"');
 sw.checked=true;await sw.onchange();await settle();
 assert.deepStrictEqual(posts,['/app/example/connect'],'the switch turns the app on as Turn on does');
 assert.strictEqual(status,answer,'the sentence shows while the question waits');
 assert.strictEqual(held.length,1,'the page asks once for the end of the question');
 await context.appStateRead();await settle();
 assert.strictEqual(held.length,1,'another read adds no second request');
 assert.strictEqual(status,answer,'the sentence stays while the question waits');assert.strictEqual(reloads,0);
 asking=false;held.shift().done();await settle();
 assert.strictEqual(status,'','the sentence goes when the question ends without Allow');
 assert.strictEqual(held.length,0,'nothing more is asked');assert.strictEqual(sw.checked,false);assert.strictEqual(reloads,0,'no reload while the app stays off');
 sw.checked=true;await sw.onchange();await settle();held.shift().fail(Error('the Panel ended'));await settle();
 assert.strictEqual(status,'','a lost request leaves no sentence behind');asking=false;
 state='connected';await context.appStateRead();await context.appStateRead();
 assert.strictEqual(reloads,1,'the full page replaces the reduced one once the app is on');
 console.log('PASS: the page says what to answer while the question waits and becomes the full page once the app is on');
})().catch(e=>{console.error(e);process.exit(1)});
