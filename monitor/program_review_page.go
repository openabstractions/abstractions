package main

// Both Models and Providers expose the canonical PROGRAM review. The browser
// sends only a key and observed revision; the backend rereads the complete Spec.
// While the runtime-down banner shows, the section is hidden whole
// (data-runtime-echo): its list cannot be read then.
const programReviewPanel = `<section id="program-review-section" data-runtime-echo class="oa-group" hidden><h2>Programs needing review</h2><p class="oa-caption">Review these apps to keep using them.</p><p class="oa-status" id="program-review-status" role="status" aria-live="polite" data-state="idle"></p><div id="program-review-rows"></div></section>
<script>(function(){
 const section=document.getElementById('program-review-section'),rows=document.getElementById('program-review-rows'),status=document.getElementById('program-review-status'),key=new URLSearchParams(location.search).get('k');
 let last='';
 async function request(body){const response=await fetch('/registry/programs',{method:body?'POST':'GET',headers:{'X-Panel-Key':key,'Content-Type':'application/json'},...(body?{body:JSON.stringify(body)}:{})});if(!response.ok)throw Error(await response.text());return response.json()}
 async function review(record,button){button.disabled=true;status.textContent='Requesting a native review…';try{const answer=await request({action:'review',key:record.Key,revision:record.Revision});status.textContent=answer.reason||('Review status: '+answer.outcome);await refresh()}catch(error){oaShowError('program-review-status',error)}finally{button.disabled=false}}
 function element(tag,className,text){const node=document.createElement(tag);if(className)node.className=className;if(text)node.textContent=text;return node}
 function reviewCaption(record,supported,pending){
  if(!supported)return "This program can't be reviewed here yet.";
  if(record.State==='disabled')return 'This program is disabled. Its current choice is preserved.';
  if(record.VerificationReason==='identity:unpinned')return 'OpenAbstractions needs to check this program again.';
  if(record.Reason==='approval:unavailable')return 'The native review question is unavailable. Try this review again.';
  if(pending)return 'Answer the open OpenAbstractions question to use this program.';
  if(record.Verification==='changed')return 'The program file changed. Review it before using it.';
  return 'Review it to use this program.'
 }
 function rowFor(record){
  const row=element('div','oa-row'),text=element('div','oa-row-text');
  const spec=record.Spec,supported=(spec.Providers||[]).length>0&&!(spec.Applications||[]).length&&!(spec.Remotes||[]).length;
  const pending=record.State==='pending_approval'&&record.Verification!=='changed'&&String(record.Reason||'').startsWith('Review the open OpenAbstractions question');
  const cause=reviewCaption(record,supported,pending);
  text.append(element('span','oa-row-label',record.ProductName||'Registered program'),element('span','oa-row-caption',cause));
  // The program's path and the service's reason are raw values: they sit
  // behind Technical details (architect ruling 2026-11-09, second block).
  const details=oaTechnical(element('details','oa-expander')),summary=element('summary',null,'Technical details');
  details.append(summary,element('p',null,record.Spec.Program));
  if(record.Reason||record.VerificationReason)details.append(element('p',null,record.Reason||record.VerificationReason));
  text.append(details);row.append(text);
  if(supported&&record.State!=='disabled'){
   const control=element('div','oa-row-control'),action=element('div');
   const button=element('button',null,pending?'Waiting for your answer':'Review');
   if(!pending)action.append(element('p','oa-row-caption',"Choosing Don't allow removes it from OpenAbstractions."));
   button.disabled=pending;button.onclick=()=>review(record,button);action.append(button);control.append(action);row.append(control);
  }
  return row;
 }
 async function refresh(){
  try{
   const answer=await request(),registrations=answer.registrations;
   if(registrations!==null&&!Array.isArray(registrations))throw Error('Invalid program registrations');
   const records=(registrations||[]).filter(record=>record.IdentityEvidence==='program'&&(record.Verification==='changed'||record.State==='pending_approval'));
   const signature=JSON.stringify(records);if(signature===last)return;last=signature;
   section.hidden=!records.length;rows.replaceChildren(...records.map(rowFor));
  }catch(error){
   console.warn('Panel could not read programs needing review');
   last='';section.hidden=true;rows.replaceChildren();status.textContent='';
  }
 }
 window.programReviewRefresh=refresh;refresh();if(typeof setInterval==='function')setInterval(()=>{if(document.visibilityState!=='hidden')refresh()},15000);
})();</script>`
