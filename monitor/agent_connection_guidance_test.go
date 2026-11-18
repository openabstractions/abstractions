package main

import ()

const agentGuidanceFixture = `
const fs=require('node:fs'),vm=require('node:vm'),assert=require('node:assert/strict');
const input=JSON.parse(fs.readFileSync(0,'utf8')),nodes=new Map(),pending=[];
function element(kind){return {kind,textContent:'',disabled:false,hidden:false,checked:false,children:[],replaceChildren(){this.children=[]},append(...items){this.children.push(...items)},querySelectorAll(){return []}}}
for(const match of input.markup.matchAll(/\bid="([^"]+)"/g))nodes.set(match[1],element());
const el=id=>{assert(nodes.has(id),'missing '+id);return nodes.get(id)};
const context=vm.createContext({el,AbortController,JSON,document:{createElement:element},para(){},call(path,body,signal){return new Promise((resolve,reject)=>pending.push({path,body,signal,resolve,reject}))},addEventListener(){},fetch:()=>Promise.resolve({}),key:'fixture',oaReady(){},fail(id,error){el(id).textContent=String(error)}});
const tick=()=>new Promise(resolve=>setImmediate(resolve));
(async()=>{
 vm.runInContext(input.script,context);
 const sentence="Codex isn't installed on this computer. Install Codex, then select Check again.";
 pending[0].resolve({supported:true,outcome:'unavailable',available:false,reason:'installed_gateway',guidance:sentence});await tick();
 assert.equal(el('agent-status').textContent,'Needs attention');
 assert.equal(el('agent-guidance').textContent,sentence);
 assert(!el('agent-guidance').textContent.includes('installed_gateway'));
 assert.equal(el('agent-primary').hidden,true,'Connect is hidden while setup cannot run');
 assert.equal(el('agent-refresh').hidden,false);
 assert.equal(el('agent-receiving').hidden,true);
 // Check again rereads the state.
 const again=el('agent-refresh').onclick();assert.equal(pending[1].path,'/connections/codex/state');
 pending[1].resolve({supported:true,outcome:'page',available:true,owned:false,registration:'absent'});await again;
 assert.equal(el('agent-status').textContent,'Not connected');assert.equal(el('agent-primary').hidden,false);assert.equal(el('agent-primary').disabled,false);
})().catch(error=>{console.error(error);process.exit(1)});
`
