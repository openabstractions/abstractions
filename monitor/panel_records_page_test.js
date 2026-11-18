// Generated codec receiving, without a browser or native/runtime effects.
require('../openabstractions-flat/abstraction-identity/javascript/test/runtime-isolation.mjs');
const assert=require('assert');
const {bridge,nativeJSON,fixture,prepare}=require('./panel_record_test_helper.js');
(async()=>{
 const logging=nativeJSON('logging','HistoryUsageResult',{outcome:'available',usage:{retained_bytes:0}});
 const usage=await bridge.decode('logging','HistoryUsageResult',logging);
 assert.strictEqual(usage.usage.retained_bytes,0);
 assert.strictEqual(usage.usage.max_use,undefined);
 const context=prepare({});
 assert.deepStrictEqual(await context.oaPanelResponse('/card/storage/logs',logging),usage);
 const record='{"resource":"card:0","capacity":9007199254740993,"held":0,"holders":[],"observed":"2026-11-04T00:00:00Z","instrument":"none"}';
 const view=await bridge.decode('resource','ResourceState',record);
 assert.strictEqual(bridge.details(view),record,'technical details keep original integers');
 await assert.rejects(()=>bridge.decode('resource','ResourceState',record.replace('"held":0','"held":0,"held":1')));
 const card=fixture('/card/table',{resources:[{resource:'card:0',capacity:10,held:0,holders:[],observed:'2026-11-04T00:00:00Z',instrument:'none'}]});
 assert.strictEqual((await context.oaPanelResponse('/card/table',card)).resources[0].resource,'card:0');
 const candidate=await bridge.encode('inference','SelectionCandidateV2',{model:'native/model',placement:'local',provider:'native'});
 assert.strictEqual(candidate.provider,'native');
 await assert.rejects(()=>bridge.encode('inference','SelectionCandidateV2',{model:'a',placement:'person'}));

})().catch(error=>{console.error(error);process.exitCode=1});

 // Damaged Panel records: missing number, missing list, unknown word, empty or
 // half-written text. The rest shows, the bad field takes its default, and one
 // line reports the failure.
 (async()=>{
  const reported=[];
  const damaged=prepare({oaReportPanelFailure:(call,cause)=>reported.push([call,cause])});
  const goodRecord=nativeJSON('resource','ResourceState',{resource:'card:0',capacity:10,held:0,holders:[],observed:'2026-11-04T00:00:00Z',instrument:'none'});
  let logged=0;
  for(const broken of [
   '',
   '{"resource":"card:1"',
   '{"resource":"card:1","capacity":5,"held":0,"holders":[],"observed":"2026-11-04T00:00:00Z"}',
   JSON.stringify({resource:'card:1',capacity:5,held:0,observed:'2026-11-04T00:00:00Z',instrument:'none'}),
   JSON.stringify({resource:'card:1',capacity:5,held:0,holders:[],observed:'2026-11-04T00:00:00Z',instrument:'unknown-word'}),
  ]) {
   reported.length=0;
   const view=await damaged.oaPanelResponse('/card/table',{resources:[goodRecord,broken]});
   assert.strictEqual(view.resources.length,2,'the rest of the table stays');
   assert.strictEqual(view.resources[0].resource,'card:0','a good record stays');
   const def=view.resources[1];
   assert.strictEqual(typeof def.capacity,'number','capacity has a number default');
   assert(Array.isArray(def.holders),'holders has a list default');
   assert.strictEqual(typeof def.instrument,'string','instrument has a word default');
   logged+=reported.length;
  }
  assert(logged>=1,'damaged records wrote a log line');
  console.log('Panel damaged record defaults passed');
 })().catch(error=>{console.error(error);process.exitCode=1});