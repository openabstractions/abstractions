package main

// registryPage is the Panel's Providers page: the model servers the runtime
// reaches with their spend, the inference gateway and its gateway keys (all
// three moved here from Models by the Panel pages audit,
// research/adopter-boundary/AUDIT-2026-10-06.md, with their script in
// serversScript), the
// providers registered in abstraction.facade/registry@1 with their readiness
// and described services, and the model servers remote runtimes report. Its
// words follow research/vocabulary/DECISION.md: Providers and Registered
// providers (D41, D42), model server (D11), modality (D82) and the three
// role phrases of D10; the wire role values provider, host and remote stay.
// The model inventory it once showed is the Models page's On this PC
// (decisions/P-J1a.md, Models page, 2026-11-01): one place for models.
// It renders every value as text and calls the panel's loopback endpoints for
// readings and public IPC edits.
//
// Its shape follows the Panel redesign (research/panel-redesign/SPEC.md §4,
// slice S8): one caption, "Where models run."; server lists use shared
// settings rows; every form is a set of choosers. A server is picked from the
// kinds and addresses the runtime already knows (the servers registered so
// far and the model servers providers declared), a hosted API from the two
// wire formats, and a typed name or address appears only behind "Other…".
// The managed-provider form left the page: providers register themselves
// through the Facade (VISION 2026-10-06), and its typed executable path and
// contract lists had no chooser to offer. /registry/providers still accepts
// both edits; the page uses withdraw.
// oaEmptyHidden is a list's empty sentence, hidden until the list is empty;
// the page's script shows it, so the section's status line keeps the last
// sentence a click wrote.
func oaEmptyHidden(id, sentence string) string {
	return `<p class="oa-empty" id="` + id + `" hidden>` + sentence + `</p>`
}

var registryPage = oaPageHead("registry", "Services", "Model servers and background services.") + `<div data-ready-owner="page" hidden></div>` +
	`<section id="hosts-section" data-runtime-echo class="oa-group"><h2>Model servers</h2>` + oaStatus("hosts-status") +
	`<div id="hosts"></div>` + oaEmptyHidden("hosts-empty", "No model servers registered.") +
	oaExpander("Add a model server", `<form id="host-add">`+
		oaRow("API", "", `<select id="host-wire" aria-label="API"><option value="">Local server</option><option value="openai-compatible">Hosted, OpenAI-compatible</option><option value="anthropic-messages">Hosted, Anthropic Messages</option></select>`, "")+
		oaRow("Server", "", `<select id="host-name-select" aria-label="Server"></select><input id="host-name" aria-label="Server name" data-oa-other hidden>`, "")+
		oaRow("Address", "", `<select id="host-base-select" aria-label="Address"></select><input id="host-base" aria-label="Address" data-oa-other hidden>`, "")+
		oaRow("Modalities", "", `<span id="host-profiles"></span>`, "host-profiles-status")+
		oaRow("Key", "", `<select id="host-credential" aria-label="Key"><option value="">None</option></select>`, "")+
		oaRow("Tokens per day", "", `<select id="host-tokens" aria-label="Tokens per day"><option value="0">No limit</option><option value="100000">100,000</option><option value="1000000">1,000,000</option><option value="10000000">10,000,000</option></select>`, "")+
		oaRow("Spend per day", "", `<select id="host-micros" aria-label="Spend per day"><option value="0">No limit</option><option value="1">1.00</option><option value="5">5.00</option><option value="20">20.00</option></select>`, "")+
		oaRow("Add this server", "", `<button id="host-add-button" type="submit" class="oa-primary" data-status="host-add-status">Add model server</button>`, "host-add-status")+
		`</form>`) + `</section>
<section id="gateway" data-runtime-echo class="oa-group"><h2>Inference gateway</h2><p class="oa-caption">A local address for apps that speak the OpenAI or Anthropic API.</p><form id="gateway-set">` +
	oaRow("Address", "", `<select id="gateway-address" aria-label="Address"></select><input id="gateway-address-other" aria-label="Other address" data-oa-other hidden>`, "") +
	oaRow("Gateway", "", `<input type="checkbox" class="switch" id="gateway-switch" aria-label="Gateway">`, "gateway-status") +
	`</form>` +
	// The base URL an OpenAI client takes, shown while the gateway listens.
	`<div id="gateway-url-row" hidden>` + oaRow("Address for apps", "An app takes this as its base URL and any text as its API key.", `<code id="gateway-url"></code><button id="gateway-url-copy" type="button">Copy</button>`, "gateway-url-status") + `</div>` +
	// The standard port (inference ruling 39): the switch is offered while
	// nothing else listens on port 11434 or OA holds it, and browser
	// extensions are added one exact origin at a time.
	`<div id="standard-port-row" hidden>` + oaRow(standardPortSwitchLabel, "", `<input type="checkbox" class="switch" id="standard-port-switch" aria-label="`+standardPortSwitchLabel+`">`, "standard-port-status") + `</div>` +
	oaRow("Browser extensions", "Extensions you add may use your models through Ollama's API.", `<button id="extension-origin-open" type="button">Add extension</button>`, "extension-origins-status") +
	`<div id="extension-origins-row" hidden><div class="oa-table"><table><thead><tr><th>Browser extension</th><th></th></tr></thead><tbody id="extension-origins"></tbody></table></div></div>` +
	`<form id="extension-origin-add" hidden>` +
	oaRow("Extension address", "From the browser's extensions page: chrome-extension:// or moz-extension:// and its ID.", `<input id="extension-origin" aria-label="Extension address" spellcheck="false" autocomplete="off" hidden>`, "") +
	oaRow("Add", "", `<button id="extension-origin-add-button" type="submit" data-status="extension-origins-status">Add extension</button>`, "") +
	`</form></section>
<section id="keys-section" data-runtime-echo class="oa-group"><h2>App keys</h2><p class="oa-caption">Give an app a key to use your models.</p>` + oaStatus("keys-status") +
	`<div class="oa-table"><table><thead><tr><th>Program</th><th>State</th><th>Credential</th><th>Issued</th><th>Issued by</th><th></th></tr></thead><tbody id="keys"></tbody></table></div>` + oaEmptyHidden("keys-empty", "No keys issued.") +
	oaExpander("Issue a key", `<form id="key-issue">`+
		oaRow("Program", "", `<select id="key-program-select" aria-label="Program"></select><input id="key-program" aria-label="Program" data-oa-other hidden>`, "")+
		oaRow("Key", "", `<select id="key-credential" aria-label="Key"><option value="">None</option></select>`, "")+
		oaRow("Issue", "", `<button id="key-issue-button" type="submit" data-status="keys-status">Issue key</button>`, "")+
		`</form>`) + `<div id="key-shown-row" hidden>` + oaRow("New key, shown once", "Give it to that app as its API key, with the gateway as its base URL.", `<code id="key-shown" data-oa-secret></code><button id="key-copy" type="button">Copy</button>`, "key-copy-status") + `</div></section>
<section id="providers-section" data-runtime-echo class="oa-group"><h2>Services</h2><p class="oa-caption">Programs that provide services on this PC.</p>` + oaStatus("registry-status") + oaStatusLine("providers-status", false) + oaStatusLine("provider-edit-status", false) + `<div id="providers"></div></section>
<section id="remote-section" data-runtime-echo class="oa-group"><h2>Other PCs' providers</h2><p class="oa-caption">Model servers other trusted PCs share.</p>` + oaStatusLine("remote-status", false) +
	`<div id="remote"></div></section>
<script>
const key=new URLSearchParams(location.search).get('k');
const el=id=>document.getElementById(id);function show(id,x){oaSetStatus(id,"ok",x)}
// listRow is one Settings-style row: a label, one caption line and an
// optional control. A raw value behind the plain words sits on the label's
// title, never as page text.
function listRow(label,title,caption,control){const r=document.createElement('div');r.className='oa-row';const t=document.createElement('div');t.className='oa-row-text';const l=document.createElement('span');l.className='oa-row-label';l.textContent=label;if(title)l.title=title;const c=document.createElement('span');c.className='oa-row-caption';c.textContent=caption;t.append(l,c);r.append(t);if(control){const box=document.createElement('div');box.className='oa-row-control';box.append(...[].concat(control));r.append(box)}return r}
function list(x){return (x||[]).join(', ')}
// servicePlain reads a contract ("abstraction.inference/chat@1") as
// its layer and name ("inference chat"); the contract itself stays on the
// row's title, since an id is never visible page text (owner, 2026-10-06).
function servicePlain(c){const m=/^abstraction\.([a-z0-9_-]+)\/([a-z0-9_.-]+)@\d+$/.exec(c);if(!m)return c;const name=m[2].replace(/[._-]+/g,' '),words=m[1]==='inference'||m[1]===m[2]?name:m[1]+' '+name;return words.charAt(0).toUpperCase()+words.slice(1)}
// readinessPlain names a provider's program state before its general readiness.
const readinessWords={ready:'Ready',refused:'Not started',unreachable:'Not reachable',disabled:'Off',starting:'Starting',stopped:'Stopped',pending:'Starting',not_ready:'Not ready'};
function readinessPlain(r,why){
 switch(why){
 case 'operator':if(r==='disabled')return 'Turned off';break;
 case 'registration:disabled':return 'Turned off';
 case 'registration:preparing':return 'Preparing';
 case 'approval:pending':return 'Waiting for your answer';
 case 'program:changed':return 'Needs review';
 case 'program:unverified':return "Couldn't check";
 case 'program:missing':return 'Program not found';
 }
 return readinessWords[r]||(r?'State: '+String(r).replace(/_/g,' '):'Unknown')
}
// provides names what a registration offers: the plain names of its
// contracts, or for a model server its engine kind.
function provides(p){const d=p.Declaration;if(d.Host&&d.Host.Kind)return 'Model server ('+d.Host.Kind+')';const c=d.Contracts||[];if(p.Role==='remote')return 'Remote runtime'+(c.length?': '+c.map(servicePlain).join(', '):'');return c.length?c.map(servicePlain).join(', '):'Nothing declared'}
// providersTable lists each registration as one row: its name, what it
// provides and its state (Panel rules: plain rows like Windows Settings,
// no column of wire words).
function providersTable(decls,revision,titles){
 const wrap=document.createElement('div');
 for(const p of decls){
  const d=p.Declaration,preparing=p.Why==='registration:preparing';
  const state=readinessPlain(p.Readiness,p.Why),off=state==='Turned off'||state==='Off';
  const provider=p.Role==='provider',canTurnOn=provider&&off&&p.Readiness==='disabled'&&
   (p.Why==='operator'||p.Why==='registration:disabled')&&revision&&d.Name;
  let b=null,reason='';
  if(canTurnOn){
   b=document.createElement('button');b.type='button';b.textContent='Turn on';
   b.onclick=()=>editProvider({edit:'turn_on',revision,name:d.Name});
  }else{
   if(off)reason=provider?'The current registration could not be confirmed.':'This page can turn on local engines only.';
   const verb=providerVerb(p);
   if(provider&&!preparing&&(!off||revision&&d.Name&&verb==='Remove')){
    b=document.createElement('button');b.type='button';b.textContent=verb;
    b.onclick=()=>withdrawProvider(d.Name,revision,verb);
   }
   // A provider that is on also turns off: the person's switch that takes
   // back what its Allow gave, beside the Turn on of a turned-off row.
   if(provider&&!preparing&&!off&&revision&&d.Name&&verb==='Remove'){
    const t=document.createElement('button');t.type='button';t.textContent='Turn off';
    t.onclick=()=>withdrawProvider(d.Name,revision,'Turn off','turn_off');
    b=[b,t];
   }
  }
  const title=[d.Name,list(d.Contracts)].filter(Boolean).join(' · ');
  const statusOnly=preparing||provider&&p.Why==='operator'&&!d.Program;
  const caption=(statusOnly?state:provides(p)+' · '+state)+(reason?'. '+reason:'');
  const row=listRow((titles&&titles[d.Name])||d.Name,title,caption,b);
  const detail=oaTechnicalLines([d.Program,p.Why].filter(Boolean));
  if(detail)row.append(detail);
  wrap.append(row);
 }
 return wrap;
}
// providerRefusal is the plain sentence for a provider change the Registry
// refused, by its outcome and reason (owner report R20c, 2026-11-10: "This
// didn't work." with "unknown: name" behind it).
function providerRefusal(outcome,reason){
 if(outcome==='unknown')return 'This engine is no longer registered.';
 if(outcome==='conflict')return reason==='retiring'?'This engine is still stopping. Try again in a moment.':'The engine list changed before this was saved. Try again.';
 if(outcome==='forbidden')return 'OpenAbstractions did not permit this Panel to change providers.';
 if(outcome==='invalid')return 'OpenAbstractions rejected this change.';
 if(outcome==='unavailable'&&reason==='registration_review')return 'This provider needs a registration and your approval before it can be turned on.';
 if(outcome==='unavailable')return 'OpenAbstractions could not change this provider right now. Try again.';
 return 'OpenAbstractions did not confirm the change.';
}
// editProvider writes one plain sentence for every result, and a failure
// always keeps what the Panel received behind Technical details: the
// outcome and reason, or the HTTP status and body, with the provider name.
async function editProvider(payload){show('provider-edit-status','Saving registration…');const what=payload.edit+' '+payload.name;let result;
 try{const r=await fetch('/registry/providers',{method:'POST',headers:{'X-Panel-Key':key,'Content-Type':'application/json'},body:JSON.stringify(payload)});const body=await r.text();if(!r.ok)throw Error('HTTP '+r.status+(body.trim()?': '+body.trim():' with no message')+' ('+what+')');result=JSON.parse(body)}
 catch(e){const text=String(e&&e.message||e||'no response');const p=oaPlain(text);if(oaRuntimeDownText(text))oaShowError('provider-edit-status',text);else showDenial('provider-edit-status',"The registration wasn't changed. "+p.line,text.includes(what)?text:text+' ('+what+')');await read();return}
 const outcome=String(result&&result.Outcome||'');
 if(outcome==='applied')show('provider-edit-status',payload.edit==='turn_on'?'Turned on.':payload.edit==='turn_off'||result.Reason==='disabled'?'Turned off.':'Removed.');
 else showDenial('provider-edit-status',"The registration wasn't changed. "+providerRefusal(outcome,result&&result.Reason),'outcome: '+(outcome||'none')+(result&&result.Reason?'\nreason: '+result.Reason:'')+'\nprovider: '+payload.name+(result&&result.Revision?'\nrevision: '+result.Revision:''));
 await read()}
// providerVerb is the button word for a registration: a product's own
// provider turns off, an app's registration is removed.
function providerVerb(p){return p.DeclaredBy==='installation'||p.DeclaredBy==='product'?'Turn off':'Remove'}
// providerArmed is the provider whose button was selected once. The first
// select writes what a second select does; the second select changes it.
// The name outlives a redraw of the table, which rebuilds its buttons.
// It lapses after five seconds, so a later single select only asks again.
let providerArmed='',providerArmedAt=0;
function withdrawProvider(name,revision,verb,edit){if(providerArmed!==name||Date.now()-providerArmedAt>5000){providerArmed=name;providerArmedAt=Date.now();show('provider-edit-status','Select '+verb+' again to '+(verb==='Turn off'?'stop ':'remove ')+name+'.');return}providerArmed='';editProvider({edit:edit||'withdraw',revision,name})}
// showDenial writes one plain sentence naming which tables a single "Show"
// click could not read, with each table's raw reason kept behind the same
// disclosure oaShowError uses, rather than three separately worded denials
// on three lines (task 2026-09-23, first-time-user walkthrough: "The runtime
// did not permit this Panel to read this." twice, then "router operation not
// permitted", for what was in every case the same one click).
function showDenial(id,line,detail){
 const e=el(id);if(e.replaceChildren)e.replaceChildren();oaStatusState(e,'error');e.textContent=line;
 if(detail){const d=document.createElement('details');d.className='oa-error-details';const s=document.createElement('summary');s.textContent='Technical details';const pre=document.createElement('pre');pre.textContent=detail;d.append(s,pre);e.append(d)}
}
// read used to run only on a "Show hosts, providers and remote runtimes"
// click, so the page opened as headers and no rows at all (task
// 2026-09-23, fifteenth first-time visitor, finding 2: every other list
// on this Panel already reads itself on arrival). It now also runs once,
// unclicked, as soon as the page's own script loads; the button, renamed
// Refresh, still re-runs it.
// A reading equal to the last one changes nothing on the page, so a
// refresh keeps every row, its status sentence and focus in place.
let registryLastView='',registryCursor='',registryPaired=false;
async function registryFetch(query){const r=await fetch('/registry/view'+query,{headers:{'X-Panel-Key':key}});if(!r.ok)throw Error(await r.text());return r.json()}
async function read(){let v;try{v=await registryFetch('')}catch(e){oaShowError('registry-status',e.message);return}registryRender(v)}
// registryRender keeps the reading's Registry cursor for registryFollow.
function registryRender(v){
 registryCursor=v.cursor||'';registryPaired=!!v.paired;
 const sig=JSON.stringify({...v,cursor:''});if(sig===registryLastView)return;registryLastView=sig;if(!v.providers_error&&v.providers&&v.providers.Outcome==='page'){window.registryCurrentProviders=v.providers;if(window.registryHostChoicesChanged)window.registryHostChoicesChanged()}
 for(const t of ['providers','remote'])el(t).replaceChildren();
 const sections=[
  {label:'Providers',statusId:'providers-status',failed:!!(v.providers_error||!v.providers||v.providers.Outcome!=='page'),text:v.providers_error||(v.providers&&v.providers.Outcome)||'unavailable',
   render:()=>{show('providers-status',v.providers.Declarations.length?'':'No services yet.');if(v.providers.Declarations.length)el('providers').append(providersTable(v.providers.Declarations,v.providers.Revision,v.titles))}},
  {label:"Other PCs' providers",statusId:'remote-status',failed:!!(v.paired&&v.remote_error),text:v.remote_error,
   render:()=>{show('remote-status','');for(const h of v.remote||[])el('remote').append(listRow(h.Host,h.Why||'',[h.Domain,h.Hosted?'hosted: '+h.Wire:'local',list(h.Profiles),oaHostState(h.Up)].filter(Boolean).join(' · ')))}},
 ];
 const failed=sections.filter(s=>s.failed);
 if(!failed.length){show('registry-status','')}
 else{
  const names=failed.map(s=>s.label).join(', ');
  const reasons=failed.map(s=>oaPlain(s.text).line);
  const sameReason=reasons.every(r=>r===reasons[0]);
  showDenial('registry-status',names+' could not be read.'+(sameReason?' '+reasons[0]:''),failed.map(s=>s.label+': '+s.text).join('\n'));
 }
 for(const s of sections){if(s.failed)show(s.statusId,'');else s.render()}
 // Other PCs' providers shows only with rows, or with a failed read while a
 // paired runtime is declared; without pairing it stays hidden.
 el('remote-section').hidden=!((v.remote||[]).length||(v.paired&&v.remote_error));
}
// The page updates itself while it is visible (Panel rules, 2026-10-07);
// there is no Refresh button. registryFollow keeps every section current:
// each request passes the cursor the last reading returned, and the server
// waits on the Registry's Observe, router@1 ObserveHosts and inference
// operator@1 ObserveOperator at once. It answers a reading when one of them
// changes, and the model server sections read again with it; it answers
// unchanged when its wait ends. A failed wait ends following; the page reads
// and follows again when it is shown again or the runtime answers again.
let registryFollowing=false;
async function registryFollow(){if(registryFollowing)return;registryFollowing=true;try{
 while(registryCursor&&document.visibilityState!=='hidden'){const after=registryCursor;let v;
  try{v=await registryFetch('?'+new URLSearchParams({cursor:after,wait_ms:'25000'}))}catch(e){registryCursor='';oaShowError('registry-status',e.message);return}
  if(v.unchanged){registryCursor=v.cursor||'';continue}
  registryRender(v);if(window.serversTick)window.serversTick();
  // A fresh reading on the same cursor answers a wait that failed.
  if(v.cursor===after){registryCursor='';return}
 }}finally{registryFollowing=false}}
var registryReadReady=read();
registryReadReady.then(registryFollow);
// oaQuiet runs one reading at a time: a timer tick while one is still
// running is skipped.
function oaQuietOnce(fn){let busy=false;return async()=>{if(busy)return;busy=true;try{await fn()}finally{busy=false}}}
const readQuiet=oaQuietOnce(read);
function registryResume(){if(registryFollowing||document.visibilityState==='hidden')return;readQuiet().then(registryFollow)}
if(typeof document.addEventListener==='function')document.addEventListener('visibilitychange',registryResume);
if(typeof oaOnRuntimeBack==='function')oaOnRuntimeBack(registryResume);
</script><script>` + serversScript + `</script>` + programReviewPanel

// serversScript is the moved sections' own script, kept inside one function
// so its helpers never collide with the Providers page's own key, el, show
// and row.
const serversScript = `(function(){
const key=new URLSearchParams(location.search).get('k');let hostsRevision='',gatewayRevision='';
const el=id=>document.getElementById(id);function show(id,x){oaSetStatus(id,'ok',typeof x==='string'?x:JSON.stringify(x,null,2))}
async function call(path,body){const r=await fetch(path,{method:body?'POST':'GET',headers:{'X-Panel-Key':key,...(body?{'Content-Type':'application/json'}:{})},body:body?JSON.stringify(body):undefined});if(!r.ok)throw Error(await r.text());return r.json()}
function shortName(path){return oaShortName(path)}
const outcomeText={forbidden:'OpenAbstractions did not permit this Panel; nothing was changed.',unavailable:'OpenAbstractions could not answer; nothing is assumed. Try again.',conflict:'The configuration changed or the program already holds a key; list again.',invalid:'OpenAbstractions refused the request as invalid.',unknown:'Nothing by that name.',no_secure_store:'OpenAbstractions has no platform store to hold a key.'};
function outcome(o,reason){return (outcomeText[o]||oaPlain(o).line)+(reason?' ('+reason+')':'')}
// row's own titles array names, per cell, the raw value behind a shortened
// or reformatted display (task 2026-09-23, tenth first-time visitor,
// findings 2 and 3: the Issued column read a raw ISO timestamp, and Issued
// by read a full path, both as visible text).
function row(tbody,cells,titles,button){const tr=document.createElement('tr');cells.forEach((c,i)=>{const td=document.createElement('td');td.textContent=c==null?'':String(c);if(titles&&titles[i])td.title=titles[i];tr.append(td)});if(arguments.length>3){const td=document.createElement('td');if(button)td.append(button);tr.append(td)}el(tbody).append(tr)}
function action(label,fn){const b=document.createElement('button');b.textContent=label;b.onclick=fn;return b}
// tableRow makes a row of n cells and an action cell; fillRow updates its
// cells' text and titles in place and swaps the action only when its label
// changes.
function tableRow(n){const tr=document.createElement('tr');for(let i=0;i<=n;i++)tr.append(document.createElement('td'));return tr}
function fillRow(tr,cells,titles,label,fn){cells.forEach((c,i)=>{const td=tr.children[i];td.textContent=c==null?'':String(c);td.title=titles&&titles[i]||''});const td=tr.children[cells.length];const b=td.children[0];if(!label){if(b)td.replaceChildren();return}if(b&&b.textContent===label){b.onclick=fn;return}td.replaceChildren(action(label,fn))}
// hostsStatus keeps the configuration revision off the visible sentence: the
// revision is a value to compare, not a sentence to read (task 2026-09-23
// finding 3, "Configuration revision providers-v2:e3b0c44298fc1c149afbf4c8"
// printed as text). It stays available as a title attribute, muted and small
// via CSS, for whoever needs to compare it; hostsRevision (the JS variable)
// still carries it for the conditional edit either way.
// hostsStatus's empty line now says what to do next, the same shape as the
// Gateway keys and Audit sections' own empty and end-of-list lines (task
// 2026-09-23, ninth first-time visitor, finding 3: Show hosts with no hosts
// left only the table's own headers and no line at all to explain them).
function hostsStatus(l){el('hosts-status').title='Configuration revision '+l.Revision;if(el('hosts-status').getAttribute&&el('hosts-status').getAttribute('data-state')==='loading')oaSetStatus('hosts-status','ok','');el('hosts-empty').hidden=!!l.Hosts.length}
// The Kind cell carries both what the Class column used to say and what Kind
// always said: a local host's Kind is already one of a known set of local
// backends, and a hosted host's Kind is already
// one of a known set of wire formats (openai-compatible, anthropic-messages),
// so "hosted" or "local" was never new information next to it (task
// 2026-09-23 finding 3, the one visible row reading the same word twice).
// hostModalities names what a server serves: "all six" when it serves the
// full set, else the list.
const hostAllProfiles=['chat','embed','transcription','speech','image','live'];
function hostModalities(e){const p=e.Profiles||[],names={chat:'chat',embed:'embeddings',transcription:'transcription',speech:'speech',image:'pictures',live:'live voice',video:'video'};return hostAllProfiles.every(x=>p.includes(x))?'all supported uses':(p.map(x=>names[x]||'other model use').join(', ')||'uses not reported')}
function hostDetails(e){return e.Base+' · '+(e.Profiles||[]).join(', ')+' · registered by '+(e.DeclaredBy==='app'?'an app':(e.DeclaredBy||''))}
function hostKind(e){return e.Hosted?'Hosted model server':'Local model server'}
// hostRowCreate and hostRowFill draw one model server as a Settings-style
// row that fits a narrow window: name, kind and uses, state, key selection,
// spend, budget and Remove. Full addresses and internal key names stay on
// the label's title.
function hostRowCreate(){const r=document.createElement('div');r.className='oa-row';const t=document.createElement('div');t.className='oa-row-text';const l=document.createElement('span');l.className='oa-row-label';const c1=document.createElement('span');c1.className='oa-row-caption';const c2=document.createElement('span');c2.className='oa-row-caption';t.append(l,c1,c2);const box=document.createElement('div');box.className='oa-row-control';const b=action('Remove',()=>{});b.type='button';box.append(b);r.append(t,box);r.parts={l,c1,c2,b};return r}
function hostStateCaption(h){
 const e=h.Entry;
 if(h.Why==='paired_name_conflict')return 'Name clash with a paired PC. Rename or remove this server to use the paired connection.';
 if(h.Up)return 'Available';
 if(e.DeclaredBy==='operator'&&!e.Hosted&&h.Why==='engine:unverified:'+e.Name){
  const platform=document.documentElement?.getAttribute('data-platform');
  if(platform==='macos')return "Local inference servers on macOS can't be checked yet.";
  if(platform==='linux')return "Local inference servers on Linux can't be checked yet.";
  if(platform==='windows')return 'Let the server register with OpenAbstractions.';
 }
 return 'Not reachable';
}
function hostRowFill(r,h){const e=h.Entry,p=r.parts;p.l.textContent=e.Name;p.l.title=hostDetails(e)+' · API: '+e.Kind+' · Key: '+(e.Credential||'none');p.c1.textContent=hostKind(e)+' · '+hostModalities(e);p.c2.textContent=hostStateCaption(h)+' · '+(e.Credential?'Key selected':'No key selected')+' · Today: '+(h.Spend?h.Spend.Tokens+' tokens, '+currency(h.Spend.Micros):'nothing spent')+' · '+(e.Ceiling?'Daily limit: '+e.Ceiling.TokensPerDay+' tokens, '+currency(e.Ceiling.MicrosPerDay):'No daily limit');p.c2.title=h.Why||'';p.b.onclick=()=>hostEdit({edit:'remove',name:e.Name},'hosts-status','Removed '+e.Name+'.')}
// currency turns a spend figure carried on the wire in micros (millionths of
// the account's currency) into the two-decimal amount a person reads (task
// 2026-09-23, fourth first-time visitor: "Spend per day (in millionths of
// your currency)" read as an internal unit). The wire keeps carrying micros;
// only the display and the form's own entry convert.
function currency(micros){return (micros/1e6).toFixed(2)}
// The State column used to read "down: Get \"http://127.0.0.1:9999/api/
// tags\": dial tcp ...: connectex: ...", a raw connection error as visible
// text; it now reads oaHostState's own plain word, the error kept as that
// cell's own title (task 2026-09-23, eleventh first-time visitor, finding
// 5).
let hostsLast='',gatewayLast='',keysLast='';
async function hosts(){try{const l=await call('/inference/hosts');{const sig=JSON.stringify(l);if(sig===hostsLast)return;hostsLast=sig}if(l.Outcome!=='page'){el('hosts').replaceChildren();hostsRevision='';el('hosts-status').title='';show('hosts-status',outcome(l.Outcome));return}hostsRevision=l.Revision;hostsStatus(l);oaKeyedRows(el('hosts'),l.Hosts,h=>h.Entry.Name,hostRowCreate,hostRowFill);hostEntries=l.Hosts.map(h=>h.Entry);refreshHostChoices()}catch(e){hostsRevision='';el('hosts-status').title='';oaShowError('hosts-status',e.message)}}
// hostEdit's applied line used to read "Applied; configuration revision
// providers-v2:42a6…", the new revision printed as visible text; it now
// reads "Applied.", the revision kept on the line's own title and in
// Technical details, oaShowResult's own shape (task 2026-09-23, tenth
// first-time visitor, finding 1).
// hostEdit used to refuse before its own list had ever been read
// ("List hosts before changing them."), even though hosts() below now
// reads it on arrival, and left the reply as "Applied. ... List again
// before another change." while the table under it kept its stale rows
// (task 2026-09-23, fourteenth first-time visitor, findings 2 and 3).
// hosts() already runs once on load; an edit reads it again on success,
// which both refreshes the table and gives hostEdit its own revision for
// the very next edit, so the precondition and the "list again" instruction
// both go.
// hostEdit writes its sentence where the click happened: Remove on the
// list's status line, Add next to the Add button.
async function hostEdit(body,statusId='hosts-status',done='Applied.'){try{const c=await call('/inference/hosts',{...body,revision:hostsRevision});if(c.Outcome==='applied'){await hosts();oaShowResult(statusId,done+(c.Reason?' Not every rule was written: '+c.Reason+'.':''),c,'Configuration revision '+c.Revision)}else{el(statusId).title='';show(statusId,outcome(c.Outcome,c.Reason))}}catch(e){oaShowError(statusId,e.message)}}
var hostsReady=hosts();
// Add host's two required fields now name themselves when left blank (task
// 2026-09-23, seventh first-time visitor, finding 4, the Issue key
// pattern): the browser blocks the submit event for a failed required
// field without running this form's own onsubmit, but always fires
// "invalid" on the field, submit or not.
for(const id of ['host-name','host-base']){const label={'host-name':'Name','host-base':'Base URL'}[id];el(id).addEventListener('invalid',()=>show('host-add-status',label+' is required to add a model server.'))}
// hostAddMissing names what the Add form still lacks, in one sentence next
// to the Add button, before anything reaches the runtime.
function hostAddMissing(wire,name,base){if(!name)return wire?'Type a name for this hosted server.':'Choose a server or type its name.';if(!/^[a-z0-9][a-z0-9_-]{0,63}$/.test(name))return 'Use lowercase letters, digits, - or _ in the server name.';if(!base)return 'Choose or type the server address.';if(!/^https?:\/\/[^\s/]+/.test(base))return 'Type the address as http:// or https:// followed by the host.';if(/^http:\/\//.test(base)&&!/^http:\/\/(127\.0\.0\.1|localhost|\[::1\])(:|\/|$)/.test(base))return 'Plain http works only on this PC; use https:// for a remote server.';return ''}
// Base URL opened as one empty field with no hint what to type; it now
// offers the documented default local server address (serve's own --base help text)
// and every base this page has already seen among the current hosts,
// "Other…" revealing the typed field for anything else (task 2026-09-23,
// eleventh first-time visitor, requirement 3).
let hostBasesSeen=new Set(['http://127.0.0.1:11434']);
function rebuildHostBaseSelect(){const select=el('host-base-select');const current=select.value;select.replaceChildren();for(const base of[...hostBasesSeen].sort()){const o=document.createElement('option');o.value=base;o.textContent=base;select.append(o)}const other=document.createElement('option');other.value='__other__';other.textContent='Other…';select.append(other);select.value=current&&(hostBasesSeen.has(current)||current==='__other__')?current:[...hostBasesSeen][0]}
el('host-base-select').onchange=()=>{const v=el('host-base-select').value;if(v==='__other__'){el('host-base').hidden=false;el('host-base').value='';el('host-base').focus()}else{el('host-base').hidden=true;el('host-base').value=v}};
el('host-base').hidden=true;rebuildHostBaseSelect();el('host-base').value=el('host-base-select').value;
el('host-add').onsubmit=ev=>{ev.preventDefault();const wire=el('host-wire').value.trim(),name=el('host-name').value.trim(),tokens=Number(el('host-tokens').value||0),micros=Math.round(Number(el('host-micros').value||0)*1e6);const profiles=hostProfilesChosen();const host={Name:name,Hosted:!!wire,Kind:wire||name,Base:el('host-base').value.trim(),Credential:el('host-credential').value.trim()};if(profiles.length)host.Profiles=profiles;if(tokens||micros)host.Ceiling={TokensPerDay:tokens,MicrosPerDay:micros};const missing=hostAddMissing(wire,name,host.Base);if(missing){oaSetStatus('host-add-status','error',missing);return}hostEdit({edit:'add',host},'host-add-status','Added '+name+'.')};
// gatewayText leaves the setting revision out of the sentence, the same
// treatment hostsStatus gives the hosts revision (task 2026-09-23 finding 3,
// "Setting revision gateway-v1:e3b0c44298fc1c149afbf4c8." sitting mid-text);
// gateway() below puts it on the element's title instead.
function gatewayText(s){if(s.Listening)return 'On. OpenAI apps use http://'+s.ListeningAddress+'/v1 and Anthropic apps use http://'+s.ListeningAddress+'.';if(s.Open)return 'On at '+s.Address+', but not listening'+(s.Why?': '+s.Why:'')+'.';return ''}
async function gateway(){try{const s=await call('/inference/gateway');{const sig=JSON.stringify(s);if(sig===gatewayLast)return;gatewayLast=sig}if(s.Outcome!=='page'){gatewayRevision='';el('gateway-status').title='';show('gateway-status',outcome(s.Outcome));return}gatewayRevision=s.Revision;el('gateway-status').title='Setting revision '+s.Revision;show('gateway-status',gatewayText(s));el('gateway-url').textContent=s.Listening?'http://'+s.ListeningAddress+'/v1':'';el('gateway-url-row').hidden=!s.Listening;el('gateway-switch').checked=!!s.Open;if(s.Address&&s.Address!==gatewayShown){gatewayShown=s.Address;gatewayAddressChoose(s.Address)}}catch(e){gatewayRevision='';el('gateway-status').title='';oaShowError('gateway-status',e.message)}}
// gatewaySet used to refuse before the setting had ever been read; gateway()
// below now reads it on arrival, so that precondition goes the same way
// hostEdit's did (task 2026-09-23, fourteenth first-time visitor, findings
// 2 and 3).
async function gatewaySet(open){try{const c=await call('/inference/gateway',{revision:gatewayRevision,open,address:open?gatewayAddress():''});if(c.Outcome!=='applied'){show('gateway-status',outcome(c.Outcome,c.Reason));return}await gateway()}catch(e){oaShowError('gateway-status',e.message)}}
el('gateway-set').onsubmit=ev=>{ev.preventDefault()};el('gateway-switch').onchange=()=>gatewaySet(!!el('gateway-switch').checked);
var gatewayReady=gateway();
// The standard port (inference ruling 39). The switch shows while port
// 11434 is free, while OA holds it, or while it is on, so a switch that is on
// can always be turned off. A web origin is never accepted: the runtime
// refuses anything but one exact extension origin.
let portRevision='',portOrigins=[],portStandard=false,portLast='';
function portText(s){if(s.Listening)return 'On. Apps that look for Ollama reach your models at http://127.0.0.1:11434.';if(s.StandardPort)return 'On, but another program answers on port 11434'+(s.Why?': '+s.Why:'')+'.';return ''}
function portRows(){const body=el('extension-origins');body.replaceChildren();for(const origin of portOrigins){const tr=document.createElement('tr');const td=document.createElement('td');td.textContent=origin;const act=document.createElement('td');const b=document.createElement('button');b.type='button';b.textContent='Remove';b.onclick=()=>portSet(portStandard,portOrigins.filter(o=>o!==origin),'extension-origins-status','Removed.');act.append(b);tr.append(td,act);body.append(tr)}el('extension-origins-row').hidden=portOrigins.length===0}
async function standardPort(){try{const s=await call('/inference/standard-port');{const sig=JSON.stringify(s);if(sig===portLast)return;portLast=sig}if(s.Outcome!=='page'){portRevision='';el('standard-port-row').hidden=true;show('extension-origins-status',outcome(s.Outcome));return}portRevision=s.Revision;portStandard=!!s.StandardPort;if(el('extension-origins-status').dataset&&el('extension-origins-status').dataset.state==='loading')show('extension-origins-status','');portOrigins=s.ExtensionOrigins||[];el('standard-port-row').hidden=!(s.PortFree||s.Listening||s.StandardPort);el('standard-port-switch').checked=portStandard;el('standard-port-status').title='Setting revision '+s.Revision;show('standard-port-status',portText(s));portRows()}catch(e){portRevision='';oaShowError('extension-origins-status',e.message)}}
async function portSet(standard,origins,status,done){try{const c=await call('/inference/standard-port',{revision:portRevision,standard_port:standard,extension_origins:origins});if(c.Outcome!=='applied'){show(status,c.Outcome==='invalid'&&c.Reason==='extension_origins'?'Enter one extension address: chrome-extension:// or moz-extension:// followed by its ID. Web addresses are never accepted.':outcome(c.Outcome,c.Reason));await standardPort();return false}await standardPort();if(done)show(status,done);return true}catch(e){oaShowError(status,e.message);return false}}
el('standard-port-switch').onchange=()=>portSet(!!el('standard-port-switch').checked,portOrigins,'standard-port-status','');
el('extension-origin-open').onclick=()=>{el('extension-origin-add').hidden=false;el('extension-origin').hidden=false;el('extension-origin').focus()};
el('extension-origin-add').onsubmit=async ev=>{ev.preventDefault();const origin=el('extension-origin').value.trim().replace(/\/+$/,'');if(!origin){oaSetStatus('extension-origins-status','error','Enter the extension address.');return}if(await portSet(portStandard,[...new Set([...portOrigins,origin])],'extension-origins-status','Added. Its first request asks you.')){el('extension-origin').value='';el('extension-origin-add').hidden=true}};
var portReady=standardPort();
// time reads a raw epoch millisecond value as a local readable time; the
// raw ISO value moves to the cell's own title (task 2026-09-23, tenth
// first-time visitor, finding 2: "Issued 2026-09-23T15:09:12.464Z").
function time(ms){return ms?oaLocalTime(ms):''}
async function keys(){try{const l=await call('/inference/keys');{const sig=JSON.stringify(l);if(sig===keysLast)return;keysLast=sig}if(l.Outcome!=='page'){el('keys').replaceChildren();show('keys-status',outcome(l.Outcome));return}if(el('keys-status').getAttribute&&el('keys-status').getAttribute('data-state')==='loading')oaSetStatus('keys-status','ok','');el('keys-empty').hidden=!!l.Keys.length;oaKeyedRows(el('keys'),l.Keys,k=>k.Program+'\n'+k.IssuedUnixMs,()=>tableRow(5),(tr,k)=>fillRow(tr,[shortName(k.Program),k.State,k.Credential||'none',time(k.IssuedUnixMs),shortName(k.IssuedBy)],[k.Program,null,null,k.IssuedUnixMs?new Date(k.IssuedUnixMs).toISOString():null,k.IssuedBy],k.State==='active'?'Revoke':'',()=>keyEdit({edit:'revoke',program:k.Program})));for(const k of l.Keys){if(k.Program)keyProgramsSeen.add(k.Program)}keyProgramChooser.rebuild()}catch(e){oaShowError('keys-status',e.message)}}
// Issue key's own Program path was a bare text box while Rights already
// offered a chooser for the same kind of field; both now build their own
// equivalent chooser from oaProgramChooser (panel_shell.go), the one
// shared implementation (task 2026-09-23, fourteenth first-time visitor,
// finding 8). Known programs here are the registered applications and
// every program already issued a key (keys() above).
let keyProgramsSeen=new Set();
const keyProgramChooser=oaProgramChooser('key-program-select','key-program',()=>[...keyProgramsSeen]);
keyProgramChooser.rebuild();var keyDeviceHoldersReady=keyProgramChooser.ready;
// keyEdit's own reply used to say "Issued. List again to refresh." (or
// "Revoked...") while the table under it kept its stale rows; it now
// refreshes the table itself before showing the confirmation (task
// 2026-09-23, fourteenth first-time visitor, finding 3).
let keyShownAt=0;
function keyClear(){keyShownAt=0;el('key-shown').textContent='';el('key-shown-row').hidden=true}
el('key-copy').onclick=async()=>{const k=el('key-shown').textContent;if(!k){oaSetStatus('key-copy-status','ok','The key is no longer shown; issue a new one.');return}await oaCopy(k,'key-copy-status','key')};
el('gateway-url-copy').onclick=()=>oaCopy(el('gateway-url').textContent,'gateway-url-status','address');
if(typeof addEventListener==='function'){addEventListener('pagehide',keyClear);if(typeof document.addEventListener==='function')document.addEventListener('visibilitychange',()=>{if(document.visibilityState==='hidden')keyClear()})}
async function keyEdit(body){keyClear();try{const r=await call('/inference/keys',body);if(r.Outcome!=='applied'){show('keys-status',outcome(r.Outcome,r.Reason));return}if(body.edit==='issue'){el('key-shown').textContent=r.Key;el('key-shown-row').hidden=false;keyShownAt=Date.now();oaSetStatus('key-copy-status','ok','Key for '+shortName(r.Record.Program)+'.'+(r.Warning?' '+r.Warning:''))}await keys();show('keys-status',body.edit==='issue'?'Issued.':'Revoked. The gateway refuses the key from its next request.')}catch(e){oaShowError('keys-status',e.message)}}
var keysReady=keys();
// Issue key used to rely on the input's own "required" attribute alone: with
// no keys listed yet and the program path left blank, a click showed no row,
// no error and no field. The browser blocks the submit event itself for a
// failed required field (this handler never even runs) and auto-focuses
// that field, but names nothing in keys-status, so the only sign was
// whatever native validation bubble the browser chose to draw — easy to
// miss, and never observable at all if a browser suppresses it (task
// 2026-09-23, fifth first-time visitor, finding 6). The input's own
// "invalid" event fires exactly when that block happens, submit or not, so
// keys-status now always names the problem too.
el('key-program').addEventListener('invalid', () => show('keys-status', 'Program path is required to issue a key.'));
el('key-issue').onsubmit=ev=>{ev.preventDefault();keyEdit({edit:'issue',program:el('key-program').value.trim(),credential:el('key-credential').value.trim()})};
// Server chooses a local server kind the runtime already knows: the kinds
// of the servers registered so far and of the model servers providers
// declared (window.registryCurrentProviders, the Providers script's own
// reading). Choosing a kind also chooses its address. A hosted API, or a
// kind nobody declared, takes a typed name behind "Other…".
let hostKindsSeen=new Map(),hostEntries=[],hostWireChosen=false;
// hostedPresets maps each hosted API to its presets by id and address, read
// from GET /connect (router's hostedcatalogue, the one owner of preset
// data); a download preset or one without an address or API is no server.
// The Add form opens on a local kind the runtime already knows, else on a
// hosted preset, never on an empty "Other…" field (Panel rules: choosers
// and defaults). Engine names come from the runtime, never from this page
// (scripts/app_names.py).
let hostedPresets={};
async function loadHostedPresets(){try{const v=await call('/connect');const out={};for(const p of (v&&v.presets)||[]){if(p.kind==='download'||!p.base||!p.api)continue;(out[p.api]=out[p.api]||new Map()).set(p.id,p.base)}hostedPresets=out;if(!hostWireChosen&&el('host-name-select').value==='__other__'&&!el('host-name').value)el('host-name-select').value='';refreshHostChoices()}catch(e){}}
// hostNameChoices is the name chooser's source for the chosen API: the
// kinds already known and the presets for a local server, the hosted
// presets for a hosted API.
function hostNameChoices(){const wire=el('host-wire').value;return wire?(hostedPresets[wire]||new Map()):hostKindsSeen}
// Successful snapshots replace their own source; failed reads keep the last
// successful choices and their existing error presentation.
function refreshHostChoices(){
 let name=el('host-name-select').value;const base=el('host-base-select').value;
 hostKindsSeen=new Map();hostBasesSeen=new Set(['http://127.0.0.1:11434']);
 for(const e of hostEntries){if(e.Base)hostBasesSeen.add(e.Base);if(!e.Hosted&&e.Kind)hostKindsSeen.set(e.Kind,e.Base||'')}
 const decls=(window.registryCurrentProviders&&window.registryCurrentProviders.Declarations)||[];
 for(const p of decls){const h=p.Declaration&&p.Declaration.Host;if(h&&h.Kind){if(!hostKindsSeen.has(h.Kind))hostKindsSeen.set(h.Kind,h.Base||'');if(h.Base)hostBasesSeen.add(h.Base)}}
 for(const b of hostKindsSeen.values())if(b)hostBasesSeen.add(b);
 for(const m of Object.values(hostedPresets))for(const b of m.values())hostBasesSeen.add(b);
 if(!hostWireChosen){const wire=hostKindsSeen.size?'':'openai-compatible';if(el('host-wire').value!==wire){el('host-wire').value=wire;rebuildHostProfiles();name=''}}
 rebuildHostBaseSelect();
 if(base==='__other__'){el('host-base-select').value=base}
 else if(base&&!hostBasesSeen.has(base)){el('host-base-select').value='__other__';el('host-base').value='';el('host-base').hidden=false}
 rebuildHostNameSelect(!name);
 if(name&&name!=='__other__'&&!hostNameChoices().has(name)){el('host-name-select').value='__other__';el('host-name').value='';el('host-name').hidden=false}
}
function rebuildHostNameSelect(sync=true){const select=el('host-name-select');const current=select.value;select.replaceChildren();const kinds=[...hostNameChoices().keys()];for(const kind of kinds){const o=document.createElement('option');o.value=kind;o.textContent=kind;select.append(o)}const other=document.createElement('option');other.value='__other__';other.textContent='Other…';select.append(other);select.value=current&&(kinds.includes(current)||current==='__other__')?current:(kinds[0]||'__other__');if(sync)hostNameSync()}
function hostNameSync(){const v=el('host-name-select').value,choices=hostNameChoices();if(v==='__other__'){el('host-name').hidden=false;if(choices.has(el('host-name').value))el('host-name').value=''}else{el('host-name').hidden=true;el('host-name').value=v;const base=choices.get(v);if(base){hostBasesSeen.add(base);rebuildHostBaseSelect();el('host-base-select').value=base;el('host-base').hidden=true;el('host-base').value=base}}}
// Modalities are toggle buttons for what the chosen API serves (serve's
// server add help); all on means the API's default, so none are sent.
const hostApiProfiles={'':['chat','embed','transcription','speech','image','live'],'openai-compatible':['chat','embed','transcription','speech','image','live'],'anthropic-messages':['chat']};
const hostProfileWords={chat:'Chat',embed:'Embeddings',transcription:'Transcription',speech:'Speech',image:'Images',live:'Live voice'};
function rebuildHostProfiles(){const out=el('host-profiles');out.replaceChildren();for(const p of hostApiProfiles[el('host-wire').value]||['chat']){const b=document.createElement('button');b.type='button';b.textContent=hostProfileWords[p]||p;b.dataset=b.dataset||{};b.dataset.profile=p;const press=v=>{b.pressed=v;if(b.setAttribute)b.setAttribute('aria-pressed',String(v))};press(true);b.onclick=()=>{press(!b.pressed);oaSetStatus('host-profiles-status','ok',b.textContent+(b.pressed?' on.':' off.'))};out.append(b)}}
function hostProfilesChosen(){const all=[...el('host-profiles').children];const on=all.filter(b=>b.pressed).map(b=>b.dataset.profile);return on.length===all.length?[]:on}
el('host-name-select').onchange=hostNameSync;el('host-wire').onchange=()=>{hostWireChosen=true;rebuildHostNameSelect();rebuildHostProfiles()};rebuildHostProfiles();
window.registryHostChoicesChanged=refreshHostChoices;refreshHostChoices();
// Address offers the gateway's recorded address and its documented default
// (serve's gateway on help), with "Other…" for a typed one.
function gatewayAddressChoose(address){const select=el('gateway-address');const known=[...new Set([address,'127.0.0.1:8793'].filter(Boolean))];select.replaceChildren();for(const a of known){const o=document.createElement('option');o.value=a;o.textContent=a;select.append(o)}const other=document.createElement('option');other.value='__other__';other.textContent='Other…';select.append(other);select.value=known[0];el('gateway-address-other').hidden=true}
let gatewayShown='';
function gatewayAddress(){const v=el('gateway-address').value;return v==='__other__'?el('gateway-address-other').value.trim():v}
el('gateway-address').onchange=()=>{el('gateway-address-other').hidden=el('gateway-address').value!=='__other__'};
gatewayAddressChoose('');
// Key lists the registered credentials, gateway keys excepted, for both
// forms; None is the default.
async function loadCredentialNames(){try{const p=await call('/credentials?cursor=');if(!p||p.Outcome!=='page')return;for(const id of ['host-credential','key-credential']){const select=el(id),current=select.value;select.replaceChildren();const none=document.createElement('option');none.value='';none.textContent='None';select.append(none);for(const m of p.Records||[]){if(m.State==='revoked'||m.Kind==='openabstractions/local-key@1')continue;const o=document.createElement('option');o.value=m.Name;o.textContent=m.Name;select.append(o)}select.value=current||''}}catch(e){}}
var credentialNamesReady=loadCredentialNames();
// The sections read again when registryFollow's wait reports a change; the
// Panel has no Refresh buttons. serversRefresh lets a test drive one reading.
window.serversRefresh={hosts,gateway,keys,standardPort};
// The page tells the screenshot tool it is ready once its first readings
// have finished (S1's oaReady; data-ready until it exists).
function oaPageReady(){if(typeof oaReady==='function')oaReady();else if(typeof document!=='undefined'&&document.documentElement)document.documentElement.dataset.ready='1'}
var hostedPresetsReady=loadHostedPresets();
Promise.all([window.registryReadReady,hostsReady,gatewayReady,portReady,keysReady,hostedPresetsReady]).then(oaPageReady,oaPageReady);
function oaQuietOnce(fn){let busy=false;return async()=>{if(busy)return;busy=true;try{await fn()}finally{busy=false}}}
const serversQuiet=oaQuietOnce(()=>{if(keyShownAt&&Date.now()-keyShownAt>60000)keyClear();return Promise.all([hosts(),gateway(),standardPort(),keys()])});
window.serversTick=serversQuiet;
if(typeof oaOnRuntimeBack==='function')oaOnRuntimeBack(serversQuiet);
})();
`

// standardPortSwitchLabel is the standard-port switch's caption (inference ruling
// 39, the 2026-11-22 polish ruling's wording).
const standardPortSwitchLabel = "Answer apps that look for Ollama (port 11434)"
