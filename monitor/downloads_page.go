package main

// downloadsPage is the Panel's Downloads page
// (decisions/RULINGS-2026-11-23-downloads-page.md, ruling 6): one row per
// download the runtime's download operator lists (abstraction-download
// DL-O2), naming the app that asked, its class, progress, rate, time left and
// the service's reason, or the service's failure message.
// A grouped install is one row that opens to its files through
// /account-work?unit= (JOB-Y10). Pause, Resume, Cancel and Download now act on
// the row's head (JOB-A21, DL-O3) and write one sentence to the row. The list
// reads on arrival, each second while a live row shows, and every five
// seconds otherwise. A runtime without the download operator lists
// Activity's units of work, with Cancel only (downloads_panel.go).
var downloadsPage = pageOwnsReady(oaPageHead("downloads", "Downloads", "Downloads that apps and OpenAbstractions asked for.")) +
	runtimeGroup(oaGroup("downloads", "All downloads", "",
		oaStatus("downloads-status"),
		`<p class="oa-row-caption" id="downloads-archive" hidden></p>`,
		`<p class="oa-empty" id="downloads-empty" hidden>No downloads right now.</p><div id="downloads-list"></div>`,
		`<button id="downloads-more" type="button" data-status="downloads-status" hidden>Show earlier</button><button id="downloads-clear" type="button" data-status="downloads-status" hidden>Clear finished</button>`)) +
	`<script>` + serviceCommonScript + downloadsScript + `</script>`

const downloadsScript = `
// dlNode builds one element with an optional shell class.
function dlNode(tag,cls){const n=document.createElement(tag);if(cls)n.className=cls;return n}
// dlFinished is a state with nothing left to pause, raise or cancel.
function dlFinished(r){return ['complete','failed','cancelled'].includes(String(r.State||''))}
// dlLive is a row whose buttons apply: unfinished, with no cancellation asked.
function dlLive(r){return !dlFinished(r)&&!r.CancellationRequested}
const dlStates={pending:'Waiting',accepted:'Waiting',running:'Downloading',transferred:'Downloaded',complete:'Done',failed:'Failed',cancelled:'Cancelled',cancelling:'Cancelling'};
// dlStateText is a state in words; a state this page does not know reads in
// words with a leading capital.
function dlStateText(r){if(!dlFinished(r)&&r.CancellationRequested)return 'Cancelling';const w=String(r.State||'');return Object.prototype.hasOwnProperty.call(dlStates,w)?dlStates[w]:oaNameWords(w)}
// dlPercent is an unfinished row's progress once it has started and until
// every byte is in, when the row names its step instead; nothing
// when its total is unknown.
function dlPercent(r){const p=r.Progress||{},total=Number(p.Total||0),done=Number(p.Done||0);return total>0&&done<total&&!dlFinished(r)&&(done>0||r.State==='running')?Math.floor(Math.min(done,total)*100/total)+'%':''}
// dlRate reads bytes per second in the Panel's byte units.
function dlRate(n){n=Number(n||0);return n>0?oaBytes(n)+'/s':''}
// dlLeft reads the download's seconds left: seconds under two minutes, then
// whole minutes, then hours and minutes. Zero means unknown.
function dlLeft(s){s=Math.ceil(Number(s||0));if(s<=0)return '';if(s<120)return s+' s left';const m=Math.ceil(s/60);if(m<120)return m+' min left';const h=Math.floor(m/60),rest=m%60;return h+' h'+(rest?' '+rest+' min':'')+' left'}
// dlClass names a class other than normal (DL-R52) with a leading capital.
function dlClass(r){const c=String(r.ScheduleClass||'');return !c||c==='normal'?'':oaNameWords(c)}
// dlCaption is a row's caption: its app and class, then its reason or state,
// progress, rate and time left. A failed row, and a live one retrying after
// a failure, read the download's failure message, which for an egress refusal
// is the rule's plain reason (DL-G8).
function dlFailure(r){return String((r.Failure||{}).Message||'').trim()}
function dlCaption(r){const parts=[r.ApplicationTitle||'',dlClass(r)];
 if(r.State==='failed')parts.push('Failed',dlFailure(r),dlWhen(r));
 else if(dlLive(r)){parts.push(r.Reason||dlStateText(r),dlPercent(r),dlRate(r.BytesPerSecond),dlLeft(r.SecondsLeft),dlFailure(r))}
 else parts.push(dlStateText(r),dlPercent(r),dlWhen(r));
 return parts.filter(Boolean).join(' · ')}
function dlSetText(row,label,caption,title){row.label.textContent=label;row.label.title=title||'';row.caption.textContent=caption||'';row.caption.hidden=!caption}
// dlBar shows an unfinished row's progress once it has started, when its
// total is known.
function dlBar(row,r){const p=r.Progress||{},total=Number(p.Total||0),done=Number(p.Done||0);row.bar.hidden=!dlPercent(r);if(total>0){row.bar.max=total;row.bar.value=Math.max(0,Math.min(done,total))}}

// Each action's outcome in one sentence (OperatorIntentOutcome, and
// CancelOperation's outcomes).
const dlSaid={
 requested:{pause:'Pause requested.',resume:'Resume requested.',cancel:'Cancellation requested; the app that asked for it sees the end.',raise:'This download goes ahead of the others now.'},
 unsupported:{pause:'This download cannot be paused; nothing was changed.',resume:'This download cannot be resumed; nothing was changed.',cancel:'This download cannot be cancelled; nothing was changed.',raise:'This download cannot be moved ahead; nothing was changed.'},
 already_terminal:'Already finished; nothing was changed.',
 cancel_requested:'Cancellation was already requested; nothing was changed.',
 unknown:'The runtime no longer holds this download.',
 forbidden:'You hold no rule for this; nothing was changed.',
 invalid:'The runtime rejected this request.',
 unavailable:'The runtime could not obtain an outcome; nothing was changed. Try again.'};
function dlSentence(action,outcome){const s=dlSaid[outcome];if(!s)return 'The runtime gave an answer this Panel does not know; nothing may have changed.';return typeof s==='string'?s:s[action]}
async function dlAct(row,action){const id=row.download.Head;try{const r=await call('/downloads/rows',{operation:id,action});row.status.textContent=dlSentence(action,r.Outcome)}catch(e){row.status.textContent=oaPlain(e&&e.message||e).line}await dlRead()}

// dlRow builds a row: a plain row for one download, an expander for a
// grouped install. Both hold the label, caption, progress bar, buttons and
// the status line each button writes.
function dlRow(r,many){let row;
 if(many){row=dlNode('details','oa-expander');const summary=dlNode('summary'),text=dlNode('span','oa-row-text'),chevron=dlNode('span','oa-row-chevron');row.body=dlNode('div','oa-expander-body');row.status=dlNode('span','oa-status');row.control=dlNode('span','oa-row-control');chevron.setAttribute('aria-hidden','true');row.text=text;summary.append(text,row.control,chevron);row.append(summary,row.body);row.addEventListener('toggle',()=>row.open?dlUnit(row):undefined)}
 else{row=dlNode('div','oa-row');row.text=dlNode('div','oa-row-text');row.control=dlNode('div','oa-row-control');row.status=dlNode('p','oa-status');row.append(row.text,row.control,row.status)}
 row.status.setAttribute('role','status');row.status.setAttribute('aria-live','polite');
 row.label=dlNode('span','oa-row-label');row.caption=dlNode('span','oa-row-caption');row.bar=document.createElement('progress');row.bar.hidden=true;
 row.text.append(row.label,row.caption,row.bar);if(many)row.text.append(row.status);
 row.many=many;row.buttons={};
 for(const [action,text] of [['pause','Pause'],['resume','Resume'],['raise','Download now'],['cancel','Cancel'],['remove','Remove from list']]){const b=document.createElement('button');b.type='button';b.textContent=text;b.onclick=e=>{if(e&&e.preventDefault)e.preventDefault();return action==='remove'?dlRemove([row.download.Head]):dlAct(row,action)};row.control.append(b);row.buttons[action]=b}
 return row}
// The Panel keeps its own view of this list: heads removed with Remove from
// list, at most 256 and pruned of heads the runtime no longer lists, and the
// time Clear finished cleared through. Neither changes a job or a file.
const dlRemovedKey='oa.downloads.removed',dlClearedKey='oa.downloads.cleared';
function dlRemoved(){try{return new Set(JSON.parse(localStorage.getItem(dlRemovedKey)||'[]'))}catch(e){return new Set()}}
function dlCleared(){try{return Number(localStorage.getItem(dlClearedKey)||0)}catch(e){return 0}}
function dlKeep(key,value){try{localStorage.setItem(key,value)}catch(e){}}
function dlTime(r){const t=Date.parse(r.UpdatedAt||'');return isNaN(t)?0:t}
function dlHidden(r,removed,cleared){return dlFinished(r)&&(removed.has(r.Head)||(cleared>0&&dlTime(r)<=cleared))}
async function dlRemove(heads){const s=dlRemoved();for(const h of heads)s.add(h);dlKeep(dlRemovedKey,JSON.stringify([...s].slice(-256)));await dlRead()}
async function dlClear(){const times=[...dlRowsByHead.values()].map(r=>r.download).filter(dlFinished).map(dlTime);dlKeep(dlClearedKey,String(Math.max(Date.now(),...times)));await dlRead()}
// dlOrder puts work in progress first, then finished rows newest first.
function dlOrder(rows){return rows.map((r,i)=>[r,i]).sort((a,b)=>(dlFinished(a[0])-dlFinished(b[0]))||(dlFinished(a[0])?dlTime(b[0])-dlTime(a[0]):0)||(a[1]-b[1])).map(p=>p[0])}
// dlWindowMs is how far back finished rows show before Show earlier.
const dlWindowMs=30*24*3600*1000;let dlOlder=false;let dlHasOlder=false;
function dlRecent(r){return dlOlder||!dlFinished(r)||!dlTime(r)||Date.now()-dlTime(r)<=dlWindowMs}
// dlWhen is a finished row's time in words.
function dlWhen(r){const t=dlTime(r);if(!t)return '';const d=new Date(t);return 'Finished '+d.toLocaleString('en-US',{month:'short',day:'numeric',hour:'numeric',minute:'2-digit'})}
const dlRowsByHead=new Map();
let dlActivity=false;
// dlShow writes one row: an existing row keeps its element, its status line
// and an open group's files.
function dlShow(r){const many=Number(r.Operations||1)>1;let row=dlRowsByHead.get(r.Head);if(row&&row.many!==many){dlRowsByHead.delete(r.Head);row=null}
 if(!row){row=dlRow(r,many);dlRowsByHead.set(r.Head,row)}
 row.download=r;dlSetText(row,r.Label||'Unlabelled download',dlCaption(r),r.Head);dlBar(row,r);
 const live=dlLive(r),full=live&&!dlActivity;
 row.buttons.pause.hidden=!full||!!r.Paused;row.buttons.resume.hidden=!full||!r.Paused;row.buttons.raise.hidden=!full||!!r.Paused||!!r.Raised;row.buttons.cancel.hidden=!live;row.buttons.remove.hidden=!dlFinished(r);
 if(many&&row.open)dlUnit(row);return row}
// dlUnit reads an open group's files (ReadAccountUnit), each indented by its depth.
function dlNote(text){const p=dlNode('p','oa-status');p.textContent=text;return p}
async function dlUnit(row){try{const t=await call('/account-work?unit='+encodeURIComponent(row.download.Head));if(t.Outcome!=='observed'){row.body.replaceChildren(dlNote(dlSentence('',t.Outcome)));return}
 const rows=(t.Nodes||[]).map(n=>{const s=n.Snapshot||{},file=dlNode('div','oa-row'),text=dlNode('div','oa-row-text'),label=dlNode('span','oa-row-label'),caption=dlNode('span','oa-row-caption');label.textContent=s.Label||'Unlabelled file';label.title=(s.Receipt||{}).OperationID||'';caption.textContent=[dlStateText(s),dlPercent(s)].filter(Boolean).join(' · ');text.append(label,caption);const indent=(24*Number(n.Depth||0))+'px';if(text.style)text.style.marginLeft=indent;else text.style={marginLeft:indent};file.append(text);return file});
 if(!t.Complete)rows.push(dlNote('Showing the first '+rows.length+' files.'));row.body.replaceChildren(...rows)}catch(e){row.body.replaceChildren(dlNote(oaPlain(e&&e.message||e).line))}}

// Reading the list: every page the runtime lists, on arrival and live, so
// the order covers all of them. Show earlier adds finished rows past 30 days.
const dlListed={forbidden:'You hold no rule to read downloads; nothing was listed.',unavailable:'The runtime could not obtain an outcome; nothing was listed. Try again.',gap:'The downloads changed while listing; they read again shortly.',invalid:'The runtime rejected this request.'};
const dlMaxPages=256;
let dlAnyLive=false,dlBusy=false;
// dlReadAll reads each page in turn; a refused page ends the read with its answer.
async function dlReadAll(){const all=[];let cursor='',activity=false;for(let i=0;i<dlMaxPages;i++){const p=await call('/downloads/rows?cursor='+encodeURIComponent(cursor));if(p.Outcome!=='page')return p;activity=activity||!!p.Activity;all.push(...(p.Rows||[]));if(p.Complete||!p.Next)return {Outcome:'page',Rows:all,Complete:!!p.Complete,Activity:activity};cursor=p.Next}return {Outcome:'page',Rows:all,Complete:false,Activity:activity}}
async function dlRead(){try{const p=await dlReadAll();dlActivity=!!p.Activity;
 if(p.Outcome!=='page'){oaPlaceRows(el('downloads-list'),[]);dlRowsByHead.clear();dlAnyLive=false;oaSetStatus('downloads-status','ok',dlListed[p.Outcome]||'The runtime gave an answer this Panel does not know.');el('downloads-more').hidden=true;el('downloads-empty').hidden=true;return}
 const removed=dlRemoved(),cleared=dlCleared(),all=p.Rows||[];if(p.Complete){const heads=new Set(all.map(r=>r.Head)),kept=[...removed].filter(h=>heads.has(h));if(kept.length<removed.size)dlKeep(dlRemovedKey,JSON.stringify(kept))}const shown=dlOrder(all.filter(r=>!dlHidden(r,removed,cleared))),listed=shown.filter(dlRecent);dlHasOlder=listed.length<shown.length;const rows=listed.map(dlShow);el('downloads-clear').hidden=!listed.some(dlFinished);
 oaPlaceRows(el('downloads-list'),rows);for(const id of [...dlRowsByHead.keys()])if(!rows.includes(dlRowsByHead.get(id)))dlRowsByHead.delete(id);dlAnyLive=all.some(dlLive);oaSetStatus('downloads-status','ok',dlActivity?'This runtime lists its background work without apps, speeds or times.':'');
 el('downloads-empty').hidden=el('downloads-list').children.length>0;el('downloads-more').hidden=!dlHasOlder}catch(e){fail('downloads-status',e)}}
el('downloads-more').onclick=()=>{dlOlder=true;return dlRead()};
// dlArchive says where downloads are also saved, with Change opening the
// setting in Settings. Without an archive the line stays hidden.
async function dlArchive(){try{const s=await call('/settings/archive'),line=el('downloads-archive');if(!s||!s.folder){line.hidden=true;return}const parts=String(s.folder).split(/[\\\\/]+/).filter(Boolean),place=parts.slice(-2).join(' › ');const a=document.createElement('a');a.textContent='Change';a.href='/settings'+location.search;line.replaceChildren((s.keep===false?'Checking '+place+' first':'Saving to '+place)+' · ',a);line.hidden=false}catch(e){}}
dlArchive();
el('downloads-clear').onclick=dlClear;
// The list follows the account's jobs through the Panel's change long-poll
// (/activity/changes): a change to the account's work reads the list once.
// A hidden page keeps the change and reads when it is shown. A failed wait
// ends following until the runtime is back.
let dlPending=false,dlAfter='';
async function dlFlush(){if(dlBusy||!dlPending||document.visibilityState!=='visible')return;dlPending=false;dlBusy=true;try{await dlRead()}finally{dlBusy=false}dlFlush()}
function dlChanges(wait){return call('/activity/changes',{after:dlAfter,wait_ms:wait})}
let dlFollowing=false;
async function dlFollow(){if(dlFollowing)return;dlFollowing=true;for(;;){const sent=dlAfter;let r;try{r=await dlChanges(25000)}catch(e){dlFollowing=false;return}if(dlAfter===sent)dlAfter=r.after||'';if((r.sections||[]).some(n=>n==='account'||n==='inventory')){dlPending=true;dlFlush()}}}
document.addEventListener('visibilitychange',dlFlush);
dlBusy=true;
var downloadsReady=dlChanges(0).then(r=>{dlAfter=r.after||''},()=>{}).then(dlRead).finally(()=>{dlBusy=false;dlFlush();dlFollow()});
// The page is ready for screenshots once its first read finishes (oaReady).
downloadsReady.catch(()=>{}).finally(()=>oaReady());
if(typeof oaOnRuntimeBack==='function')oaOnRuntimeBack(()=>{dlAfter='';dlPending=true;dlFlush();dlFollow()});
`
