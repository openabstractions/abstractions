package main

import "net/http"

// storagePage is the Panel's Storage page (rulings 2026-11-22,
// STORAGE-HOLDS-AND-QUOTA; storage STO-W14..W15). It shows on arrival the
// disk's free space and the space OpenAbstractions keeps free for every
// app's writes, each app's share of the runtime's content with the person's
// per-app limit, OA's model files and the stored files no app uses with
// Remove, and the space each storage class takes. Remove opens an inline
// confirmation in its row; the runtime asks the person once whether the
// Panel may remove models and files (the Asks layer's popup), and the row
// says so when that question is open. The page has no popup of its own.
// With a download archive set, a model row also offers Copy to archive and,
// once the archive's copy is verified, Remove from this PC (m-2).
var storagePage = oaPageHead("storage", "Storage", "Space apps and models use on this device.") +
	runtimeGroup(oaGroup("storage-disk", "This disk", "",
		oaStatus("storage-disk-status"),
		`<div class="oa-row"><div class="oa-row-text"><span class="oa-row-label">Free space</span><span class="oa-row-caption" id="storage-volume"></span></div><span class="oa-row-control" id="storage-free-size">…</span></div>`,
		`<div class="oa-row"><div class="oa-row-text"><span class="oa-row-label">Kept free</span><span class="oa-row-caption">Apps can't fill the disk past this.</span></div><span class="oa-row-control" id="storage-floor-size">…</span></div>`)) +
	runtimeGroup(oaGroup("storage-apps", "Apps", "",
		oaStatus("storage-apps-status"),
		`<div id="storage-apps-rows"></div>`,
		oaRow("Limit for each app", "Off unless you choose a size. Kept free space applies to every app.",
			`<select id="storage-budget" aria-label="Limit for each app" disabled><option value="">Off</option><option value="1073741824">1 GB</option><option value="4294967296">4 GB</option><option value="17179869184">16 GB</option></select>`,
			"storage-budget-status"))) +
	runtimeGroup(oaGroup("storage-models", "Models and files", "",
		oaStatus("storage-models-status"),
		`<div id="storage-models-rows"></div><div class="oa-row-control" id="storage-paging" hidden><button type="button" id="storage-prev" hidden>Previous</button><button type="button" id="storage-next" hidden>Next</button></div>`)) +
	runtimeGroup(storageSection) + `
<script>
const key=new URLSearchParams(location.search).get('k');
const el=id=>document.getElementById(id);function show(id,x){el(id).textContent=typeof x==='string'?x:JSON.stringify(x,null,2)}
function storageRow(label,caption,control){const row=document.createElement('div'),text=document.createElement('div'),l=document.createElement('span'),c=document.createElement('span');row.className='oa-row';text.className='oa-row-text';l.className='oa-row-label';c.className='oa-row-caption';l.textContent=label;c.textContent=caption||'';text.append(l);if(caption)text.append(c);row.append(text);row.label=l;row.caption=c;if(control){const box=document.createElement('span');box.className='oa-row-control';box.append(...[].concat(control));row.append(box);row.control=box}return row}
function storageSize(bytes){const s=document.createElement('span');s.textContent=oaBytes(bytes);return s}
function storageAppName(program){return oaNameWords(oaShortName(program))||'An app'}
// storageUsage draws the disk rows and each app's share (content-remover@1
// Usage). The floor is the space every app's writes keep free (STO-W14).
async function storageUsage(){
 try{const u=await call('/storage/usage');
  if(u.outcome!=='available')throw Error(u.outcome==='forbidden'?'This Panel may not read storage use.':'Storage use is unavailable right now.');
  show('storage-free-size',oaBytes(u.free));show('storage-floor-size',oaBytes(u.floor));
  oaSetStatus('storage-disk-status','ok',u.free<=u.floor?'The disk is full: apps can\'t save new files until you free space.':'');
  const rows=(u.apps||[]).map(a=>storageRow(a.title||storageAppName(a.program),a.objects===1?'1 file':a.objects+' files',storageSize(a.bytes)));
  if(u.unattributed>0)rows.push(storageRow('Not from an app','Files OpenAbstractions stored before it tracked apps',storageSize(u.unattributed)));
  el('storage-apps-rows').replaceChildren(...rows);
  oaSetStatus('storage-apps-status','ok',rows.length?'':'No app has stored files here yet.');
  storageBudgetShow(u.budget||0);
 }catch(e){show('storage-free-size','Unavailable');show('storage-floor-size','Unavailable');oaShowError('storage-disk-status',e.message);oaShowError('storage-apps-status',e.message)}}
// The per-app limit is the person's storage_app_budget setting, off by
// default (STO-W15); the select writes it through OpenAbstractions settings.
let storageBudgetRevision=null;
function storageBudgetShow(budget){const sel=el('storage-budget');if(storageBudgetBusy)return;const value=budget?String(budget):'';if(![...(sel.options||[])].some(o=>o.value===value)&&value){const o=document.createElement('option');o.value=value;o.textContent=oaBytes(budget);sel.append(o)}sel.value=value}
let storageBudgetBusy=false;
async function storageBudgetRead(){try{const u=await call('/settings/typed?action=user'),snap=u.snapshot||{};storageBudgetRevision=snap.revision||'';el('storage-budget').disabled=false}catch(e){storageBudgetRevision=null;el('storage-budget').disabled=true;oaSetStatus('storage-budget-status','error','The limit can\'t be changed right now.')}}
async function storageBudgetSave(){const sel=el('storage-budget');if(storageBudgetRevision===null)return;
 const change={key:'storage_app_budget'};if(sel.value)change.set={kind:'bytes',bytes:Number(sel.value)};
 storageBudgetBusy=true;sel.disabled=true;oaSetStatus('storage-budget-status','loading','Saving…');
 try{const saved=await call('/settings/typed',{revision:storageBudgetRevision,changes:[change]});
  if(saved.outcome==='applied')oaSetStatus('storage-budget-status','ok',sel.value?'Each app can store up to '+oaBytes(Number(sel.value))+' here.':'Apps can store files until the disk reaches its kept free space.');
  else oaSetStatus('storage-budget-status','error',saved.outcome==='conflict'?'The setting changed elsewhere; try again.':'The limit was not saved.');
 }catch(e){oaSetStatus('storage-budget-status','error','The limit was not saved.')}
 finally{storageBudgetBusy=false;await storageBudgetRead();await storageUsage()}}
// Models and files: one row each, largest first, with Remove once the
// runtime's own check found nothing holding it.
const storageCursors=[''];let storageConfirm='',storagePending=false,storageLastLine='',storageRecheck=0;
// storageSchedule lists again once at the runtime's due time, while the page
// is in view: a row still checking then gets its second check.
function storageSchedule(ms){clearTimeout(storageRecheck);storageRecheck=0;if(!(ms>0)||document.visibilityState!=='visible')return;storageRecheck=setTimeout(()=>{storageRecheck=0;storageCandidates()},ms)}
const storageOutcome={removed:'Removed.',held:'An app uses it, so it stays.',busy:'It\'s open in a running program. Close the program, then try again.',
 unavailable:'Still checking. Try again in a minute.',not_found:'It\'s already gone.',unsupported:'This can\'t be removed here.',
 forbidden:"It wasn't removed. If OpenAbstractions asked whether the Panel may remove models and files, choose Allow, then select Remove again."};
function storageCandidateRow(item){
 const caption=item.kind==='model'?'Model file':'No app uses it';
 const row=storageRow(item.name,caption,[storageSize(item.bytes)]);row.render=storageRender;
 const status=document.createElement('p');status.className='oa-status';status.setAttribute('role','status');row.append(status);row.status=status;
 if(item.needs_administrator){row.caption.textContent=caption+' · Needs an administrator to remove';return row}
 if(!item.ready){row.caption.textContent=(item.kind==='model'?caption+' · ':'')+'Checking whether an app uses it';return row}
 const remove=document.createElement('button');remove.type='button';remove.textContent='Remove';row.control.append(remove);row.size=row.control.children[0];row.remove=remove;
 if(item.kind==='model'&&item.digest)storageKeep(row,item);
 remove.addEventListener('click',()=>{if(storageConfirm||storagePending)return;storageConfirm=item.target;
  const confirm=document.createElement('button'),cancel=document.createElement('button');confirm.type=cancel.type='button';confirm.textContent='Remove';confirm.className='oa-primary';cancel.textContent='Cancel';
  row.caption.textContent='Remove '+item.name+' ('+oaBytes(item.bytes)+')? This can\'t be undone.';
  row.control.replaceChildren(confirm,cancel);
  cancel.addEventListener('click',()=>{if(storagePending)return;storageConfirm='';storageCandidates()});
  confirm.addEventListener('click',async()=>{if(storagePending||storageConfirm!==item.target)return;storagePending=true;confirm.disabled=cancel.disabled=true;
   row.caption.textContent=(item.kind==='model'?caption+' · ':'')+'Checking whether an app uses it';
   let line='';try{const r=await call('/storage/remove',{target:item.target});line=r.outcome==='held'&&(r.holders||[]).length?'Used by '+r.holders.map(storageAppName).join(', ')+', so it stays.':storageOutcome[r.outcome]||'It was not removed.';
    if(r.outcome==='removed')line='Removed '+item.name+'. '+oaBytes(item.bytes)+' is free again.'}catch(e){line=oaPlain(e.message||String(e)).line}
   finally{storagePending=false;storageConfirm='';storageLastLine=line;await Promise.all([storageCandidates(),storageUsage(),storage()])}});
 });
 return row}
// Copy to archive and Remove from this PC (m-2). A model row reads its copy
// in the download archive; while a copy runs, the row waits for the
// runtime's next change and shows it. Remove from this PC checks the whole
// archive copy first, and the row waits for that removal's outcome.
let storageRender=0;
const storageKeepLine={waiting:'Waiting to copy to your download archive',copying:'Copying to your download archive',no_room:'Your download archive is full',
 in_archive:'Kept in your download archive',verifying:'Checking the copy in your download archive',unreachable:"Your download archive isn't answering",unknown_source:"Can't be copied: its download source isn't known",unsupported:"Can't be copied to your download archive"};
const storageKeepRemoved={not_kept:"It wasn't removed: the copy in your download archive doesn't match this file."};
function storageKeepPercent(v){return ['copying','verifying'].includes(v.state)&&v.total?' · '+Math.floor(v.done*100/v.total)+'%':''}
function storageKeepShow(row,item,v){
 if(row.render!==storageRender||storageConfirm||v.outcome!=='answered'||v.state==='no_archive')return;
 const line=storageKeepLine[v.state]||'';
 row.caption.textContent='Model file'+(line?' · '+line:'')+storageKeepPercent(v);
 const label=['absent','present','no_room'].includes(v.state)?'Copy to archive':v.state==='in_archive'?'Remove from this PC':'';
 if(!label){row.control.replaceChildren(row.size,row.remove);return}
 const b=document.createElement('button');b.type='button';b.textContent=label;row.control.replaceChildren(row.size,b,row.remove);
 b.addEventListener('click',label==='Copy to archive'?async()=>{if(storageConfirm||storagePending)return;b.disabled=true;
  try{const next=await call('/storage/archive',{action:'copy',digest:item.digest});if(next.outcome!=='answered')throw Error("It wasn't copied. Try again in a minute.");storageKeepShow(row,item,next);storageKeepWait(row,item,next)}
  catch(e){b.disabled=false;oaSetStatus('storage-models-status','error',oaPlain(e.message||String(e)).line)}}:()=>{
  if(storageConfirm||storagePending)return;storageConfirm=item.target;
  const confirm=document.createElement('button'),cancel=document.createElement('button');confirm.type=cancel.type='button';confirm.textContent='Remove from this PC';confirm.className='oa-primary';cancel.textContent='Cancel';
  row.caption.textContent='Remove '+item.name+' ('+oaBytes(item.bytes)+') from this PC? Your download archive keeps a copy.';
  row.control.replaceChildren(confirm,cancel);
  cancel.addEventListener('click',()=>{if(storagePending)return;storageConfirm='';storageCandidates()});
  confirm.addEventListener('click',async()=>{if(storagePending||storageConfirm!==item.target)return;storagePending=true;confirm.disabled=cancel.disabled=true;
   let line='';try{const r=await storageKeepRemoval(row,item,await call('/storage/archive',{action:'remove',target:item.target}));line=storageKeepRemoved[r.outcome]||(r.outcome==='held'&&(r.holders||[]).length?'Used by '+r.holders.map(storageAppName).join(', ')+', so it stays.':storageOutcome[r.outcome]||'It was not removed.');
    if(r.outcome==='removed')line='Removed '+item.name+' from this PC. '+oaBytes(item.bytes)+' is free again. Your download archive keeps a copy.'}catch(e){line=oaPlain(e.message||String(e)).line}
   finally{storagePending=false;storageConfirm='';storageLastLine=line;await Promise.all([storageCandidates(),storageUsage(),storage()])}});
 });
}
// storageKeepRemoval waits for a removal that is checking the archive copy
// and answers its outcome.
async function storageKeepRemoval(row,item,r){
 let v=r;
 while(v.outcome==='verifying'||v.outcome==='answered'&&v.removal==='verifying'){
  if(v.state)row.caption.textContent=storageKeepLine.verifying+storageKeepPercent(v);
  const started=Date.now();const next=await call('/storage/archive',{action:'read',digest:item.digest,seen:v.token||''});
  if(next.outcome!=='answered')return next;
  if(next.removal&&next.removal!=='verifying')return {outcome:next.removal,holders:next.holders};
  if(!next.removal)return {outcome:'unavailable'};
  if(next.token===v.token&&Date.now()-started<1000&&v.outcome==='answered')return {outcome:'unavailable'};
  v=next}
 return v}
async function storageKeep(row,item){try{const v=await call('/storage/archive',{action:'read',digest:item.digest});storageKeepShow(row,item,v);storageKeepWait(row,item,v)}catch(e){}}
async function storageKeepWait(row,item,v){
 while(row.render===storageRender&&v.outcome==='answered'&&['waiting','copying'].includes(v.state)){
  const started=Date.now();let next;
  try{next=await call('/storage/archive',{action:'read',digest:item.digest,seen:v.token})}catch(e){return}
  // An answer that neither changed nor waited ends the loop.
  if(next.token===v.token&&Date.now()-started<1000)return;
  v=next;storageKeepShow(row,item,v)}}
async function storageCandidates(){if(storageConfirm||storagePending)return;const cursor=storageCursors.at(-1);
 try{const v=await call('/storage/candidates'+(cursor?'?cursor='+encodeURIComponent(cursor):''));if(storageConfirm||storagePending)return;
 storageRender++;
  const rows=(v.rows||[]).map(storageCandidateRow);el('storage-models-rows').replaceChildren(...rows);
  const prev=el('storage-prev'),next=el('storage-next');prev.hidden=storageCursors.length===1;next.hidden=!v.next;el('storage-paging').hidden=prev.hidden&&next.hidden;
  prev.onclick=()=>{if(storageCursors.length>1&&!storageConfirm){storageCursors.pop();return storageCandidates()}};
  next.onclick=()=>{if(v.next&&!storageConfirm){storageCursors.push(v.next);return storageCandidates()}};
  const line=storageLastLine;storageLastLine='';
  oaSetStatus('storage-models-status',line&&!/^Removed/.test(line)?'error':'ok',line||(rows.length||storageCursors.length>1?'':'No model files or unused files to remove.'));
  storageSchedule(v.recheck_ms);
 }catch(e){oaShowError('storage-models-status',e.message)}}
async function storage(){try{const v=await call('/storage/inventory');for(const row of v.classes||[])show('storage-size-'+row.class,oaBytes(row.bytes));storageItems('storage-large',v.large,'No large items reported.');storageItems('storage-matches',v.matches,'No verified matches reported.');el('storage-items').hidden=false;const disk=v.disk;show('storage-volume',disk?'On '+disk.volume:'');oaSetStatus('storage-status','ok',v.unclassified?oaBytes(v.unclassified)+" isn't sorted into a type yet.":'')}catch(e){el('storage-items').hidden=true;for(const name of ['data','tmp','cache'])show('storage-size-'+name,'Size unavailable');oaShowError('storage-status',e.message)}}
function storageItems(id,items,empty){
 const rows=(items||[]).map(item=>{const places=item.places?.join(', ')||item.store||'',holders=item.listed_by?.length?'Listed by '+item.listed_by.join(', '):'';
  return storageRow(item.name+(item.locations?' · '+item.locations+' copies':''),[places,holders].filter(Boolean).join(' · '),[document.createTextNode(oaBytes(item.bytes)+(item.locations?' each':''))])});
 if(!rows.length){const row=document.createElement('p');row.textContent=empty;rows.push(row)}
 el(id).replaceChildren(...rows)}
async function storageLogs(){try{const v=await call('/storage/logs');if(v.outcome!=='available'||!v.usage)throw Error('Log size and limits are unavailable.');const u=v.usage;show('storage-size-logs',oaBytes(u.retained_bytes));show('storage-keep-logs',(u.max_use!==undefined?'Up to '+oaBytes(u.max_use):'No size limit')+(u.max_retention_ms!==undefined?'; kept up to '+(u.max_retention_ms/86400000).toLocaleString(undefined,{maximumSignificantDigits:4})+' days.':'; no age limit.')+(u.oldest?' Oldest log: '+oaLocalTime(u.oldest)+'.':' No logs.'))}catch(e){show('storage-size-logs','Size unavailable');show('storage-keep-logs','Kept within the configured size and age limits.')}}
el('storage-budget').addEventListener('change',storageBudgetSave);
document.addEventListener('visibilitychange',()=>{if(document.visibilityState==='visible')Promise.all([storageUsage(),storageCandidates(),storage(),storageLogs()]);else storageSchedule(0)});
var storageReady=Promise.all([storageUsage(),storageBudgetRead(),storageCandidates(),storage(),storageLogs()]);
</script>`

// storageRoutes serves the Storage page and its calls.
func (p *servicePanel) storageRoutes(mux *http.ServeMux, key string) {
	mux.HandleFunc("/storage", panelHTMLPage(key, "storage", "Storage", storagePage))
	mux.HandleFunc("/storage/inventory", guard(key, p.storageInventory))
	mux.HandleFunc("/storage/logs", guard(key, p.storageLogs))
	mux.HandleFunc("/storage/usage", guard(key, p.storageUsage))
	mux.HandleFunc("/storage/candidates", guard(key, p.storageCandidates))
	mux.HandleFunc("/storage/remove", guard(key, p.storageRemove))
	mux.HandleFunc("/storage/archive", guard(key, p.storageArchive))
}

// storageClassRow is one class: its person-facing label and keep rule.
type storageClassRow struct {
	Class string
	Label string
	Keep  string
}

// storageClassRows lists the classes in the collector's removal order
// (STO-T3), with data, which it never touches, last.
var storageClassRows = []storageClassRow{
	{Class: "tmp", Label: "Temporary files", Keep: "Removed when the work that used them ends."},
	{Class: "cache", Label: "Cache", Keep: "Reused by OpenAbstractions."},
	{Class: "logs", Label: "Logs", Keep: "Kept within the configured size and age limits."},
	{Class: "data", Label: "Data", Keep: "Kept until you remove it."},
}

// storageSection is the storage classes group: one row per class with its
// keep rule, then the largest items and duplicates the inventory reports.
var storageSection = func() string {
	rows := ""
	for _, row := range storageClassRows {
		rows += `<div class="oa-row" data-storage="` + row.Class + `"><div class="oa-row-text"><span class="oa-row-label">` + row.Label +
			`</span><span class="oa-row-caption" id="storage-keep-` + row.Class + `">` + row.Keep + `</span></div><span id="storage-size-` + row.Class + `">…</span></div>`
	}
	return oaGroup("storage-section", "Types of storage", "",
		`<p class="oa-status" id="storage-status" role="status" aria-live="polite" data-state="loading">Reading storage sizes…</p>`, rows, `<div id="storage-items" hidden><h3>Largest items</h3><div id="storage-large"></div><h3>Duplicates</h3><div id="storage-matches"></div></div>`)
}()