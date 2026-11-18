// Runs Panel page scripts against a real Panel handler and prints what the
// named elements show. Usage: node panel_real_answer_test.js <cases.json>
// cases.json: {base, cases:[{name, fragment, run, ids}]}. Each case loads the
// shell's plainScript, the record script and the page fragment's scripts,
// then awaits run (an expression in the page's scope) and prints one line:
// "case <name> <JSON of id: shown text>".
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'), path=require('path'), nodeVM=require('vm');
const {prepare}=require('./panel_record_test_helper.js');
const input=JSON.parse(fs.readFileSync(process.argv[2],'utf8'));
const shell=fs.readFileSync(path.join(__dirname,'panel_shell.go'),'utf8');
const marker='const plainScript = `', at=shell.indexOf(marker)+marker.length;
const plain=shell.slice(at,shell.indexOf('`',at)).split('<script>')[1].split('</script>')[0];
process.on('unhandledRejection',()=>{});
function fakeNode(){const attrs={};const n={tagName:'DIV',id:'',value:'',textContent:'',innerHTML:'',className:'',title:'',checked:false,disabled:false,hidden:false,open:false,children:[],options:[],dataset:{},style:{},classList:{add(){},remove(){},toggle(){},contains(){return false}},setAttribute(k,v){attrs[k]=String(v)},getAttribute(k){return attrs[k]},removeAttribute(k){delete attrs[k]},hasAttribute(k){return k in attrs},addEventListener(){},removeEventListener(){},append(...v){n.children.push(...v.map(x=>typeof x==='string'?Object.assign(fakeNode(),{textContent:x}):x))},prepend(...v){n.children.unshift(...v)},appendChild(v){n.children.push(v);return v},insertBefore(v){n.children.unshift(v);return v},replaceChildren(...v){n.children=[];n.append(...v)},removeChild(v){n.children=n.children.filter(x=>x!==v);return v},remove(){},replaceWith(){},querySelector(){return null},querySelectorAll(){return []},closest(){return null},contains(){return false},focus(){},blur(){},click(){},scrollIntoView(){},showModal(){},close(){},reset(){},select(){}};return n}
function shown(n,seen=new Set()){if(!n||seen.has(n))return '';seen.add(n);const own=typeof n.textContent==='string'?n.textContent:'';const kids=(n.children||[]).map(c=>shown(c,seen)).filter(Boolean);return [own,...kids].filter(Boolean).join(' | ')}
async function runCase(c){
 const dom={};
 const document={getElementById(id){return dom[id]??(dom[id]=Object.assign(fakeNode(),{id}))},createElement(tag){return Object.assign(fakeNode(),{tagName:String(tag).toUpperCase()})},createElementNS(){return fakeNode()},createTextNode(t){return Object.assign(fakeNode(),{textContent:String(t)})},createDocumentFragment(){return fakeNode()},querySelector(){return null},querySelectorAll(){return []},addEventListener(){},removeEventListener(){},body:fakeNode(),documentElement:fakeNode(),head:fakeNode(),visibilityState:'visible',hidden:false,readyState:'complete',title:''};
 const realFetch=(url,options)=>fetch(input.base+url,options);
 const waiting=url=>/wait_ms=[1-9]|follow=1/.test(url);
 const context={console:{log(){},error(){},warn(){},info(){},debug(){}},setTimeout,clearTimeout,setInterval:()=>0,clearInterval(){},queueMicrotask,
  document,location:{search:'?k='+input.key,pathname:'/',href:input.base+'/',origin:input.base,reload(){}},navigator:{platform:'Windows',userAgent:'oa-test'},history:{pushState(){},replaceState(){}},
  localStorage:{getItem(){return null},setItem(){},removeItem(){}},sessionStorage:{getItem(){return null},setItem(){},removeItem(){}},
  fetch:(url,options)=>waiting(String(url))?new Promise(()=>{}):realFetch(String(url),options),URL,URLSearchParams,TextEncoder,TextDecoder,AbortController,
  requestAnimationFrame:f=>setTimeout(()=>f(0),0),cancelAnimationFrame(){},getComputedStyle:()=>({}),matchMedia:()=>({matches:false,addEventListener(){}}),
  addEventListener(){},removeEventListener(){},dispatchEvent(){},CustomEvent:class{},Event:class{},ResizeObserver:class{observe(){}},MutationObserver:class{observe(){}disconnect(){}},
  oaReportPanelFailure(){},alert(){},confirm:()=>false,performance:{now:()=>Date.now()},innerWidth:1280,innerHeight:800,
 };
 context.window=context;
 nodeVM.createContext(context);
 nodeVM.runInContext(plain,context,{filename:'plainScript'});
 prepare(context);
 for(const m of c.fragment.matchAll(/<script>([\s\S]*?)<\/script>/g))nodeVM.runInContext(m[1],context,{filename:c.name+'.js'});
 await new Promise(r=>setTimeout(r,50));
 try{await nodeVM.runInContext(c.run,context,{filename:c.name+'-run.js'})}catch(_){}
 await new Promise(r=>setTimeout(r,50));
 const out={};for(const id of c.ids)out[id]=shown(dom[id]);
 console.log('case '+c.name+' '+JSON.stringify(out));
}
(async()=>{for(const c of input.cases)await runCase(c);process.exit(0)})().catch(e=>{console.error(e);process.exit(1)});
