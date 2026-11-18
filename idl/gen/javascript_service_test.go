package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestJavaScriptServiceNoIPCAndFullMask(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable")
	}
	var fields strings.Builder
	for i := 1; i <= 32; i++ {
		fmt.Fprintf(&fields, "%d:required string f%d\n", i, i)
	}
	s, e := parse(head + "struct Record {" + fields.String() + "}(document=\"true\",unknown_fields=\"refuse\")\nservice Store {Record Load(1:string key)}(wire_name=\"example/store@1\")")
	if e != nil {
		t.Fatal(e)
	}
	s.NoIPC = true
	if e = validateServiceBackend(s, "javascript"); e != nil {
		t.Fatal(e)
	}
	body := genJS(s)
	if strings.Contains(body, "OAServiceFrame") || strings.Contains(body, "StoreClient") {
		t.Fatal("no-IPC output gained transport")
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "rec.mjs", body)
	writeNamespaceFile(t, dir, "test.mjs", `import assert from 'node:assert/strict';import * as r from './rec.mjs';
const value=r.newRecord();assert.deepEqual(r.decode(r.encode(value)),value);
await assert.rejects(new r.Store().load('key'),/not implemented/);
class Memory extends r.Store {async load(key){return value;}}
assert.equal(await new Memory().load('key'),value);`)
	c := exec.Command(node, "test.mjs")
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("interface/mask %v\n%s", e, out)
	}
}

func TestJavaScriptServiceKeywordProperties(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable")
	}
	s, err := parse(head + `struct Record {1:required string class 2:required string default 3:required string return}(document="true",unknown_fields="refuse") service Store {Record Load(1:string key)}(wire_name="example/store@1")`)
	if err != nil {
		t.Fatal(err)
	}
	if err = validateServiceBackend(s, "javascript"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "rec.mjs", genJS(s))
	writeNamespaceFile(t, dir, "test.mjs", `import assert from 'node:assert/strict';import * as r from './rec.mjs';
const value={class:'read',default:'fallback',return:'answer'};
assert.deepEqual(r.decode(r.encode(value)),value);
const client=new r.StoreClient({exchangeFrame:async bytes=>{
const request=JSON.parse(new TextDecoder().decode(bytes));assert.equal(request.method,'Load');
return new TextEncoder().encode('{"version":1,"service":"example/store@1","method":"Load","ok":true,"payload":'+JSON.stringify({value})+'}');}});
assert.deepEqual(await client.load('key'),value);`)
	c := exec.Command(node, "test.mjs")
	c.Dir = dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("keyword properties %v\n%s", err, out)
	}
	for _, word := range []string{"class", "default", "return"} {
		bad, err := parse(head + `struct Record {1:required string value}(document="true",unknown_fields="refuse") service Store {Record Load(1:string ` + word + `)}(wire_name="example/store@1")`)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateServiceBackend(bad, "javascript"); err == nil || !strings.Contains(err.Error(), "reserved word") {
			t.Fatalf("parameter %s: %v", word, err)
		}
	}
}

func TestJavaScriptServiceExchange(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node unavailable")
	}
	s, err := parse(head + replyFixture)
	if err != nil {
		t.Fatal(err)
	}
	if err = validateServiceBackend(s, "javascript"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	host := strings.Replace(replyExchangeGo, "v,e:=d.ExchangeFrame(b)", `if os.Args[1]=="oneway"{if e=d.WriteFrame(b);e!=nil{panic(e)};return};v,e:=d.ExchangeFrame(b)`, 1)
	codec := genJS(s) + "\nexport {readOAServiceFrame, writeOAServiceFrame, _serviceDecode, _serviceEncode};\n"
	for name, body := range map[string]string{"go.mod": "module exchange.test\n\ngo 1.22\n", "rec/rec.go": genGo(s), "rec.mjs": codec, "main.go": host, "main.mjs": jsServiceExchangeTest} {
		writeNamespaceFile(t, dir, name, body)
	}
	exe := filepath.Join(dir, "host.exe")
	c := exec.Command("go", "build", "-buildvcs=false", "-o", exe, "main.go")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off")
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("host %v\n%s", e, out)
	}
	c = exec.Command(node, "main.mjs", exe)
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("JavaScript exchange %v\n%s", e, out)
	} else {
		t.Log(string(out))
	}
}

func TestJavaScriptServicePreflight(t *testing.T) {
	for _, change := range [][2]string{{"Query {", "Reader {"}, {"Echo(", "constructor("}, {"Echo(", "then("}, {"string value", "string value(javascript.name=\"bad.name\")"}} {
		s, e := parse(head + strings.Replace(replyFixture, change[0], change[1], 1))
		if e != nil {
			continue
		}
		if validateServiceBackend(s, "javascript") == nil {
			t.Fatalf("accepted collision %v", change)
		}
	}
	s, e := parse(head + replyFixture)
	if e != nil {
		t.Fatal(e)
	}
	selectedDef, e := selected(s, []string{"Record"})
	if e != nil {
		t.Fatal(e)
	}
	plain, e := parse(head + strings.Split(replyFixture, "service Query")[0])
	if e != nil {
		t.Fatal(e)
	}
	if genJS(selectedDef) != genJS(plain) {
		t.Fatal("record selection changed")
	}
}

const jsServiceExchangeTest = `
import assert from 'node:assert/strict';
import {spawnSync} from 'node:child_process';
import * as r from './rec.mjs';
const host=process.argv[2];
let calls=0;
function invoke(mode,frame) {calls++;const p=spawnSync(host,[mode],{input:frame});assert.equal(p.status,0,p.stderr.toString());return new Uint8Array(p.stdout);}
const transport={exchangeFrame:async frame=>invoke('exchange',frame),writeFrame:async frame=>{invoke('oneway',frame);}};
const c=new r.QueryClient(transport);
const record=r.newRecord();record.value='雪<&';
assert.equal((await c.echo(record,'',false,0n)).value,record.value);
const raw='{ "a" : [1,\n false] }';
assert.equal(new TextDecoder().decode(await c.opaque(raw)),raw);
assert.equal(await c.reset(),undefined);
assert.equal(await c.notify(),undefined);
for(const [kind,code,message] of [['future_code','future_code',''],['handler_error','handler_error','legacy detail'],['fallback','internal','handler failed']])
 await assert.rejects(c.fail(kind),e=>e instanceof r.ServiceError&&e.code===code&&e.message===(message||code));
const count=calls;
for(const args of [[record,'',false,0],[record,'',0,0n],[{...record,value:'\ud800'},'',false,0n],[record,'',false,9223372036854775808n]]) await assert.rejects(c.echo(...args),r.Refusal);
for(const value of ['{','{}{}','{"same":1,"same":2}']) await assert.rejects(c.opaque(value),r.Refusal);
assert.equal(calls,count);
const good={version:1,service:'example.query/query@1',method:'Echo',ok:true,payload:{value:{value:'x'}}};
for(const value of [{...good,version:2},{...good,method:'wrong'},{...good,service:'wrong'},{...good,payload:{}},{...good,payload:{value:{value:false}}},{...good,ok:false,payload:{code:'',message:''}}]) {
 const bad=new r.QueryClient({exchangeFrame:async()=>new TextEncoder().encode(JSON.stringify(value))});
 await assert.rejects(bad.echo(record,'',false,0n),e=>e instanceof r.Refusal||e instanceof r.DispatchError);
}
const offline=new Error('offline');
await assert.rejects(new r.QueryClient({exchangeFrame:async()=>{throw offline;}}).reset(),e=>e===offline);
const encoder=new TextEncoder();
const timedRaw='{ "timeout_ms": [0, "0", 4294967295] }';
let plain, oneway, timedCalls=0;
const old=new r.QueryClient({exchangeFrame:async frame=>{plain=frame;return invoke('exchange',frame);},
 writeFrame:async frame=>{oneway=frame;invoke('oneway',frame);}});
await old.opaque(timedRaw);
await old.notify();
const timedTransport={
 exchangeFrame() { assert.fail('known timed method used the plain transport'); },
 async exchangeFrameTimed(frame, head, tail) {
   assert.equal(this,timedTransport);
   assert.deepEqual(frame,plain);
   const envelope=r._serviceDecode(r.readOAServiceFrame,frame,0);
   assert.equal(envelope.timeoutMs,undefined);
   let retimed;
   for (const remaining of [0,1,4294967295,413]) {
     const digits=encoder.encode(String(remaining));
     retimed=new Uint8Array(head.byteLength+digits.byteLength+tail.byteLength);
     retimed.set(head);retimed.set(digits,head.byteLength);retimed.set(tail,head.byteLength+digits.byteLength);
     assert.deepEqual(retimed,r._serviceEncode(r.writeOAServiceFrame,{...envelope,timeoutMs:BigInt(remaining)},0));
   }
   timedCalls++;
   return invoke('exchange',retimed);
 },
 async writeFrame(frame) { assert.deepEqual(frame,oneway);invoke('oneway',frame); },
};
const timedClient=new r.QueryClient(timedTransport);
assert.equal(new TextDecoder().decode(await timedClient.opaque(timedRaw)),timedRaw);
await timedClient.notify();
assert.equal(timedCalls,1);
// A request past one frame is encoded once and sent as it is: no timed form.
const longRaw='"'+'x'.repeat(3<<20)+'"';let longFrames=0;
const longClient=new r.QueryClient({...timedTransport,async exchangeFrame(frame){
  longFrames++;assert.equal(r._serviceDecode(r.readOAServiceFrame,frame,0).timeoutMs,undefined);
  return encoder.encode('{"version":1,"service":"example.query/query@1","method":"Opaque","ok":true,"payload":{"value":{}}}');}});
assert.equal(new TextDecoder().decode(await longClient.opaque(longRaw)),'{}');
assert.equal(timedCalls,1);assert.equal(longFrames,1);
console.log('PASS: generated JavaScript/Go replies, oneway, exact raw tokens, typed input and hostile reply controls');
`
