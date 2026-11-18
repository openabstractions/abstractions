package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestGeneratedGoMessagesHeadersParksAndPreservesPreviousPage(t *testing.T) {
	s, err := parse(constraintHead + `
enum Outcome {1: page 2: unavailable}(unknown="refuse")
enum View {1: body 2: headers}(unknown="refuse")
struct Page {
  1:required Outcome outcome
  2:required string cursor
  3:required string revision
  4:required list<string> messages
  5:required list<string> headers
  6:optional i64 unread(omit="absent")
}(document="true",unknown_fields="refuse")
service Messages {
  Page Wait(1:string instance,2:string context,3:View view,4:string after,5:string revision,6:i64 wait_ms(range="0..30000"))(idempotent="true",parked="preflight headers")
}(wire_name="abstraction.facade/messages@1")
`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "go.mod", "module parked.messages.test\n\ngo 1.26\n")
	writeNamespaceFile(t, dir, "rec.go", genGo(s))
	writeNamespaceFile(t, dir, "rec_test.go", generatedGoMessagesHeadersTest)
	cmd := exec.CommandContext(t.Context(), "go", "test", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const generatedGoMessagesHeadersTest = `package rec

import (
	"context"
	"io"
	"reflect"
	"testing"
)

type watchFixture struct{
	t *testing.T
	ctx context.Context
	negotiated, expires bool
	fallbackMs int64
	timedFallback bool
	earlierErr error
	ordinary, attempted, parked int
}

type plainWatch struct{ fixture *watchFixture }
func (w plainWatch) ExchangeFrame(frame []byte)([]byte,error) {
	return w.fixture.ExchangeFrameContext(w.fixture.ctx,frame)
}

func (w *watchFixture) reply(frame []byte, parked bool) ([]byte,error) {
	w.t.Helper()
	v, err := servicePayloadMode(frame, parked)
	if err != nil {
		w.t.Fatal(err)
	}
	hasBudget := w.timedFallback && !parked
	if v.Service != "abstraction.facade/messages@1" || v.Method != "Wait" || (v.Park != nil) != parked ||
		(v.TimeoutMs != nil) != hasBudget || hasBudget && *v.TimeoutMs != 31000 {
		w.t.Fatalf("wrong Wait wire frame: %s", frame)
	}
	r := &reader{buf: []byte(v.Arguments),depth:1}
	r.ws()
	args, err := r.decodeOAMessagesWaitArguments()
	want := int64(30000)
	if !parked && w.fallbackMs != 0 {
		want = w.fallbackMs
	}
	if err != nil || args.Context != "test-chat" || args.View != ViewHeaders ||
		args.Instance != "" || args.After != "" || args.Revision != "prior" || args.WaitMs != want {
		w.t.Fatalf("wrong Wait arguments: %+v %v", args, err)
	}
	return serviceReply(v,"{\"value\":{\"outcome\":\"page\",\"cursor\":\"\",\"revision\":\"next\",\"messages\":[],\"headers\":[],\"unread\":0}}",nil)
}

func (w *watchFixture) ExchangeFrameContext(ctx context.Context, frame []byte) ([]byte,error) {
	if ctx != w.ctx {
		w.t.Fatal("lost caller context")
	}
	w.ordinary++
	return w.reply(frame, false)
}

func (w *watchFixture) ExchangeFrameParkedContext(ctx context.Context, frame []byte, timed func(int64)([]byte,error), park func(*int64)([]byte,error)) ([]byte,bool,error) {
	w.attempted++
	if !w.negotiated {
		if w.timedFallback {
			// Check the initial ordinary frame too: an older hello without
			// timeout support sends it without calling the timed builder.
			w.timedFallback=false
			w.reply(frame,false)
			w.timedFallback=true
			var err error
			if frame,err=timed(31000);err!=nil{
				w.t.Fatal(err)
			}
		}
		reply,err:=w.ExchangeFrameContext(ctx,frame)
		return reply,false,err
	}
	if ctx != w.ctx {
		w.t.Fatal("lost parked caller context")
	}
	w.parked++
	p,err:=park(nil)
	if err!=nil{
		w.t.Fatal(err)
	}
	reply,err:=w.reply(p,true)
	if err!=nil{
		w.t.Fatal(err)
	}
	// Any late response data must be discarded on local cutoff.
	return reply,w.expires,w.earlierErr
}

func TestHeadersFallbackReporting(t *testing.T) {
	for _,tt:=range []struct{
		name string
		negotiated,timedFallback bool
	}{
		{"parked",true,false},
		{"timed fallback",false,true},
		{"older fallback",false,false},
	}{
		t.Run(tt.name,func(t *testing.T){
			w:=&watchFixture{t:t,ctx:t.Context(),negotiated:tt.negotiated,timedFallback:tt.timedFallback,fallbackMs:25000}
			c:=NewMessagesSessionClient(w.ctx,w)
			prior:=Page{Outcome:OutcomePage,Revision:"prior",Messages:[]string{},Headers:[]string{}}
			page,parked,err:=c.WaitHeadersWithFallback("test-chat",prior,25000)
			if err!=nil||parked!=tt.negotiated||page.Revision!="next"{
				t.Fatalf("page=%+v parked=%v err=%v",page,parked,err)
			}
			if _,parked,err=c.WaitHeadersWithFallback("test-chat",prior,30001);err==nil||parked||w.attempted!=1{
				t.Fatalf("invalid fallback reached exchange: parked=%v err=%v attempts=%d",parked,err,w.attempted)
			}
		})
	}
}

func TestHeadersSender(t *testing.T) {
	for _,tt:=range []struct{
		name string
		legacyCall,plainTransport,negotiated,expires bool
		earlierErr error
		ordinary,attempted,parked int
	}{
		{"parked change",false,false,true,false,nil,0,1,1},
		{"parked cutoff",false,false,true,true,nil,0,1,1},
		{"declined hello",false,false,false,false,nil,1,1,0},
		{"peer without sessions",false,true,false,false,nil,1,0,0},
		{"bounded Wait even with a capable session",true,false,true,false,nil,1,0,0},
		{"earlier native failure",false,false,true,false,io.EOF,0,1,1},
	}{
		t.Run(tt.name,func(t *testing.T){
			w:=&watchFixture{t:t,ctx:t.Context(),negotiated:tt.negotiated,expires:tt.expires,earlierErr:tt.earlierErr}
			c:=NewMessagesSessionClient(w.ctx,w)
			if tt.plainTransport{
				c=NewMessagesClient(plainWatch{fixture:w}).WithContext(w.ctx)
			}
			prior:=Page{Outcome:OutcomePage,Revision:"prior",Messages:[]string{},Headers:[]string{"previous header"},Unread:new(int64(4))}
			var page Page
			var err error
			if tt.legacyCall{
				page,err=c.Wait("","test-chat",ViewHeaders,"",prior.Revision,30000)
			}else{
				page,err=c.WaitHeaders("test-chat",prior)
			}
			if err!=tt.earlierErr{
				t.Fatal(err)
			}
			if tt.expires&&!reflect.DeepEqual(page,prior){
				t.Fatalf("cutoff did not preserve the previous page: %+v",page)
			}
			if tt.earlierErr!=nil&&page.Revision!=""{
				t.Fatalf("native error produced a page: %+v",page)
			}
			if !tt.expires&&tt.earlierErr==nil&&page.Revision!="next"{
				t.Fatalf("normal exchange produced the wrong page: %+v",page)
			}
			if w.ordinary!=tt.ordinary||w.attempted!=tt.attempted||w.parked!=tt.parked{
				t.Fatalf("ordinary/attempted/parked = %d/%d/%d, want %d/%d/%d",w.ordinary,w.attempted,w.parked,tt.ordinary,tt.attempted,tt.parked)
			}
		})
	}
}
`
