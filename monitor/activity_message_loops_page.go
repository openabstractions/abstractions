package main

var messageLoopControls = `<div id="message-loop-controls" hidden>` + oaRow("Stop agents that keep answering each other", "When two agents keep replying to each other, OpenAbstractions stops them after this many replies.",
	`<select id="message-loop-global" aria-label="Stop agents that keep answering each other" disabled></select>`, "message-loop-status") +
	`<div id="message-loop-pairs"></div></div>`

const messageLoopScript = `
const messageLoopRoute='/activity/messages/loops';
const messageLoopChoices=[[6,'After 6 replies'],[12,'After 12 replies'],[24,'After 24 replies'],[0,'Off']];
let messageLoopPage=null,messageLoopEpoch=0,messageLoopReading=false,messageLoopSaving=false;

function messageLoopOptions(select,includeGlobal){
 const choices=includeGlobal?[['','Use the setting above'],...messageLoopChoices]:messageLoopChoices;
 for(const [value,label] of choices){const option=document.createElement('option');option.value=String(value);option.textContent=label;select.append(option)}
}

function renderMessageLoopControls(){
 const global=el('message-loop-global');
 const pairs=el('message-loop-pairs');
 global.disabled=messageLoopSaving||!messageLoopPage;
 if(messageLoopPage)global.value=String(messageLoopPage.replies);
 pairs.replaceChildren();
 if(!messageLoopPage)return;
 const revision=messageLoopPage.revision;
 for(const pair of messageLoopPage.pairs){
  const title=pair.first+' and '+pair.second;
  const row=workRow(title,pair.stops.length?'':'Working');
  const select=document.createElement('select');
  select.setAttribute('aria-label','Stop agents that keep answering each other, for '+title);
  messageLoopOptions(select,true);
  select.value=pair.replies==null?'':String(pair.replies);
  select.disabled=messageLoopSaving;
  select.onchange=()=>saveMessageLoop({action:'pair',revision,pair:pair.id,replies:select.value===''?null:Number(select.value)});
  row.control.append(select);
  for(const stop of pair.stops){
   const conversation=document.createElement('div');
   conversation.className='oa-row-control';
   const state=document.createElement('span');
   state.className='oa-row-caption';
   state.textContent='Stopped a reply loop '+oaWhen(stop.stoppedAt);
   if(stop.firstChat&&stop.secondChat)state.textContent+=' · '+stop.firstChat+' and '+stop.secondChat;
   const button=document.createElement('button');
   button.type='button';
   button.textContent='Let it continue';
   button.disabled=messageLoopSaving;
   button.onclick=()=>saveMessageLoop({action:'continue',conversation:stop.conversation,stop:stop.id});
   conversation.append(state,button);
   row.append(conversation);
  }
  pairs.append(row);
 }
}

async function fetchMessageLoopPages(epoch){
 // Discard the whole partial read if settings change between pages.
 for(let attempt=0;attempt<2;attempt++){
  const pairs=new Map(),seen=new Set();
  let first=null,cursor='';
  do{
   const url=cursor?messageLoopRoute+'?cursor='+encodeURIComponent(cursor):messageLoopRoute;
   const page=await call(url);
   if(epoch!==messageLoopEpoch)return null;
   if(page.outcome==='gap'||(first&&page.outcome==='page'&&page.revision!==first.revision))break;
   if(page.outcome!=='page')return page;
   first??=page;
   for(const pair of page.pairs){
    const row=pairs.get(pair.id);
    if(row)row.stops.push(...pair.stops);
    else pairs.set(pair.id,{...pair,stops:[...pair.stops]});
   }
   cursor=page.cursor||'';
   if(!cursor)return {outcome:'page',revision:first.revision,replies:first.replies,pairs:[...pairs.values()]};
   if(seen.has(cursor))return {outcome:'unavailable'};
   seen.add(cursor);
  }while(cursor);
 }
 return {outcome:'gap'};
}

async function readMessageLoopSettings(){
 if(messageLoopReading||messageLoopSaving||document.hidden)return;
 const epoch=++messageLoopEpoch;
 messageLoopReading=true;
 try{
  const page=await fetchMessageLoopPages(epoch);
  if(!page||epoch!==messageLoopEpoch)return;
  el('message-loop-controls').hidden=page.outcome==='unsupported';
  if(page.outcome!=='page'){
   messageLoopPage=null;
   renderMessageLoopControls();
   if(page.outcome!=='unsupported')oaSetStatus('message-loop-status','error','Reply loop settings are unavailable.');
   return;
  }
  if(JSON.stringify(messageLoopPage)!==JSON.stringify(page)){
   messageLoopPage=page;
   renderMessageLoopControls();
   oaSetStatus('message-loop-status','idle','');
  }
 }catch(e){
  if(epoch!==messageLoopEpoch)return;
  el('message-loop-controls').hidden=false;
  messageLoopPage=null;
  renderMessageLoopControls();
  oaShowError('message-loop-status',e);
 }finally{if(epoch===messageLoopEpoch)messageLoopReading=false}
}

async function saveMessageLoop(edit){
 if(messageLoopSaving||!messageLoopPage)return;
 messageLoopEpoch++;
 messageLoopReading=false;
 messageLoopSaving=true;
 renderMessageLoopControls();
 oaSetStatus('message-loop-status','loading','Saving…');
 let problem='';
 try{
  const reply=await call(messageLoopRoute,edit);
  if(reply.outcome==='conflict')problem='Messages changed. Review the latest settings.';
  else if(reply.outcome!=='applied')problem='OpenAbstractions could not apply that change.';
 }catch(e){problem=e.message||String(e)}
 finally{
  messageLoopSaving=false;
  messageLoopPage=null;
  renderMessageLoopControls();
 }
 await readMessageLoopSettings();
 if(problem)oaSetStatus('message-loop-status','error',problem);
}

messageLoopOptions(el('message-loop-global'),false);
el('message-loop-global').onchange=()=>saveMessageLoop({action:'global',revision:messageLoopPage?.revision,replies:Number(el('message-loop-global').value)});
`
