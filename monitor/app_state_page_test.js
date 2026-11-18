// Run with node monitor/app_state_page_test.js. Drives the app page's state
// (app_page.go, appStateScript) against a fake /apps/rows: a connected app
// shows its switch On and no box; Off calls Remove for this person and the
// box says the app is turned off, with the permissions as a plain list; On
// calls Connect. An app not turned on yet, a restart and a fault each show
// their box. No browser starts.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('vm'),assert=require('assert');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
const fields=new Map();
function node(){return {textContent:'',hidden:false,disabled:false,checked:false,dataset:{}}}
function el(id){if(!fields.has(id))fields.set(id,node());return fields.get(id)}
let state='connected',reply={outcome:'applied'};const posts=[],offs=[],said=[];
const lines={connected:{line:'Connected · Running in 3 chats'},off:{line:'Turned off',button:'Turn on',act:'turn_on'},
 not_on:{line:'Not turned on yet',button:'Turn on',act:'turn_on'},restart:{line:'Restart Example to finish connecting.',tone:'warn'},
 failed:{line:'Windows blocked it. Allow it in Windows Security.',tone:'bad',button:'Try again',act:'retry'},
 connecting:{line:'Connecting'}};let settle1=[];
const rows=()=>({served:true,yours:[{application:'example',title:'Example',page:true,integration_version:'0.9.1',...lines[state]}],more:[]});
const context={Promise,
 el,appSubject:{name:'example',title:'Example'},appPath:'/app/example',
 appDone:r=>r&&r.outcome==='applied',appSetOff:m=>offs.push(m),
 // As decodeAppAction: every action is one confirmed request.
 call:async(path,body)=>{if(path==='/apps/rows')return rows();if(path==='/apps/rows?settled=example')return new Promise((done,fail)=>settle1.push({done:()=>done(rows()),fail}));if(!body||body.confirm!==true)throw new Error('one confirmed request is required');
  posts.push(path);if(path.endsWith('/remove'))state='off';else if(reply.outcome==='applied')state='connected';return path.endsWith('/remove')?{outcome:'applied'}:reply},
 oaSetStatus(id,tone,text){said.push([tone,text])},oaShowError(id,e){throw e}};
vm.createContext(context);
vm.runInContext(fs.readFileSync(__dirname+'/app_page.go','utf8').match(/^async function appAction\(.*$/m)[0],context);
(async()=>{
 vm.runInContext(constant('app_page.go','appStateScript'),context);
 const settle=()=>new Promise(r=>setImmediate(r));await settle();
 const sw=el('app-switch');
 assert.strictEqual(el('app-remove-section').hidden,true,'Remove gives way to the switch');assert.strictEqual(el('app-connect-section').hidden,true,'the switch connects');
 assert.strictEqual(el('app-switch-wrap').hidden,false);assert.strictEqual(sw.checked,true);
 assert.strictEqual(el('app-state').hidden,true,'a working app shows no box');assert.strictEqual(offs.at(-1),'');
 assert.strictEqual(el('app-about-uninstall').hidden,false,'an installed integration offers Uninstall');
 sw.checked=false;await sw.onchange();await settle();
 assert.deepStrictEqual(posts,['/app/example/remove'],'Off removes the app for this person');
 assert.strictEqual(sw.checked,false);
 assert.strictEqual(el('app-state').hidden,false);assert.strictEqual(el('app-state-line').textContent,'Example is turned off here');
 assert.strictEqual(el('app-state-caption').hidden,false);assert.strictEqual(el('app-state-button').hidden,true,'the switch is the one way back');
 assert.strictEqual(offs.at(-1),'off','the permissions become a plain list');
 sw.checked=true;await sw.onchange();await settle();
 assert.deepStrictEqual(posts,['/app/example/remove','/app/example/connect'],'On connects');
 assert.strictEqual(el('app-state').hidden,true);assert.strictEqual(sw.checked,true);
 state='not_on';await context.appStateRead();
 assert.strictEqual(el('app-state-line').textContent,'Example is not turned on yet');assert.strictEqual(offs.at(-1),'not_on');
 assert.strictEqual(el('app-state-button').hidden,true,'Off is the switch alone');
 state='restart';await context.appStateRead();
 assert.strictEqual(el('app-state-line').textContent,'Restart Example to finish connecting.');assert.strictEqual(sw.checked,true);assert.strictEqual(el('app-state-button').hidden,true);
 state='failed';await context.appStateRead();
 assert.strictEqual(el('app-state-line').textContent,'Couldn\'t connect Example');assert.strictEqual(el('app-state-caption').textContent,'Windows blocked it. Allow it in Windows Security.');assert.strictEqual(el('app-state-button').textContent,'Try again');
 await el('app-state-button').onclick();await settle();
 assert.strictEqual(posts.at(-1),'/app/example/connect','Try again connects');assert.strictEqual(sw.checked,true);
 state='off';reply={outcome:'unavailable',message:'Example isn\'t installed.'};await context.appStateRead();sw.checked=true;await sw.onchange();await settle();
 assert.deepStrictEqual(said.at(-1),['error','Example isn\'t installed.'],'a refused On says why');assert.strictEqual(sw.checked,false);
 // While the runtime connects the app, one request waits for the end, and the
 // page then shows what came of it without being opened again.
 state='connecting';await context.appStateRead();await context.appStateRead();
 assert.strictEqual(el('app-state-line').textContent,'Connecting…');assert.strictEqual(settle1.length,1,'one request waits');
 state='failed';settle1.shift().done();await settle();
 assert.strictEqual(el('app-state-line').textContent,'Couldn\'t connect Example');
 state='connecting';await context.appStateRead();state='connected';settle1.shift().done();await settle();
 assert.strictEqual(el('app-state').hidden,true,'a connected app shows no box');
 state='connecting';await context.appStateRead();settle1.shift().fail(Error('the runtime ended'));await settle();
 assert.strictEqual(settle1.length,0,'a lost request is not sent again by itself');
 // The request that waited is the last one, whatever its answer says.
 await context.appStateRead();settle1.shift().done();await settle();
 assert.strictEqual(settle1.length,0,'no request follows the answer');
 state='connected';await context.appStateRead();assert.strictEqual(el('app-state').hidden,true);
 // The Apps list's button sends the same confirmed request.
 const part=()=>({dataset:{},classList:{add(){}},setAttribute(){},addEventListener(type,f){(this.listeners=this.listeners||{})[type]=f},append(...c){this.children=(this.children||[]).concat(c)}});
 context.document={createElement:part};context.key='k';context.location={};context.appsReadRows=()=>{};context.oaPlain=line=>({line});
 const list=fs.readFileSync(__dirname+'/service_page.go','utf8'),from=list.indexOf('let appsOpening=');
 vm.runInContext(list.slice(from,list.indexOf('async function appsReadRows(',from)),context);
 reply={outcome:'applied'};const before=posts.length,row=context.appsRowsRow({application:'example',title:'Example',...lines.off});
 const [,control,status]=row.children;await control.children[0].onclick();
 assert.deepStrictEqual(posts.slice(before),['/app/example/connect']);assert.strictEqual(status.dataset.state,'idle');
 // A second click on a row whose page is on its way lets that page arrive;
 // another row, a button and a click after the page failed to come still act.
 let now=1000;context.Date={now:()=>now};
 const click=(row,extra)=>{const e={target:{closest:()=>null},stopped:false,preventDefault(){},stopImmediatePropagation(){this.stopped=true},...extra};row.listeners.click(e);return !e.stopped};
 const other=context.appsRowsRow({application:'other',title:'Other',page:true,line:'Connected'});
 const open=context.appsRowsRow({application:'example',title:'Example',page:true,line:'Connected'});
 assert.strictEqual(click(open),true);now+=1500;assert.strictEqual(click(open),false,'the first click goes on');
 assert.strictEqual(click(open,{target:{closest:s=>s==='button'?{}:null}}),true,'a button in the row acts');
 assert.strictEqual(click(other),true);assert.strictEqual(click(open),true,'the last row pressed opens');
 now+=10001;assert.strictEqual(click(open),true,'a page that did not come can be asked for again');
 console.log('PASS: the app page shows its state with one switch and a box only when there is something to say');
})().catch(e=>{console.error(e);process.exit(1)});
