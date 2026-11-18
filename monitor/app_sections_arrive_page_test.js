// Run with node monitor/app_sections_arrive_page_test.js. An app's page opens
// without the sections its helper answers (app_sections.go). The page asks for
// them once it stands, puts them in their place and starts them. A read that
// fails is made again, and a page the person left asks no more. No browser starts.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('vm'),assert=require('assert');
function constant(file,name){const s=fs.readFileSync(__dirname+'/'+file,'utf8'),m='const '+name+' = `',i=s.indexOf(m)+m.length;assert(i>=m.length,name);return s.slice(i,s.indexOf('`',i))}
const settle=()=>new Promise(r=>setImmediate(r));
function page(answers){
 const asked=[],waits=[],started=[];
 const place={isConnected:true,dataset:{oaApp:'example'},put:null,replaceWith(content){this.put=content;this.isConnected=false}};
 const context={Promise,Math,URLSearchParams,
  setTimeout:(resume,ms)=>{waits.push({resume,ms})},
  call:async path=>{asked.push(path);const a=answers.shift();if(a instanceof Error)throw a;return a},
  document:{visibilityState:'visible',addEventListener(){},querySelectorAll:()=>[],querySelector:q=>q==='[data-oa-sections-place]'?place:null,
   createElement:()=>({set innerHTML(html){this.content={html,children:html?[{matches:()=>true,hasAttribute:()=>false,querySelectorAll:()=>{started.push(html);return []}}]:[]}}})}};
 vm.createContext(context);vm.runInContext(constant('app_sections.go','appSectionsScript'),context);
 return {asked,waits,started,place};
}
(async()=>{
 let p=page([Error('the helper is busy'),{html:'<section>Queue</section>'}]);await settle();
 assert.deepStrictEqual(p.asked,['/app/example/sections']);
 assert.strictEqual(p.place.put,null,'a failed read keeps the place');
 assert.strictEqual(p.waits.length,1);assert.strictEqual(p.waits[0].ms,2000);
 p.waits.shift().resume();await settle();
 assert.strictEqual(p.asked.length,2,'the failed read is made again');
 assert.strictEqual(p.place.put.html,'<section>Queue</section>','the sections stand in their place');
 assert.deepStrictEqual(p.started,['<section>Queue</section>'],'each section starts once');
 assert.strictEqual(p.waits.length,0,'nothing more is asked');
 p=page([{html:''}]);await settle();
 assert.strictEqual(p.place.isConnected,false,'an app without sections leaves no empty place');assert.strictEqual(p.waits.length,0);
 p=page([Error('the helper is busy')]);await settle();p.place.isConnected=false;p.waits.shift().resume();await settle();
 assert.strictEqual(p.asked.length,1,'a page the person left asks no more');
 console.log('PASS: the sections arrive after the page and a failed read is made again');
})().catch(e=>{console.error(e);process.exit(1)});
