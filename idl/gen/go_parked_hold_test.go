package main

import (
	"os"
	"os/exec"
	"testing"
)

func TestGeneratedGoHoldUsesNegotiatedParkAndReturnsDeadline(t *testing.T) {
	s, err := parse(constraintHead + `
enum ApplicationOutcome {1: applied 2: stale}(unknown="refuse")
struct ApplicationChange {
  1:required ApplicationOutcome outcome
  2:required string instance
}(document="true",unknown_fields="refuse")
service Applications {
  ApplicationChange Hold(1:string application(length="1..64",pattern="no_control"),2:string instance(length="1..128",pattern="no_control"),3:i64 wait_ms(range="0..30000"))(remote="local",idempotent="true",parked="preflight deadline")
}(wire_name="abstraction.facade/applications@3")
`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeNamespaceFile(t, dir, "go.mod", "module parked.hold.test\n\ngo 1.26\n")
	writeNamespaceFile(t, dir, "rec.go", genGo(s))
	writeNamespaceFile(t, dir, "rec_test.go", generatedGoHoldTest)
	cmd := exec.CommandContext(t.Context(), "go", "test", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

const generatedGoHoldTest = `package rec

import (
	"context"
	"errors"
	"io"
	"testing"
)

type holdTransport struct {
	t *testing.T
	ctx context.Context
	negotiated bool
	expired bool
	wireErr error
	waitMs int64
	plain, attempted, parked int
}

func (h *holdTransport) checkFrame(frame []byte, parked bool) *oaServiceFrame {
	h.t.Helper()
	v, err := servicePayloadMode(frame, parked)
	if err != nil {
		h.t.Fatal(err)
	}
	if v.Service != "abstraction.facade/applications@3" || v.Method != "Hold" ||
		(v.Park != nil) != parked || v.TimeoutMs != nil {
		h.t.Fatalf("unexpected request: %s", frame)
	}
	r := &reader{buf: []byte(v.Arguments), depth: 1}
	r.ws()
	args, err := r.decodeOAApplicationsHoldArguments()
	if err != nil {
		h.t.Fatal(err)
	}
	if args.Application != "test.app" || args.Instance != "current" || args.WaitMs != h.waitMs {
		h.t.Fatalf("unexpected Hold arguments: %+v", args)
	}
	return v
}

func (h *holdTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	h.plain++
	return serviceReply(h.checkFrame(frame, false), "{\"value\":{\"outcome\":\"applied\",\"instance\":\"current\"}}", nil)
}

func (h *holdTransport) ExchangeFrameParkedContext(ctx context.Context, frame []byte, _ func(int64) ([]byte,error), park func(*int64) ([]byte,error)) ([]byte,bool,error) {
	h.attempted++
	if ctx != h.ctx {
		h.t.Fatal("Hold lost its caller context")
	}
	h.checkFrame(frame, false)
	if !h.negotiated {
		reply, err := h.ExchangeFrame(frame)
		return reply, false, err
	}
	h.parked++
	p, err := park(nil)
	if err != nil {
		h.t.Fatal(err)
	}
	if h.wireErr != nil && !h.expired {
		h.checkFrame(p, true)
		return nil, false, h.wireErr
	}
	reply, err := serviceReply(h.checkFrame(p, true), "{\"value\":{\"outcome\":\"applied\",\"instance\":\"current\"}}", nil)
	if err != nil {
		h.t.Fatal(err)
	}
	// Deliberately offer applied payload bytes even on expiry to prove the
	// client never publishes a late result.
	return reply, h.expired, h.wireErr
}

func TestHoldSender(t *testing.T) {
	closeErr := errors.New("fixture close failure")
	for _, tt := range []struct {
		name string
		wait int64
		negotiated, expired bool
		wireErr, wantErr error
		plain, attempted, parked int
	}{
		{"accepted maximum", 30000, true, false, nil, nil, 0, 1, 1},
		{"declined maximum", 30000, false, false, nil, nil, 1, 1, 0},
		{"below maximum", 29999, true, false, nil, nil, 1, 0, 0},
		{"local cutoff", 30000, true, true, nil, context.DeadlineExceeded, 0, 1, 1},
		{"cutoff with close error", 30000, true, true, closeErr, context.DeadlineExceeded, 0, 1, 1},
		{"earlier EOF", 30000, true, false, io.EOF, io.EOF, 0, 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &holdTransport{t: t, ctx: t.Context(), negotiated: tt.negotiated, expired: tt.expired, wireErr: tt.wireErr, waitMs: tt.wait}
			got, err := NewApplicationsClient(h).WithContext(h.ctx).Hold("test.app", "current", tt.wait)
			if !errors.Is(err, tt.wantErr) || tt.wireErr != nil && !errors.Is(err, tt.wireErr) {
				t.Fatalf("Hold result %+v, error %v, want %v", got, err, tt.wantErr)
			}
			if tt.wantErr == nil {
				if got.Outcome != ApplicationOutcomeApplied || got.Instance != "current" {
					t.Fatalf("unexpected successful Hold result: %+v", got)
				}
			} else if got != (ApplicationChange{}) {
				t.Fatalf("failed Hold published a result: %+v", got)
			}
			if h.plain != tt.plain || h.attempted != tt.attempted || h.parked != tt.parked {
				t.Fatalf("plain/attempted/parked = %d/%d/%d, want %d/%d/%d", h.plain, h.attempted, h.parked, tt.plain, tt.attempted, tt.parked)
			}
		})
	}
}
`
