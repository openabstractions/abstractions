package main

import (
	"html"
	"strings"
)

// identitySection is the Identity section of the Settings page: which
// runtime this device is using, how it recognized this Panel, and what this
// platform can prove about it. It had its own page at /identity until the
// Panel pages audit (research/adopter-boundary/AUDIT-2026-10-06.md) folded it
// into Settings; /identity still answers the guarded JSON call identityScript
// makes, inside the Settings page's one script tag. Its one caption states that plainly (task
// 2026-09-23, twelfth first-time visitor, finding 3: the page used to lay
// out every paragraph this check produces, one after another); the check
// itself then shows only the verdict sentence, with everything else it can
// also show behind a single Technical details disclosure.
//
// In the Panel redesign (research/panel-redesign/SPEC.md §4, slice S9) this
// section is Settings' About, shown on arrival: the Panel's version, the
// runtime it is connected to, and the identity verdict, each a row.
var identitySection = `<section id="identity" class="oa-group"><h2>About</h2>` +
	oaRow("Version", "", `<span id="about-version">`+html.EscapeString(panelVersionText())+`</span>`, "") +
	runtimeEcho(oaRow("Connection", "", "", "about-runtime")) +
	devKeysSlot +
	// This Panel: one caption (when it was checked), a short verdict as the
	// row's status line, and the full explanation in its Technical details.
	strings.TrimSuffix(strings.Replace(oaRow("This Panel", "Checking…", `<button id="identity-check" type="button">Check again</button>`, "identity-status"),
		`<span class="oa-row-caption">`, `<span class="oa-row-caption" id="identity-checked">`, 1), "</div>") +
	`<div id="identity-view"></div></div></section>`

// identityScript shares the Settings page's script with loggingScript, which
// declares the same standing phrases as standingText; this copy carries its
// own name so the two declarations never collide.
const identityScript = `
// identityPara writes one finding as a status line: .oa-status with
// data-state (ok, error) and, for what was proven, data-evidence (verified,
// claimed); no page-local class (SPEC §6).
const identityEvidence={verified:['ok','verified'],asserted:['ok','claimed'],claim:['ok','claimed'],error:['error','']};
function identityPara(parent,text,kind,title){const p=para(parent,text,'',title);const [state,evidence]=identityEvidence[kind]||['idle',''];p.className='oa-status';if(p.setAttribute){p.setAttribute('data-state',state);if(evidence)p.setAttribute('data-evidence',evidence)}else{p.dataset=Object.assign(p.dataset||{},{state},evidence?{evidence}:{})}return p}

const identityStandingText={established:'verified by the logging service',vouched:'vouched for through a trusted path',asserted:'asserts verification nothing the Panel trusts stands behind'};
// identityMechanismText and identityTransportText read the raw mechanism
// ("identity/windows") and transport ("npipe") words as a plain phrase
// (task 2026-09-23, eighth first-time visitor, finding 7): "established by
// identity/windows over npipe" is now "established by the Windows identity
// check over a named pipe". An unlisted future word still shows, unchanged,
// the same way storeLabel (credentials_page.go) treats an unrecognized
// platform store word.
const identityMechanismText={'identity/windows':'the Windows identity check','identity/linux':'the Linux identity check','identity/darwin':'the macOS identity check'};
function identityMechanismPhrase(m){return identityMechanismText[m]||m}
const identityTransportText={npipe:'a named pipe',unix:'a Unix domain socket'};
function identityTransportPhrase(t){return identityTransportText[t]||t}
const identityCodeText={signed:'OpenAbstractions\' program is code-signed on this machine',bound:'OpenAbstractions\' program is verified by content match but not code-signed on this machine',unsigned:'OpenAbstractions\' program is not code-signed on this machine',none:'OpenAbstractions\' program\'s code identity is not verified on this machine'};
const identityProofPhrase={kernel:'proven by the operating system',signed:'proven by a validated code signature',bound:'proven by a bound handle to the process',pid:'proven by process id, a weaker check',claimed:'only the peer\'s own claim',none:'not proven',invalid:'a signature the operating system rejected',unmet:'signed, but not by what this call required'};
// identityAttributeOK marks a row that needs no attention: it reached what
// this transport can prove, or its shortfall is the one every development
// build has (an unpackaged, unsigned program) rather than a surprise.
function identityAttributeOK(a){if(a.attribute==='package'&&a.proof==='none')return true;if(a.attribute==='code'&&a.proof==='unsigned')return true;return a.proof===a.ceiling}
function identityAttributeLine(a){const reachedMax=a.proof===a.ceiling;switch(a.attribute){
 case 'user':return 'Who is connected: '+(identityProofPhrase[a.proof]||a.proof)+(reachedMax?', the strongest proof this connection allows.':'; this connection could prove more.');
 case 'process':return 'Which process: '+(identityProofPhrase[a.proof]||a.proof)+(reachedMax?', the strongest proof this connection allows.':'; this connection could prove more.');
 case 'path':return a.proof==='none'||a.proof==='claimed'?'Which program: not proven.':'Which program: proven by its path.';
 case 'package':if(a.proof==='none')return 'Signed package: none; this connection could prove one. Expected for a development build; an installed OpenAbstractions carries one.';return 'Signed package: '+(reachedMax?'signed.':(identityProofPhrase[a.proof]||a.proof)+'.');
 case 'code':if(a.proof==='unsigned')return 'Signed code: not signed; expected for a development build.';return 'Signed code: '+(reachedMax?'signed.':(identityProofPhrase[a.proof]||a.proof)+'.');
 default:return a.attribute+': '+(identityProofPhrase[a.proof]||a.proof)+'.';
}}
function identityProofClause(v){const bind=v.ceiling.bindable?'The connection is proven by the operating system':'The connection is not proven by the operating system';const code=(v.runtime.attributes||[]).find(a=>a.attribute==='code');const codeClause=code&&identityCodeText[code.proof];return codeClause?bind+'; '+codeClause+'.':bind+'.'}
// identityShortVerdict is the row's status line: one short sentence and its
// state; identityVerdict, the full explanation, sits in Technical details.
function identityShortVerdict(v){const r=v.runtime;if(r.outcome==='observed')return v.ceiling.bindable?['Verified by the operating system','ok']:['Connected; the operating system does not prove this connection','ok'];if(r.absent)return ['OpenAbstractions is not reachable.','error'];return ['Not confirmed.','error']}
function identityVerdict(v){const r=v.runtime;if(r.outcome==='observed')return(v.explicit?'This Panel is talking to the OpenAbstractions it was started for.':'This Panel is talking to the OpenAbstractions installed on this machine.')+' '+identityProofClause(v);if(r.absent)return 'This Panel cannot reach OpenAbstractions right now.';return 'This Panel could not confirm which OpenAbstractions it is talking to.'}
// renderIdentity used to lay out every paragraph this check produces
// directly on the page: the selection warning, each platform declaration,
// every proof attribute, every capability line, the logging service's own
// stamp, and the limits list, one after another (task 2026-09-23, twelfth
// first-time visitor, finding 3: the page's own caption already says what
// this section is; a first-time visitor then sees one verdict sentence,
// with everything this check can also show, unchanged, behind a single
// Technical details disclosure, next to the raw JSON that was already
// there).
function renderIdentity(v){const out=el('identity-view');out.replaceChildren();const s=v.selection;
const details=oaTechnical(document.createElement('details'));const summary=document.createElement('summary');summary.textContent='Technical details';details.append(summary);
const body=document.createElement('div');details.append(body);out.append(details);
identityPara(body,identityVerdict(v),v.runtime.outcome==='observed'?'verified':'error');
if(s.status!=='TRUSTED')identityPara(body,'Installed runtime selection: '+s.status+(s.detail?'. '+s.detail:'')+'.','error');
for(const d of v.declarations)identityPara(body,'Platform declaration for '+d.name+': '+d.status+'.');
heading(body,'What was proven, and what this transport can prove at most');const r=v.runtime;
if(r.outcome==='observed'){
// The sentence used to name the account by its raw SID, the program by its
// full path and the mechanism/transport by their raw words ("Account
// S-1-5-21-…, program C:\...\Abstraction Panel.exe, pid 1234, established
// by identity/windows over npipe"); it now names the account by its
// display name, the program by its file name, and the mechanism/transport
// in plain words, with the raw SID, full path and pid kept on the
// sentence's own title (task 2026-09-23, eighth first-time visitor,
// finding 7).
identityPara(body,'Your account, '+(r.accountName||r.account)+', running '+shortName(r.program)+', established by '+identityMechanismPhrase(r.mechanism)+' over '+identityTransportPhrase(r.transport)+'.','verified','account '+r.account+'; program '+r.program+'; pid '+r.pid);let allOK=true;for(const a of r.attributes){const ok=identityAttributeOK(a);if(!ok)allOK=false;identityPara(body,identityAttributeLine(a),ok?'verified':'error')}identityPara(body,allOK?'Nothing here needs your attention.':'Some of what is proven here falls short of what this connection allows; check the rows above.')}else{if(r.outcome)identityPara(body,'OpenAbstractions showed no identity for this Panel.','error');else identityPara(body,r.absent?'OpenAbstractions is not reachable.':oaPlain(r.error).line,'error');const c=v.ceiling;identityPara(body,'This transport can prove at most: user '+c.best.user+', process '+c.best.process+', path '+c.best.path+', package '+c.best.package+', code '+c.best.code+'. '+(c.bindable?'A binding pins the caller\'s process.':'No binding pins the caller\'s process.'))}
// Each capability line used to name its own contract id inline, "Logging
// (abstraction.logging/sink@1): Ready for this Panel." (task 2026-09-23,
// seventh first-time visitor, finding 2: an id is never visible page text).
// It now reads "Logging: ready for this Panel.", the label lowercased into
// the sentence; the contract id moves to the line's own title attribute.
for(const c of v.capabilities)identityPara(body,c.name+': '+c.label.toLowerCase()+' for this Panel.',c.status==='resolved'?'':c.status==='forbidden'?'error':'',c.contract);
if(v.capabilityError)identityPara(body,'Resolution check stopped: '+v.capabilityError,'error');
heading(body,'How the logging service bound this Panel');const L=v.logging;
// The logging service's own stamp used to read "executable C:\...\Abstraction
// Panel.exe, account S-1-5-21-…, pid 1234 (identity/windows, verified by the
// logging service)", the same raw SID, full path and pid the sentence above
// it named directly until the previous fix. It now names the account by its
// display name and the program by its file name, in the same shape as that
// sentence; the raw path, account and pid sit on this sentence's own title
// (task 2026-09-23, ninth first-time visitor, finding 1).
function loggingStandingPhrase(stamp){return stamp.standing==='established'?'verified by '+identityMechanismPhrase(stamp.by):(identityStandingText[stamp.standing]||stamp.standing)}
if(L.outcome==='found'){if(L.claim)identityPara(body,'The Panel wrote a record claiming to be '+L.claim.program+'.','claim');if(L.stamp)identityPara(body,'The logging service saw the same: your account, '+(L.stamp.accountName||L.stamp.user||L.stamp.uid)+', running '+shortName(L.stamp.exe)+', '+loggingStandingPhrase(L.stamp)+'.',L.stamp.standing==='established'?'verified':'asserted','executable '+L.stamp.exe+'; account '+(L.stamp.user||L.stamp.uid)+'; pid '+L.stamp.pid);if(L.agreesWithRuntime===true)identityPara(body,'The logging service and OpenAbstractions bound the same program, account and process.');if(L.agreesWithRuntime===false)identityPara(body,'The logging service and OpenAbstractions disagree about this Panel.','error')}
else identityPara(body,L.absent?'OpenAbstractions is not reachable.':'The logging service did not show its view.','error');
heading(body,'Limits on this platform');
const limits=document.createElement('ul');for(const l of v.limits){const li=document.createElement('li');li.textContent=l;limits.append(li)}body.append(limits);
const pre=document.createElement('pre');pre.textContent=JSON.stringify(v,null,2);body.append(pre)}
// identityCheck used to run only on a Check identity click, so the page
// opened as one caption and one button with no verdict until clicked (task
// 2026-09-23, twelfth first-time visitor, finding 1: the other pages
// already read themselves on arrival). It now also runs once, unclicked, as
// soon as the page's own script loads; Check identity still re-runs it.
async function identityCheck(){show('identity-status','Checking identity...');try{const v=await call('/identity');renderIdentity(v);const[verdict,state]=identityShortVerdict(v);if(v.runtime.absent)oaRuntimeEcho('identity-status',()=>oaSetStatus('identity-status',state,verdict));else oaSetStatus('identity-status',state,verdict);el('identity-checked').textContent='Checked '+oaWhen(v.checkedAt);el('identity-checked').title=v.checkedAt}catch(e){el('identity-view').replaceChildren();fail('identity-status',e)}}
el('identity-check').onclick=identityCheck;
var identityCheckReady=identityCheck();
`
