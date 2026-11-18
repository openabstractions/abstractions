package main

import (
	"strings"
)

// serviceCommonScript is shared by the Status page and the six pages split
// out of it (task 2026-09-23, requirement 1: each of Work, Questions and
// rights, Settings, Logging, Identity and Explore gets its own page instead
// of scrolling one long Status page). Every one of those pages already used
// this same handful of DOM and fetch helpers inline; this is that text once,
// prefixed onto each page's own script tag, so it still reads as one
// self-contained script block, the shape monitor/*_page_test.js expects.
const serviceCommonScript = `const key=new URLSearchParams(location.search).get('k');
const el=id=>document.getElementById(id);function show(id,x){el(id).textContent=typeof x==='string'?x:JSON.stringify(x,null,2)}
function fail(id,e){ if (typeof oaShowError === 'function') oaShowError(id, e.message || String(e)); else show(id, e.message || String(e)) }
function para(parent,text,cls,title){const p=document.createElement('p');p.textContent=text;if(cls)p.className=cls;if(title)p.title=title;parent.append(p);return p}
// statusPara writes one finding as an .oa-status line with data-state (ok,
// error, idle) instead of a page-local class (SPEC §6).
function statusPara(parent,text,state,title){const p=para(parent,text,'',title);p.className='oa-status';if(p.setAttribute)p.setAttribute('data-state',state);else p.dataset=Object.assign(p.dataset||{},{state});return p}
function heading(parent,text){const h=document.createElement('h3');h.textContent=text;parent.append(h)}
function emptyState(parent,title,text){const box=document.createElement('div');box.className='oa-empty';heading(box,title);para(box,text);parent.append(box)}
function shortName(path){return oaShortName(path)}
function capitalize(s){return s?s.charAt(0).toUpperCase()+s.slice(1):s}
`

// servicePage is the Apps page (research/panel-redesign/SPEC.md §4, S2):
// one caption, a health banner shown only while one of the runtime's
// services or a list read fails (a stopped runtime is the shell's banner,
// runtimeScript), this account's apps with the state the runtime gives each
// (/apps/rows), the apps the person removed, and Add more. Saved permissions live on
// Permissions and on each app page; background services are on the Services page.
// The banner's row
// sits in a plain wrapper, so hidden wins over the row's grid display.
var servicePage = pageOwnsReady(oaPageHead("status", "Apps", "Apps that use OpenAbstractions.")) +
	`<div id="apps-health" hidden><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="apps-health-label"></span><span class="oa-row-caption" id="apps-health-caption" hidden></span></div>` +
	`<div class="oa-row-control"><button id="apps-health-retry">Try again</button></div>` +
	`<p class="oa-status" id="apps-health-status" role="status" aria-live="polite" data-state="idle"></p></div></div>` +
	oaGroup("service-check", "Your apps", "", `<div id="apps-none" hidden><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label">No apps use OpenAbstractions yet</span></div><div class="oa-row-control"><a id="apps-catalog" href="/catalog">Open Catalog</a></div></div></div>`, runtimeEcho(oaStatus("apps-status")), `<div id="apps-desktop-reconnect" hidden><div class="oa-row"><div class="oa-row-text"><span id="apps-desktop-reconnect-title" class="oa-row-label"></span></div><div class="oa-row-control"><button id="apps-desktop-reconnect-button" type="button" data-status="apps-desktop-reconnect-status">Reconnect</button></div></div></div>`, oaStatusLine("apps-desktop-reconnect-status", false), `<div id="apps-yours" hidden></div><div id="apps-removed"></div>`, oaStatusLine("apps-pending-status", false)) +
	`<script>` + serviceCommonScript + appTileScript + appsRowScript + appsPageScript + `</script>`

// pageOwnsReady marks a page head as the page's own readiness owner
// (data-ready-owner="page"): its script calls oaReady once its first reads
// finish, so the screenshot tool waits for that and not for load.
func pageOwnsReady(head string) string {
	return strings.Replace(head, `<header class="oa-pagehead"`, `<header class="oa-pagehead" data-ready-owner="page"`, 1)
}

// appsRowScript draws one row of /apps/rows as the runtime words it, for
// Apps and Catalog. A pressed button reads the page's rows again through
// the page's appsReadRows.
const appsRowScript = `
// appsOpenOnce lets the page a pressed row opens arrive: another click on the
// same row would begin that page again from the start.
let appsOpening={href:'',until:0};
if(typeof addEventListener==='function')addEventListener('pageshow',()=>{appsOpening={href:'',until:0}});
function appsOpenOnce(e,href){
 if(e.target&&e.target.closest&&e.target.closest('button')||e.button||e.ctrlKey||e.shiftKey||e.metaKey||e.altKey)return;
 if(appsOpening.href===href&&Date.now()<appsOpening.until){e.preventDefault();e.stopImmediatePropagation();return}
 appsOpening={href,until:Date.now()+10000};
}
function appsRowsRow(r){
 const row=document.createElement('div');row.className='oa-row';
 const text=document.createElement(r.page?'a':'div');text.className='oa-row-text';
 if(r.page)text.href='/app/'+encodeURIComponent(r.application)+'?k='+encodeURIComponent(key||'');
 const label=document.createElement('span');label.className='oa-row-label';label.textContent=r.title;
 const line=document.createElement('span');line.className='oa-row-caption';line.textContent=r.line;if(r.tone)line.dataset.tone=r.tone;
 text.append(label,line);
 if(r.note){const note=document.createElement('span');note.className='oa-row-caption';note.textContent=r.note;text.append(note)}
 const control=document.createElement('div');control.className='oa-row-control';
 const status=document.createElement('p');status.className='oa-status';status.setAttribute('role','status');status.setAttribute('aria-live','polite');status.setAttribute('data-state','idle');
 if(r.button&&r.act==='get'&&r.href){const b=document.createElement('button');b.type='button';b.textContent=r.button;b.setAttribute('aria-label',r.button+' '+r.title);b.onclick=()=>window.open(r.href,'_blank','noopener');control.append(b)}

 else if(r.button){const b=document.createElement('button');b.type='button';b.textContent=r.button;b.setAttribute('aria-label',r.button+' '+r.title);
  b.onclick=async()=>{b.disabled=true;status.dataset.state='loading';status.textContent=r.act==='turn_on'?'Connecting':'Trying again';
   try{const x=r.act==='update'?await call('/apps/integration-update',{}):await call('/app/'+encodeURIComponent(r.application)+'/connect',{confirm:true});if(x&&x.outcome==='conflict'&&r.page){location.href=text.href;return}const said=x&&(x.later||!['applied','unchanged','waiting'].includes(x.outcome));status.dataset.state=said&&!x.later?'error':'idle';status.textContent=x&&x.outcome==='waiting'?'Updates when you close '+r.title+'.':said&&x.message||''}catch(e){status.dataset.state='error';status.textContent=oaPlain(e&&e.message||String(e)).line}
   b.disabled=false;appsReadRows()};control.append(b)}
 if(r.page){const c=document.createElement('a');c.className='oa-row-chevron';c.href=text.href;c.setAttribute('aria-hidden','true');c.tabIndex=-1;control.append(c);row.classList.add('oa-row-nav');row.addEventListener('click',e=>appsOpenOnce(e,text.href),true);row.onclick=e=>{const t=e.target;if(t&&t.closest&&t.closest('button,a'))return;location.href=text.href}}
 if(r.page&&typeof oaAppTile==='function'){row.classList.add('app-row-tiled');row.append(oaAppTile(r.application,r.title))}
 row.append(text,control,status);return row}
`

// appsPageScript draws Your apps from /apps/rows, and checks the runtime
// (/runtime) on arrival, every half minute while the page is visible, and on
// Try again.
const appsPageScript = `
// While a row says Connecting, one request waits for its end; its answer has
// no such row.
let appsConnecting=false;
async function appsReadRows(settled){
 let v;try{v=await call('/apps/rows'+(settled?'?settled=':''))}catch(e){if(settled)appsConnecting=false;return}
 if(settled)appsConnecting=false;
 if(!settled&&!appsConnecting&&(v.yours||[]).some(r=>/^Connecting/.test(r.line))){appsConnecting=true;appsReadRows(true)}
 const yours=el('apps-yours');yours.hidden=false;
 yours.replaceChildren(...(v.yours||[]).map(appsRowsRow));oaSetStatus('apps-status','idle','');renderAppsHealth();
 el('apps-none').hidden=(v.yours||[]).length>0;
}
const catalogLink=el('apps-catalog');if(catalogLink)catalogLink.href='/catalog?k='+encodeURIComponent(key||'');
const appsState={runtime:''};var appsRun=null;let appsRecovered=false;
async function appsRemovedRead(signal){
 try{const v=await call('/apps/removed',undefined,signal);appsRemoved.entries=v.entries||[];appsRemoved.damaged=!!v.damaged;renderAppsRemoved()}catch(e){}
}
// Apps the person removed stay out until Connect here. Damaged removal
// records show one line with Clear.
const appsRemoved={entries:[],damaged:false};
function appsRemovedRow(label,caption,button,action){
 const row=document.createElement('div');row.className='oa-row';
 const text=document.createElement('div');text.className='oa-row-text';
 const l=document.createElement('span');l.className='oa-row-label';l.textContent=label;
 const c=document.createElement('span');c.className='oa-row-caption';c.textContent=caption;text.append(l,c);
 const control=document.createElement('div');control.className='oa-row-control';
 const b=document.createElement('button');b.textContent=button;control.append(b);
 row.append(text,control);
 b.onclick=async()=>{b.disabled=true;try{const v=await action();oaSetStatus('apps-pending-status','ok',v.message)}catch(err){oaSetStatus('apps-pending-status','error',oaPlain(err&&err.message||String(err)).line)}await appsRemovedRead();b.disabled=false};
 return row;
}
function renderAppsRemoved(){
 const out=el('apps-removed');if(!out)return;out.replaceChildren();
 const rows=[];
 if(appsRemoved.damaged)rows.push(appsRemovedRow('Removed apps','The list of removed apps could not be read.','Clear',()=>call('/apps/removed/clear',{})));
 for(const e of appsRemoved.entries.filter(e=>e&&e.name))rows.push(appsRemovedRow(e.title||e.name,'You removed it.','Connect',()=>call('/apps/removed/connect',{name:e.name,revision:e.revision})));
 if(!rows.length)return;
 const h=document.createElement('h3');h.textContent='Removed';out.append(h,...rows);
}
// The banner names the first failure: a service the runtime resolves, or
// the registry read. It stays hidden while everything works.
// appsHealthText writes a sentence as the banner's label, its first
// sentence without the period, and the rest as its caption ("OpenAbstractions
// is not running" / "Open OpenAbstractions from the Start menu, then check
// again"; architect ruling
// 2026-11-09, second block).
function appsHealthText(sentence){const at=sentence.indexOf('. '),label=at>0?sentence.slice(0,at):sentence.replace(/[.]$/,''),caption=at>0?sentence.slice(at+2).replace(/[.]$/,''):'';el('apps-health-label').textContent=label;el('apps-health-caption').textContent=caption;el('apps-health-caption').hidden=!caption}
function renderAppsHealth(){
 const problem=appsState.runtime,banner=el('apps-health');
 // A stopped runtime is the shell's banner (runtimeScript); every list
 // failing with it is that same news.
 if(typeof oaRuntimeIsDown==='function'&&oaRuntimeIsDown()){banner.hidden=true;return}
 if(problem){banner.hidden=false;appsHealthText(problem);appsRecovered=false;return}
 if(appsRecovered){appsHealthText('OpenAbstractions works again.');return}
 banner.hidden=true;
}
const appsServiceProblem={unavailable:1,incompatible:1};
async function appsCheckRuntime(){
 try{const v=await call('/runtime');
  // Not running is the shell's banner (runtimeScript), as on every page.
  if(typeof oaRuntimeMark==='function')oaRuntimeMark(!!v.error);
  if(v.error)appsState.runtime='';
  else{const failing=(v.capabilities||[]).find(c=>appsServiceProblem[c.status]);appsState.runtime=failing?oaPlain('service resolution: '+failing.status+': '+failing.contract).line:''}
 }catch(e){appsState.runtime='OpenAbstractions is not reachable. '+oaStartAgain()+'.'}
 renderAppsHealth();
}
function appsPause(signal,ms){return new Promise(resolve=>{if(signal&&signal.aborted){resolve();return}const done=()=>{clearTimeout(timer);if(signal)signal.removeEventListener('abort',done);resolve()},timer=setTimeout(done,ms);if(signal)signal.addEventListener('abort',done,{once:true})})}
appsRun=typeof AbortController==='undefined'?null:new AbortController();
var appsHealthReady=appsCheckRuntime();
// The screenshot tool waits for data-ready once the first reads finished.
var appsArrived=Promise.all([appsHealthReady,appsReadRows(),appsRemovedRead(appsRun&&appsRun.signal)]).then(()=>{if(typeof oaReady==='function')oaReady()});
// appsReread checks the runtime and reads again each list that failed: Check
// again, and the shell's call once the runtime answers again.
async function appsReread(){
 await appsCheckRuntime();
}
if(typeof oaOnRuntimeBack==='function')oaOnRuntimeBack(appsReread);
el('apps-health-retry').onclick=async()=>{
 const before=appsState.runtime;
 await appsReread();
 const after=appsState.runtime;
 if(before&&!after){appsRecovered=true;el('apps-health').hidden=false;renderAppsHealth()}
 oaSetStatus('apps-health-status',after?'error':'ok',after?'Checked '+oaLocalTime(new Date())+'; the problem remains.':'Checked '+oaLocalTime(new Date())+'; everything works.');
};
if(typeof window.addEventListener==='function')window.addEventListener('pagehide',()=>{if(appsRun)appsRun.abort()});
if(typeof document.addEventListener==='function'){
 const tick=()=>setTimeout(async()=>{if(document.visibilityState!=='hidden')await appsCheckRuntime();tick()},30000);tick();
 document.addEventListener('visibilitychange',()=>{if(document.visibilityState!=='hidden')appsCheckRuntime()});
}
`

// runtimeSupportScript is the existing runtime diagnostic, presented from
// Settings when requested. It uses the existing guarded /runtime handler.
const runtimeSupportScript = `
function runtimeSentence(v){if(v.explicit)return 'Connected to the OpenAbstractions this Panel was started for.';if(v.bootstrap!=='unknown')return 'Connected to the installed OpenAbstractions.';return 'This Panel is a development build; no installed OpenAbstractions was found next to it.'}
const capabilityPlainStatus={unavailable:1,forbidden:1,incompatible:1,invalid_request:1};
function capabilityLine(c){if(!capabilityPlainStatus[c.status])return c.name+': '+c.label;return c.name+': '+oaPlain('service resolution: '+c.status+': '+c.contract).line}
function renderRuntime(v){const out=el('runtime');out.replaceChildren();para(out,v.error?'OpenAbstractions is not reachable. Try again or restart OpenAbstractions.':'Connected to OpenAbstractions. Review an app’s pending request on Permissions if it needs access.');const details=oaTechnical(document.createElement('details'));const summary=document.createElement('summary');summary.textContent='Technical details';details.append(summary);para(details,runtimeSentence(v));if(v.detail&&!v.explicit)para(details,v.detail);for(const c of v.capabilities||[])statusPara(details,capabilityLine(c),c.status==='forbidden'?'error':'idle');const pre=document.createElement('pre');pre.textContent=JSON.stringify(v,null,2);details.append(pre);out.append(details)}
// Check the service used to write nothing a second click could tell apart
// from the first: renderRuntime always rebuilds the same content from the
// same reply, with no line saying a check had actually just run (task
// 2026-09-23, thirteenth first-time visitor, finding 1). One line beside
// the button now names when this click's own answer came back.
// runtimeSupportStart binds Check the service once its row is on the page
// (Settings renders it only when Show developer tools is on).
function runtimeSupportStart(){el('status').onclick=async()=>{try{const v=await call('/runtime');renderRuntime(v);el('check-status').textContent='Checked '+oaLocalTime(new Date())+'.'}catch(e){el('runtime').replaceChildren();fail('check-status',e)}};}
`
