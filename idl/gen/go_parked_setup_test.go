package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestGeneratedGoSetupReceiveNegotiatesParkAndKeepsAckUncertainty(t *testing.T) {
	s, err := parse(constraintHead + `
enum Outcome {1: page 2: unavailable}(unknown="refuse")
struct SetupRequestRead {
  1:required Outcome outcome
  2:optional string request(omit="absent")
}(document="true",unknown_fields="refuse")
service Applications {
  SetupRequestRead ReceiveSetupRequest(1:string after(length="0..64",pattern="no_control"))(idempotent="true",parked="preflight receive",parked_answer="outcome=page")
  SetupRequestRead Activate(1:string key)(idempotent="true")
}(wire_name="abstraction.facade/applications@3")
`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "go.mod", "module parked.setup.test\n\ngo 1.26\n")
	writeNamespaceFile(t, dir, "rec.go", genGo(s))
	writeNamespaceFile(t, dir, "rec_test.go", generatedGoSetupReceiveTest)
	cmd := exec.CommandContext(t.Context(), "go", "test", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const generatedGoSetupReceiveTest = `package rec

import (
	"context"
	"errors"
	"io"
	"testing"
)

type fixture struct {
	t *testing.T
	after string
	negotiated bool
	expired bool
	peerErr error
	ordinary int
	parked int
}

func (f *fixture) receive(frame []byte, parked bool) ([]byte, error) {
	v, err := servicePayloadMode(frame, parked)
	if err != nil || v.Method != "ReceiveSetupRequest" || (v.Park != nil) != parked {
		f.t.Fatalf("wrong receive frame %s: %v", frame, err)
	}
	r := &reader{buf: []byte(v.Arguments),depth:1}
	r.ws()
	args, err := r.decodeOAApplicationsReceiveSetupRequestArguments()
	if err != nil || args.After != f.after {
		f.t.Fatalf("wrong receive arguments %+v: %v", args, err)
	}
	if parked {
		f.parked++
		d := &ApplicationsDispatcher{}
		if err := d.PreflightParkedFrame(frame); err != nil {
			f.t.Fatalf("typed preflight rejected the receive: %v", err)
		}
		v.Method = "Activate"
		v.Arguments = "{\"key\":\"test\"}"
		if err := d.PreflightParkedFrame(encOAServiceFrame(nil,v,0)); err == nil {
			f.t.Fatal("idle parking reached Activate")
		}
		v.Method = "ReceiveSetupRequest"
		v.Arguments = "{\"after\":\"a\",\"wait_ms\":30000}"
		if err := d.PreflightParkedFrame(encOAServiceFrame(nil,v,0)); err == nil {
			f.t.Fatal("parked receive admitted an extra argument")
		}
	} else {
		f.ordinary++
	}
	return serviceReply(v,"{\"value\":{\"outcome\":\"page\",\"request\":\"fresh\"}}",nil)
}

func (f *fixture) ExchangeFrame(frame []byte) ([]byte,error) { return f.receive(frame,false) }

func (f *fixture) ExchangeFrameParked(frame []byte, timed func(int64)([]byte,error), park func(*int64)([]byte,error)) ([]byte,bool,error) {
	if !f.negotiated {
		frame, err := timed(25000)
		if err != nil { return nil,false,err }
		reply,err:=f.ExchangeFrame(frame)
		return reply,false,err
	}
	body,err:=park(nil)
	if err!=nil { return nil,false,err }
	reply,err:=f.receive(body,true)
	if err!=nil { return nil,false,err }
	if f.peerErr!=nil { return nil,false,f.peerErr }
	return reply,f.expired,nil
}

func TestReceiveSender(t *testing.T) {
	for _,tt:=range []struct{
		name,after string
		negotiated,expired bool
		peerErr,wantErr error
		wantPage,wantRequest bool
	}{
		{"parked request","old",true,false,nil,nil,true,true},
		{"bit off","old",false,false,nil,nil,true,true},
		{"pure local cutoff","",true,true,nil,nil,true,false},
		{"uncertain acknowledged cutoff","old",true,true,nil,context.DeadlineExceeded,false,false},
		{"transport failure with after","old",true,false,io.EOF,io.EOF,false,false},
	}{
		t.Run(tt.name,func(t *testing.T){
			f:=&fixture{t:t,after:tt.after,negotiated:tt.negotiated,expired:tt.expired,peerErr:tt.peerErr}
			got,err:=NewApplicationsClient(f).ReceiveSetupRequest(tt.after)
			if !errors.Is(err,tt.wantErr)||(got.Outcome==OutcomePage)!=tt.wantPage||(got.Request!="")!=tt.wantRequest {
				t.Fatalf("unexpected receive result: %+v %v",got,err)
			}
			if f.ordinary+f.parked!=1 || (f.parked==1)!=tt.negotiated {
				t.Fatalf("ordinary=%d parked=%d",f.ordinary,f.parked)
			}
		})
	}
}
`
