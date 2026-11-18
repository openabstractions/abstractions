package main

import "strings"

// workPage is the Panel's Activity page (research/panel-redesign/SPEC.md §4,
// S5): what happened, and who allowed it. A timeline of model calls
// (/inference/audit), answers to apps' questions, the person's own and an
// assistant's (/activity/answers, the asks answer audit), and app starts
// (/activity/starts, the application start log; activity_panel.go), the
// Memory lines (/activity/memory, the lease audit; activity_memory.go), narrowed
// by a quick range and a chooser of registered apps; downloads and other
// background work every app started (/account-work, with Cancel); the work
// this Panel started (/inventory); and the runtime's detailed log behind an
// expander (logging_page.go). Everything reads on arrival and again when its
// source changes (/activity/changes), so the page has no Refresh button.
// "Show more" appears only past a page. Section ids account-work and work
// keep their reference anchors (help.go). Its rows say job (D1) and the wire
// keeps RequestIdentity until job/acceptance@2,
// research/vocabulary/DECISION.md §4.
// activityStacked marks a table to fold the named columns under each row's
// main cell in a narrow window.
func activityStacked(table string, folded ...string) string {
	table = strings.Replace(table, `class="oa-table"`, `class="oa-table oa-table-stack"`, 1)
	for _, header := range folded {
		table = strings.Replace(table, `<th>`+header+`</th>`, `<th class="oa-wide-only">`+header+`</th>`, 1)
	}
	return table
}

// activitySection is a group of rows without a heading.
func activitySection(id string, rows ...string) string {
	return `<section id="` + id + `" class="oa-group">` + strings.Join(rows, "") + `</section>`
}

// activityFold is one row of the Activity list that opens what it names
// beneath it, in a card of its own without a heading.
func activityFold(id, summary, caption string, rows ...string) string {
	return activitySection(id, oaExpanderCaption(summary, caption, strings.Join(rows, "")))
}

var workPage = oaPageHead("work", "Activity", "") +
	// One filter bar for both lists below: the period and the app.
	runtimeGroup(`<div id="activity-filter" class="oa-group">`+oaRow("Show", "", `<span id="range" role="group" aria-label="Range"></span><select id="app-filter" aria-label="App"><option value="">All apps</option></select>`, "range-status")+`</div>`) +
	runtimeGroup(`<div id="paid" class="oa-group" hidden><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label">Paid online</span><span class="oa-row-caption" id="paid-line"></span></div></div></div>`) +
	runtimeGroup(activitySection("timeline",
		`<div data-ready-owner="page" hidden></div>`,
		oaStatus("timeline-status"),
		`<p class="oa-empty" id="timeline-empty" hidden></p>`,
		activityStacked(oaTable("timeline-table", "Time", "App", "Activity", "Outcome"), "Outcome"),
		`<div class="oa-toolbar"><button id="timeline-more" type="button" data-status="timeline-status" hidden>Show more</button></div>`)) +
	runtimeGroup(activitySection("model-requests", oaExpander("Model requests",
		`<p class="oa-caption" id="requests-caption">Models on this PC are free.</p>`+
		oaRow("Filter requests", "", `<select id="request-machine" aria-label="Computer"><option value="">All PCs</option></select><select id="request-model" aria-label="Model"><option value="">All models</option></select><select id="request-outcome" aria-label="Outcome"><option value="">All results</option></select>`, "request-filter-status")+
		libraryReadingStatus("request-status", "Reading model requests…")+`<p class="oa-empty" id="request-empty" hidden></p>`+
		activityStacked(oaTable("request-table", "Time", "Request", "Cost", "Outcome"), "Cost", "Outcome")+
		`<p class="oa-status" id="request-damaged" role="status" hidden></p>`+
		`<button id="request-more" type="button" data-status="request-status" hidden>Show more requests</button>`+
		`<div id="request-tech" hidden>`+oaTechnicalDetails(`<pre id="request-details"></pre>`)+`</div>`))) +
	activitySection("activity-more", `<a class="oa-row oa-row-nav" id="more-answers" href="/rights#app-questions"><span class="oa-row-text"><span class="oa-row-label">Past answers</span><span class="oa-row-caption">What you allowed and turned down, and when</span></span><span class="oa-row-chevron" aria-hidden="true"></span></a>`,
		`<a class="oa-row oa-row-nav" id="more-downloads" href="/downloads"><span class="oa-row-text"><span class="oa-row-label">Downloads</span><span class="oa-row-caption">Files your apps and OpenAbstractions download</span></span><span class="oa-row-chevron" aria-hidden="true"></span></a>`) +
	messageActivitySection +
	agentExitActivitySection +
	runtimeGroup(activityFold("account-work", "Downloads and background work", "What runs for your apps now",
		oaStatus("account-status"),
		`<p class="oa-empty" id="account-empty" hidden>No downloads or background work right now.</p><div id="account"></div>`,
		`<div class="oa-toolbar"><button id="account-more" type="button" data-status="account-status" hidden>Show more</button></div>`)) +
	activityFold("notifications", "Notifications", "Apps that notified you this week, and the switch that stops each one",
		oaStatus("notifications-status"),
		`<p class="oa-empty" id="notifiers-empty" hidden>No app has notified you this week.</p><div id="notifiers"></div>`,
		// A shown notification keeps its actions here, so one the person
		// missed stays answerable (actionable-notifications design §4.9).
		`<div id="notifications-open"></div>`,
		oaTable("notifications-table", "Time", "App", "Notification", "State")) +
	runtimeGroup(activityFold("work", "Started from this Panel", "Work you started on these pages",
		oaStatus("inventory-status"),
		`<p class="oa-empty" id="records-empty" hidden>This Panel has started no work.</p><div id="records"></div>`,
		`<div class="oa-toolbar"><button id="next" type="button" data-status="inventory-status" hidden>Show more</button></div>`)) +
	oaExpander("Detailed log", loggingSection) +
	`<script>` + serviceCommonScript + messageActivityScript + messageLoopScript + agentExitActivityScript + requestSelectionScript + workScript + packageSaveScript + loggingScript + `</script>`

const workScript = `
let binding=null;
async function bind(){if(!binding)binding=await call('/binding');return binding}
// workRow is one oa-row built in the page: a label, an optional caption, the
// row's buttons and its own status line each button writes one sentence to.
function workRow(label,caption,title){const row=document.createElement('div');row.className='oa-row';const text=document.createElement('div');text.className='oa-row-text';const l=document.createElement('span');l.className='oa-row-label';text.append(l);const c=document.createElement('span');c.className='oa-row-caption';text.append(c);const control=document.createElement('div');control.className='oa-row-control';const status=document.createElement('p');status.className='oa-status';status.setAttribute('role','status');status.setAttribute('aria-live','polite');row.append(text,control,status);row.status=status;row.control=control;row.label=l;row.caption=c;setRowText(row,label,caption,title);return row}
// setRowText rewrites a row's label and caption without touching its
// buttons or status line.
function setRowText(row,label,caption,title){row.label.textContent=label;row.label.title=title||'';row.caption.textContent=caption||'';row.caption.hidden=!caption}
function rowButton(row,text,onclick){const b=document.createElement('button');b.type='button';b.textContent=text;b.onclick=onclick;row.control.append(b);return b}

// --- Timeline: model calls, answers and app starts, newest first. ---
const timelineRanges=[['today','Today','today'],['week','This week',7*86400e3],['all','All','all']];
const rangeSentence={today:'today',week:'this week',all:'yet'};
const timelinePage=50;
let rangeKey='today',appFilter='',timelineShown=timelinePage,auditCursor=0,auditEntries=[],answers=[],starts=[],setupGrants=[],appRequestLines=[],elevatedLines=[],memoryLines=[],storageLines=[],ownerSince=0,registered=[];
function rangeSince(key){const r=timelineRanges.find(x=>x[0]===key);if(r[2]==='all')return 0;if(r[2]==='today'){const d=new Date();d.setHours(0,0,0,0);return d.getTime()}return Date.now()-r[2]}
const callResult={completed:'Answered',cancelled:'Cancelled',refused:'Refused',not_permitted:'Not permitted',budget_exceeded:'Budget exceeded',unsupported_feature:'Unsupported feature',no_host:'No model server',unavailable:'Unavailable',invalid:'Invalid',forbidden:'Forbidden',exhausted:'Limit reached'};
// sameFile matches a model call's program to a registered app's program as
// the runtime reports both; the page folds no case itself.
function sameFile(a,b){return !!a&&a===b}
// appOf names a model call's program by its registered app's name, or by its
// file name when no registered app matches.
function activityAppName(app){return app.title||oaShortName(app.program)||'Unknown app'}
function appOf(program){const app=registered.find(a=>sameFile(a.program,program));return app?activityAppName(app):oaShortName(program)||'Unknown app'}
// Answers and app starts come worded from their owners (activity_panel.go):
// the app by the shared naming rule, what was asked or done, and who decided.
// timelineStatement says an answered question as what it settled: "Allow
// <app> to send tasks to <other app>'s chats?" allowed reads "<app> may send
// tasks to <other app>'s chats".
function timelineStatement(what,outcome){const m=/^Allow (.+?) to (.+)\?$/.exec(String(what||''));if(!m)return what;const no=/^(Turned down|Declined|Blocked|Denied|Not allowed)/i.test(String(outcome||''));return m[1]+(no?' may not ':' may ')+m[2]}
// requestGroups folds the requests since a time into one line per day, app,
// model and place: "<App> used <model>", with the count, the place and the
// cost under it.
function requestGroups(since,chosen){const groups=new Map();for(const r of auditEntries){if(!requestReadable(r)||r.Entry.UnixMs<since)continue;const e=r.Entry;if(chosen&&!sameFile(chosen.program,e.Program))continue;const app=registered.find(a=>sameFile(a.program,e.Program)),name=app?activityAppName(app):e.Route==='remote'?'Remote app':'Unregistered app',day=new Date(e.UnixMs).toDateString(),k=day+'\n'+name+'\n'+(e.Model||'')+'\n'+(r.Placement||'');if(!groups.has(k))groups.set(k,{name,model:e.Model?oaModelName(e.Model):'a model',place:r.Placement,rows:[]});groups.get(k).rows.push(r)}
 return [...groups.values()].map(g=>{const at=Math.max(...g.rows.map(r=>r.Entry.UnixMs)),first=Math.min(...g.rows.map(r=>r.Entry.UnixMs)),n=g.rows.length,place=g.place==='hosted'?'online':g.place==='local'?'on this PC':g.place==='remote'?'on a paired PC':'',cost=g.place==='hosted'?paidLine(paidSum(g.rows)):'Free',caption=[requestNumber(n)+(n===1?' request':' requests')+(n>1?' since '+new Date(first).toLocaleTimeString([],{hour:'2-digit',minute:'2-digit'}):'')+(place?' '+place:''),cost].filter(Boolean).join(' · ');return {at,app:g.name,what:g.name+' used '+g.model,caption,outcome:''}})}
function timelineItems(){const since=rangeSince(rangeKey),chosen=registered.find(a=>a.program===appFilter);const items=[];
 // Model requests show as one line per day, app, model and place.
 items.push(...requestGroups(since,chosen));
 for(const e of answers.concat(starts,setupGrants,appRequestLines,elevatedLines,memoryLines,storageLines)){if(!e.at||e.at<since)continue;if(chosen&&!sameFile(chosen.program,e.program)&&!sameFile(chosen.program,e.also))continue;items.push({at:e.at,app:e.app||appOf(e.program),what:timelineStatement(e.what,e.outcome),outcome:e.outcome,undo:e.undo,restore:e.restore})}
 return items.sort((x,y)=>y.at-x.at)}
// timelineKeys keys each row by what it shows, so a live reread keeps the
// rows that stay (oaKeyedRows); equal rows are told apart by their order.
function timelineKeys(items){const seen=new Map();return items.map(i=>{const k=i.at+'\n'+i.app+'\n'+i.what+'\n'+i.outcome+'\n'+(i.caption||''),n=seen.get(k)||0;seen.set(k,n+1);return k+'\n'+n})}
function timelineRow(){const tr=document.createElement('tr');for(let i=0;i<4;i++)tr.append(document.createElement('td'));const what=document.createElement('div'),narrow=document.createElement('div');narrow.className='oa-row-caption oa-narrow-only';const cap=document.createElement('div');cap.className='oa-row-caption';tr.children[2].append(what,cap,narrow);tr.children[3].className='oa-wide-only';tr.parts={what,narrow,cap};return tr}
// timelineLast writes a row's last cell, its outcome in words (said); a
// Setup permission's row also carries Undo (CONV-U1), which removes exactly
// that rule.
function timelineLast(cell,item,said){if(item.restore){if(!cell.undoButton){const text=document.createElement('span'),button=document.createElement('button');button.type='button';button.textContent='Restore';cell.replaceChildren(text,button);cell.undoText=text;cell.undoButton=button}cell.undoText.textContent=said+' ';cell.undoButton.onclick=()=>restoreStorage(item.restore,cell.undoButton);return}if(!item.undo){if(cell.undoButton||cell.textContent!==said){cell.undoButton=null;cell.textContent=said}return}if(!cell.undoButton){const text=document.createElement('span'),button=document.createElement('button');button.type='button';button.textContent='Undo';button.setAttribute('data-status','timeline-status');cell.replaceChildren(text,button);cell.undoText=text;cell.undoButton=button}cell.undoText.textContent=said+' ';cell.undoButton.onclick=()=>undoSetupGrant(item.undo)}
async function restoreStorage(occurrence,button){button.disabled=true;try{const r=await call('/activity/storage',{occurrence});answersAt=0;await timeline();const message={queued:'Restore queued.',restored:'Restored from the download archive.'};oaSetStatus('timeline-status',message[r.outcome]?'ok':'error',message[r.outcome]||'This archive restore is unavailable.')}catch(e){oaShowError('timeline-status',e)}finally{button.disabled=false}}
async function undoSetupGrant(undo){try{const r=await call(undo.line?'/activity/rights-changes':'/activity/setup-grants',undo);answersAt=0;await timeline();oaSetStatus('timeline-status','ok',r.message)}catch(e){oaShowError('timeline-status',e)}}
function renderTimeline(){const items=timelineItems(),shown=items.slice(0,timelineShown),keys=timelineKeys(shown);
 renderRequests();
 oaKeyedRows(el('timeline-table').querySelector('tbody'),shown,(item,i)=>keys[i],timelineRow,(tr,item)=>{const values=[activityCap(oaLocalTime(new Date(item.at).toISOString())),item.app,item.what,item.outcome];values.slice(0,2).forEach((v,i)=>{if(tr.children[i].textContent!==v)tr.children[i].textContent=v});if(tr.parts.what.textContent!==values[2])tr.parts.what.textContent=values[2];tr.parts.cap.textContent=item.caption||'';tr.parts.cap.hidden=!item.caption;tr.parts.narrow.textContent=values[3]||'';timelineLast(tr.children[3],item,values[3])});
 const chosen=registered.find(a=>a.program===appFilter);const empty=el('timeline-empty');empty.hidden=items.length>0;empty.textContent='Nothing happened'+(chosen?' with '+activityAppName(chosen):'')+' '+rangeSentence[rangeKey]+'.';
 el('timeline-table').parentNode.hidden=!items.length;el('timeline-more').hidden=items.length<=timelineShown;return items.length}
function renderRange(){const out=el('range');out.replaceChildren();for(const[k,label]of timelineRanges){const b=document.createElement('button');b.type='button';b.textContent=label;b.setAttribute('aria-pressed',String(k===rangeKey));b.onclick=()=>{rangeKey=k;timelineShown=timelinePage;renderRange();const n=renderTimeline();show('range-status','Showing '+rangeSentence[k]+': '+n+(n===1?' event.':' events.'))};out.append(b)}}
async function loadApps(){registered=await oaRegisteredApps();const select=el('app-filter'),current=select.value;select.replaceChildren();const all=document.createElement('option');all.value='';all.textContent='All apps';select.append(all);for(const a of registered){const o=document.createElement('option');o.value=a.program;o.textContent=activityAppName(a);o.title=a.program;select.append(o)}select.value=registered.some(a=>a.program===current)?current:''}
el('app-filter').onchange=()=>{appFilter=el('app-filter').value;timelineShown=timelinePage;const n=renderTimeline();const chosen=registered.find(a=>a.program===appFilter);show('range-status','Showing '+(chosen?activityAppName(chosen):'all apps')+': '+n+(n===1?' event.':' events.'))};
el('timeline-more').onclick=()=>{timelineShown+=timelinePage;renderTimeline();oaSetStatus('timeline-status','ok','Showing older events.')};
// readAudit reads model calls forward from the last cursor. The first pass
// reads to the end, keeping the newest 2,000, so Last hour is current on
// arrival; later passes read a few pages. A gap continues from the oldest
// call still retained.
let auditRead=false;
async function readAudit(){for(let i=0;!auditRead||i<8;i++){const p=await call('/inference/requests?cursor='+auditCursor);if(p.Outcome==='gap'){auditCursor=p.Next;continue}if(p.Outcome!=='page')return p.Outcome;auditEntries.push(...(p.Entries||[]));if(auditEntries.length>2000)auditEntries=auditEntries.slice(-2000);auditCursor=p.Next;if(p.AtEnd||!(p.Entries||[]).length){auditRead=true;break}}return 'page'}
// This is the same service-owned audit, with no separate history or current
// host settings used as historical proof. Incoming remote domain names
// identify the caller, so they never become the execution computer here.
let requestShown=timelinePage,requestHistoryAvailable=false;
function requestName(value,fallback){const name=String(value||'');return !name||/[\\/]|[0-9a-f]{16,}|^computer-[0-9a-f]{8}$|^sha256:|^S-1-|^abstraction\.|\.(exe|app|dll)$/i.test(name)?fallback:name.replace(/[_-]+/g,' ')}
// requestServer names a model server by its upstream project (oaEngineName).
function requestServer(value,fallback){return requestName(value,'')?oaEngineName(value):fallback}
function requestMachine(r){const e=r.Entry;if(r.Placement==='local')return {key:'local',label:'This PC'};if(r.Placement==='hosted')return {key:'hosted',label:'Hosted'};if(r.Placement==='remote')return {key:e.Domain||'remote',label:requestName(e.Domain,'Paired PC')};return {key:'unreported',label:'Not recorded'}}
// requestReadable is a journal record with the time, app and outcome a row
// needs; any other record is left out and counted for the damaged line.
function requestReadable(r){const e=r&&r.Entry;return !!(e&&Number(e.UnixMs)>0&&typeof e.Program==='string')}
function requestNumber(n){return Math.max(0,Math.round(Number(n)||0)).toLocaleString('en-US')}
// requestWhat is the request in words: the app and model, then what it did.
// activityQuiet hides a group that has nothing to show: an empty one takes
// no card. It runs when the page's rows change, never on a timer.
function activityQuiet(){const set=(id,hide)=>{const g=el(id);if(g&&g.hidden!==hide)g.hidden=hide};
 for(const [group,empty] of [['account-work','account-empty'],['notifications','notifiers-empty'],['work','records-empty']]){const e=el(empty);if(e)set(group,!e.hidden)}
 const runs=el('agent-exit-results'),pick=el('agent-exit-agent'),status=el('agent-exit-status');if(runs&&pick&&status)set('agent-exits',runs.hidden&&pick.value==='all'&&/^No runs yet/.test(status.textContent||''))}
if(typeof MutationObserver==='function'&&document.body&&typeof document.body.nodeType==='number'){new MutationObserver(activityQuiet).observe(document.body,{subtree:true,childList:true,characterData:true,attributes:true,attributeFilter:['hidden']});activityQuiet()}
// activityCap starts a table cell with a capital letter.
function activityCap(text){text=String(text||'');return text.charAt(0).toUpperCase()+text.slice(1)}
// activityModelTitles reads the model library once, so requests name each
// model by its title.
const activityModelTitlesRead=call('/inference/library').then(v=>{for(const m of (v&&v.models)||[]){const title=m.title;if(!title)continue;for(const n of [m.key,m.name].concat(m.names||[]))if(n)oaModelTitles[n]=title}try{renderTimeline()}catch(e){console.warn('Activity could not redraw requests with model titles')}}).catch(()=>console.warn('Activity could not read the model titles'));
function requestWhat(r){const e=r.Entry,app=registered.find(a=>sameFile(a.program,e.Program)),who=app?activityAppName(app):e.Route==='remote'?'Remote app':'Unregistered app',model=e.Model?oaModelName(e.Model):'',online=r.Placement==='hosted'?', online':'';const did=Number(e.Images)>0?requestNumber(e.Images)+(Number(e.Images)===1?' picture':' pictures'):Number(e.TokensIn)>0||Number(e.TokensOut)>0?'Read about '+requestWords(e.TokensIn)+' words'+(Number(e.TokensOut)>0?', wrote about '+requestWords(e.TokensOut):''):Number(e.AudioSeconds)>0?requestNumber(e.AudioSeconds)+' seconds of audio':'';const tokens=Number(e.TokensIn)>0||Number(e.TokensOut)>0?'Read '+requestNumber(e.TokensIn)+' tokens, wrote '+requestNumber(e.TokensOut):'';return {head:who+(model?' · '+model+online:''),did,tokens}}
// requestWords is a token count as the words a person reads: about three
// words for four tokens. Every line that uses it says "about".
function requestWords(tokens){return requestNumber(Number(tokens)*0.75)}
// requestSpeed is how fast the answer came: words written a second, or
// seconds a picture; nothing when the record has no time.
function requestSpeed(e){const ms=Number(e.WallMs)||0;if(ms<=0)return 'Not measured';if(Number(e.Images)>0){const each=ms/1000/Number(e.Images);return (each<10?each.toFixed(1).replace(/\.0$/,''):Math.round(each))+' seconds each'}if(Number(e.TokensOut)>0)return 'About '+requestWords(Number(e.TokensOut)*1000/ms)+' words a second';return (ms<10000?(ms/1000).toFixed(1).replace(/\.0$/,''):Math.round(ms/1000))+' seconds'}
let requestBadLogged=0;
function requestDamagedLine(){const bad=auditEntries.filter(r=>!requestReadable(r)).length,line=el('request-damaged');line.hidden=!bad;line.textContent=bad===1?'One record could not be read and is left out.':bad+' records could not be read and are left out.';if(bad&&bad!==requestBadLogged)console.warn('Activity left out '+bad+' model request records it could not read');requestBadLogged=bad}
// requestPaid is the price of one request: Free on this PC or a paired
// one, the host's reported price for an online model, or null when an online
// model reported none.
function requestPaid(r){if(r.Placement!=='hosted')return {free:true};if(r.CostBasis==='subscription')return {plan:true};const c=r.Cost;if(!c||!c.Currency||!(Number(c.Micros)>=0))return null;return {micros:Number(c.Micros),unit:c.Currency}}
function paidText(micros,unit){const v=micros/1e6;if(/^[A-Z]{3}$/.test(unit)){try{return new Intl.NumberFormat(undefined,{style:'currency',currency:unit,maximumFractionDigits:v<1?4:2}).format(v)}catch(e){}}return v.toLocaleString(undefined,{maximumFractionDigits:4})+' '+unit}
function requestCost(r){const p=requestPaid(r);return !p?'No price':p.free?'Free':p.plan?'Subscription, not counted':paidText(p.micros,p.unit)}
// paidSum adds the priced online requests by unit and names the online
// models that reported no price.
function paidSum(rows){const units=new Map(),unpriced=new Set();for(const r of rows){const p=requestPaid(r);if(!p){unpriced.add(r.Entry.Model?oaModelName(r.Entry.Model):'Model not recorded');continue}if(p.free||p.plan)continue;units.set(p.unit,(units.get(p.unit)||0)+p.micros)}const text=[...units].map(([u,m])=>paidText(m,u)).join(' + ');return {text,unpriced:[...unpriced]}}
function paidLine(s){const parts=[s.text||(s.unpriced.length?'':paidText(0,'USD'))];if(s.unpriced.length)parts.push('No price: '+s.unpriced.join(', '));return parts.filter(Boolean).join(' · ')}
function renderPaid(){const day=new Date();day.setHours(0,0,0,0);const week=Date.now()-7*86400e3,ok=auditEntries.filter(requestReadable),line=el('paid-line'),card=el('paid');if(!line||!card)return;card.hidden=!ok.some(r=>r.Placement==='hosted');if(card.hidden)return;
 const today=paidSum(ok.filter(r=>r.Entry.UnixMs>=day.getTime())),seven=paidSum(ok.filter(r=>r.Entry.UnixMs>=week)),none=paidText(0,'USD');
 line.textContent='Today '+(today.text||none)+' · This week '+(seven.text||none)+(seven.unpriced.length?' · No price: '+seven.unpriced.join(', '):'')}
// renderToday writes today's count of model requests into the list's caption.
function renderToday(){const d=new Date();d.setHours(0,0,0,0);const n=auditEntries.filter(r=>requestReadable(r)&&r.Entry.UnixMs>=d.getTime()).length,cap=el('requests-caption');if(cap)cap.textContent=requestNumber(n)+(n===1?' request':' requests')+' today. Models on this PC are free.'}
function requestRows(){const since=rangeSince(rangeKey),chosen=registered.find(a=>a.program===appFilter);return auditEntries.filter(r=>requestReadable(r)&&r.Entry.UnixMs>=since&&(!chosen||sameFile(chosen.program,r.Entry.Program))).slice().sort((a,b)=>b.Entry.UnixMs-a.Entry.UnixMs)}
function requestOptions(id,all,rows,key,label){const select=el(id),prior=select.value,options=new Map();for(const row of rows)options.set(key(row),label(row));select.replaceChildren();const first=document.createElement('option');first.value='';first.textContent=all;select.append(first);for(const [value,text]of options){const option=document.createElement('option');option.value=value;option.textContent=text;select.append(option)}select.value=options.has(prior)?prior:''}
function renderRequests(){const rows=requestRows();requestOptions('request-machine','All PCs',rows,r=>requestMachine(r).key,r=>requestMachine(r).label);requestOptions('request-model','All models',rows,r=>r.Entry.Model||'unreported',r=>r.Entry.Model?oaModelName(r.Entry.Model):'Not recorded');requestOptions('request-outcome','All results',rows,r=>r.Entry.Outcome||'unknown',r=>callResult[r.Entry.Outcome]||'Other outcome');
 const filtered=rows.filter(r=>(!el('request-machine').value||requestMachine(r).key===el('request-machine').value)&&(!el('request-model').value||(r.Entry.Model||'unreported')===el('request-model').value)&&(!el('request-outcome').value||(r.Entry.Outcome||'unknown')===el('request-outcome').value)),shown=filtered.slice(0,requestShown);
 oaKeyedRows(el('request-table').querySelector('tbody'),shown,r=>String(r.Entry.Sequence)+'\n'+r.Entry.UnixMs+'\n'+r.Entry.Operation,()=>{const row=document.createElement('tr');for(let i=0;i<4;i++)row.append(document.createElement('td'));const head=document.createElement('div'),did=document.createElement('div'),narrow=document.createElement('div');did.className='oa-row-caption';narrow.className='oa-row-caption oa-narrow-only';row.children[1].append(head,did,narrow);row.parts={head,did,narrow};return row},(row,r)=>{const e=r.Entry,what=requestWhat(r);row.children[0].textContent=activityCap(oaLocalTime(new Date(e.UnixMs).toISOString()));row.parts.head.textContent=what.head;row.parts.did.textContent=what.did;row.parts.did.title=what.tokens||'';row.parts.did.hidden=!what.did;row.parts.did.textContent=[what.did,requestSpeed(e)].filter(Boolean).join(' · ');row.parts.did.hidden=false;row.children[2].textContent=requestCost(r);row.children[3].textContent=callResult[e.Outcome]||'Other outcome';row.parts.narrow.textContent=row.children[2].textContent+' · '+row.children[3].textContent;row.children[2].className='oa-wide-only';row.children[3].className='oa-wide-only'});
 el('request-table').parentNode.hidden=!shown.length;el('request-empty').hidden=shown.length>0;el('request-empty').textContent=requestHistoryAvailable?'No model requests match these filters.':'Model requests are unavailable right now.';el('request-more').hidden=filtered.length<=requestShown;el('request-tech').hidden=!shown.length;el('request-details').textContent=shown.length?JSON.stringify(shown,null,2):'';requestDamagedLine();renderToday();renderPaid()
}
for(const id of ['request-machine','request-model','request-outcome'])el(id).onchange=()=>{requestShown=timelinePage;renderRequests()};
el('request-more').onclick=()=>{requestShown+=timelinePage;renderRequests()};
// readOwner reads one owner's events from its first page until they reach
// back 7 days or the owner has no more, at most 8 pages of 64. A list that
// changed while paging (gap, stale) reads once more from the start. An
// owner too old to keep the list (unsupported) lists nothing.
async function readOwner(path){const back=Date.now()-7*86400e3;for(let attempt=0;attempt<2;attempt++){let cursor='',events=[],changed=false;
 for(let i=0;i<8;i++){const p=await call(path+'?cursor='+encodeURIComponent(cursor));if(p.outcome==='gap'||p.outcome==='stale'){changed=true;break}if(p.outcome==='unsupported')return {outcome:'page',events:[],since:0};if(p.outcome!=='page')return {outcome:p.outcome};const page=p.events||[];events.push(...page);if(p.complete||!p.next||!page.length||page[page.length-1].at<back)return {outcome:'page',events,since:p.completeSince||0};cursor=p.next}
 if(!changed)return {outcome:'page',events,since:0}}return {outcome:'gap'}}
// timelineReads read one timeline section each, named as /activity/changes
// names them. Each keeps its last good list when a read answers otherwise.
let answersSince=0,startsSince=0;
const timelineReads={answers:async()=>{const a=await readOwner('/activity/answers');if(a.outcome==='page'){answers=a.events;answersSince=a.since||0}return a.outcome},
 starts:async()=>{const s=await readOwner('/activity/starts');if(s.outcome==='page'){starts=s.events;startsSince=s.since||0}return s.outcome},
 grants:async()=>{const g=await call('/activity/setup-grants');if(g.outcome==='page')setupGrants=g.events||[];return 'page'},
 'app-requests':async()=>{const q=await call('/activity/app-requests');if(q.outcome==='page')appRequestLines=q.events||[];return 'page'},
 elevated:async()=>{try{const v=await call('/activity/elevated');if(v.outcome==='page')elevatedLines=v.events||[]}catch(e){elevatedLines=[]}return 'page'},
 memory:async()=>{try{const v=await call('/activity/memory');if(v.outcome==='page')memoryLines=v.events||[]}catch(e){memoryLines=[]}return 'page'},
 storage:async()=>{try{const v=await call('/activity/storage');storageLines=v.outcome==='page'?v.events||[]:[]}catch(e){storageLines=[]}return 'page'}};
const timelineSections=['requests',...Object.keys(timelineReads)];
const timelineOutcome={forbidden:'You hold no rule to read this; nothing was listed.',unavailable:'The runtime could not answer right now.',gap:'The list kept changing; it reads again shortly.'};
// timelineProblems keeps each section's last problem, so a section that did
// not change keeps its sentence.
const timelineProblems={};
async function timeline(sections=timelineSections){for(const section of sections){if(!timelineSections.includes(section))continue;try{const o=section==='requests'?await readAudit():await timelineReads[section]();if(section==='requests'){requestHistoryAvailable=o==='page';if(!requestHistoryAvailable){auditEntries=[];auditCursor=0;auditRead=false;oaSetStatus('request-status','error',o==='forbidden'?'This Panel may not read model requests.':'Model requests are unavailable right now.')}else oaSetStatus('request-status','idle','')}timelineProblems[section]=o!=='page'?timelineOutcome[o]||'The runtime answered '+String(o).replace(/_/g,' ')+'.':''}catch(e){if(section==='requests'){requestHistoryAvailable=false;auditEntries=[];auditCursor=0;auditRead=false;oaShowError('request-status',e)}timelineProblems[section]=e.message||String(e)}}ownerSince=Math.max(answersSince,startsSince);renderTimeline();const problems=Object.values(timelineProblems).filter(Boolean);if(problems.length)oaShowError('timeline-status',problems.join(' '));else oaSetStatus('timeline-status','ok',ownerSince>rangeSince(rangeKey)?'Answers and app starts before '+oaLocalTime(new Date(ownerSince).toISOString())+' are no longer kept.':'')}

// --- Downloads and background work every app started: one row per unit of
// work, a job with the jobs it started or one group of jobs (abstraction-job
// JOB-Y10), with its rolled-up progress. A unit of several jobs opens to
// list them, read when it opens and again while it stays open. ---
let accountCursor='',accountPages=1;const accountText={forbidden:'You hold no rule for this; nothing was listed or changed.',unavailable:'The runtime could not obtain a decision; nothing was listed or changed. Try again.',gap:'The jobs changed while listing; they read again shortly.',invalid:'The job service rejected this request.',unknown:'No job has this id.'};
async function accountCancel(row,id){try{const r=await call('/account-work',{operation:id});row.status.textContent=r.Outcome==='requested'?'Cancellation requested; the program that submitted it sees the end.':r.Outcome==='already_terminal'?'Already finished.':(accountText[r.Outcome]||'OpenAbstractions jobs answered '+r.Outcome+'.')}catch(e){row.status.textContent=e.message||String(e)}}
const accountRows=new Map();
// jobFinished is a job state that has nothing left to cancel.
function jobFinished(s){return ['complete','failed','cancelled'].includes(String(s.State||''))}
// jobStateText reads a job's state in words (architect ruling 2026-11-09,
// second block); a state this page does not know reads in words with a
// leading capital.
const jobStates={pending:'Waiting to start',running:'Running',transferred:'Done; result not collected',complete:'Done',failed:'Failed',cancelled:'Cancelled',accepted:'Accepted',cancelling:'Cancelling'};
function jobStateText(state){const word=String(state||'');return Object.prototype.hasOwnProperty.call(jobStates,word)?jobStates[word]:oaNameWords(word)}
// jobPercent is a running job's or unit's progress in words, or nothing.
function jobPercent(s){const total=Number((s.Progress&&s.Progress.Total)||0),done=Number((s.Progress&&s.Progress.Done)||0);return total>0&&s.State==='running'?' · '+Math.floor(Math.min(done,total)*100/total)+'%':''}
// unitCaption is a unit's state in words, with its count of jobs when it
// holds more than one, and its progress while it runs.
function unitCaption(u){const n=Number(u.Operations||1);return jobStateText(u.State)+(n>1?' · '+n+(u.Complete===false?'+':'')+' jobs':'')+jobPercent(u)+jobWaiting(u)}
// unitBar shows a unit's rolled-up progress while it runs.
function unitBar(row,u){const total=Number((u.Progress&&u.Progress.Total)||0),done=Number((u.Progress&&u.Progress.Done)||0);row.bar.hidden=u.State!=='running'||total<=0;if(total>0){row.bar.max=total;row.bar.value=Math.max(0,Math.min(done,total))}}
// unitExpander is the row of a unit of several jobs: its header holds the
// label, caption, status line, progress bar and Cancel, and its body the jobs.
function unitExpander(label,caption,title){const node=(tag,cls)=>{const n=document.createElement(tag);if(cls)n.className=cls;return n};const row=node('details','oa-expander'),summary=node('summary'),text=node('span','oa-row-text'),l=node('span','oa-row-label'),c=node('span','oa-row-caption'),status=node('span','oa-status'),control=node('span','oa-row-control'),chevron=node('span','oa-row-chevron'),body=node('div','oa-expander-body');
 status.setAttribute('role','status');status.setAttribute('aria-live','polite');chevron.setAttribute('aria-hidden','true');text.append(l,c,status);summary.append(text,control,chevron);row.append(summary,body);
 Object.assign(row,{status,control,label:l,caption:c,body,text});setRowText(row,label,caption,title);row.addEventListener('toggle',()=>row.open?unitRead(row):undefined);return row}
// unitNodeRow is one job of an open unit, its text indented by its depth.
function unitNodeRow(n){const s=n.Snapshot||{};const row=workRow(s.Label||'Unlabelled job',jobStateText(s.State)+jobPercent(s)+jobWaiting(s),(s.Receipt||{}).OperationID);
 const indent=(24*Number(n.Depth||0))+'px',text=row.children[0];if(text.style)text.style.marginLeft=indent;else text.style={marginLeft:indent};return row}
function unitNote(text){const p=document.createElement('p');p.className='oa-status';p.textContent=text;return p}
async function unitRead(row){const id=row.unit.Head;try{const t=await call('/account-work?unit='+encodeURIComponent(id));if(t.Outcome!=='observed'){row.body.replaceChildren(unitNote(accountText[t.Outcome]||'The job service answered '+t.Outcome+'.'));return}
 const rows=(t.Nodes||[]).map(unitNodeRow);if(!t.Complete)rows.push(unitNote('Showing the first '+rows.length+' jobs.'));row.body.replaceChildren(...rows)}catch(e){row.body.replaceChildren(unitNote(e.message||String(e)))}}
function accountRow(u){const id=u.Head,label=u.Label||'Unlabelled job',many=Number(u.Operations||1)>1;let row=accountRows.get(id);if(row&&row.many!==many){accountRows.delete(id);row=null}
 if(!row){row=many?unitExpander(label,unitCaption(u),id):workRow(label,unitCaption(u),id);row.many=many;row.bar=document.createElement('progress');row.bar.hidden=true;(many?row.text:row.label.parentNode).append(row.bar);row.cancel=rowButton(row,'Cancel',e=>{if(e&&e.preventDefault)e.preventDefault();return accountCancel(row,id)});accountRows.set(id,row)}else setRowText(row,label,unitCaption(u),id);
 row.unit=u;unitBar(row,u);row.cancel.hidden=jobFinished(u);if(many&&row.open)unitRead(row);return row}
// accountList reads the first page (more=false, live) or the next one
// (more=true, Show more).
async function accountList(more){try{const p=await call('/account-work?cursor='+encodeURIComponent(more?accountCursor:''));if(p.Outcome!=='page'){if(!more){oaPlaceRows(el('account'),[]);accountRows.clear()}oaSetStatus('account-status','ok',accountText[p.Outcome]||'The job service answered '+p.Outcome+'.');el('account-more').hidden=true;el('account-empty').hidden=true;return}accountCursor=p.Next;const rows=(p.Units||[]).map(accountRow);if(more){el('account').append(...rows);accountPages++;oaSetStatus('account-status','ok',rows.length?'Showing more work.':'No more work to show.')}else{oaPlaceRows(el('account'),rows);for(const id of [...accountRows.keys()])if(!rows.includes(accountRows.get(id)))accountRows.delete(id);accountPages=1;oaSetStatus('account-status','ok','')}
 el('account-empty').hidden=el('account').children.length>0;el('account-more').hidden=!!p.Complete||!p.Units||!p.Units.length}catch(e){fail('account-status',e)}}
el('account-more').onclick=()=>accountList(true);

// --- Work this Panel started. ---
let cursor='',inventoryPages=1;
// jobWaiting names what a job waits for in words; a reason this page does
// not know reads "waiting".
const jobWaits={'network:metered':'waiting for an unmetered network','model:loading':'loading the model'};
function jobWaiting(s){return s.Waiting?' ('+(Object.prototype.hasOwnProperty.call(jobWaits,s.Waiting)?jobWaits[s.Waiting]:'waiting')+')':''}
function jobLabel(s){return (s.Label?s.Label+(s.LabelDerived?' (derived)':''):'Unlabelled job')+jobWaiting(s)}
const cancelOutcomeText={requested:'Cancellation requested; the program that submitted it sees the end.',already_terminal:'Nothing to cancel; this job has finished.',forbidden:'You are not authorized to cancel this; nothing was changed.',unavailable:'The job service could not complete this; try again.',unsupported:'This runtime does not support canceling this way.',unknown:'No job has this id.'};
function jobActionSentence(action,r){if(action==='cancel')return cancelOutcomeText[r.Outcome]||'The job service answered '+r.Outcome+'.';if(r.Outcome!=='observed'||!r.Snapshot)return cancelOutcomeText[r.Outcome]||'The job service answered '+r.Outcome+'.';return 'State: '+jobStateText(r.Snapshot.State)+'.'}
async function downloadWorkResult(row,b){
 const snap=row.snapshot;
 const q=new URLSearchParams({key:snap.Receipt.Identity.Key,epoch:snap.Receipt.Identity.HistoryEpoch,owner:b.history.LogicalOwner,endpoint:b.endpoint});
 const path='/result?'+q;
 row.status.textContent='Downloading the result.';
 try{
  const reply=await fetch(path,{headers:{'X-Panel-Key':key}});
  if(!reply.ok||reply.headers.get('Content-Type')!=='application/octet-stream'){row.status.textContent='This result is unavailable.';return}
  oaSavePanelBlob(await reply.blob(),'operation-result.bin');
  row.status.textContent='The result is in your downloads.';
 }catch(e){row.status.textContent='The result could not be downloaded.'}
}
const inventoryRows=new Map();
function inventoryRow(s,b){const id=s.Receipt.OperationID,same=s.Receipt.LogicalOwner===b.history.LogicalOwner;let row=inventoryRows.get(id);if(!row){row=workRow('','',id);row.buttons=[];
 for(const action of ['observe','cancel'])row.buttons.push(rowButton(row,action==='observe'?'Check state':'Cancel',async()=>{const snap=row.snapshot;try{row.status.textContent=jobActionSentence(action,await call('/action',{action,endpoint:b.endpoint,owner:b.history.LogicalOwner,identity:snap.Receipt.Identity}))}catch(e){row.status.textContent=e.message||String(e)}}));
 row.buttons.push(rowButton(row,'Download result',()=>downloadWorkResult(row,b)));
 if(!same)row.status.textContent='Another runtime holds this work, so it is read-only here.';inventoryRows.set(id,row)}
 row.snapshot=s;setRowText(row,jobLabel(s),jobStateText(s.State),id);for(const button of row.buttons)button.disabled=!same;row.buttons[1].hidden=jobFinished(s);return row}
async function inventory(more){try{const p=await call('/inventory?cursor='+encodeURIComponent(more?cursor:''));if(p.Outcome!=='page'){oaSetStatus('inventory-status','ok',p.Outcome==='gap'?'The list changed while reading; it reads again shortly.':'The job service answered '+p.Outcome+'.');el('next').hidden=true;return}cursor=p.Next;const b=await bind();const rows=(p.Snapshots||[]).map(s=>inventoryRow(s,b));if(more){el('records').append(...rows);inventoryPages++;oaSetStatus('inventory-status','ok',rows.length?'Showing more work.':'No more work to show.')}else{oaPlaceRows(el('records'),rows);for(const id of [...inventoryRows.keys()])if(!rows.includes(inventoryRows.get(id)))inventoryRows.delete(id);inventoryPages=1;oaSetStatus('inventory-status','ok','')}
 el('records-empty').hidden=el('records').children.length>0;el('next').hidden=!!p.Complete||!rows.length}catch(e){fail('inventory-status',e)}}
el('next').onclick=()=>inventory(true);

// --- Notifications: per-app counts beside the switch (ASK-N6), and the
// notifications the runtime holds now. ---
const notifierRows=new Map();
const notificationStates={scheduled:'Waiting for its job',posted:'Shown',acted:'Chosen',dismissed:'Closed',withdrawn:'Withdrawn',expired:'Expired'};
// notifierFold shows OpenAbstractions' own programs as one row (architect
// ruling 2026-11-09, second block): their week's count summed, off only
// when every one is off, and its switch changes each.
function notifierFold(list){const own=list.filter(n=>n.own);if(!own.length)return list;const merged={key:'own',program:own[0].program,name:'OpenAbstractions',own:true,programs:own,week:own.reduce((sum,n)=>sum+(n.week||0),0),off:own.every(n=>n.off)};const at=list.indexOf(own[0]);return list.filter((n,i)=>!n.own||i===at).map(n=>n.own?merged:n)}
async function notifierSwitch(row,n){const on=n.off;try{for(const one of n.programs||[n])await call('/notifications',{program:one.program,on});row.status.textContent=on?'Notifications from '+n.name+' are on.':'Notifications from '+n.name+' are off; its shown notifications were withdrawn.';await notifications()}catch(e){row.status.textContent=e.message||String(e)}}
function notifierRow(n){const key=n.key||n.program;let row=notifierRows.get(key);const caption=(n.week===1?'1 notification':n.week+' notifications')+' this week'+(n.off?'; turned off':'');if(!row){row=workRow(n.name,caption,n.program);row.button=rowButton(row,'',()=>notifierSwitch(row,row.n));notifierRows.set(key,row)}else setRowText(row,n.name,caption,n.program);row.n=n;row.button.textContent=n.off?'Turn on':'Turn off';return row}
// A shown notification's actions: one button each, sent with the token it was
// shown with through the native click's path (/notifications/act). The
// sentence goes to the row, or to the group once the answered row is gone.
const notificationOpenRows=new Map();
let notificationsFailed=false,notificationsRead=false;
function notificationOpenRow(n){let row=notificationOpenRows.get(n.id);const caption=[n.name,n.body].filter(Boolean).join(' · ');if(!row){row=workRow(n.title,caption,'');notificationOpenRows.set(n.id,row)}else setRowText(row,n.title,caption,'');row.n=n;const actions=JSON.stringify(n.actions);if(row.actions!==actions){row.actions=actions;row.control.replaceChildren();for(const a of n.actions)rowButton(row,a.title,()=>notificationAct(row,a))}return row}
async function notificationAct(row,a){const n=row.n;for(const b of row.control.children)b.disabled=true;let line='',state='ok',operation='';
 try{const r=await call('/notifications/act',{id:n.id,action:a.id,token:n.token});line=r.message;operation=r.operation||''}catch(e){line=oaPlain(e&&e.message||e).line;state='error'}
 await notifications();const now=notificationOpenRows.get(n.id);
 if(now){now.status.textContent=line;for(const b of now.control.children)b.disabled=false}else oaSetStatus('notifications-status',state,line);
 if(operation)await focusJob(operation)}
async function notifications(){try{const v=await call('/notifications');if(v.outcome!=='page'){oaSetStatus('notifications-status','ok','The notification service answered '+v.outcome+'.');return}
 const rows=notifierFold(v.notifiers||[]).map(notifierRow);oaPlaceRows(el('notifiers'),rows);for(const k of [...notifierRows.keys()])if(!rows.includes(notifierRows.get(k)))notifierRows.delete(k);el('notifiers-empty').hidden=rows.length>0;
 const open=(v.notifications||[]).filter(n=>n.actions&&n.actions.length).map(notificationOpenRow);oaPlaceRows(el('notifications-open'),open);for(const k of [...notificationOpenRows.keys()])if(!open.includes(notificationOpenRows.get(k)))notificationOpenRows.delete(k);
 const body=el('notifications-table').querySelector('tbody');body.replaceChildren();for(const n of v.notifications||[]){const tr=document.createElement('tr');const state=(notificationStates[n.state]||n.state)+(n.action?': '+n.action:'');for(const value of [n.at?activityCap(oaLocalTime(new Date(n.at).toISOString())):'',n.name,n.title,state]){const td=document.createElement('td');td.textContent=value;tr.append(td)}body.append(tr)}
 el('notifications-table').hidden=!(v.notifications||[]).length;
 // A reread clears only a failure's sentence, so an action's sentence stays.
 if(notificationsFailed||!notificationsRead){notificationsFailed=false;notificationsRead=true;oaSetStatus('notifications-status','ok','')}}catch(e){notificationsFailed=true;fail('notifications-status',e)}}
// A notification's Open Activity action opens this page at its job's row,
// from a native click (the operation query) or from its button here.
const focusOperation=new URLSearchParams(location.search).get('operation')||'';
let focused=false;
// A job inside a unit focuses its unit's row, found through the unit's head.
async function focusJob(operation){let row=accountRows.get(operation);if(!row){try{const t=await call('/account-work?unit='+encodeURIComponent(operation));if(t.Outcome==='observed'&&t.Nodes&&t.Nodes.length)row=accountRows.get(t.Nodes[0].Snapshot.Receipt.OperationID)}catch(e){}}if(!row){oaSetStatus('account-status','ok','The job this notification named is not in the current list.');return false}row.setAttribute('aria-current','true');row.scrollIntoView({block:'center'});row.status.textContent='This is the job the notification named.';return true}
async function focusRow(){if(!focusOperation||focused)return;focused=await focusJob(focusOperation)}
// The page follows its sections through one long-poll to this Panel
// (/activity/changes, activity_changes.go), which waits on each section's
// own source and names the sections that changed. Each named section reads
// once. A hidden page keeps the names and reads them when it is shown. A
// list the person paged through with Show more keeps its pages until reload.
function readMessages(){return Promise.all([readMessageActivity(),readMessageLoopSettings()])}
const sectionReads={messages:readMessages,exits:refreshAgentExits,account:()=>accountPages===1?accountList(false):null,inventory:()=>inventoryPages===1?inventory(false):null,notifications:()=>notifications()};
const allSections=[...timelineSections,...Object.keys(sectionReads)];
async function readSections(names){const reads=[];const shown=names.filter(n=>timelineSections.includes(n));if(shown.length)reads.push(timeline(shown));for(const n of names)if(sectionReads[n])reads.push(Promise.resolve(sectionReads[n]()));await Promise.all(reads.map(r=>r.catch(()=>{})))}
let workBusy=false,changesAfter='';const pendingSections=new Set();
async function flushSections(){if(workBusy||document.visibilityState!=='visible'||!pendingSections.size)return;workBusy=true;const names=[...pendingSections];pendingSections.clear();try{await readSections(names)}finally{workBusy=false}flushSections()}
function changesRequest(wait){return call('/activity/changes',{after:changesAfter,wait_ms:wait,agent:agentExitFilter()})}
// followChanges asks again as soon as an answer arrives. A Panel that did
// not answer is asked again after five seconds.
async function followChanges(){for(;;){const sent=changesAfter;let r;try{r=await changesRequest(25000)}catch(e){await new Promise(done=>setTimeout(done,5000));continue}if(changesAfter===sent)changesAfter=r.after||'';for(const n of r.sections||[])pendingSections.add(n);flushSections()}}
document.addEventListener('visibilitychange',flushSections);
renderRange();
workBusy=true;
// The first answer fixes where the follow starts, before the first reads.
var workReady=loadApps().then(()=>changesRequest(0).then(r=>{changesAfter=r.after||''},()=>{})).then(()=>Promise.all([timeline(),readMessages(),readAgentExits(),accountList(false).then(focusRow),inventory(false),notifications()])).finally(()=>{workBusy=false;flushSections();followChanges()});
// The page is ready for screenshots once its first reads finish, whether
// they succeeded or failed (oaReady, panel_shell.go).
workReady.catch(()=>{}).finally(()=>oaReady());
// A runtime that comes back starts the follow over, so a source that had
// refused is waited on again.
if(typeof oaOnRuntimeBack==='function')oaOnRuntimeBack(()=>{changesAfter='';for(const n of allSections)pendingSections.add(n);flushSections()});
`

// requestSelectionScript words a model request's Selection cell. An explicit
// request whose served model differs from the asked one names the asked model,
// written by name the way the model columns write theirs.
const requestSelectionScript = `
function requestSelection(r,server,name){const e=r.Entry||{};
if(r.Selection==='preferred_route_unavailable')return 'Preferred route unavailable'+((r.UnavailableHosts||[]).length?' ('+r.UnavailableHosts.map(server).join(', ')+')':'');
if(r.Selection==='preferred')return 'Preferred model';
if(r.Selection==='explicit_model')return r.PreferredModel&&e.Model&&r.PreferredModel.toLowerCase()!==e.Model.toLowerCase()?'Substituted for '+name(r.PreferredModel):'Asked for this model';
return r.Selection?String(r.Selection).replace(/_/g,' '):'Not recorded'}
`
