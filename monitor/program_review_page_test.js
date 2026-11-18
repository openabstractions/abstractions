// Inert Models/Providers composition; no browser, native runtime or effects.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const fs=require('fs'),vm=require('vm'),assert=require('assert');
const {fakeDocument}=require('./panel_fake_dom_test_helper.js');
const source=fs.readFileSync(__dirname+'/program_review_page.go','utf8');
const script=source.split('<script>')[1].split('</script>')[0];
// plainScript (panel_shell.go) is ahead of every page: oaShowError and oaTechnical.
const shell=fs.readFileSync(__dirname+'/panel_shell.go','utf8'),plainMark='const plainScript = `',plainAt=shell.indexOf(plainMark)+plainMark.length;
const plain=shell.slice(plainAt,shell.indexOf('`',plainAt)).split('<script>')[1].split('</script>')[0];
const document=fakeDocument();
for(const id of ['program-review-section','program-review-status','program-review-rows'])document.element(id,'div');
const record={Key:'canonical-program',Revision:'observed-revision',IdentityEvidence:'program',Verification:'changed',State:'enabled',Spec:{Program:'C:\\fixture\\provider.exe',Providers:[{Name:'inventory'}],Servers:[{Name:'preserved-server'}]}};
let records=[record],posted=[],failRead=false,failReview=false,malformed=false;
const warnings=[];
const context={document,URLSearchParams,console:{warn:message=>warnings.push(message)},location:{search:'?k=fixture'},fetch:async(path,options)=>{
 assert.equal(path,'/registry/programs');assert.equal(options.headers['X-Panel-Key'],'fixture');
 if(options.method==='POST'){posted.push(JSON.parse(options.body));if(failReview)return{ok:false,text:async()=>'Review unavailable'};return{ok:true,json:async()=>({outcome:'pending',reason:'Review the native question.'})}}
 if(failRead)return{ok:false,text:async()=>'service resolution: runtime_unavailable: abstraction.facade/registry@3 for S-1-5-21-1-2-3-1001'};
 return{ok:true,json:async()=>malformed?{programs:records}:{registrations:records}};
}};context.window=context;
vm.createContext(context);vm.runInContext(plain,context);vm.runInContext(script,context);
(async()=>{
 await context.programReviewRefresh();
 const rows=document.getElementById('program-review-rows');let row=rows.children[0];const button=row.querySelector('button');
 assert.equal(row.querySelector('.oa-row-caption').textContent,'The program file changed. Review it before using it.');
 assert.equal(row.querySelector('details[data-oa-technical] p').textContent,record.Spec.Program);
 assert.equal(button.parentNode.children[0].textContent,"Choosing Don't allow removes it from OpenAbstractions.");
 assert.equal(button.textContent,'Review');assert.deepEqual(posted,[]);await button.onclick();
 assert.deepEqual(posted,[{action:'review',key:'canonical-program',revision:'observed-revision'}]);
 await context.programReviewRefresh();assert.strictEqual(rows.children[0],row,'unchanged polling preserves focus and disclosure');
 records=[{...record,VerificationReason:'identity:unpinned'}];await context.programReviewRefresh();
 assert.equal(rows.children[0].querySelector('.oa-row-caption').textContent,'OpenAbstractions needs to check this program again.');
 assert.equal(rows.children[0].querySelector('button').textContent,'Review');
 records=[{...record,State:'pending_approval',Verification:'unverified',Reason:'Review the open OpenAbstractions question q-1.'}];await context.programReviewRefresh();assert(rows.children[0].querySelector('button').disabled,'an open native review stays pending');
 assert(!rows.children[0].textContent.includes("Choosing Don't allow"),'pending status does not open a review');
 records=[{...record,State:'pending_approval',Verification:'unverified',Reason:'approval:pending'}];await context.programReviewRefresh();assert(!rows.children[0].querySelector('button').disabled,'a registration nobody reviewed waits for the Review click');
 records=[{...record,State:'pending_approval',Verification:'unverified',Reason:'approval:unavailable'}];await context.programReviewRefresh();assert(!rows.children[0].querySelector('button').disabled,'absent native group offers explicit retry');assert(rows.children[0].textContent.includes('question is unavailable'),'missing question differs from live pending review');
 const unsupportedSpecs=[{Applications:[{Name:'existing-native-app'}]},{Remotes:[{Name:'existing-native-remote'}]},{Providers:[]}];
 for(const unsupported of unsupportedSpecs){
  records=[{...record,Spec:{...record.Spec,...unsupported}}];await context.programReviewRefresh();
  assert.equal(rows.children[0].querySelector('button'),null,'unsupported Spec stays with its existing owner');
  assert.equal(rows.children[0].querySelector('.oa-row-caption').textContent,"This program can't be reviewed here yet.");
 }
 records=[{...record,State:'disabled'}];await context.programReviewRefresh();assert.equal(rows.children[0].querySelector('button'),null,'disabled intent is preserved');
 records=[];await context.programReviewRefresh();assert(document.getElementById('program-review-section').hidden);
 assert.equal(posted.length,1,'projecting states sends no review request');
 // Optional list failures leave neither a stale action nor an empty error
 // heading. An actual Review failure still appears where the person clicked.
 records=[record];await context.programReviewRefresh();
 failRead=true;await context.programReviewRefresh();
 const status=document.getElementById('program-review-status');
 const section=document.getElementById('program-review-section');
 assert(section.hidden);assert.equal(rows.children.length,0);assert.equal(status.textContent,'');
 assert.deepEqual(warnings,['Panel could not read programs needing review']);
 failRead=false;malformed=true;await context.programReviewRefresh();
 assert(section.hidden);assert.equal(warnings.length,2,'a malformed response records the read failure');
 malformed=false;await context.programReviewRefresh();assert(!section.hidden);
 failReview=true;await rows.children[0].querySelector('button').onclick();
 assert(status.textContent);assert(!section.hidden);
 records=null;await context.programReviewRefresh();assert(section.hidden);
 for(const file of ['registry_page.go','inference_page.go'])assert(fs.readFileSync(__dirname+'/'+file,'utf8').includes('+ programReviewPanel'),'Models and Providers share the actual review owner');
 console.log('program review page PASS');
})().catch(error=>{console.error(error);process.exitCode=1});
