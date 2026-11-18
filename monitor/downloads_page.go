package main

// downloadsPage is the Panel's Downloads page: one row per download the
// runtime's download operator lists, naming the
// app that asked, its class, progress, rate, time left and the service's
// reason, or the service's failure message. Rows sit in three groups: Now
// (running, waiting and paused), Stopped (failed and cancelled) and Finished
// (the last 30 days, newest first; Older downloads shows the rest). The
// network folder's row leads the page while one is set and closes it while
// none is. A grouped install is one row that opens to its files through
// /account-work?unit=. Pause, Resume, Cancel, Download now, Try again and Delete partial file act on
// the row's head and write one sentence to the row. Remove
// from list and Clear list change only this Panel's view; no file is
// deleted. The list follows the account's work through the change
// long-poll. A runtime without the download operator lists Activity's units
// of work, with Cancel only (downloads_panel.go).
var downloadsPage = pageOwnsReady(oaPageHead("downloads", "Downloads", "Files your apps and OpenAbstractions download.")) +
	`<div id="downloads-archive-top" hidden></div>` +
	runtimeGroup(oaGroup("downloads", "Now", "",
		oaStatus("downloads-status"),
		`<p class="oa-empty" id="downloads-empty" hidden>Nothing is downloading.</p><div id="downloads-list"></div>`)) +
	runtimeGroup(`<div id="downloads-stopped-group" hidden>`+oaGroup("downloads-stopped", "Stopped", "", `<div id="downloads-stopped-rows"></div>`)+`</div>`) +
	runtimeGroup(`<div id="downloads-finished-group" hidden>`+oaGroup("downloads-finished", "Finished", "The last 30 days, newest first.", `<div id="downloads-done"></div>`,
		`<div id="downloads-more-row" hidden>`+oaRow("Older downloads", "Finished more than 30 days ago", `<button id="downloads-more" type="button" data-status="downloads-more-status">Show</button>`, "downloads-more-status")+`</div>`,
		oaRow("Clear list", "Clears this list. No files are deleted.", `<button id="downloads-clear" type="button">Clear</button>`, "downloads-clear-status"))+`</div>`) +
	`<div id="downloads-archive-end" hidden></div>` +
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
// dlClass names a class other than normal with a leading capital.
function dlClass(r){const c=String(r.ScheduleClass||'');return !c||c==='normal'?'':oaNameWords(c)}
// dlCaption is a row's caption: its app and class, then its reason or state,
// progress, rate and time left. A failed row, and a live one retrying after
// a failure, read the download's failure message, which for an egress refusal
// is the rule's plain reason.
function dlFailure(r){return String((r.Failure||{}).Message||'').trim()}
// dlSize is how much of the file is here: "212 of 640 MB" while it is
// unfinished, the whole size once done, nothing when no size is known.
function dlSize(r){const p=r.Progress||{},total=Number(p.Total||0),done=Number(p.Done||0);if(dlFinished(r)&&r.State!=='failed'&&r.State!=='cancelled')return total>0?oaBytes(total):done>0?oaBytes(done):'';if(total>0&&done>0&&done<total)return oaBytes(done)+' of '+oaBytes(total);return total>0?oaBytes(total):''}
// dlKept is what a stopped download keeps for Try again: "21.4 GB kept on
// this computer".
function dlKept(r){const n=Number(r.PartialBytes||0);return n>0?oaBytes(n)+' kept on this computer':''}
// dlStopped is a download that ended without its file: Try again applies.
function dlStopped(r){return r.State==='failed'||r.State==='cancelled'}
// dlSource is where a finished download's bytes came from, in the
// download record's words; nothing when the runtime does not say.
const dlSources={archive:'From your network folder',this_pc:'Already on this PC',internet:'From the internet',mixed:'From several places'};
function dlSource(r){const w=String(r.Source||'');return Object.prototype.hasOwnProperty.call(dlSources,w)?dlSources[w]:''}
function dlCaption(r){const parts=[r.ApplicationTitle||'',dlClass(r)];
 if(r.State==='failed')parts.push(dlWhenSaid('Failed',r),dlFailure(r),dlKept(r)||dlSize(r));
 else if(r.State==='cancelled')parts.push(dlWhenSaid('Cancelled',r),dlKept(r)||dlSize(r));
 else if(dlLive(r)){parts.push(r.Reason||dlStateText(r),dlSize(r),dlRate(r.BytesPerSecond),dlLeft(r.SecondsLeft),dlFailure(r))}
 else if(r.State==='complete'||r.State==='transferred')parts.push(dlWhen(r)||dlStateText(r),dlSize(r),dlSource(r));
 else parts.push(dlStateText(r),dlSize(r));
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
// Try again and Delete partial file answer with their own figures.
const dlRestartSaid={restarted:r=>Number(r.KeptBytes||0)>0?'Downloading again from the '+oaBytes(r.KeptBytes)+' kept.':'Downloading again.',unfinished:()=>'This download has not stopped; nothing was changed.',complete:()=>'Every file is already here; nothing was changed.',unsupported:()=>'This download cannot start again; nothing was changed.'};
const dlDeleteSaid={deleted:r=>'Deleted '+oaBytes(r.Freed)+' of partial files.',nothing_kept:()=>'Nothing was kept; nothing was deleted.',in_use:()=>'A download is using these files; nothing was deleted.',unfinished:()=>'Cancel the download first; nothing was deleted.',unsupported:()=>'This download keeps no files; nothing was deleted.'};
function dlAnswer(action,r){const own=action==='restart'?dlRestartSaid:action==='delete'?dlDeleteSaid:null;if(r.Reason)return String(r.Reason);if(own&&Object.prototype.hasOwnProperty.call(own,r.Outcome))return own[r.Outcome](r);return dlSentence(action,r.Outcome)}
function dlSentence(action,outcome){const s=dlSaid[outcome];if(!s)return 'The runtime gave an answer this Panel does not know; nothing may have changed.';return typeof s==='string'?s:s[action]}
async function dlAct(row,action){const id=row.download.Head;if(action==='delete')row.status.textContent='Waiting for your answer';try{const r=await call('/downloads/rows',{operation:id,action});row.status.textContent=dlAnswer(action,r)}catch(e){row.status.textContent=oaPlain(e&&e.message||e).line}await dlRead()}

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
 for(const [action,text] of [['pause','Pause'],['resume','Resume'],['raise','Download now'],['cancel','Cancel'],['restart','Try again'],['delete','Delete partial file'],['remove','Remove from list']]){const b=document.createElement('button');b.type='button';b.textContent=text;b.onclick=e=>{if(e&&e.preventDefault)e.preventDefault();return action==='remove'?dlRemove([row.download.Head]):dlAct(row,action)};row.control.append(b);row.buttons[action]=b}
 return row}
// The Panel keeps its own view of this list: heads removed with Remove from
// list, at most 256 and pruned of heads the runtime no longer lists, and the
// time Clear list cleared through. Neither changes a job or a file.
const dlRemovedKey='oa.downloads.removed',dlClearedKey='oa.downloads.cleared';
function dlRemoved(){try{return new Set(JSON.parse(localStorage.getItem(dlRemovedKey)||'[]'))}catch(e){return new Set()}}
function dlCleared(){try{return Number(localStorage.getItem(dlClearedKey)||0)}catch(e){return 0}}
function dlKeep(key,value){try{localStorage.setItem(key,value)}catch(e){}}
function dlTime(r){const t=Date.parse(r.UpdatedAt||'');return isNaN(t)?0:t}
function dlHidden(r,removed,cleared){return dlFinished(r)&&!(Number(r.PartialBytes||0)>0)&&(removed.has(r.Head)||(cleared>0&&dlTime(r)<=cleared))}
async function dlRemove(heads){const s=dlRemoved();for(const h of heads)s.add(h);dlKeep(dlRemovedKey,JSON.stringify([...s].slice(-256)));await dlRead()}
async function dlClear(){const times=[...dlRowsByHead.values()].map(r=>r.download).filter(dlFinished).map(dlTime);dlKeep(dlClearedKey,String(Math.max(Date.now(),...times)));await dlRead()}
// dlOrder puts work in progress first, then finished rows newest first.
function dlOrder(rows){return rows.map((r,i)=>[r,i]).sort((a,b)=>(dlFinished(a[0])-dlFinished(b[0]))||(dlFinished(a[0])?dlTime(b[0])-dlTime(a[0]):0)||(a[1]-b[1])).map(p=>p[0])}
// dlWindowMs is how far back finished rows show before Show earlier.
const dlWindowMs=30*24*3600*1000;let dlEarlier=false;let dlHasEarlier=false;
function dlRecent(r){return dlEarlier||!dlFinished(r)||!dlTime(r)||Date.now()-dlTime(r)<=dlWindowMs}
// dlWhen is a finished row's time in words.
function dlWhen(r){const t=dlTime(r);if(!t)return '';const d=new Date(t);return 'Finished '+d.toLocaleString('en-US',{month:'short',day:'numeric',hour:'numeric',minute:'2-digit'})}
// dlWhenSaid is how a stopped row ended and its day: "Cancelled Dec 16".
function dlWhenSaid(word,r){const t=dlTime(r);return t?word+' '+new Date(t).toLocaleString('en-US',{month:'short',day:'numeric'}):word}
const dlRowsByHead=new Map();
let dlActivity=false;
// dlShow writes one row: an existing row keeps its element, its status line
// and an open group's files.
function dlShow(r){const many=Number(r.Operations||1)>1;let row=dlRowsByHead.get(r.Head);if(row&&row.many!==many){dlRowsByHead.delete(r.Head);row=null}
 if(!row){row=dlRow(r,many);dlRowsByHead.set(r.Head,row)}
 row.download=r;dlSetText(row,r.Label||'Unlabelled download',dlCaption(r),r.Head);dlBar(row,r);
 const live=dlLive(r),full=live&&!dlActivity;
 row.buttons.pause.hidden=!full||!!r.Paused;row.buttons.resume.hidden=!full||!r.Paused;row.buttons.raise.hidden=!full||!!r.Paused||!!r.Raised||!(r.State==='pending'||r.State==='accepted'||!!r.Waiting);row.buttons.cancel.hidden=!live;
 // A row that keeps bytes stays listed until they are deleted or used.
 const stopped=dlStopped(r)&&!dlActivity,kept=Number(r.PartialBytes||0);row.buttons.remove.hidden=!dlFinished(r)||kept>0;row.buttons.restart.hidden=!stopped;row.buttons.delete.hidden=!stopped||kept<=0;row.buttons.delete.textContent=kept>0?'Delete partial file ('+oaBytes(kept)+')':'Delete partial file';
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
 if(p.Outcome!=='page'){for(const id of ['downloads-list','downloads-stopped-rows','downloads-done'])oaPlaceRows(el(id),[]);el('downloads-stopped-group').hidden=true;el('downloads-finished-group').hidden=true;dlRowsByHead.clear();dlAnyLive=false;oaSetStatus('downloads-status','ok',dlListed[p.Outcome]||'The runtime gave an answer this Panel does not know.');el('downloads-empty').hidden=true;return}
 const removed=dlRemoved(),cleared=dlCleared(),all=p.Rows||[];if(p.Complete){const heads=new Set(all.map(r=>r.Head)),kept=[...removed].filter(h=>heads.has(h));if(kept.length<removed.size)dlKeep(dlRemovedKey,JSON.stringify(kept))}const shown=dlOrder(all.filter(r=>!dlHidden(r,removed,cleared))),listed=shown.filter(dlRecent),earlier=shown.filter(r=>!dlRecent(r));dlHasEarlier=earlier.length>0;const rows=listed.map(dlShow),now=[],stopped=[],done=[];listed.forEach((r,i)=>(r.State==='complete'||r.State==='transferred'?done:dlFinished(r)?stopped:now).push(rows[i]));
 oaPlaceRows(el('downloads-list'),now);oaPlaceRows(el('downloads-stopped-rows'),stopped);oaPlaceRows(el('downloads-done'),done);el('downloads-stopped-group').hidden=!stopped.length;el('downloads-finished-group').hidden=!done.length&&!dlHasEarlier;dlEarlierRow(earlier);for(const id of [...dlRowsByHead.keys()])if(!rows.includes(dlRowsByHead.get(id)))dlRowsByHead.delete(id);dlAnyLive=all.some(dlLive);oaSetStatus('downloads-status','ok',dlActivity?'This runtime lists its background work without apps, speeds or times.':'');
 el('downloads-empty').hidden=el('downloads-list').children.length>0}catch(e){fail('downloads-status',e)}}
// dlEarlierRow counts the finished downloads from more than 30 days ago and names
// the day the window starts.
function dlEarlierRow(earlier){const row=el('downloads-more-row');row.hidden=!earlier.length;if(!earlier.length)return;const cap=row.querySelector?row.querySelector('.oa-row-caption'):null,since=new Date(Date.now()-dlWindowMs).toLocaleDateString('en-GB',{day:'numeric',month:'long'}),text=earlier.length+' more from before '+since;if(cap)cap.textContent=text}
el('downloads-more').onclick=()=>{dlEarlier=true;return dlRead()};
// dlArchive is the network folder's row: at the top while one is set, with
// what it does and Change, and at the end while none is, with Choose
// folder. Both open the setting in Settings. An unreadable setting shows no
// row and writes a log line.
function dlArchiveRow(label,caption,action){const row=dlNode('div','oa-row'),text=dlNode('div','oa-row-text'),l=dlNode('span','oa-row-label'),c=dlNode('span','oa-row-caption'),control=dlNode('div','oa-row-control'),a=document.createElement('a');l.textContent=label;c.textContent=caption;text.append(l,c);a.textContent=action;a.href='/settings'+location.search;control.append(a);row.append(text,control);return row}
function dlArchiveGroup(row){const g=dlNode('section','oa-group'),h=document.createElement('h2');h.textContent='Network folder';g.append(h,row);return g}
function dlArchiveSet(s,top,end){const place=String(s.folder).split(/[\\\\/]+/).filter(Boolean).slice(-2).join(' › '),state=s.reachable===true?['Reachable'].concat(s.free>0?[oaBytes(s.free)+' free']:[]):s.reachable===false?['Not reachable now']:[];top.replaceChildren(dlArchiveGroup(dlArchiveRow(place,state.concat([s.keep===false?'Models are read from here first':'Models are saved here and read from here first']).join(' · '),'Change')));top.hidden=false;end.hidden=true}
// dlArchive shows the stored setting at once, then asks the folder whether
// it answers and how much room it has.
async function dlArchive(){const top=el('downloads-archive-top'),end=el('downloads-archive-end');try{const s=await call('/settings/archive');if(s&&s.folder){dlArchiveSet(s,top,end);try{const probed=await call('/settings/archive?probe=1');if(probed&&probed.folder)dlArchiveSet(probed,top,end)}catch(e){console.warn('Downloads could not ask the network folder whether it answers')}}else{end.replaceChildren(dlArchiveGroup(dlArchiveRow('Not set','Choose a folder on your network, and models download once for every computer that uses it','Choose folder')));end.hidden=false;top.hidden=true}}catch(e){console.warn('Downloads could not read the network folder setting');top.hidden=true;end.hidden=true}}
dlArchive();
el('downloads-clear').onclick=async()=>{await dlClear();oaSetStatus('downloads-clear-status','ok','The list is cleared. No files were deleted.')};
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
