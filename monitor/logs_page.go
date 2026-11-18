package main

import (
	"html"
	"strings"
)

// logsPage is the Panel's Logs page (architect ruling C3 of 2026-11-23, the
// 0.9.0 viewer): one list of every log this Panel may read, OA records and
// this computer's system logs merged by time through
// abstraction.logging/view@1 (/logs/view, logs_view.go). It opens on the
// last hour, newest first, following: new rows arrive at the top. Filters
// are the source or app, the level, a search text and the window; changing
// one reads again. Crash rows and the records kept around an error are
// marked, a native row names its source, and Show more pages older rows.
// Refused items and gaps read as one sentence. Prepare debug package saves
// the logging service's package of the window and program shown
// (/logging/package, logging_package.go) as a browser download; a refusal
// reads as one sentence in the status line. An app's
// page links here with ?program=.
var logsPage = pageOwnsReady(oaPageHead("logs", "Logs", "Records from your apps and this computer's system logs.")) +
	runtimeGroup(oaGroup("logs-records", "Records", "",
		oaRow("", "", `<select id="logs-source" aria-label="Source">`+logsSourceOptions()+`</select> <span id="logs-range"></span> <span id="logs-level"></span> `+
			`<input id="logs-text" type="search" placeholder="Search messages" aria-label="Search messages" maxlength="256">`, ""),
		`<div id="logs-custom" hidden>`+oaRow("Custom range", "", `<label>From <input id="logs-from" type="datetime-local"></label> <label>Until <input id="logs-until" type="datetime-local"></label> <button id="logs-custom-apply" type="button" data-status="logs-status">Apply</button>`, "")+`</div>`,
		`<div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="logs-state">Following new records</span></div><div class="oa-row-control">`+
			`<button id="logs-follow" type="button" data-status="logs-status">Pause</button> <button id="logs-package" type="button" data-status="logs-status">Prepare debug package</button></div></div>`,
		oaStatus("logs-status"),
		oaStatusLine("logs-notice", false),
		`<div id="logs-list"></div>`,
		`<button id="logs-more" type="button" data-status="logs-status" hidden>Show more</button>`)) +
	`<script>` + serviceCommonScript + packageSaveScript + logsScript + `</script>`

// logsSourceOptions is the source chooser as served: All, then this
// platform's native sources. The script adds each program it sees.
func logsSourceOptions() string {
	options := `<option value="">All</option><optgroup label="System logs" id="logs-sources">`
	for _, id := range nativeLogSources() {
		options += `<option value="source:` + html.EscapeString(id) + `">` + html.EscapeString(logsSourceName(id)) + `</option>`
	}
	return options + `</optgroup><optgroup label="Apps" id="logs-programs"></optgroup>`
}

// logsScript drives the page. Each read or follow run owns its replies
// through lgEpoch, so a filter change drops a reply still in flight.
var logsScript = strings.TrimSpace(`
let lgEpoch=0,lgRequest=null,lgNext='',lgFollow='',lgQuery=null,lgFollowing=true,lgLooping=false,lgRange='hour',lgLevel='';
const lgPrograms=new Set(),lgKept=1000;
const lgRanges=[['hour','Last hour',3600e3],['today','Today','today'],['week','Last 7 days',7*86400e3],['custom','Custom',null]];
const lgLevels=[['','Everything'],['4','Warnings and errors'],['8','Errors']];
const lgContext={before_error:'Before an error',after_error:'After an error',context_other:'Near an error'};
function lgNode(tag,cls,text){const n=document.createElement(tag);if(cls)n.className=cls;if(text!=null)n.textContent=text;return n}
function lgLevelWord(level){return level>=12?'Crash':level>=8?'Error':level>=4?'Warning':level>=0?'Info':'Debug'}
// lgWhen is a row's time with seconds, and its date when not today.
function lgWhen(t){const d=new Date(t);if(isNaN(d.getTime()))return String(t||'');const clock=oaClockText(d,true);return d.toDateString()===new Date().toDateString()?clock:d.toLocaleDateString()+' '+clock}
// lgWho names a row's writer: the program for an OA record, the claimed
// writer and its source for a native one.
function lgWho(r){if(r.source==='oa')return r.program?shortName(r.program):'OpenAbstractions';return [r.writer,r.sourceName||r.source].filter(Boolean).join(' in ')}
function lgSince(){const found=lgRanges.find(c=>c[0]===lgRange);if(lgRange==='custom'){const v=el('logs-from').value;const d=new Date(v);return v&&!isNaN(d.getTime())?d.toISOString():new Date(Date.now()-3600e3).toISOString()}if(found[2]==='today'){const d=new Date();d.setHours(0,0,0,0);return d.toISOString()}return new Date(Date.now()-found[2]).toISOString()}
function lgUntil(){if(lgRange!=='custom')return '';const v=el('logs-until').value;const d=new Date(v);return v&&!isNaN(d.getTime())?d.toISOString():''}
// lgLive is a window that reaches now, the only one worth following.
function lgLive(){return !lgQuery||!lgQuery.until}
// lgSelection is the filter as /logs/view's query; a follow and Show more
// repeat it exactly, since logging seals a cursor to its selection.
function lgSelection(){const q={since:lgSince()};const until=lgUntil();if(until)q.until=until;const source=el('logs-source').value;if(source.startsWith('program:'))q.program=source.slice(8);else if(source.startsWith('source:'))q.source=source.slice(7);if(lgLevel)q.level=lgLevel;const text=el('logs-text').value.trim();if(text)q.text=text.slice(0,256);return q}
function lgURL(extra){return '/logs/view?'+new URLSearchParams({...lgQuery,...extra})}
function lgAddProgram(program){if(!program||lgPrograms.has(program))return;lgPrograms.add(program);const group=el('logs-programs');const o=lgNode('option','',shortName(program));o.value='program:'+program;o.title=program;const after=[...group.children].find(c=>c.textContent.localeCompare(o.textContent)>0);group.insertBefore(o,after||null)}
// lgRow builds one row: message, a caption of time, level, writer and mark,
// and a crash line. A row with more to show (a longer message, attributes)
// is an expander that opens to them. A record's text is marked
// data-oa-record: it shows what was written (panel_rules.js).
function lgRow(r){const message=String(r.message||''),first=message.split(/\r?\n/)[0],attrs=r.attrs&&Object.keys(r.attrs).length?r.attrs:null,long=first!==message||first.length>240;
 const text=lgNode('span','oa-row-text');text.setAttribute('data-oa-record','');
 const said=r.crash?[r.crash.kind,r.crash.value].filter(Boolean).join(': ')||first:first;
 text.append(lgNode('span','oa-row-label',long&&!r.crash?first.slice(0,240)+'…':said||'(no message)'));
 text.append(lgNode('span','oa-row-caption',[lgWhen(r.time),lgLevelWord(r.level),lgWho(r),lgContext[r.context]||''].filter(Boolean).join(' · ')));
 let row;
 if(attrs||long||r.program){row=lgNode('details','oa-expander');const summary=lgNode('summary');const chevron=lgNode('span','oa-row-chevron');chevron.setAttribute('aria-hidden','true');summary.append(text,chevron);
  const body=lgNode('div','oa-expander-body');body.setAttribute('data-oa-record','');
  if(long)body.append(lgNode('p','',message));
  if(attrs)for(const k of Object.keys(attrs).sort())body.append(lgNode('p','',k+' = '+attrs[k]));
  if(r.program)body.append(lgNode('p','','program = '+r.program));
  row.append(summary,body)}
 else{row=lgNode('div','oa-row');row.append(text)}
 row.dataset.source=r.source;if(r.crash)row.dataset.mark='crash';else if(r.context)row.dataset.mark=r.context;
 if(r.crash){const c=lgNode('p','oa-status','This program crashed.');c.setAttribute('data-state','error');text.append(c)}
 if(r.program)lgAddProgram(r.program);return row}
function lgTrim(){const list=el('logs-list');while(list.children.length>lgKept)list.removeChild(list.lastChild)}
function lgSay(){el('logs-state').textContent=!lgLive()?'This window has ended':lgFollowing?'Following new records':'Paused';el('logs-follow').textContent=lgFollowing?'Pause':'Follow';el('logs-follow').hidden=!lgLive()}
function lgNotice(v){if(v.notice)oaSetStatus('logs-notice','ok',v.notice)}
function lgStop(){lgEpoch++;if(lgRequest)lgRequest.abort();lgRequest=null;lgLooping=false}
// lgRead reads the window newest first: the first page on a filter change,
// the next earlier page with Show more.
async function lgRead(more){if(!more){lgStop();lgQuery=lgSelection();lgNext='';oaSetStatus('logs-notice','idle','');oaSetStatus('logs-status','loading','Loading…')}
 const epoch=lgEpoch;const request=lgRequest=new AbortController();
 try{const v=await call(lgURL({mode:'read',cursor:more?lgNext:''}),null,request.signal);if(epoch!==lgEpoch)return;
  if(v.outcome!=='page'){oaSetStatus('logs-status','error',v.outcome==='invalid'?'OpenAbstractions logging refused this filter.':'OpenAbstractions logging cannot read logs right now.');el('logs-more').hidden=true;return}
  const rows=v.rows.map(lgRow);if(more)el('logs-list').append(...rows);else el('logs-list').replaceChildren(...rows);lgTrim();
  lgNext=v.next;if(!more)lgFollow=v.follow;el('logs-more').hidden=v.atEnd;lgNotice(v);
  const empty=!el('logs-list').children.length;const range=(lgRanges.find(c=>c[0]===lgRange)||[])[1]||'';
  oaSetStatus('logs-status','ok',empty?(lgRange==='custom'?'No records in this window.':'No records in the '+(lgRange==='hour'?'last hour':lgRange==='today'?'day so far':'last 7 days')+'.'):more&&!rows.length?'No earlier records.':'');
  lgSay();if(!more&&lgFollowing&&lgLive())lgLoop()}
 catch(e){if(epoch===lgEpoch&&!(e&&e.name==='AbortError'))fail('logs-status',e)}finally{if(lgRequest===request)lgRequest=null}}
// lgLoop follows: each reply's rows come oldest first and go on top.
async function lgLoop(){if(lgLooping)return;lgLooping=true;const epoch=lgEpoch;
 while(lgFollowing&&epoch===lgEpoch&&lgLive()){const request=new AbortController();lgRequest=request;
  try{const v=await call(lgURL({mode:'follow',cursor:lgFollow,wait:'10000',count:'256'}),null,request.signal);if(epoch!==lgEpoch)return;
   if(v.outcome!=='page'){oaSetStatus('logs-status','error','OpenAbstractions logging stopped following.');lgFollowing=false;break}
   lgFollow=v.follow;lgNotice(v);const list=el('logs-list');for(const r of v.rows)list.insertBefore(lgRow(r),list.firstChild);lgTrim();
   if(v.rows.length&&el('logs-status').textContent.startsWith('No records'))oaSetStatus('logs-status','ok','')}
  catch(e){if(epoch!==lgEpoch||e&&e.name==='AbortError')return;fail('logs-status',e);lgFollowing=false;break}
  finally{if(lgRequest===request)lgRequest=null}}
 if(epoch===lgEpoch){lgLooping=false;lgSay()}}
function lgRenderChoices(id,choices,current,pick){const out=el(id);out.replaceChildren();for(const[value,label]of choices){const b=lgNode('button',current===value?'active':'',label);b.type='button';b.setAttribute('data-status','logs-status');b.setAttribute('aria-pressed',current===value?'true':'false');b.onclick=()=>pick(value);out.append(b)}}
function lgRenderRange(){lgRenderChoices('logs-range',lgRanges.map(c=>[c[0],c[1]]),lgRange,v=>{lgRange=v;lgRenderRange();el('logs-custom').hidden=v!=='custom';if(v==='custom'){lgCustomDefaults();return}lgFollowing=true;return lgRead(false)})}
function lgRenderLevel(){lgRenderChoices('logs-level',lgLevels,lgLevel,v=>{lgLevel=v;lgRenderLevel();return lgRead(false)})}
function lgLocal(d){const p=n=>String(n).padStart(2,'0');return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())+'T'+p(d.getHours())+':'+p(d.getMinutes())}
function lgCustomDefaults(){if(!el('logs-from').value)el('logs-from').value=lgLocal(new Date(Date.now()-3600e3));if(!el('logs-until').value)el('logs-until').value=lgLocal(new Date())}
el('logs-custom-apply').onclick=()=>lgRead(false);
el('logs-source').onchange=()=>lgRead(false);
let lgTyping=null;
el('logs-text').addEventListener('input',()=>{clearTimeout(lgTyping);lgTyping=setTimeout(()=>lgRead(false),400)});
el('logs-more').onclick=()=>lgRead(true);
el('logs-follow').onclick=()=>{if(lgFollowing){lgFollowing=false;lgStop();lgSay();return}lgFollowing=true;lgSay();return lgLoop()};
// Prepare debug package saves the logging package of the window
// and program shown as a download; a package covers at most 7 days.
el('logs-package').onclick=()=>{const q=lgQuery||lgSelection();const until=q.until||new Date().toISOString();let since=q.since;const floor=new Date(Date.parse(until)-7*86400e3+60e3).toISOString();if(!since||since<floor)since=floor;const p=new URLSearchParams({k:key,since,until});if(q.program)p.set('program',q.program);return oaSavePackage('logs-status',p)};
const lgStart=new URLSearchParams(location.search).get('program');
if(lgStart){lgAddProgram(lgStart);el('logs-source').value='program:'+lgStart}
lgRenderRange();lgRenderLevel();
lgRead(false).finally(()=>oaReady());
`)
