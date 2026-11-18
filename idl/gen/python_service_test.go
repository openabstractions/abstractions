package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// servicePython is the interpreter TestMain verified before any test ran. When
// the run opted out of Python, the calling test skips and says why.
func servicePython(t *testing.T) string {
	t.Helper()
	if pythonSkipped != "" {
		t.Skip("Python-backed test skipped by " + pythonSkipped)
	}
	if testPython == "" {
		t.Fatal("TestMain did not resolve a Python interpreter")
	}
	return testPython
}
func TestPythonServiceValidation(t *testing.T) {
	s, e := parse(head + replyFixture)
	if e != nil {
		t.Fatal(e)
	}
	if e = validateServiceBackend(s, "python"); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ old, new string }{{"Query {", "Record_ {"}, {"string text", "string text(python.name=\"class\")"}, {"string text", "string text(python.name=\"record\")"}, {"string text", "string text(python.name=\"self\")"}, {"string value", "string value(python.name=\"a.b\")"}} {
		d, e := parse(head + strings.Replace(replyFixture, tc.old, tc.new, 1))
		if e != nil {
			t.Fatal("must reach Python preflight", tc, e)
		}
		if e = validateServiceBackend(d, "python"); e == nil {
			t.Fatal("accepted", tc)
		}
	}
	alias := strings.Replace(replyFixture, "string text", "string text(python.name=\"label\")", 1)
	s, e = parse(head + alias)
	if e != nil || validateServiceBackend(s, "python") != nil {
		t.Fatal("legal alias", e)
	}
	selectedDef, e := selected(s, []string{"Record"})
	if e != nil {
		t.Fatal(e)
	}
	plain, e := parse(head + strings.Split(alias, "service Query")[0])
	if e != nil {
		t.Fatal(e)
	}
	if genPy(selectedDef) != genPy(plain) {
		t.Fatal("record-only selection changed bytes")
	}
}
func TestPythonGoServiceExchange(t *testing.T) {
	p := servicePython(t)
	s, e := parse(head + replyFixture)
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	host := strings.Replace(replyExchangeGo, "v,e:=d.ExchangeFrame(b)", `if os.Args[1]=="oneway"{if e=d.WriteFrame(b);e!=nil{panic(e)};return};v,e:=d.ExchangeFrame(b)`, 1)
	for n, b := range map[string]string{"go.mod": "module exchange.test\n\ngo 1.22\n", "rec/rec.go": genGo(s), "rec.py": genPy(s), "main.go": host, "main.py": pythonExchangeTest} {
		writeNamespaceFile(t, dir, n, b)
	}
	exe := filepath.Join(dir, "host.exe")
	c := exec.Command("go", "build", "-buildvcs=false", "-o", exe, "main.go")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off")
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("Go host %v\n%s", e, out)
	}
	c = exec.Command(p, "-B", "main.py", exe)
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("Python exchange %v\n%s", e, out)
	} else {
		t.Log(string(out))
	}
}

const pythonExchangeTest = `import sys, subprocess, json
import rec as r
host=sys.argv[1]
class Transport:
 def __init__(self):self.calls=0;self.frame=None;self.reply=None
 def write_frame(self,frame):
  self.calls+=1;self.frame=frame
  subprocess.run([host,'oneway','Notify'],input=frame,check=True,capture_output=True)
 def exchange_frame(self,frame):
  self.calls+=1;self.frame=frame
  if self.reply is not None:return self.reply
  return subprocess.run([host,'serve',''],input=frame,check=True,capture_output=True).stdout
t=Transport();c=r.QueryClient(t)
def equal_request(method):assert t.frame==subprocess.run([host,'emit',method],capture_output=True,check=True).stdout
v=c.echo(r.Record(value='\u96ea<&'),'',False,0);assert v.value=='\u96ea<&';equal_request('Echo')
raw=b'{ "a" : [1,\n false] }';assert c.opaque(raw)==raw;equal_request('Opaque')
assert c.reset() is None;equal_request('Reset')
try:c.fail('future_code');raise AssertionError('accepted failure')
except r.ServiceError as e:assert e.code=='future_code' and e.message==''
equal_request('Fail')
for kind,code,message in [('handler_error','handler_error','legacy detail'),('fallback','internal','handler failed')]:
 try:c.fail(kind);raise AssertionError('accepted '+kind)
 except r.ServiceError as e:assert e.code==code and e.message==message
assert c.notify() is None
class TimedTransport(Transport):
 def __init__(self):super().__init__();self.timed=[]
 def _exchange_frame_timed(self,plain,head,tail):
  envelope=r._service_payload(plain)
  assert envelope.timeout_ms is None
  for remaining in (4294967295,7,0):
   rebuilt=head+str(remaining).encode('ascii')+tail
   assert rebuilt==r._service_request(envelope.service,envelope.method,envelope.arguments,timeout_ms=remaining)
   assert r._service_payload(rebuilt).timeout_ms==remaining
  self.timed.append(plain)
  return self.exchange_frame(head+b'7'+tail)
timed=TimedTransport();timed_client=r.QueryClient(timed)
embedded=b'{"timeout_ms": 0}';assert timed_client.opaque(embedded)==embedded
assert len(timed.timed)==1 and r._service_payload(timed.frame).timeout_ms==7
assert timed_client.notify() is None and len(timed.timed)==1 and r._service_payload(timed.frame).timeout_ms is None
big=b'"'+b'x'*(3<<20)+b'"';assert timed_client.opaque(big)==big
assert len(timed.timed)==1 and r._service_payload(timed.frame).timeout_ms is None
count=t.calls
for args in [(r.Record(value='x'),'',False,True),(r.Record(value='x'),'',False,1.5),(r.Record(value='x'),'',False,2**63),(r.Record(value='x'),'',0,0),(r.Record(value=1),'',False,0)]:
 try:c.echo(*args);raise AssertionError('coerced wrong type')
 except r.Refusal:pass
for raw in [b'{',b'{}{}',b'{"a":1,"a":2}',b'"\xff"']:
 try:c.opaque(raw);raise AssertionError('accepted bad raw')
 except r.Refusal:pass
assert t.calls==count
reply={'version':1,'service':'example.query/query@1','method':'Echo','ok':True,'payload':{'value':{'value':'x'}}}
for bad in [b'{',json.dumps(reply).encode()+b'{}',json.dumps(dict(reply,version=2)).encode(),json.dumps(dict(reply,service='wrong')).encode(),json.dumps(dict(reply,method='wrong')).encode(),json.dumps(dict(reply,payload={})).encode(),json.dumps(dict(reply,payload={'value':{'value':False}})).encode(),json.dumps(dict(reply,ok=False,payload={'code':'','message':''})).encode(),json.dumps(dict(reply,ok=False,payload={'code':'future_code'})).encode()]:
 t.reply=bad
 try:c.echo(r.Record(value='x'),'',False,0);raise AssertionError('accepted bad response')
 except (r.Refusal,r.DispatchError):pass
t.reply=json.dumps(dict(reply,ok=False,payload={'code':'unknown','message':''})).encode()
try:c.echo(r.Record(value='x'),'',False,0);raise AssertionError('accepted failure')
except r.ServiceError as e:assert e.code=='unknown' and e.message==''
class Offline:
 def exchange_frame(self,frame):raise OSError('offline')
try:r.QueryClient(Offline()).reset();raise AssertionError('swallowed transport error')
except OSError:pass
print('Python '+sys.version.split()[0]+': typed replies, oneway, raw bytes, zero/false/empty, malformed frames and unknown errors passed')
`

func TestPythonLoggingClient(t *testing.T) {
	p := servicePython(t)
	path := productionFile(t, "abstraction-logging/logging.thrift")
	source, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	s, e := parse(string(source))
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	for n, b := range map[string]string{"go.mod": "module log.test\n\ngo 1.22\n", "rec/rec.go": genGo(s), "rec.py": genPy(s), "main.go": pythonLoggingHost, "main.py": pythonLoggingTest} {
		writeNamespaceFile(t, dir, n, b)
	}
	exe := filepath.Join(dir, "host.exe")
	c := exec.Command("go", "build", "-buildvcs=false", "-o", exe, "main.go")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off")
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("logging host %v\n%s", e, out)
	}
	c = exec.Command(p, "-B", "main.py", exe)
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("logging client %v\n%s", e, out)
	}
	// Exercise real CLI preflight, not just internal emitters.
	input := filepath.Join(dir, "logging.thrift")
	os.WriteFile(input, source, 0600)
	var report bytes.Buffer
	if e = run([]string{input, filepath.Join(dir, "output"), "python"}, &report); e != nil {
		t.Fatal(e)
	}
}

const pythonLoggingHost = `package main
import("io";"os";r "log.test/rec")
type handler struct{}
func(handler)Write(v r.Record)error{if v.Schema!=1||v.Msg!=""||v.Level!=0{panic("changed log record")};return nil}
func main(){b,e:=io.ReadAll(os.Stdin);if e!=nil{panic(e)};d:=r.SinkDispatcher{Handler:handler{}};if e=d.WriteFrame(b);e!=nil{panic(e)}}
`
const pythonLoggingTest = `import sys,subprocess
import rec as r
class Transport:
 calls=0
 def write_frame(self,frame):self.calls+=1;subprocess.run([sys.argv[1]],input=frame,capture_output=True,check=True)
t=Transport();c=r.SinkClient(t);v=r.Record(schema=1,time='2026-09-11T00:00:00Z',level=0,msg='');assert c.write(v) is None and t.calls==1
v.schema=2
try:c.write(v);raise AssertionError('bad schema emitted')
except r.Refusal as e:assert e.word=='bad_schema'
assert t.calls==1
`

func TestPythonServiceAliasesAndVocabulary(t *testing.T) {
	source := head + `struct Record{1:required list<string> content 2:optional list<string> critical(omit="zero")}(document="true",unknown_fields="refuse")
 vocabulary Content {1:"base"(when="always")}(of="Record",names="content",critical="critical")
 service S{oneway void Write(1:string args(python.name="_oa_args"),2:string other(python.name="label")) Record Echo(1:Record record)}(wire_name="example/s@1")`
	s, e := parse(source)
	if e != nil {
		t.Fatal(e)
	}
	if e = validateServiceBackend(s, "python"); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "rec.py", genPy(s))
	writeNamespaceFile(t, dir, "test.py", pythonAliasVocabularyTest)
	c := exec.Command(servicePython(t), "-B", "test.py")
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("aliases/vocabulary %v\n%s", e, out)
	}
}

const pythonAliasVocabularyTest = `import json
import rec as r
class T:
 calls=0
 def write_frame(self,b):self.calls+=1;assert json.loads(b)['arguments']=={'args':'one','other':'two'}
 def exchange_frame(self,b):self.calls+=1;return b'{"version":1,"service":"example/s@1","method":"Echo","ok":true,"payload":{"value":{"content":[]}}}'
t=T();c=r.SClient(t);c.write(_oa_args='one',label='two');assert t.calls==1
try:c.echo(r.Record(content=[]));raise AssertionError('vocabulary bypass')
except r.Refusal as e:assert e.word=='content_mismatch'
assert t.calls==1
try:c.echo(r.Record(content=['base']));raise AssertionError('invalid result vocabulary')
except r.Refusal as e:assert e.word=='content_mismatch'
assert t.calls==2
`

// TestPythonDispatcherMatchesGo serves the reply fixture with the generated
// Python dispatcher and Go's: for every request the Python client builds, and
// for Describe, an unknown service, an unknown method, the wrong mode and
// refused arguments, the two reply byte for byte alike. The Python-only cases
// cover handler failures, invalid results, one-way frames, the handler's
// ready and metadata hooks and serve_endpoint's routing.
func TestPythonDispatcherMatchesGo(t *testing.T) {
	p := servicePython(t)
	s, e := parse(head + replyFixture)
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	for n, b := range map[string]string{"go.mod": "module exchange.test\n\ngo 1.22\n", "rec/rec.go": genGo(s), "rec.py": genPy(s), "main.go": replyExchangeGo, "main.py": pythonDispatcherTest} {
		writeNamespaceFile(t, dir, n, b)
	}
	exe := filepath.Join(dir, "host.exe")
	c := exec.Command("go", "build", "-buildvcs=false", "-o", exe, "main.go")
	c.Dir = dir
	c.Env = append(os.Environ(), "GOWORK=off")
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("Go host %v\n%s", e, out)
	}
	c = exec.Command(p, "-B", "main.py", exe)
	c.Dir = dir
	if out, e := c.CombinedOutput(); e != nil {
		t.Fatalf("Python dispatcher %v\n%s", e, out)
	} else {
		t.Log(string(out))
	}
}

const pythonDispatcherTest = `import sys, subprocess, json
import rec as r
host=sys.argv[1]
class H(r.Query):
 calls=0
 def echo(self,record,text,enabled,count):
  H.calls+=1
  if text or enabled or count:raise AssertionError('changed zero values')
  return record
 def opaque(self,payload):H.calls+=1;return payload
 def reset(self):H.calls+=1
 def notify(self):H.calls+=1
 def fail(self,kind):
  H.calls+=1
  if kind in ('raise','fallback'):raise RuntimeError('secret error')
  if kind=='missing_code':raise r.ServiceError('', 'private detail')
  if kind=='handler_error':raise r.ServiceError('handler_error', 'legacy detail')
  if kind=='invalid':return 5
  if kind=='ok':return 'fine'
  raise r.ServiceError(kind)
d=r.QueryDispatcher(H())
class Capture:
 frame=None
 def exchange_frame(self,frame):self.frame=frame;raise OSError('captured')
 def write_frame(self,frame):self.frame=frame
def frame_of(call):
 t=Capture()
 try:call(r.QueryClient(t))
 except OSError:pass
 return t.frame
def go(frame):return subprocess.run([host,'serve',''],input=frame,check=True,capture_output=True).stdout
echo=frame_of(lambda c:c.echo(r.Record(value='雪<&'),'',False,0))
frames=[echo,frame_of(lambda c:c.opaque(b'{ "a" : [1,\n false] }')),frame_of(lambda c:c.reset()),frame_of(lambda c:c.fail('future_code')),
 *(frame_of(lambda c:c.fail(kind)) for kind in ('fallback','missing_code','handler_error')),
 b'{"version":1,"service":"abstraction.facade/endpoint@1","method":"Describe","arguments":{}}',
 b'{"version":1,"service":"abstraction.facade/endpoint@1","method":"Other","arguments":{}}',
 b'{"version":1,"service":"abstraction.facade/endpoint@1","method":"Describe","arguments":{"x":1}}',
 echo.replace(b'example.query/query@1',b'example.query/other@1'),echo.replace(b'"Echo"',b'"Else"'),
 frame_of(lambda c:c.notify()).replace(b'"Notify"',b'"Notify"'),
 echo.replace(b'"count": 0',b'"count": false'),echo.replace(b'"count": 0',b'"missing": 0')]
for f in frames:
 mine,theirs=d.exchange_frame(f),go(f)
 assert mine==theirs,(f,mine,theirs)
count=H.calls
assert H.calls==count
for bad in [echo.replace(b'"version": 1',b'"version": 2',1),echo+b'{}',echo[:-1]]:
 try:d.exchange_frame(bad);raise AssertionError('answered a malformed envelope')
 except (r.Refusal,r.DispatchError):pass
assert H.calls==count
c=r.QueryClient(d)
assert c.fail('ok')=='fine'
for kind,code,message in [('raise','internal','handler failed'),('missing_code','internal','handler failed'),('handler_error','handler_error','legacy detail'),('invalid','invalid_result',''),('future_code','future_code','')]:
 try:c.fail(kind);raise AssertionError('accepted '+kind)
 except r.ServiceError as e:assert e.code==code and e.message==message,(kind,e.code,e.message)
before=H.calls
assert d.write_frame(frame_of(lambda c:c.notify())) is None and H.calls==before+1
try:d.write_frame(echo);raise AssertionError('wrong mode')
except r.DispatchError as e:assert e.code=='wrong_mode'
class Waiting(H):
 def ready(self):return False,'loading "weights"\n'
 def describe_metadata(self):return ['g'],{'z':'1','a':'雪'}
reply=r.serve_endpoint(b'{"version":1,"service":"abstraction.facade/endpoint@1","method":"Describe","arguments":{ }}','engine','1.0',r.QueryDispatcher(Waiting()),d)
value=json.loads(reply)['payload']['value']
assert value['program']=='engine' and value['version']=='1.0',value
first,second=value['services']
assert first=={'contract':'example.query/query@1','readiness':'not_ready','why':'loading "weights"\n','guarantees':['g'],'capabilities':{'a':'雪','z':'1'}},first
assert second['readiness']=='ready' and second['why']=='',second
assert r.serve_endpoint(echo,'engine','1.0',d)==go(echo)
assert json.loads(r.serve_endpoint(echo.replace(b'example.query/query@1',b'example.query/other@1'),'engine','1.0',d))['payload']['code']=='unknown_service'
print('Python '+sys.version.split()[0]+': dispatcher replies equal Go, failures, one-way, Describe and serve_endpoint passed')
`
