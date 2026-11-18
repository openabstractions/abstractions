package agentconn

import (
	"context"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"reflect"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The fixture admits through two bounded ordinary watch operations.
const codexHeadersTestAdmission = 2 * messagesWatchBudget

type codexHeadersFixture struct {
	calls    []string
	fallback []int64
	parked   bool
	next     wire.Page
	err      error
	closed   bool
}

func (s *codexHeadersFixture) wait(_ context.Context, name, revision string, waitMs int64) (wire.Page, error) {
	s.calls = append(s.calls, name+" ordinary "+revision)
	s.fallback = append(s.fallback, waitMs)
	return s.next, s.err
}

func (s *codexHeadersFixture) waitHeaders(_ context.Context, name string, previous wire.Page, fallback int64) (wire.Page, bool, error) {
	s.calls = append(s.calls, name+" headers "+previous.Revision)
	s.fallback = append(s.fallback, fallback)
	return s.next, s.parked, s.err
}

func (s *codexHeadersFixture) Close() error {
	s.closed = true
	return nil
}

func TestCodexHeadersSessionSeedsReusesAndReopensOnAdmissionLoss(t *testing.T) {
	owner, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := newAgentToolAdmission()
	a.Confirm(time.Now().Add(codexHeadersTestAdmission))
	status := &messagesInboxStatus{admission: a}
	status.setInstance("instance-one")
	chat := &messagesBackend{contextName: "exact-chat", status: status}
	var lifetimes []context.Context
	first := &codexHeadersFixture{parked: true, next: wire.Page{Outcome: wire.OutcomePage, Revision: "r1"}}
	second := &codexHeadersFixture{next: wire.Page{Outcome: wire.OutcomePage, Revision: "r2"}}
	opened := 0
	chat.codexHeaders = func(call, lifetime context.Context) (codexHeadersSession, error) {
		if _, ok := call.Deadline(); !ok {
			t.Fatal("opening had no bound")
		}
		if _, ok := lifetime.Deadline(); ok {
			t.Fatal("an operation deadline became a session deadline")
		}
		lifetimes = append(lifetimes, lifetime)
		opened++
		switch opened {
		case 1:
			return first, nil
		case 2:
			return second, nil
		default:
			t.Fatal("opened an extra session")
			return nil, errors.New("unexpected session")
		}
	}
	w := &codexInboxHeaders{owner: owner, chat: chat}
	defer w.close()
	read := func(revision string, wait int64, want string) {
		t.Helper()
		out, err := w.MessagesWatch(owner, gateway.MessagesWatchInput{Revision: revision, WaitMs: wait})
		if err != nil || out.Outcome != wire.OutcomePage || out.Context != chat.contextName || out.Revision != want {
			t.Fatalf("headers %q: %+v %v", revision, out, err)
		}
	}
	read("earlier-session", codexHeadersLegacyWaitMs, "r1")
	if !w.rearm {
		t.Fatal("seed did not allow rearming")
	}
	first.next = wire.Page{Outcome: wire.OutcomePage, Revision: "r1-next", PendingUntilUnixMs: 102, ReplyUntilUnixMs: 205}
	read("r1", codexHeadersLegacyWaitMs, "r1-next")
	if !w.rearm || w.previous.PendingUntilUnixMs != 102 || w.previous.ReplyUntilUnixMs != 205 {
		t.Fatal("parked snapshot or its exact native deadlines were lost")
	}
	read("r1-next", 5000, "r1-next")
	if w.rearm {
		t.Fatal("a short recheck skipped local pacing")
	}
	a.SetReady(false)
	if !errors.Is(context.Cause(lifetimes[0]), chatpresence.ErrSuspended) {
		t.Fatal("admission loss did not cancel its session scope")
	}
	a.Confirm(time.Now().Add(codexHeadersTestAdmission))
	read("r1-next", codexHeadersLegacyWaitMs, "r2")
	if !first.closed {
		t.Fatal("replaced admission retained the old session")
	}
	read("r2", codexHeadersLegacyWaitMs, "r2")
	if w.rearm {
		t.Fatal("older peer skipped its existing local pacing")
	}
	wantFirst := []string{"exact-chat ordinary ", "exact-chat headers r1", "exact-chat ordinary r1-next"}
	wantSecond := []string{"exact-chat ordinary ", "exact-chat headers r2"}
	if !reflect.DeepEqual(first.calls, wantFirst) || !reflect.DeepEqual(second.calls, wantSecond) ||
		!reflect.DeepEqual(second.fallback, []int64{0, codexHeadersLegacyWaitMs}) {
		t.Fatalf("first=%v second=%v fallback=%v", first.calls, second.calls, second.fallback)
	}
}

func TestCodexHeadersHelloFallbackNeverHidesTrustRefusal(t *testing.T) {
	a := newAgentToolAdmission()
	a.Confirm(time.Now().Add(codexHeadersTestAdmission))
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Revision: "legacy"}}
	chat := &messagesBackend{
		application: "oa-codex-integration", instance: "owned", contextName: "exact-chat",
		status: &messagesInboxStatus{admission: a},
		native: func(context.Context) (nativeMessages, error) { return probe, nil },
	}
	helloErr := error(io.EOF)
	attempts := 0
	chat.codexHeaders = func(context.Context, context.Context) (codexHeadersSession, error) {
		attempts++
		return nil, &codexHeadersHelloError{cause: helloErr}
	}
	w := &codexInboxHeaders{owner: t.Context(), chat: chat}
	defer w.close()
	in := gateway.MessagesWatchInput{Revision: "prior", WaitMs: codexHeadersLegacyWaitMs}
	out, err := w.MessagesWatch(t.Context(), in)
	if err != nil || out.Outcome != wire.OutcomePage || out.Revision != "legacy" ||
		probe.calls != 1 || probe.contextName != "exact-chat" || probe.view != wire.ViewHeaders || probe.waitMs != codexHeadersLegacyWaitMs {
		t.Fatalf("ordinary fallback: %+v %v, probe %+v", out, err, probe)
	}
	helloErr = listen.ErrServerUntrusted
	out, err = w.MessagesWatch(t.Context(), in)
	if err != nil || out.Outcome != wire.OutcomeInvalid || probe.calls != 1 || attempts != 2 {
		t.Fatalf("trust refusal: %+v %v, reads=%d hellos=%d", out, err, probe.calls, attempts)
	}
}
