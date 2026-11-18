//go:build windows || linux

package agentconn

import (
	"context"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// A moved helper whose chat is parked after a confirmed refusal gets a tool
// call from its host. The call wakes the parked presence's own retry; the
// retry admits, the park ends, and the successor answers the same call. The
// chat comes back at that call, for Claude's and Codex's connectors alike.
func TestParkedMovedHelperCallWakesItsRetry(t *testing.T) {
	for _, application := range []string{"oa-claude-integration", "oa-codex-integration"} {
		t.Run(application, func(t *testing.T) { parkedMovedHelperCallWakesItsRetry(t, application) })
	}
}

func parkedMovedHelperCallWakesItsRetry(t *testing.T, application string) {
	shortenAgentTiming(t)
	t.Setenv("OA_HANDOVER_FIXTURE_CHAT", "local_parked_call")
	old, fresh := newChatSendRuntime(), newChatSendRuntime()
	h := startAgentHandoverHostWith(t, application, old, fresh, 1, "", true)
	h.adopt()
	h.bindChat()
	h.sendWithin("before-park")
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 64)}
	admission := newAgentToolAdmission()
	status := &messagesInboxStatus{admission: admission, recovery: f}
	refusal := chatpresence.At(chatpresence.StepAnnounce, &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden, Reason: "rights"})
	attempts := make(chan int, 64)
	count := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		superviseAgentPresence(ctx, func(ctx context.Context, admitted func(string), _ bool, _ func()) error {
			count++
			attempts <- count
			if count <= 2 {
				return refusal
			}
			// The admission holds until the test ends, as a held one does.
			admission.Confirm(time.Now().Add(testBound(t)))
			admitted("instance-after-park")
			<-ctx.Done()
			return ctx.Err()
		}, status, readmitImmediately, time.Now)
	}()
	t.Cleanup(func() { cancel(); <-done })
	for want := 1; want <= 2; want++ {
		select {
		case <-attempts:
		case <-ctx.Done():
			t.Fatalf("no attempt %d", want)
		}
	}
	select {
	case <-f.waits:
	case <-ctx.Done():
		t.Fatal("the presence did not park")
	}
	if parked, _ := h.stdio.Parked(); !parked {
		t.Fatal("the refused presence did not park the relay")
	}
	h.moveImage(old)
	out, text := h.send("while-parked")
	if strings.Contains(text, handover.ParkedSentence) {
		t.Fatalf("the parked chat answered without trying again: %s", text)
	}
	if out.IsError || outcomeOf(out) != "sent" {
		t.Fatalf("the call on the parked chat: %s", text)
	}
	if sent := fresh.sends(); len(sent) != 1 || sent[0].Request.IdempotencyKey != "while-parked" {
		t.Fatalf("the successor did not send the parked call: %v", sent)
	}
}
