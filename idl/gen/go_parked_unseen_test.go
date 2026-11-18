package main

import (
	"os"
	"os/exec"
	"testing"
)

// A contract the generator has never seen takes a parked wait from its
// annotation alone: the client answers the declared unchanged reading at its
// own deadline, and the dispatcher joins the parked call through its hook.
func TestGeneratedGoParkedWaitFollowsTheAnnotationOfAnUnseenContract(t *testing.T) {
	s, err := parse(constraintHead + `
enum TideOutcome {1: risen 2: calm 3: gap}(unknown="refuse")
struct TideReading {
  1:required TideOutcome outcome
  2:required list<string> marks
  3:required string mark
}(document="true",unknown_fields="refuse")
service Tides {
  TideReading Watch(1:string mark,2:i64 depth,3:i64 wait_ms(range="0..9000"))(readonly="true",parked="hook unchanged",parked_bounds="depth=1..8,mark=..64",parked_answer="outcome=calm,mark=mark")
}(wire_name="example.harbour/tides@4")
`)
	if err != nil {
		t.Fatal(err)
	}
	src := genGo(s)
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "go.mod", "module parked.unseen.test\n\ngo 1.26\n")
	writeNamespaceFile(t, dir, "rec.go", src)
	writeNamespaceFile(t, dir, "rec_test.go", generatedGoUnseenTest)
	cmd := exec.CommandContext(t.Context(), "go", "test", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const generatedGoUnseenTest = `package rec

import (
	"context"
	"testing"
)

type tideTransport struct{ t *testing.T; parked int }

func (x *tideTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	x.t.Fatal("a maximum wait went out unparked")
	return nil, nil
}

func (x *tideTransport) ExchangeFrameParkedContext(ctx context.Context, frame []byte, _ func(int64) ([]byte, error), park func(*int64) ([]byte, error)) ([]byte, bool, error) {
	p, err := park(nil)
	if err != nil {
		x.t.Fatal(err)
	}
	if v, err := servicePayloadMode(p, true); err != nil || v.Park == nil || v.Method != "Watch" {
		x.t.Fatalf("parked frame %s: %v", p, err)
	}
	x.parked++
	return nil, true, nil
}

type tides struct{}

func (tides) Watch(mark string, depth, waitMs int64) (TideReading, error) {
	return TideReading{Outcome: TideOutcomeRisen, Marks: []string{"high"}, Mark: "m2"}, nil
}

func TestUnseenParkedWait(t *testing.T) {
	x := &tideTransport{t: t}
	got, err := NewTidesClient(x).WithContext(t.Context()).Watch("m1", 4, 9000)
	if err != nil || got.Outcome != TideOutcomeCalm || got.Mark != "m1" || len(got.Marks) != 0 || x.parked != 1 {
		t.Fatalf("deadline answer %+v, %v, parked %d", got, err, x.parked)
	}
	joined := 0
	d := &TidesDispatcher{Handler: tides{}, ParkedWatch: func(context.Context, *int64) (Tides, error) { joined++; return tides{}, nil }}
	park := true
	args := oaTidesWatchArguments{Mark: "m1", Depth: 4, WaitMs: 9000}
	frame := encOAServiceFrame(nil, &oaServiceFrame{Version: 1, Service: "example.harbour/tides@4", Method: "Watch", Arguments: Raw(encOATidesWatchArguments(nil, &args, 1)), Park: &park}, 0)
	if _, err := d.ExchangeFrameContext(t.Context(), frame); err != nil || joined != 1 {
		t.Fatalf("parked dispatch joined %d: %v", joined, err)
	}
	args.Depth = 9
	frame = encOAServiceFrame(nil, &oaServiceFrame{Version: 1, Service: "example.harbour/tides@4", Method: "Watch", Arguments: Raw(encOATidesWatchArguments(nil, &args, 1)), Park: &park}, 0)
	if reply, _ := d.ExchangeFrameContext(t.Context(), frame); joined != 1 || len(reply) == 0 {
		t.Fatalf("an out-of-bounds parked call reached the hook: %s", reply)
	}
}
`
