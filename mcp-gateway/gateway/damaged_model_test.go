package gateway

import (
	"context"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// endedChat3 ends every operation with end.
type endedChat3 struct {
	chat3CompleteFixture
	end wire.ChatResult
}

func (f *endedChat3) Observe(context.Context, string, int64, int64, int64, int64) (wire.ChatPage, error) {
	end := f.end
	return wire.ChatPage{Outcome: wire.PageOutcomePage, AtEnd: true, Next: 1, Events: []wire.ChatEvent{
		{Sequence: 0, Kind: wire.ChatEventKindEnd, End: &end}}}, nil
}

// oa_inference_complete ends a call that read a damaged model part with the
// one sentence for it and keeps the machine word as its reason.
func TestCompleteEndsADamagedModelCallWithItsSentence(t *testing.T) {
	chat := &endedChat3{end: wire.ChatResult{Outcome: wire.ChatResultOutcomeFailed, Cause: inference.DamagedPartWord}}
	out, err := waitCompletionChat3(t.Context(), chat, "operation", 0)
	if err != nil || out.State != "ended" || out.Reason != inference.DamagedPartWord || out.Message != inference.DamagedModelSentence(out.Model) {
		t.Fatalf("%+v %v", out, err)
	}
}
