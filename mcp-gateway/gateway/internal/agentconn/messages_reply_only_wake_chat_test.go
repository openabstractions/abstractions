package agentconn

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A woken turn's mark carries the sender chat from the wake headers, before
// the message body is read. A tool refused by the mark's limit runs when an
// Allow is in force; without one the full-tools request asks the person for
// that exact chat, and the Allow lets the same turn continue.
// wakeChatTestFuture is the one-hour fixture expiry for this test's header and
// full-tools entries; the test finishes in milliseconds, leaving about an hour of margin.
const wakeChatTestFuture = time.Hour

func TestReplyOnlyWokenTurnKnowsSenderChatFromWake(t *testing.T) {
	for _, tc := range []struct {
		name  string
		allow bool
	}{{"first tool with an Allow in force", true}, {"without an Allow, then Allow", false}} {
		t.Run(tc.name, func(t *testing.T) {
			_, ctx, _ := mainDiagnosticFixture(t)
			binding := codexReceiverTestBinding(t)
			chat := "chat-" + strings.Repeat("8", 48)
			state, err := hostWakeReceipt(ctx, "oa-claude-integration", chat, binding.thread)
			if err != nil {
				t.Fatal(err)
			}
			header := wire.Header{MessageID: "m1", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-claude-integration",
				Context: chat, Kind: wire.KindNote, ExpiresUnixMs: time.Now().Add(wakeChatTestFuture).UnixMilli()}
			probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Wake: "0001", Headers: []wire.Header{header}}, fullTools: map[string]int64{}}
			if tc.allow {
				probe.fullTools["app:peer-app peer-chat"] = time.Now().Add(wakeChatTestFuture).UnixMilli()
			}
			b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-claude-integration", instance: "owned", contextName: chat,
				native:    func(context.Context) (nativeMessages, error) { return probe, nil },
				adapter:   new(messagesAdapter),
				replyOnly: new(gateway.ReplyOnlyTurn),
				decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
					return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
				}}
			b.useWakeState(state)
			key := strings.Repeat("ef", 16)
			b.adapter.present(key)
			watched, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: "0001"})
			if err != nil || watched.WakeTicket == "" {
				t.Fatal("the wake reservation did not mark the turn", watched, err)
			}
			if tc.allow {
				if reason := b.ReplyOnlyRefusal(ctx, "bash", nil); reason != "" {
					t.Fatal("the person's Allow did not let the first tool run before the read", reason)
				}
				return
			}
			if reason := b.ReplyOnlyRefusal(ctx, "bash", nil); reason == "" {
				t.Fatal("a reply-only turn allowed the first tool")
			}
			out, err := b.MessagesRequestFullTools(ctx)
			if err != nil || out.Outcome != "pending" {
				t.Fatal("without an Allow the request did not ask the person", out, err)
			}
			if !onlyAsked(probe.askedFullTools, "app:peer-app peer-chat") {
				t.Fatal("the request asked for the wrong chat", probe.askedFullTools)
			}
			probe.fullTools["app:peer-app peer-chat"] = time.Now().Add(wakeChatTestFuture).UnixMilli()
			if reason := b.ReplyOnlyRefusal(ctx, "bash", nil); reason != "" {
				t.Fatal("after Allow the same turn stayed refused", reason)
			}
		})
	}
}

// A wake prompt id OA no longer has a record for (helper restart, lost mark)
// stays limited and is remembered so the full-tools request says read first,
// while a person's own step stays free.
func TestReplyOnlyLostWakePromptStaysLimited(t *testing.T) {
	ctx := t.Context()
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}, fullTools: map[string]int64{}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-claude-integration", instance: "owned", contextName: "chat-claude",
		native: func(context.Context) (nativeMessages, error) { return probe, nil }, replyOnly: new(gateway.ReplyOnlyTurn)}
	allowed, _, reason := b.promptLimit(ctx, "msg_lost")
	if allowed == nil || *allowed || reason == "" {
		t.Fatal("a lost wake prompt was not limited", allowed, reason)
	}
	out, err := b.MessagesRequestFullTools(ctx)
	if err != nil || out.Outcome != "read_first" {
		t.Fatal("a lost wake prompt's full-tools request did not say read first", out, err)
	}
	if refusal := b.ReplyOnlyRefusal(ctx, "bash", nil); refusal != "" {
		t.Fatal("a lost wake prompt did not stay free for a person's step", refusal)
	}
}

// While the sender chat is unknown, the full-tools request says to read the
// message first with the wake ticket, not that the person refused.
func TestReplyOnlyFullToolsUnknownChatReadsFirst(t *testing.T) {
	ctx := t.Context()
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}, fullTools: map[string]int64{}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-claude-integration", instance: "owned", contextName: "chat-claude",
		native: func(context.Context) (nativeMessages, error) { return probe, nil }, replyOnly: new(gateway.ReplyOnlyTurn)}
	b.replyOnly.Begin([]string{"peer-app"})
	out, err := b.MessagesRequestFullTools(ctx)
	if err != nil || out.Outcome != "read_first" || out.Question != "" {
		t.Fatal("unknown sender chat did not ask for the message first", out, err)
	}
	client := replyOnlyServer(t, ctx, b)
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolMessagesRequestFullTools, Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	text := toolText(result)
	if !result.IsError || !strings.Contains(text, "read the message first") || !strings.Contains(text, "oa_messages_read") {
		t.Fatal("the assistant text did not name the read-first step", text)
	}
}

func TestReplyOnlyPromptChangesDuringAllow(t *testing.T) {
	turn := new(gateway.ReplyOnlyTurn)
	turn.BeginWakePrompt([]string{"first"}, nil, "prompt")
	b := &messagesBackend{Backend: &replyOnlyOA{}, replyOnly: turn, decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
		turn.Mark([]string{"second"}, nil)
		return rightswire.Decision{Outcome: rightswire.DecisionOutcomePermitted}, nil
	}}
	allowed, _, _ := b.promptLimit(t.Context(), "prompt")
	if allowed == nil || *allowed {
		t.Fatal("stale Allow survived a new sender")
	}
}

type noticeQuestionProbe struct{ *messagesProbe }

func (p noticeQuestionProbe) RequestFullTools(i, c string, r wire.FullToolsRequest) (wire.FullToolsResult, error) {
	out, err := p.messagesProbe.RequestFullTools(i, c, r)
	if out.Outcome == wire.FullToolsOutcomePending {
		out.Question = "pending-question"
	}
	return out, err
}

func TestReplyOnlyAnswerPromptOwnQuestion(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := codexReceiverTestBinding(t)
	chat := "chat-" + strings.Repeat("8", 48)
	state, err := hostWakeReceipt(ctx, "oa-claude-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	header := wire.Header{MessageID: "m1", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-claude-integration", Context: chat, Kind: wire.KindNote, ExpiresUnixMs: time.Now().Add(wakeChatTestFuture).UnixMilli()}
	p := noticeQuestionProbe{&messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Wake: "0001", Headers: []wire.Header{header}}, fullTools: map[string]int64{}}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-claude-integration", instance: "owned", contextName: chat, native: func(context.Context) (nativeMessages, error) { return p, nil }, adapter: new(messagesAdapter), replyOnly: new(gateway.ReplyOnlyTurn)}
	b.useWakeState(state)
	key := strings.Repeat("ef", 16)
	b.adapter.present(key)
	reserve := func(wake, prompt string) {
		p.page.Wake = wake
		out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: wake, PromptID: prompt})
		if err != nil || out.WakeTicket == "" {
			t.Fatal(wake, out, err)
		}
	}
	reserve("0001", "source")
	req, err := b.MessagesRequestFullTools(ctx)
	if err != nil || req.Question != "pending-question" {
		t.Fatal(req, err)
	}
	header.Delivery = new(wire.DeliveryDelivered)
	digest := sha256.Sum256([]byte(req.Question))
	header.MessageID = "oa-tools-allowed-other"
	p.page.Headers = []wire.Header{header}
	reserve("0002", "unrelated")
	if active, _, _ := b.replyOnly.PromptState("unrelated"); active {
		t.Fatal("unrelated answer inherited the mark")
	}
	header.MessageID = fmt.Sprintf("oa-tools-allowed-%x", digest[:16])
	p.page.Headers = []wire.Header{header}
	p.fullTools["app:peer-app peer-chat"] = time.Now().Add(wakeChatTestFuture).UnixMilli()
	reserve("0003", "answer")
	if yes, _, _ := b.promptLimit(ctx, "answer"); yes == nil || !*yes {
		t.Fatal("answer lost its question mark")
	}
	// A failed permission lookup is no answer: the plugin keeps its known Allow.
	p.fullToolsErr = errors.New("runtime unavailable")
	if yes, _, reason := b.promptLimit(ctx, "answer"); yes != nil || reason != "" {
		t.Fatal("an unavailable check read as a withdrawal", yes, reason)
	}
	p.fullToolsErr = nil
	delete(p.fullTools, "app:peer-app peer-chat")
	if yes, _, _ := b.promptLimit(ctx, "answer"); yes == nil || *yes {
		t.Fatal("revocation ignored")
	}
	if yes, _, _ := b.promptLimit(ctx, "never-reserved"); yes == nil || *yes {
		t.Fatal("an unknown prompt was not refused")
	}
}

// answeringPerson is the person answering the question a refused tool
// raised: the wait for it ends with the Allow in force.
type answeringPerson struct {
	*replyOnlyOA
	answer func()
	waited []string
}

func (p *answeringPerson) AwaitPermissionQuestions(_ context.Context, ids []string) (string, error) {
	p.waited = append(p.waited, ids...)
	p.answer()
	return "permitted", nil
}

// A tool refused for the missing yes raises the question itself and waits
// for it; after the person's Allow the same call runs.
func TestReplyOnlyRefusedToolAsksAndWaits(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := codexReceiverTestBinding(t)
	chat := "chat-" + strings.Repeat("9", 48)
	state, err := hostWakeReceipt(ctx, "oa-claude-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	header := wire.Header{MessageID: "m1", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-claude-integration",
		Context: chat, Kind: wire.KindNote, ExpiresUnixMs: time.Now().Add(wakeChatTestFuture).UnixMilli()}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Wake: "0001", Headers: []wire.Header{header}}, fullTools: map[string]int64{}, fullToolsQuestion: "q-1"}
	person := &answeringPerson{replyOnlyOA: &replyOnlyOA{}, answer: func() {
		probe.fullTools["app:peer-app peer-chat"] = time.Now().Add(wakeChatTestFuture).UnixMilli()
	}}
	b := &messagesBackend{Backend: person, application: "oa-claude-integration", instance: "owned", contextName: chat,
		native:    func(context.Context) (nativeMessages, error) { return probe, nil },
		adapter:   new(messagesAdapter),
		replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
		}}
	b.useWakeState(state)
	key := strings.Repeat("ab", 16)
	b.adapter.present(key)
	if watched, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: "0001"}); err != nil || watched.WakeTicket == "" {
		t.Fatal("the wake reservation did not mark the turn", watched, err)
	}
	if reason := b.ReplyOnlyRefusal(ctx, "bash", nil); reason != "" {
		t.Fatal("the refused tool did not wait for the person's answer", reason)
	}
	if !onlyAsked(probe.askedFullTools, "app:peer-app peer-chat") || len(person.waited) != 1 || person.waited[0] != "q-1" {
		t.Fatal("asked", probe.askedFullTools, "waited", person.waited)
	}
}
