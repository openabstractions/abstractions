package agentconn

import (
	"context"
	"errors"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

type callerLogsFixture struct {
	gateway.Backend
	calls int
	input gateway.LogsFollowInput
	out   gateway.LogsFollowOutput
	err   error
}

func (f *callerLogsFixture) LogsFollow(_ context.Context, in gateway.LogsFollowInput) (gateway.LogsFollowOutput, error) {
	f.calls++
	f.input = in
	return f.out, f.err
}

func TestMessagesBackendLogsFollowStaysCallerBound(t *testing.T) {
	ctx := t.Context()
	owner := &callerLogsFixture{out: gateway.LogsFollowOutput{Outcome: "page", Cursor: "next", Records: []any{"own"}}}
	b := &messagesBackend{Backend: owner}
	for _, input := range []gateway.LogsFollowInput{{App: "another-app"}, {About: "my_requests", App: "another-app"}, {}} {
		out, err := b.LogsFollow(ctx, input)
		if err != nil || out.Outcome != "not_permitted" || out.Message == "" || len(out.Records) != 0 || owner.calls != 0 {
			t.Fatalf("other target %+v: %+v, %v, forwarded %d", input, out, err, owner.calls)
		}
	}
	in := gateway.LogsFollowInput{About: "my_requests", Cursor: "previous", Contract: "inference", Since: "2026-12-03T12:00:00Z"}
	out, err := b.LogsFollow(ctx, in)
	if err != nil || out.Outcome != "page" || out.Cursor != "next" || len(out.Records) != 1 || out.Records[0] != "own" || owner.input != in || owner.calls != 1 {
		t.Fatalf("caller follow: %+v, %v, forwarded %+v (%d)", out, err, owner.input, owner.calls)
	}
	owner.out = gateway.LogsFollowOutput{Outcome: "not_permitted", Message: "Native logging refused this read."}
	out, err = b.LogsFollow(ctx, in)
	if err != nil || out.Outcome != owner.out.Outcome || out.Message != owner.out.Message || len(out.Records) != 0 || owner.calls != 2 {
		t.Fatalf("native refusal: %+v, %v, forwarded %d", out, err, owner.calls)
	}
	owner.err = errors.New("the caller reader is unavailable")
	if _, err := b.LogsFollow(ctx, in); !errors.Is(err, owner.err) || owner.calls != 3 {
		t.Fatalf("native outage: %v, forwarded %d", err, owner.calls)
	}
	out, err = (&messagesBackend{}).LogsFollow(ctx, in)
	if err != nil || out.Outcome != "unavailable" || len(out.Records) != 0 {
		t.Fatalf("missing backend: %+v, %v", out, err)
	}
}
