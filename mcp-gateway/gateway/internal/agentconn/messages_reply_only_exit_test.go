package agentconn

import (
	"context"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

func TestReplyOnlyFullToolsWithoutSenderAsksNothing(t *testing.T) {
	b := &messagesBackend{
		replyOnly: new(gateway.ReplyOnlyTurn),
		native: func(context.Context) (nativeMessages, error) {
			t.Fatal("looked up a question without a sender")
			return nil, nil
		},
	}
	out, err := b.MessagesRequestFullTools(t.Context())
	if err != nil || out.Outcome != "not_reply_only" || out.Question != "" {
		t.Fatal(out, err)
	}
	b.replyOnly.Mark(nil, nil)
	out, err = b.MessagesRequestFullTools(t.Context())
	if err != nil || out.Outcome != "unavailable" || out.Question != "" {
		t.Fatal(out, err)
	}
}

func TestReplyOnlyFullToolsRequiresCurrentMark(t *testing.T) {
	b := &messagesBackend{replyOnly: new(gateway.ReplyOnlyTurn)}
	b.replyOnly.Mark([]string{"peer-app"}, nil)
	b.decideFullTools = func(context.Context, string) (rightswire.Decision, error) {
		b.replyOnly.End()
		return rightswire.Decision{Outcome: rightswire.DecisionOutcomePermitted}, nil
	}
	out, err := b.MessagesRequestFullTools(t.Context())
	if err != nil || out.Outcome != "unavailable" {
		t.Fatal(out, err)
	}
}

func TestReplyOnlyMarkedAsksToolsStayOutsideFullTools(t *testing.T) {
	for _, app := range []string{"oa-codex-integration", "oa-claude-integration", "oa-opencode-integration"} {
		t.Run(app, func(t *testing.T) {
			b := &messagesBackend{application: app, replyOnly: new(gateway.ReplyOnlyTurn)}
			b.decideFullTools = func(context.Context, string) (rightswire.Decision, error) {
				t.Fatal("answering looked up a full-tools permission")
				return rightswire.Decision{}, nil
			}
			b.replyOnly.Mark([]string{"peer-app"}, nil)
			for _, name := range gateway.AsksAnsweringToolNames() {
				if got := b.ReplyOnlyRefusal(t.Context(), name, nil); got != replyOnlyAsksRefusal {
					t.Errorf("%s: %q", name, got)
				}
			}
			for _, name := range gateway.AsksToolNames() {
				if got := b.ReplyOnlyRefusal(t.Context(), name, nil); got != "" {
					t.Errorf("%s: %q", name, got)
				}
			}
		})
	}
}

func TestReplyOnlyCodexWatchRemainsObservationOnly(t *testing.T) {
	b := &messagesBackend{
		application: "oa-codex-integration", replyOnly: new(gateway.ReplyOnlyTurn),
		instance: "owned", contextName: "chat-" + strings.Repeat("a", 48),
		native: func(context.Context) (nativeMessages, error) {
			t.Fatal("Codex watch sent adapter-only fields to the native inbox")
			return nil, nil
		},
	}
	declareHostLikeCodex(b)
	for _, in := range []gateway.MessagesWatchInput{
		{ReserveWake: "0001"}, {WakeTicket: "00000001"},
	} {
		out, err := b.MessagesWatch(t.Context(), in)
		if err != nil || out.Outcome != wire.OutcomeInvalid || out.Reason != "adapter_key" {
			t.Fatal(out, err)
		}
	}
}

type replyOnlyChangingDirectory struct {
	gateway.Backend
	change func()
}

func (o *replyOnlyChangingDirectory) Applications(context.Context, gateway.ApplicationsInput) (gateway.ApplicationsOutput, error) {
	o.change()
	return gateway.ApplicationsOutput{Outcome: "page", Applications: []gateway.Application{{Name: "peer-app", Title: "Peer"}}}, nil
}

func TestReplyOnlyWatchUsesTheSameMarkForChoiceAndTitle(t *testing.T) {
	b := &messagesBackend{
		application: "oa-claude-integration", replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomePermitted}, nil
		},
	}
	b.replyOnly.Begin([]string{"peer-app"})
	b.Backend = &replyOnlyChangingDirectory{change: func() {
		b.replyOnly.Begin([]string{"another-app"})
	}}
	full, title := b.peerFullTools(t.Context(), true)
	if full == nil || *full || title != "" {
		t.Fatal("returned a choice for the previous mark", full, title)
	}
}

func TestReplyOnlyWatchChecksTheMarkAfterReadingAsks(t *testing.T) {
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}
	b := &messagesBackend{
		application: "oa-claude-integration", instance: "owned",
		contextName:   "chat-" + strings.Repeat("a", 48),
		native:        func(context.Context) (nativeMessages, error) { return probe, nil },
		replyOnly:     new(gateway.ReplyOnlyTurn),
		asksAnswering: true,
		responder: func(context.Context) (gateway.AsksResponder, error) {
			t.Fatal("resolved a responder without enrollment")
			return nil, nil
		},
		decideFullTools: func(_ context.Context, subject string) (rightswire.Decision, error) {
			if subject == "app:peer-app" {
				return rightswire.Decision{Outcome: rightswire.DecisionOutcomePermitted}, nil
			}
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
		},
	}
	b.replyOnly.Begin([]string{"peer-app"})
	b.asksAccess = func(context.Context) (string, error) {
		b.replyOnly.Begin([]string{"another-app"})
		return rightswire.DecisionOutcomeNotGranted.String(), nil
	}
	out, err := b.MessagesWatch(t.Context(), gateway.MessagesWatchInput{})
	if err != nil || out.Outcome != wire.OutcomePage || out.PeerFullTools == nil || *out.PeerFullTools {
		t.Fatal(out, err)
	}
}

func TestReplyOnlyWatchChecksConsentAfterFindingTheSenderTitle(t *testing.T) {
	allowed := true
	b := &messagesBackend{
		application: "oa-claude-integration", replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
			if allowed {
				return rightswire.Decision{Outcome: rightswire.DecisionOutcomePermitted}, nil
			}
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
		},
	}
	b.replyOnly.Begin([]string{"peer-app"})
	b.Backend = &replyOnlyChangingDirectory{change: func() { allowed = false }}
	full, _ := b.peerFullTools(t.Context(), true)
	if full == nil || *full {
		t.Fatal("returned an approval withdrawn during sender title lookup", full)
	}
}

// declareHostLikeCodex sets what a host declares that starts its chats'
// woken turns itself and whose own tools stay open in them, as Codex's
// plug does.
func declareHostLikeCodex(b *messagesBackend) {
	b.hostToolsOpen.Store(true)
	b.hostReservesWakes.Store(true)
}
