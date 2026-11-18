package main

// libraryScript draws the Models page's Memory, In memory now, On this
// computer, Suggested by installed engines and engine rows, and runs the established setup's
// row (setup_step.go) in Used by default. It runs after inferenceScript, whose call, el,
// node, serial, bytes, button, confirmed, localStep, local, modelsLive's
// hooks and oaModelsUseFor (set by selection_page.go) it uses.
//
// One read of /inference/library (models_library.go) feeds both model
// sections, with the graphics memory each running engine holds; the
// account defaults (/registry/selection) mark the chat and picture models
// apps use, and /setup/modelhost/chat says which copy OA's own model host
// can host or already hosts. A model row says what the person can do:
// Use for chat, Use for pictures, Remove (the model host stops hosting it;
// the file stays where it is). OA deletes no file here. A row names its
// engines by their upstream projects ("Runs on llama.cpp"); the router's
// engine guide for every model sits behind the group's one Technical
// details (architect ruling 2026-11-09, second block).
// While the first read of the model folders runs, the section says so and
// asks again; it never shows an empty list for a read still running.
// A model row's caption is its size, its engine and its state; the folders
// stay on the caption's title and under Technical details, and the Context
// chooser sits in the row's controls (layout ruling 2026-11-10,
// decisions/P-J1a.md).
const libraryScript = `<script>
let libraryView=null,libraryDefaults={},librarySeq=0,libraryTimer=null;
const libraryRows=new Map();
// The groups of On this PC, in order. Model files is the one group
// while the router cannot say what runs them.
const libraryGroupWords=[['chat','Chat and coding'],['image','Pictures'],['video','Video'],['other','Other uses'],['none',''],['files','Model files']];
const libraryPolicyUses=Object.keys(modelsDefaultPolicies);
const libraryDefaultCaptions={chat:'Chat model for your apps',image:'Picture model for your apps',video:'Video model for your apps'};
const libraryUseButtons={chat:'Use for chat',image:'Use for pictures',video:'Use for video'};
const libraryChangeText={conflict:'The choice changed elsewhere; try again.',forbidden:'OpenAbstractions did not permit this Panel to change this choice.',unavailable:'OpenAbstractions could not save this choice right now.'};
function libraryStatusLine(){const p=node('p','oa-status');p.id='models-local-line-'+(++librarySeq);if(p.setAttribute){p.setAttribute('role','status');p.setAttribute('aria-live','polite')}return p}
// libraryProblem writes one sentence and keeps the owner's own words
// behind Technical details.
function libraryProblem(id,line,raw){const e=el(id);if(!e)return;oaStatusState(e,'error');if(e.replaceChildren)e.replaceChildren();e.textContent=line;if(raw){const d=node('details','oa-error-details'),s=node('summary',null,'Technical details'),pre=node('pre',null,String(raw));d.append(s,pre);e.append(d)}}
// libraryClear drops an empty-state sentence before keyed rows return.
function libraryClear(box){if(Array.from(box.children||[]).some(c=>!c.dataset||c.dataset.key==null))box.replaceChildren()}
function libraryGroupOf(m){if(!(libraryView||{}).catalog_known)return 'files';if(!m.ready)return 'none';return libraryPolicyUses.find(use=>m.uses.includes(use))||'other'}
// libraryIsDefault reports whether the account default for use names m.
function libraryIsDefault(m,use){const first=libraryDefaults[use];return !!first&&(first===m.key||(m.names||[]).includes(first))}
function libraryDefaultUse(m){return libraryPolicyUses.find(use=>libraryIsDefault(m,use))}
// libraryHosted names an exact inventory copy in ModelHost's hosted list,
// including a reconciler-hosted model in an external folder.
function libraryHosted(m){return(m.objects||[]).find(o=>o.hosted)||null}
// libraryRunsOn names the engines that run m by upstream name, once each:
// the engine guide's engines, else the model servers that are known engines.
function libraryRunsOn(m){const names=[],known=e=>Object.prototype.hasOwnProperty.call(oaEngineTitles,String(e).toLowerCase());for(const e of(m.runs_on||[]).length?m.runs_on:(m.engines||[]).filter(known)){const n=oaEngineName(e);if(!names.includes(n))names.push(n)}return names.length?'Runs on '+names.join(' or '):''}
// libraryUseWords names what a model is for, as a first-time user reads it.
const libraryUseWords={chat:'Chat and coding',image:'Pictures',video:'Video',embed:'Search',transcription:'Speech to text',speech:'Speech',live:'Live audio'};
function libraryUsesText(uses){const words=[];for(const u of uses||[]){const w=libraryUseWords[u];if(w&&!words.includes(w))words.push(w)}return words.join(', ')}
// libraryOfferedBy names the engines whose installed packages offer m, once
// each, joined as libraryRunsOn joins them.
function libraryOfferedBy(m){const names=[];for(const o of m.offers||[]){const n=oaEngineName(o.engine||o.modelHost);if(!names.includes(n))names.push(n)}return names.length?[names.join(' or ')]:[]}
// libraryAddable is a model OpenAbstractions can download but has no copy of.
function libraryAddable(m){return !!((libraryView||{}).catalog_known&&!m.ready&&!(m.objects||[]).length&&(m.offers||[]).length)}
// libraryStoppedEngine is the engine that runs m when every engine that could
// run it cannot start, so the model's own row says why it does not run.
function libraryStoppedEngine(m){const natives=typeof libraryEngineNatives==='undefined'?[]:libraryEngineNatives,engines=(m.engines||[]).map(e=>natives.find(n=>n.name===e)).filter(Boolean);if(!engines.length||!engines.every(n=>libraryCannotStart.has(n.readiness)))return null;return {title:oaEngineName(engines[0].name)}}
function libraryCaption(m){const known=(libraryView||{}).catalog_known,parts=[],uses=libraryUsesText(m.uses);if(libraryAddable(m)){const size=m.size||Math.max(0,...(m.offers||[]).map(o=>Number(o.size||o.Size||0)));return libraryOfferedBy(m).concat(uses?[uses]:[],size>0?[oaBytes(size)]:[],['Not on this PC']).join(' · ')}
 // Under Other uses the heading names no use, so the row says its own.
 if(uses&&!(m.uses||[]).some(u=>u==='chat'||u==='image'||u==='video'))parts.push(uses);if(m.size)parts.push(oaBytes(m.size));const down=libraryStoppedEngine(m);if(down)parts.push('Can\'t run now: '+down.title+' could not start');else if(known&&m.ready&&libraryRunsOn(m))parts.push(libraryRunsOn(m));const use=libraryDefaultUse(m);if(use)parts.push(libraryDefaultCaptions[use]);else if(known)parts.push(m.running?'In memory':m.ready?'Not in memory':'No engine runs it yet');// A model OpenAbstractions does not hold itself has no Remove here; the
 // row names who keeps its file.
 if(known&&!libraryHosted(m)){const i=parts.findIndex(p=>/^Runs on /.test(p));if(i>=0)parts[i]+=', which keeps its file'}
 return parts.join(' · ')}
// libraryActions are what the person can do with m, in order.
function libraryActions(m){const list=[],use=m.ready&&libraryPolicyUses.find(use=>m.uses.includes(use)&&!libraryIsDefault(m,use));if(use)list.push(use);if(libraryHosted(m))list.push('remove');return list}
function libraryOfferKey(offer){return offer?JSON.stringify([offer.modelHost,offer.model,offer.engine]):''}
function libraryDownloadOffers(m){return m.ready?[]:m.offers||[]}
function libraryMainDownload(m){
 const offers=libraryDownloadOffers(m);
 if(offers.length===1)return offers[0];
 const preferred=libraryOfferKey(m.preferred_offer);
 return offers.find(offer=>libraryOfferKey(offer)===preferred);
}
function libraryAlternateDownloads(m){
 const primary=libraryOfferKey(libraryMainDownload(m));
 return libraryDownloadOffers(m).filter(offer=>libraryOfferKey(offer)!==primary);
}
function libraryDownloadBusy(row,busy){
 row.downloadBusy=busy;
 const main=Array.from(row.parts.control.children||[]);
 const alternatives=Array.from((row.parts.downloadAlternates||{}).children||[]);
 for(const b of main.concat(alternatives))if(b.dataset&&b.dataset.download)b.disabled=busy;
}
// The runtime reads the exact pinned offer and reserves its download (AH, AL).
async function libraryDownload(row,offer,primary){
 const current=primary?[libraryMainDownload(row.model)]:libraryAlternateDownloads(row.model);
 if(row.downloadBusy||!current.some(o=>libraryOfferKey(o)===libraryOfferKey(offer)))return;
 const sid=row.parts.status.id,name=row.model.title||oaModelName(row.model.name);
 libraryDownloadBusy(row,true);
 oaSetStatus(sid,'loading','Starting the download…');
 try{
  const r=await call('/inference/offer-download',{modelHost:offer.modelHost,model:offer.model,engine:offer.engine});
  if(r.outcome==='started'){row.saidDownloading=true;oaSetStatus(sid,'ok','Downloading '+name+(r.size?', '+oaBytes(r.size):'')+'.')}
  else if(r.outcome==='changed'){oaSetStatus(sid,'ok','This model changed; choose Download again.');await libraryRead()}
  else oaSetStatus(sid,'error',r.outcome==='refused'?'OpenAbstractions did not permit this Panel to download this model.':'The download could not start right now.');
 }catch(e){oaShowError(sid,e)}finally{libraryDownloadBusy(row,false)}
}
function libraryDownloadButton(row,offer,primary){
 const label=primary?'Download':'Download for '+oaEngineName(offer.engine);
 const b=button(label,()=>libraryDownload(row,offer,primary));
 b.dataset.download='yes';
 b.disabled=!!row.downloadBusy;
 return b;
}
function libraryModelDetails(row,m){
 const offers=libraryAlternateDownloads(m);
 const guide=(m.engine_guide||[]).filter(line=>line&&line!=='Engine association is unknown.');
 const folders=(m.places||[]).filter(place=>place.path).map(place=>'in '+place.path);
 const tokens=(m.speeds||[]).map(l=>l.tokens).filter(Boolean).slice(0,1).map(t=>'Speed in tokens: '+t);
 const facts=tokens.concat(guide,folders).join('\n');
 if(!row.parts.details){
  if(!facts&&!offers.length)return;
  const details=node('details','oa-error-details'),text=node('pre'),list=node('div','oa-row-control');
  details.append(node('summary',null,'Technical details'),text,list);
  row.children[0].append(details);
  row.parts.details=details;
  row.parts.detailText=text;
  row.parts.downloadAlternates=list;
 }
 row.parts.details.hidden=!facts&&!offers.length;
 row.parts.detailText.textContent=facts;
 row.parts.detailText.hidden=!facts;
 row.parts.downloadAlternates.hidden=!offers.length;
 oaKeyedRows(row.parts.downloadAlternates,offers,libraryOfferKey,offer=>libraryDownloadButton(row,offer,false));
}
function libraryRow(){const row=node('div','oa-row'),text=node('div','oa-row-text'),label=node('span','oa-row-label'),caption=node('span','oa-row-caption'),control=node('div','oa-row-control'),status=libraryStatusLine();text.append(label,caption);row.append(text,control,status);row.parts={label,caption,control,status};row.fixed=true;row.actions=null;return row}
// libraryStep runs one model host step through Engines' one-step-at-a-time
// runner, then reads the rows again.
async function libraryStep(row,request,done){const reply=await localStep(row,request,done);for(const b of row.parts.control.children||[])if(b.dataset&&b.dataset.armed==='yes')disarm(b);await libraryRead();return reply}
async function libraryUnhostCopies(model){for(const copy of(model.objects||[]).filter(o=>o.hosted)){const reply=await call('/setup/modelhost/unhost',{store:copy.store,id:copy.id,confirm:true,models:[...new Set([model.key,...(model.names||[])].filter(Boolean))]});if(!reply.unhosted)throw Error('OpenAbstractions kept a hosted copy.')}return{unhosted:true}}
function libraryButton(row,action){const name=()=>row.model.title||oaModelName(row.model.name);
 if(libraryUseButtons[action])return button(libraryUseButtons[action],()=>libraryUse(row,action));
 const b=button('Remove',null);b.onclick=confirmed(b,row,()=>libraryDefaultUse(row.model)?'Confirm to remove '+name()+' from OpenAbstractions; apps stop using it until Set up runs again, and its file stays where it is.':'Confirm to remove '+name()+' from OpenAbstractions; its file stays where it is.',()=>undefined,()=>libraryStep(row,()=>libraryUnhostCopies(row.model),()=>name()+' is removed from OpenAbstractions; its file stays where it is.'));return b}
// A row keeps its buttons while one waits for Confirm.
// The Context chooser of a model OA's model host runs (architect decision D,
// 2026-11-08): Automatic plus each size that fits this machine, from
// /inference/library. The choice is the model_context setting: the model
// host unloads the model once no request uses it, and the next conversation
// loads at the new size. It sits in the row's controls before the buttons;
// what context does is behind the section's Learn more.
let libraryContextUser=null;
function libraryTokens(n){return n>=1024?Math.floor(n/1024)+'K':String(n)}
async function libraryContextRead(){try{const u=await call('/settings/typed?action=user'),snap=u.snapshot||{},e=(snap.entries||[]).find(e=>e.key==='model_context');libraryContextUser={revision:snap.revision||'',map:(e&&e.value&&e.value.text_map)||{}}}catch(e){libraryContextUser=null}}
function libraryContextOptions(c){return [{value:'',text:'Automatic context'}].concat((c.sizes||[]).map(s=>({value:String(s.context),text:libraryTokens(s.context)+' context'+(s.slots===1?', one chat at a time':'')})))}
// libraryContextRow fills the row's Context chooser, made once per row; a
// model without one leaves the row without it.
function libraryContextRow(row,m){const c=m.context;if(!c)return null;let sel=row.parts.context;
 if(!sel){sel=node('select');if(sel.setAttribute)sel.setAttribute('aria-label','Context');row.parts.context=sel;sel.onchange=()=>libraryContextSave(row,sel)}
 const options=libraryContextOptions(c),sig=JSON.stringify(options);
 if(sel.dataset.sig!==sig){sel.replaceChildren(...options.map(o=>{const op=node('option',null,o.text);op.value=o.value;return op}));sel.dataset.sig=sig}
 const chosen=String((libraryContextUser&&libraryContextUser.map[m.key])||'');
 sel.value=options.some(o=>o.value===chosen)?chosen:'';sel.disabled=!libraryContextUser;return sel}
async function libraryContextSave(row,select){const sid=row.parts.status.id;if(!libraryContextUser)return;
 const map=Object.assign({},libraryContextUser.map);if(select.value)map[row.model.key]=select.value;else delete map[row.model.key];
 const change={key:'model_context'};if(Object.keys(map).length)change.set={kind:'text_map',text_map:map};
 select.disabled=true;oaSetStatus(sid,'loading','Saving…');
 try{const saved=await call('/settings/typed',{revision:libraryContextUser.revision,changes:[change]});
  if(saved.outcome==='applied')oaSetStatus(sid,'ok','The new size applies to the next chat.');
  else oaSetStatus(sid,'error',saved.outcome==='conflict'?'The choice changed elsewhere; try again.':saved.outcome==='not_permitted'?'This setting cannot be changed.':'OpenAbstractions could not save this choice right now.')}
 catch(e){modelsShowError(sid,e)}
 await libraryContextRead();libraryContextRow(row,row.model)}
function libraryUpdate(row,m){
 libraryRows.set(m.key,row);
 row.model=m;
 row.parts.label.textContent=m.title||oaModelName(m.name);
 row.parts.caption.textContent=libraryCaption(m);
 row.parts.caption.title=(m.places||[]).map(p=>p.path).filter(Boolean).join('\n');
 librarySpeedLines(row,m.speeds||[]);
 libraryComponents(row,m.components||[]);
 const context=libraryContextRow(row,m),actions=libraryActions(m),primary=libraryMainDownload(m);
 const sig=JSON.stringify([!!context,actions,libraryOfferKey(primary)]);
 const armed=Array.from(row.parts.control.children||[]).some(b=>b.dataset&&b.dataset.armed==='yes');
 if(sig!==row.actions&&!armed){
  row.actions=sig;
  row.parts.control.replaceChildren(...(context?[context]:[]),...actions.map(a=>libraryButton(row,a)),...(primary?[libraryDownloadButton(row,primary,true)]:[]));
 }
 libraryModelDetails(row,m);
 libraryDownloadState(row,m);
}
// A download of the model that Setup, the command line or another window
// started shows as the person's own click leaves it.
function libraryDownloadState(row,m){
 if(!m.downloading){row.saidDownloading=false;return}
 if(row.saidDownloading||row.downloadBusy)return;
 row.saidDownloading=true;
 const offer=libraryMainDownload(m)||(m.offers||[])[0]||{},size=Number(offer.size||m.size||0);
 oaSetStatus(row.parts.status.id,'ok','Downloading '+(m.title||oaModelName(m.name))+(size?', '+oaBytes(size):'')+'.');
}
// librarySpeedText writes one setup's speed line; the setup is named only
// when the model has more than one. librarySpeedLines shows up to three
// lines under the caption, and none for a model without timed requests.
function librarySpeedText(line,several){const setup=several?[line.engine?oaEngineName(line.engine):'',line.device?'on '+line.device:'',line.battery?'on battery':''].filter(Boolean).join(' '):'';return line.text+(setup?' · '+setup:'')}
function librarySpeedLines(row,lines){if(!row.parts.speed){if(!lines.length)return;row.parts.speed=node('div');row.parts.speed.dataset.speed='yes';row.parts.caption.after?row.parts.caption.after(row.parts.speed):row.children[0].append(row.parts.speed)}row.parts.speed.hidden=!lines.length;row.parts.speed.replaceChildren(...lines.slice(0,3).map(l=>{const n=node('div','oa-row-caption');n.textContent=librarySpeedText(l,lines.length>1);return n}))}
const libraryComponentWords={projector:'Vision projector',vae:'Picture decoder',lora:'Model adjustment',adapter:'Model adapter',encoder:'Input encoder'};
function libraryComponents(row,components){if(!components.length){if(row.parts.components)row.parts.components.hidden=true;return}if(!row.parts.components){row.parts.components=node('div');row.children[0].append(row.parts.components)}row.parts.components.hidden=false;row.parts.components.replaceChildren(...components.map(c=>{const detail=node('div','oa-row-caption'),role=libraryComponentWords[c.role]||'Model component';detail.textContent=role+(c.name?' · '+oaModelName(c.name):'')+(c.place&&c.place.name?' · in '+c.place.name:'');detail.title=c.place&&c.place.path||'';return detail}))}
// The Use buttons make the model the account default that apps follow.
async function libraryUse(row,use){const sid=row.parts.status.id,name=row.model.title||oaModelName(row.model.name);if(typeof oaModelsUseFor!=='function'){oaSetStatus(sid,'error','Model choices cannot be saved on this page right now.');return}oaSetStatus(sid,'loading','Saving…');try{const r=await oaModelsUseFor(use,row.model.key);if(r.busy){oaSetStatus(sid,'ok','Another choice is being saved; try again.');return}const outcome=r.change&&r.change.outcome;if(outcome==='applied')oaSetStatus(sid,'ok',name+' is now the '+modelsUseWord(use)+' model for your apps.');else oaSetStatus(sid,'error',libraryChangeText[outcome]||'OpenAbstractions refused this choice.');await libraryRead()}catch(e){if(e&&e.message==='needs-key')oaSetStatus(sid,'error','This model needs a saved key before an app can use it.');else oaShowError(sid,e)}}
function libraryGroupBox(){const box=node('div'),heading=node('h3'),rows=node('div');box.append(heading,rows);box.parts={heading,rows};return box}
function libraryRenderModels(){const v=libraryView,box=el('models-local-rows'),all=v.models||[],models=all.filter(m=>!libraryAddable(m)),offers=all.filter(libraryAddable);
 el('models-offers-group').hidden=!offers.length;oaKeyedRows(el('models-offers-rows'),offers,m=>m.key,m=>libraryRows.get(m.key)||libraryRow(),libraryUpdate);
 if(!models.length){for(const k of [...libraryRows.keys()])if(!offers.some(m=>m.key===k))libraryRows.delete(k);box.replaceChildren(...(v.files_known&&v.catalog_known?[modelsEmptyNote()]:[]));return}
 libraryClear(box);
 const groups=libraryGroupWords.map(([id,title])=>({id,title,models:models.filter(m=>libraryGroupOf(m)===id)})).filter(g=>g.models.length);
 oaKeyedRows(box,groups,g=>g.id,libraryGroupBox,(group,g)=>{group.parts.heading.textContent=g.title;group.parts.heading.hidden=!g.title;oaKeyedRows(group.parts.rows,g.models,m=>m.key,m=>libraryRows.get(m.key)||libraryRow(),libraryUpdate)});
 for(const k of [...libraryRows.keys()])if(!all.some(m=>m.key===k))libraryRows.delete(k)}
function libraryTextRow(){const row=node('div','oa-row'),text=node('div','oa-row-text'),label=node('span','oa-row-label'),caption=node('span','oa-row-caption');text.append(label,caption);row.append(text);row.parts={label,caption};return row}
// In memory now: one row per loaded model with what it is for, the memory
// it holds, its engine and its speed; one row says so when nothing is
// loaded.
function libraryRunningModel(r){return (libraryView.models||[]).find(m=>m.key===r.key||(m.names||[]).includes(r.name))||null}
function libraryRunningRow(){const row=libraryTextRow();row.parts.speed=node('span','oa-row-caption');row.parts.used=node('span','oa-row-caption');row.children[0].append(row.parts.speed,row.parts.used);
 const control=node('div','oa-row-control'),free=node('button',null,'Unload'),status=libraryStatusLine();free.type='button';free.hidden=true;free.onclick=e=>{if(e&&e.preventDefault)e.preventDefault();return libraryUnloadPress(row)};control.append(free);row.append(control,status);row.parts.free=free;row.parts.status=status;return row}
// Unload asks once before it frees the model: the confirmation says that
// saved chats go on from where they were and how long a chat without a saved
// copy takes to read again at the model's measured speed.
function libraryUnloadAsk(r){const m=libraryRunningModel(r),speed=m&&(m.speeds||[])[0];return ['Confirm to unload '+(r.title||oaModelName(r.name))+'. Its saved chats go on from where they were, and the next answer reads only what is new.',speed&&speed.reread?speed.reread:''].filter(Boolean).join(' ')}
function libraryUnloadPress(row){const b=row.parts.free;if(b.dataset.armed!=='yes'){b.dataset.armed='yes';b.textContent='Confirm';row.parts.status.textContent=libraryUnloadAsk(row.resident);row.parts.status.hidden=false;return}b.dataset.armed='';b.textContent='Unload';return libraryFree(row)}
// Unload's answers in one sentence each (residents@1 Unload).
const libraryFreeSaid={unloaded:c=>Number(c.Freed||0)>0?'Freed '+oaBytes(c.Freed)+'.':'The memory is free.',unloading:()=>'The memory is freed once the answer that is running now ends.',not_loaded:()=>'This model is no longer in memory.',unsupported:()=>'This engine cannot free its memory on request.',unavailable:()=>'The runtime could not obtain an outcome; nothing was changed. Try again.',forbidden:()=>'You hold no rule for this; nothing was changed.',kept:()=>'The memory stays in use; nothing was changed.'};
async function libraryFree(row){const r=row.resident;if(!r)return;row.parts.free.disabled=true;row.parts.status.textContent='Waiting for your answer';row.parts.status.hidden=false;try{const c=await call('/models/free',{model:r.resident,['host']:r.engine});row.parts.status.textContent=c.Reason?String(c.Reason):Object.prototype.hasOwnProperty.call(libraryFreeSaid,c.Outcome)?libraryFreeSaid[c.Outcome](c):'The runtime gave an answer this Panel does not know; nothing may have changed.';row.parts.status.hidden=false}catch(e){row.parts.status.textContent=oaPlain(e&&e.message||e).line;row.parts.status.hidden=false}finally{row.parts.free.disabled=false}libraryRead()}
// Last used: the newest answered request for each model in the request
// records, read forward from where the last read ended. A record without a
// model or time is skipped; an unreadable journal leaves the line out.
const libraryUses=new Map();let libraryUseCursor=0,libraryApps=[];
async function libraryLastUseRead(){try{libraryApps=typeof oaRegisteredApps==='function'?await oaRegisteredApps():[];for(let i=0;i<256;i++){const p=await call('/inference/requests?cursor='+libraryUseCursor);if(p.Outcome==='gap'){libraryUseCursor=p.Next;continue}if(p.Outcome!=='page')return;for(const r of p.Entries||[]){const e=r&&r.Entry;if(e&&e.Model&&Number(e.UnixMs)>0&&e.Outcome==='completed'){const prior=libraryUses.get(e.Model);if(!prior||prior.at<e.UnixMs)libraryUses.set(e.Model,{at:e.UnixMs,program:e.Program})}}libraryUseCursor=p.Next;if(p.AtEnd||!(p.Entries||[]).length)return}}catch(e){console.warn('Models could not read when each model was last used')}}
function libraryAgo(ms){const d=Date.now()-ms;if(!(d>=0))return '';if(d<60e3)return 'just now';const m=Math.round(d/60e3);if(m<60)return m===1?'1 minute ago':m+' minutes ago';const h=Math.round(d/3600e3);if(h<24)return h===1?'1 hour ago':h+' hours ago';return oaWhen(new Date(ms).toISOString())}
function libraryLastUse(keys){let best=null;for(const k of keys){const u=libraryUses.get(k);if(u&&(!best||u.at>best.at))best=u}if(!best)return '';const app=libraryApps.find(a=>a.program===best.program),name=app?(app.title||oaShortName(app.program)):oaShortName(best.program);return name?'Last used by '+name+' '+libraryAgo(best.at):''}
function libraryRenderRunning(){const v=libraryView,box=el('models-running-rows'),list=v.running||[];if(!v.catalog_known){box.replaceChildren();return}libraryClear(box);oaKeyedRows(box,list.length?list:[{none:true}],r=>r.none?'none':r.key+'\n'+r.engine,libraryRunningRow,(row,r)=>{if(r.none){row.resident=null;row.parts.free.hidden=true;row.parts.label.textContent='No model in memory';row.parts.caption.textContent='A model loads when an app needs it.';row.parts.speed.hidden=true;row.parts.used.hidden=true;return}const m=libraryRunningModel(r),speed=m&&(m.speeds||[])[0];row.resident=r;row.parts.free.hidden=!(r.unloadable&&r.resident);row.parts.label.textContent=r.title||oaModelName(r.name);row.parts.caption.textContent=[libraryUsesText(r.uses),r.memory>0?'Holds '+oaBytes(r.memory):'',].filter(Boolean).join(' · ');libraryRowDetails(row,[speed&&speed.tokens?'Speed in tokens: '+speed.tokens:'','Runs on '+oaEngineName(r.engine)].filter(Boolean).join('\n'));row.parts.speed.textContent=speed?speed.text:'';row.parts.speed.hidden=!speed;const used=libraryLastUse([r.key,r.name].concat(m?m.names||[]:[]));row.parts.used.textContent=used;row.parts.used.hidden=!used})}
// Memory: the graphics card memory from the resource table, one bar per
// card with each holder by name and what is free. A loaded model's engine
// reads as the model it holds. The shell decodes each record and reports a
// damaged one (oaPanelResponse); a record without a resource is left out.
let libraryMemory=null;
function libraryMemoryHolder(h,titles){const parts=String(h.program||'').split(/:(.*)/s),host=parts[0]==='host'&&parts.length>1?parts:null;if(host){const r=((libraryView||{}).running||[]).filter(x=>x.engine===host[1]);if(r.length){const names=r.map(x=>x.title||oaModelName(x.name));return names.length===1?names[0]:names.slice(0,-1).join(', ')+' and '+names[names.length-1]}return oaEngineName(host[1])}return (titles||{})[h.program]||oaNameWords(oaShortName(h.program))||'Other programs'}
function libraryMemoryRow(){const row=libraryTextRow();row.parts.meter=node('div');row.parts.note=node('span','oa-row-caption');row.children[0].append(row.parts.meter,row.parts.note);return row}
function libraryMemoryRender(){const box=el('models-memory-rows'),v=libraryMemory;if(!v)return;const cards=(v.resources||[]).filter(r=>r&&/^card:/.test(String(r.resource||''))).map(r=>({card:r})),m=v.memory,rows=cards.slice();
 if(m&&m.total>0)rows.push({computer:m});
 if(!rows.length){box.replaceChildren(node('p','oa-empty','This PC reports no memory figures.'));return}
 libraryClear(box);
 oaKeyedRows(box,rows,x=>x.card?x.card.resource:'computer',libraryMemoryRow,(row,x)=>{
  if(x.computer){const used=x.computer.total-x.computer.available;row.parts.label.textContent='PC memory';row.parts.caption.textContent=oaBytesOf(used,x.computer.total)+' in use';row.parts.meter.replaceChildren(oaMeter([{label:'Apps and Windows',amount:used}],x.computer.total));row.parts.note.hidden=true;return}
  const r=x.card,holders=(r.holders||[]).filter(h=>Number(h.amount)>0).sort((a,b)=>b.amount-a.amount),total=Number(r.capacity)||0,used=Number(r.held)||holders.reduce((n,h)=>n+Number(h.amount),0);
  row.parts.label.textContent=cards.length>1?oaResourceLabel(r.resource):'Graphics memory';
  row.parts.caption.textContent=total?oaBytesOf(used,total)+' in use':oaBytes(used)+' in use';
  const parts=holders.map(h=>({label:libraryMemoryHolder(h,v.titles),amount:Number(h.amount)})),named=parts.reduce((n,p)=>n+p.amount,0);if(used>named)parts.push({label:'Other programs',amount:used-named});row.parts.meter.replaceChildren(oaMeter(parts,total));
  const top=holders[0],most=total&&top&&Number(top.amount)>total/2;
  row.parts.note.textContent=most?((n=>n+(/ and /.test(n)?' take':' takes'))(libraryMemoryHolder(top,v.titles)))+' most of the graphics memory. Other models load once some is free.':'';row.parts.note.hidden=!most});
}
var libraryMemoryRead=serial(async()=>{try{libraryMemory=await call('/card/table');oaSetStatus('models-memory-status','idle','');libraryMemoryRender()}catch(e){if(!libraryMemory)el('models-memory-rows').replaceChildren();oaShowError('models-memory-status',e)}});
function libraryStatus(){const v=libraryView;
 if(v.reading)oaSetStatus('models-local-status','loading','Reading model folders…');
 else if(v.files_refused)libraryProblem('models-local-status','This Panel may not read the model folders.',v.files_error);
 else if(v.files_error)oaRuntimeEcho('models-local-status',()=>libraryProblem('models-local-status','The model folders could not be read right now.',v.files_error),v.files_error);
 else if(v.catalog_refused)libraryProblem('models-local-status','This Panel may not see which engines run these models.',v.catalog_error);
 else if(v.catalog_error)libraryProblem('models-local-status','Which engines run these models is unknown right now.',v.catalog_error);
 else oaSetStatus('models-local-status','idle','');
 if(v.catalog_refused)libraryProblem('models-running-status','This Panel may not see which models are loaded.',v.catalog_error);
 else if(v.catalog_error)libraryProblem('models-running-status','Which models are loaded is unknown right now.',v.catalog_error);
 else oaSetStatus('models-running-status','idle','')}
// libraryDefaultsRead reads what an app without its own choice follows for
// each account policy: the selection owner's effective resolution, which
// includes the profile default Setup writes (INF-R1).
async function libraryDefaultsRead(){const found={};await Promise.all(Object.entries(modelsDefaultPolicies).map(async([use,name])=>{try{const r=await call('/registry/selection',{edit:'effective',name});const read=r.read||{},first=read.outcome==='found'&&read.policy&&(read.policy.candidates||[])[0];if(first)found[use]=first.model}catch(e){}}));libraryDefaults=found}
// libraryRead reads the model rows; while the first read of the model
// folders runs it asks again after a few seconds.
var libraryRead=serial(async()=>{let v;try{v=await call('/inference/library')}catch(e){if(!libraryView){el('models-local-rows').replaceChildren();el('models-running-rows').replaceChildren()}oaShowError('models-local-status',e);oaShowError('models-running-status',e);return}
 await libraryDefaultsRead();await libraryContextRead();await libraryLastUseRead();await localReady;libraryView=v;oaSourceTitles=v.source_titles||{};libraryRenderModels();libraryRenderRunning();libraryRenderEngines();libraryMemoryRender();libraryStatus();
 if(v.reading&&typeof setTimeout==='function'){clearTimeout(libraryTimer);libraryTimer=setTimeout(()=>libraryRead(),3000)}});
// Engines lists model servers and the packages each native provider declares.
// The Registry provides readiness and the Router provides package identities.
// A model server with an earlier declaration still has its own status row.
let libraryEngineHosts=[],libraryEngineNatives=[],libraryEngineNativeError='';
const libraryCannotStart=new Set(['refused','unreachable','not_ready','disabled']);
function libraryNativeEngines(v){
 const providers=v.providers||{};
 if(v.providers_error||providers.Outcome!=='page')throw Error(v.providers_error||'provider declarations: '+(providers.Outcome||'no reply'));
 const packages=v.engine_packages||{};
 return(providers.Declarations||[]).filter(d=>d.Role==='provider'&&d.Declaration&&(d.Declaration.Contracts||[]).some(c=>String(c).startsWith('abstraction.inference/'))).map(d=>{
  const name=d.Declaration.Name;
  return{name,readiness:String(d.Readiness||''),why:String(d.Why||''),packages:Object.prototype.hasOwnProperty.call(packages,name)?packages[name]:[]};
 });
}
async function libraryEngines(){const box=el('models-engine-rows');let l;try{[l,libraryEngineNatives]=await Promise.all([call('/inference/hosts'),call('/registry/view').then(v=>{const n=libraryNativeEngines(v);libraryEngineNativeError='';return n}).catch(e=>{libraryEngineNativeError=String(e&&e.message||e);return[]})])}catch(e){box.replaceChildren();oaShowError('models-engine-status',e);return}if(l.Outcome!=='page'){libraryEngineHosts=[];if(!libraryEngineNatives.length&&!libraryEngineNativeError){box.replaceChildren();libraryProblem('models-engine-status',l.Outcome==='forbidden'?'This Panel may not read the model servers.':'The model servers could not be read right now.',l.Outcome);return}}else{libraryEngineHosts=l.Hosts||[];oaSetStatus('models-engine-status','idle','')}libraryRenderEngines();if(libraryView)libraryRenderModels()}
function libraryNativeRows(n){
 const packages=new Map();
 for(const entry of n.packages||[])if(entry.ID&&!packages.has(entry.ID))packages.set(entry.ID,entry);
 const loaded=packages.size<=1&&((libraryView&&libraryView.running)||[]).some(r=>r.engine===n.name);
 const stopped=!loaded&&libraryCannotStart.has(n.readiness);
 const held=((libraryView&&libraryView.running)||[]).filter(r=>r.engine===n.name).map(r=>r.title||oaModelName(r.name));
 const state=loaded?'Runs '+(held.length>1?held.slice(0,-1).join(', ')+' and '+held[held.length-1]:held[0]):stopped?'Cannot start':packages.size>1?'':'Starts when an app asks';
 const plainWhy=n.why&&!/[a-z]:\\|\\\\|\/[\w.-]+\/|\.(exe|dll)\b/i.test(n.why)?n.why:'';
 const readinessWords={refused:'it was refused',unreachable:'it does not answer',not_ready:'it is not ready yet',disabled:'it is turned off'};
 const caption=stopped?(/^stopped\b/i.test(plainWhy)?plainWhy:'Stopped: '+(plainWhy||readinessWords[n.readiness]||'it could not start')):'On this PC'+(state?' · '+state:'');
 const reason=stopped?[n.why,'Readiness: '+n.readiness].filter(Boolean).join('\n'):'';
 if(!packages.size)return[{key:'native\n'+n.name,name:n.name,caption,details:reason,stopped}];
 return Array.from(packages.values(),pkg=>({
  key:'package\n'+n.name+'\n'+pkg.ID,name:n.name,label:pkg.Name,caption,stopped,
  details:[pkg.Version?'Version '+pkg.Version:'',pkg.Binding,pkg.BindingReason,reason].filter(Boolean).join('\n')
 }));
}
function libraryRowDetails(row,raw){let d=row.parts.details;if(!raw){if(d)d.hidden=true;return}if(!d){d=node('details','oa-error-details');const s=node('summary',null,'Technical details'),pre=node('pre');d.append(s,pre);row.children[0].append(d);row.parts.details=d}d.hidden=false;d.children[1].textContent=raw}
function libraryRenderEngines(){const box=el('models-engine-rows'),names=libraryEngineNatives.map(n=>n.name),hosts=libraryEngineHosts.filter(h=>!h.Entry.Hosted&&!names.includes(h.Entry.Name)),rows=hosts.map(h=>({key:'host\n'+h.Entry.Name,name:h.Entry.Name,caption:(h.Entry.Hosted?'Online service':'On this PC')+' · '+oaHostState(h.Up)})).concat(libraryEngineNatives.flatMap(libraryNativeRows));if(libraryEngineNativeError)rows.push({key:'native-error',label:'Engines cannot be read now.',caption:'',details:libraryEngineNativeError});if(!rows.length){box.replaceChildren(node('p','oa-empty','No engines yet.'));return}libraryClear(box);oaKeyedRows(box,rows,r=>r.key,libraryTextRow,(row,r)=>{row.parts.label.textContent=r.label||oaEngineName(r.name);row.parts.label.title=r.name||'';row.parts.caption.textContent=r.caption;libraryRowDetails(row,r.details);libraryStoppedLink(row,r.stopped)})}
// libraryStoppedLink gives a stopped engine's row the one place that starts
// it again: Services, where its readiness and Turn on are.
function libraryStoppedLink(row,on){let c=row.parts.go;if(on&&!c){c=node('div','oa-row-control');const a=node('a',null,'Open Services');a.href='/registry?k='+encodeURIComponent(key||'');c.append(a);row.append(c);row.parts.go=c}if(c)c.hidden=!on}
el('models-providers').href='/registry?k='+encodeURIComponent(key||'');
// setupStepLoad and setupStepReady are the established setup's row
// (setupStepScript, in the script before this one).
oaModelsFirstReads.push(libraryRead(),libraryMemoryRead(),libraryEngines(),setupStepReady);
// The live reread (modelsLive) runs these hooks with live set.
oaModelsHooks.push(live=>{if(live){libraryRead();libraryMemoryRead();libraryEngines();setupStepLoad()}});
// librarySpeedsFollow follows speeds@1 Observe while the page is shown and
// reads the model rows again when a new speed arrives.
let librarySpeedsRun=null,librarySpeedsVersion='';
function librarySpeedsPause(signal,ms){return new Promise(resolve=>{const timer=setTimeout(done,ms);function done(){clearTimeout(timer);signal.removeEventListener('abort',done);resolve()}signal.addEventListener('abort',done,{once:true})})}
async function librarySpeedsFollow(run){while(!run.signal.aborted){try{const o=await call('/inference/speeds/observe?'+new URLSearchParams({version:librarySpeedsVersion}),undefined,run.signal);if(run.signal.aborted)return;if(o.outcome==='changed'){const first=!librarySpeedsVersion;librarySpeedsVersion=o.version||'';if(!first)await libraryRead()}else if(o.outcome!=='unchanged')await librarySpeedsPause(run.signal,5000)}catch(e){if(run.signal.aborted)return;await librarySpeedsPause(run.signal,5000)}}}
function librarySpeedsStart(){if(librarySpeedsRun||document.visibilityState==='hidden'||typeof AbortController==='undefined')return;const run=new AbortController();librarySpeedsRun=run;librarySpeedsFollow(run).finally(()=>{if(librarySpeedsRun===run)librarySpeedsRun=null})}
function librarySpeedsStop(){if(librarySpeedsRun){librarySpeedsRun.abort();librarySpeedsRun=null}}
librarySpeedsStart();
if(typeof window!=='undefined'&&typeof window.addEventListener==='function'){window.addEventListener('pagehide',librarySpeedsStop);window.addEventListener('pageshow',librarySpeedsStart)}
if(typeof document.addEventListener==='function')document.addEventListener('visibilitychange',()=>{if(document.visibilityState==='hidden')librarySpeedsStop();else librarySpeedsStart()});
</script>`
