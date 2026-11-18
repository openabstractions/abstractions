package agentconn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

type chatAllocationOutcomeProbe struct {
	*statusMessagesProbe
	result        msg.ChatInboxChange
	allocationErr error
	calls         int
}

func TestLegacyChatReplacementRequiresVerifiedRuntimeAndAllocation(t *testing.T) {
	old := fixtureNativeChatContext(codexAttachThread)
	fresh := nativecli.LegacyChatReplacement(old)
	for _, tc := range []struct {
		name       string
		generation uint64
		outcome    msg.Outcome
		address    string
		replace    bool
	}{
		{"verified successor", 2, msg.OutcomePage, fresh, true},
		{"same runtime", 1, msg.OutcomePage, fresh, false},
		{"unobserved runtime", 0, msg.OutcomePage, fresh, false},
		{"unrelated address", 2, msg.OutcomePage, fixtureNativeChatContext(codexOtherThread), false},
		{"opened instead of allocated", 2, msg.OutcomeOpened, fresh, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &chatAllocationOutcomeProbe{result: msg.ChatInboxChange{Outcome: tc.outcome, Context: tc.address}}
			status := &messagesInboxStatus{
				chatReceiver: true, chatSource: true, admission: newAgentToolAdmission(),
				recovery: &upgradePresenceFixture{current: tc.generation}, admittedRuntime: 1,
				chatReplaced:         make(chan struct{}),
				authorizeChatReplace: func(from, to string) bool { return from == old && to == fresh },
			}
			_, err := status.openContext(t.Context(), probe, "instance", old, nil)
			if tc.replace && !errors.Is(err, errAgentChatLegacyReplaced) || !tc.replace && !errors.Is(err, chatpresence.ErrContextChanged) {
				t.Fatal(err)
			}
			select {
			case <-status.chatReplaced:
				if !tc.replace {
					t.Fatal("renewal changed the existing inbox without migration proof")
				}
			default:
				if tc.replace {
					t.Fatal("verified allocation did not retire the old receiver")
				}
			}
		})
	}
}

// The runtime's one-time legacy replacement arrives while the helper's image
// is still current, seconds before Setup moves it aside. Accepting it keeps
// the later handover open; a changed context still fences it.
func TestAcceptedLegacyReplacementKeepsHandoverOpen(t *testing.T) {
	old := fixtureNativeChatContext(codexAttachThread)
	fresh := nativecli.LegacyChatReplacement(old)
	for _, tc := range []struct {
		name    string
		address string
		fenced  bool
	}{
		{"accepted replacement", fresh, false},
		{"changed context", fixtureNativeChatContext(codexOtherThread), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdio := newAgentStdio(eofReader{}, io.Discard, nil, nil, false, func() bool { return false })
			setProcessAgentStdio(stdio)
			t.Cleanup(func() { setProcessAgentStdio(nil) })
			probe := &chatAllocationOutcomeProbe{result: msg.ChatInboxChange{Outcome: msg.OutcomePage, Context: tc.address}}
			status := &messagesInboxStatus{
				chatReceiver: true, chatSource: true, admission: newAgentToolAdmission(),
				recovery: &upgradePresenceFixture{current: 2}, admittedRuntime: 1,
				chatReplaced:         make(chan struct{}),
				authorizeChatReplace: func(from, to string) bool { return from == old && to == fresh },
			}
			if _, err := status.openContext(t.Context(), probe, "instance", old, nil); err == nil {
				t.Fatal("a changed chat inbox kept the old receiver")
			}
			if fenced := stdio.Fenced(); fenced != tc.fenced {
				t.Fatalf("handover fenced %v, want %v", fenced, tc.fenced)
			}
		})
	}
}

func TestLegacyChatReplacementStartsFreshReceiverOnSameSource(t *testing.T) {
	ctx := testCaller(t)
	old := fixtureNativeChatContext(codexAttachThread)
	fresh := nativecli.LegacyChatReplacement(old)
	generations := &upgradePresenceFixture{current: 1, changed: make(chan struct{})}
	source := newAgentToolAdmission()
	source.Confirm(time.Now().Add(testBound(t)))
	start := make(chan *messagesBackend, 2)
	dispatched := make(chan string, 2)
	b := &messagesBackend{
		application: "oa-claude-integration", instance: "source-instance", contextName: "source",
		chatID: codexAttachThread, requireChat: true,
		status: &messagesInboxStatus{admission: source, recovery: generations},
		native: func(context.Context) (nativeMessages, error) {
			address := old
			if generations.generation() > 1 {
				address = fresh
			}
			return &chatAllocationOutcomeProbe{statusMessagesProbe: new(statusMessagesProbe),
				result: msg.ChatInboxChange{Outcome: msg.OutcomePage, Context: address}}, nil
		},
		chatPresence: func(ctx context.Context, address string, status *messagesInboxStatus, ready func(string), _ bool) error {
			status.admission.Confirm(time.Now().Add(testBound(t)))
			ready(address)
			dispatched <- address
			<-ctx.Done()
			return ctx.Err()
		},
	}
	stop, err := b.followChatReceiver(ctx, func(_ context.Context, receiver *messagesBackend) error {
		start <- receiver
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	expectReceiver := func(address string) *messagesBackend {
		t.Helper()
		select {
		case actual := <-dispatched:
			if actual != address {
				t.Fatalf("receiving route %q, want %q", actual, address)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return <-start
	}
	original := expectReceiver(old)
	generations.publish(2)
	if _, err := original.status.openContext(ctx, nil, old, old, nil); !errors.Is(err, errAgentChatLegacyReplaced) {
		t.Fatal(err)
	}
	receiver := expectReceiver(fresh)
	if receiver == original || receiver.chatID != original.chatID || receiver.status.chatSourceInstance() != b.instance || !source.Current() {
		t.Fatal("replacement changed the source binding or reused the retired receiver")
	}
	if _, closeCall, admitted := original.status.admission.Begin(ctx); admitted {
		closeCall()
		t.Fatal("old receiver stayed admitted")
	}
}

func (p *chatAllocationOutcomeProbe) InboxOpenChat(string, string, string, msg.ChatBinding) (msg.ChatInboxChange, error) {
	p.calls++
	return p.result, p.allocationErr
}

func TestChatAllocationRefusalsAndMalformedSuccessNeverBecomeAdmissionRetry(t *testing.T) {
	for outcome := msg.OutcomeSent; outcome <= msg.OutcomeEnded; outcome++ {
		for _, contextName := range []string{"", "wrong-context"} {
			p := &chatAllocationOutcomeProbe{statusMessagesProbe: new(statusMessagesProbe), result: msg.ChatInboxChange{Outcome: outcome, Context: contextName}}
			b := &messagesBackend{application: "oa-codex-integration", instance: "source-instance", contextName: "source", chatID: codexAttachThread, chatContext: fixtureNativeChatContext(codexAttachThread), native: func(context.Context) (nativeMessages, error) { return p, nil }}
			b.chatPresence = func(context.Context, string, *messagesInboxStatus, func(string), bool) error {
				t.Fatal("failed allocation advertised receiving")
				return nil
			}
			receiver, stop, err := b.newChatReceiver(t.Context())
			// Only the runtime's enrollment verdict (forbidden, ended) and a
			// moved chat context are final; every other answer is a loss.
			retry := outcome != msg.OutcomeForbidden && outcome != msg.OutcomeEnded
			if outcome == msg.OutcomePage || outcome == msg.OutcomeOpened {
				retry = !chatpresence.RoutingContext.MatchString(contextName)
			}
			if err == nil || errors.Is(err, errChatSourceAdmissionUnavailable) != retry || receiver != nil || stop != nil || b.chatReceiver != nil || p.calls != 1 {
				t.Fatal(outcome, contextName, receiver, err, p.calls)
			}
		}
	}
	p := &chatAllocationOutcomeProbe{statusMessagesProbe: new(statusMessagesProbe), allocationErr: &msg.Refusal{Word: "unknown_field"}}
	b := &messagesBackend{application: "oa-codex-integration", instance: "source-instance", contextName: "source", chatID: codexAttachThread, native: func(context.Context) (nativeMessages, error) { return p, nil }, chatPresence: func(context.Context, string, *messagesInboxStatus, func(string), bool) error { return nil }}
	if _, _, err := b.newChatReceiver(t.Context()); err == nil || errors.Is(err, errChatSourceAdmissionUnavailable) || p.calls != 1 {
		t.Fatal("protocol refusal entered admission retry", err, p.calls)
	}
}

func TestChatAllocationFactoryAndReplyErrorClassification(t *testing.T) {
	for _, factory := range []bool{false, true} {
		for _, tc := range []struct {
			err   error
			retry bool
		}{
			{io.EOF, true},
			{&client.ResolutionError{Status: client.RuntimeUnavailable}, true},
			{&client.ResolutionError{Status: client.ResolutionErrorStatus("forbidden")}, true},
			{&msg.Refusal{Word: "unknown_field"}, false},
			{&msg.Refusal{Word: "bad_string"}, true},
			{msg.DispatchError("mismatched_response"), true},
			{listen.ErrServerUntrusted, true},
		} {
			p := &chatAllocationOutcomeProbe{statusMessagesProbe: new(statusMessagesProbe), allocationErr: tc.err}
			b := &messagesBackend{application: "oa-codex-integration", instance: "original-source", contextName: "original-context", chatID: codexAttachThread, native: func(context.Context) (nativeMessages, error) {
				if factory {
					return nil, tc.err
				}
				return p, nil
			}, chatPresence: func(context.Context, string, *messagesInboxStatus, func(string), bool) error {
				t.Fatal("failed allocation advertised")
				return nil
			}}
			_, _, err := b.newChatReceiver(t.Context())
			if !errors.Is(err, tc.err) || errors.Is(err, errChatSourceAdmissionUnavailable) != tc.retry {
				t.Fatal(factory, tc.err, err, tc.retry)
			}
			if factory && p.calls != 0 {
				t.Fatal("factory failure dispatched", p.calls)
			}
		}
	}
	for _, sourceGate := range []bool{false, true} {
		cause := errors.New("unclassified factory failure")
		b := &messagesBackend{chatID: codexAttachThread, native: func(context.Context) (nativeMessages, error) { return nil, cause }, chatPresence: func(context.Context, string, *messagesInboxStatus, func(string), bool) error { return nil }}
		if sourceGate {
			a := newAgentToolAdmission()
			a.Confirm(time.Now().Add(time.Minute))
			b.status = &messagesInboxStatus{admission: a}
		}
		// A factory failure is a loss the presence admits again.
		if _, _, err := b.newChatReceiver(t.Context()); !errors.Is(err, cause) || !errors.Is(err, errChatSourceAdmissionUnavailable) {
			t.Fatal("generic factory error was not a loss", sourceGate, err)
		}
	}
}

func configureInertChatPresence(b *messagesBackend, directory *chaosRuntime) {
	b.chatPresence = func(ctx context.Context, contextName string, status *messagesInboxStatus, ready func(string), readmit bool) error {
		return agentPresenceAttempt(ctx, directory, func(ctx context.Context) nativeMessages {
			client, err := b.native(ctx)
			if err != nil {
				panic(err)
			}
			return client
		}, b.application, contextName, ready, status, readmit)
	}
}

type chatSendVersionProbe struct {
	*messagesProbe
	chatCalls int
}

func (p *chatSendVersionProbe) SendChat(string, string, msg.ChatSendRequest) (msg.SendResult, error) {
	p.chatCalls++
	return msg.SendResult{}, &msg.ServiceError{Code: msg.ServiceErrorCodeUnknownMethod}
}

func TestCodexRequiredChatSendNeverDowngradesOnOldRuntime(t *testing.T) {
	p := &chatSendVersionProbe{messagesProbe: new(messagesProbe)}
	b := &messagesBackend{instance: "source-instance", contextName: "source", requireChat: true, chatContext: "canonical", native: func(context.Context) (nativeMessages, error) { return p, nil }}
	out, err := b.MessagesSend(t.Context(), gateway.MessagesSendInput{To: "app:receiver", Context: "target", Kind: "question", Body: "question", IdempotencyKey: "key", ExpiresUnixMs: 2000, AnswerByUnixMs: 1500})
	if err != nil || out.Outcome != msg.OutcomeUnavailable || out.Reason != "dispatch_unknown_method" || p.chatCalls != 1 || p.calls != 0 {
		t.Fatal(out, err, p)
	}
	b.chatContext = ""
	out, err = b.MessagesSend(t.Context(), gateway.MessagesSendInput{To: "app:receiver", Context: "target", Kind: "note", Body: "note", IdempotencyKey: "key", ExpiresUnixMs: 2000})
	if err != nil || out.Outcome != msg.OutcomeSent || p.chatCalls != 1 || p.calls != 1 || p.instance != "source-instance" || p.contextName != "source" {
		t.Fatal("unbound helper lost actual source-only sending", out, err, p)
	}
}

func fixtureNativeChatContext(chat string) string {
	sum := sha256.Sum256([]byte("inert-runtime-store-owner\x00" + chat))
	return "chat-" + hex.EncodeToString(sum[:24])
}

func TestCodexHostChatBindingRetainsFirstIDWithoutAllocatingAddress(t *testing.T) {
	b := new(messagesBackend)
	if err := b.bindChat(codexAttachThread); err != nil {
		t.Fatal(err)
	}
	if b.chatID != codexAttachThread || b.chatContext != "" {
		t.Fatal("adapter allocated a native address locally", b.chatID, b.chatContext)
	}
	if err := b.bindChat(codexOtherThread); err == nil {
		t.Fatal("changed host ID accepted")
	}
	if err := b.bindChat("invalid"); err == nil {
		t.Fatal("invalid host ID accepted")
	}
	if b.chatID != codexAttachThread {
		t.Fatal("refusal replaced retained binding")
	}
}

func TestCodexCanonicalPresenceKeepsConcurrentSourceSeparate(t *testing.T) {
	runtime := newChaosRuntime()
	makeBackend := func(source string) *messagesBackend {
		presence, err := runtime.Announce(t.Context(), facade.ApplicationPresence{Application: "oa-codex-integration", LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runtime.InboxOpenChat(presence.Instance, source, "", msg.ChatBinding{}); err != nil {
			t.Fatal(err)
		}
		b := &messagesBackend{application: "oa-codex-integration", instance: presence.Instance, contextName: source, native: func(context.Context) (nativeMessages, error) { return runtime, nil }}
		b.chatPresence = func(ctx context.Context, contextName string, status *messagesInboxStatus, ready func(string), readmit bool) error {
			return agentPresenceAttempt(ctx, runtime, func(context.Context) nativeMessages { return runtime }, b.application, contextName, ready, status, readmit)
		}
		if err := b.bindChat(codexAttachThread); err != nil {
			t.Fatal(err)
		}
		return b
	}
	a, b := makeBackend("source-a"), makeBackend("source-b")
	first, stopA, err := a.newChatReceiver(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stopA()
	deadline := time.Now().Add(3 * time.Second)
	for first.inboxInstance() == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if first.inboxInstance() == "" {
		t.Fatal("canonical presence not admitted")
	}
	second, stopB, err := b.newChatReceiver(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stopB()
	if first.contextName != second.contextName || first.contextName == a.contextName || second.contextName == b.contextName {
		t.Fatal("source and receiving identities collapsed")
	}
	deadline = time.Now().Add(3 * time.Second)
	for second.inboxInstance() == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if second.inboxInstance() == "" {
		t.Fatal("newer source did not take over canonical chat")
	}
	interfaces, _ := first.status.receivingPresence()
	if len(interfaces) != 0 {
		t.Fatal(interfaces)
	}
	if out, _ := runtime.InboxOpen("foreign", first.contextName, ""); out.Outcome != msg.OutcomeForbidden {
		t.Fatal(out)
	}
}
