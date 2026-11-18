package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	messageswire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/chatlifetime"
)

type chat3CompleteFixture struct {
	starts                []wire.RequestV4
	cancels               int
	pages                 []wire.ChatPage
	admission             wire.ChatAdmission
	startError, waitError error
	epoch                 string
	observe               func(context.Context, string, int64, int64) (wire.ChatPage, error)
	cancel                func(context.Context, string)
	started               func()
	startDeadline         time.Time
}

func (f *chat3CompleteFixture) GetHistoryWindow(context.Context) (wire.ChatHistoryRead, error) {
	return wire.ChatHistoryRead{Outcome: wire.ChatHistoryOutcomeAvailable, Window: &acceptance.HistoryWindow{LogicalOwner: "owner", HistoryEpoch: f.epoch, MinimumRetentionMs: 60000}}, nil
}
func (f *chat3CompleteFixture) StartV4(ctx context.Context, request wire.RequestV4) (wire.ChatAdmission, error) {
	f.starts = append(f.starts, request)
	f.startDeadline, _ = ctx.Deadline()
	if f.started != nil {
		f.started()
	}
	return f.admission, f.startError
}
func (f *chat3CompleteFixture) Observe(ctx context.Context, id string, cursor, _events, _bytes, waitMS int64) (wire.ChatPage, error) {
	if f.observe != nil {
		return f.observe(ctx, id, cursor, waitMS)
	}
	if len(f.pages) == 0 {
		return wire.ChatPage{}, f.waitError
	}
	page := f.pages[0]
	f.pages = f.pages[1:]
	return page, nil
}
func (f *chat3CompleteFixture) Cancel(ctx context.Context, id string) (wire.ChatCancellation, error) {
	f.cancels++
	if f.cancel != nil {
		f.cancel(ctx, id)
	}
	return wire.ChatCancellation{Outcome: wire.CancelOutcomeCancelled}, nil
}

func chat3CompletionOwner(t *testing.T) *OA {
	t.Helper()
	return &OA{stateDir: t.TempDir(), state: casapi.BoundedFileStore{MaxBytes: maxHandleRecordBytes}}
}
func chat3CompletionInput() CompleteInput {
	return CompleteInput{IncludeReasoning: true, RequestKey: "caller-persisted", Model: "model", Prompt: "prompt", Hosting: "local"}
}
func chat3CompletionPage(cursor int64) wire.ChatPage {
	finish := wire.FinishReasonOther
	return wire.ChatPage{Outcome: wire.PageOutcomePage, Next: cursor + 3, AtEnd: true, Events: []wire.ChatEvent{
		{Sequence: cursor, Kind: wire.ChatEventKindPart, Part: &wire.ChatPart{Block: 0, Kind: wire.ChatPartKindReasoning, Text: "private display reasoning"}},
		{Sequence: cursor + 1, Kind: wire.ChatEventKindPart, Part: &wire.ChatPart{Block: 1, Kind: wire.ChatPartKindText, Text: "answer"}},
		{Sequence: cursor + 2, Kind: wire.ChatEventKindEnd, End: &wire.ChatResult{Outcome: wire.ChatResultOutcomeCompleted, FinishReason: &finish}},
	}}
}

func TestChat3CompleteSeparatesReasoningAndPersistsIdentityBeforeStart(t *testing.T) {
	o := chat3CompletionOwner(t)
	f := &chat3CompleteFixture{epoch: "first", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeAccepted, Request: "operation"}, pages: []wire.ChatPage{chat3CompletionPage(0)}}
	out, err := o.completeWithChat3(context.Background(), f, chat3CompletionInput())
	if err != nil || out.Text != "answer" || len(out.Reasoning) != 1 || out.Reasoning[0].Text != "private display reasoning" || out.Cursor != 3 {
		t.Fatalf("completion %+v %v", out, err)
	}
	if len(f.starts) != 1 || f.starts[0].Identity.Key != "caller-persisted" || f.starts[0].Identity.HistoryEpoch != "first" {
		t.Fatalf("identity %+v", f.starts)
	}
	f.pages = []wire.ChatPage{chat3CompletionPage(0)}
	f.epoch = "changed"
	if _, err := o.completeWithChat3(context.Background(), f, chat3CompletionInput()); err != nil || len(f.starts) != 1 {
		t.Fatalf("accepted duplicate started again: %v starts %d", err, len(f.starts))
	}
	changed := chat3CompletionInput()
	changed.Prompt = "another"
	if _, err := o.completeWithChat3(context.Background(), f, changed); err == nil {
		t.Fatal("key reused for changed body")
	}
}

// A Start from a call without a deadline carries the call's follow time and
// start room: the runtime waits that long for a host that is still starting,
// in place of the default call budget a frame without timeout_ms reads as.
func TestChat3CompleteStartCarriesTheCallsStartRoom(t *testing.T) {
	o := chat3CompletionOwner(t)
	f := &chat3CompleteFixture{epoch: "first", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeUnavailable, Reason: "activating:host"}}
	before := time.Now()
	if _, err := o.completeWithChat3(context.Background(), f, chat3CompletionInput()); err != nil || len(f.starts) != 1 {
		t.Fatalf("start %v %d", err, len(f.starts))
	}
	if f.startDeadline.IsZero() || f.startDeadline.Before(before.Add(defaultCallWait+callStartRoom)) {
		t.Fatalf("start deadline %v, want at least the follow time and start room after %v", f.startDeadline, before)
	}
}

func TestChat3CompleteLostStartDoesNotAcquireNewEpochOrSubmitAgain(t *testing.T) {
	o := chat3CompletionOwner(t)
	f := &chat3CompleteFixture{epoch: "first", startError: errors.New("reply lost")}
	first, err := o.completeWithChat3(context.Background(), f, chat3CompletionInput())
	if err != nil || first.Outcome != "unknown" {
		t.Fatalf("first %+v %v", first, err)
	}
	f.epoch = "after-restart"
	f.startError = nil
	second, err := o.completeWithChat3(context.Background(), f, chat3CompletionInput())
	if err != nil || second.Outcome != "unknown" || len(f.starts) != 1 {
		t.Fatalf("uncertain retry %+v %v starts %d", second, err, len(f.starts))
	}
}

func TestChat3CompleteResumeDeadlineAndGapNeverStartOrCancel(t *testing.T) {
	for _, gap := range []bool{false, true} {
		t.Run(map[bool]string{false: "deadline", true: "gap"}[gap], func(t *testing.T) {
			o := chat3CompletionOwner(t)
			f := &chat3CompleteFixture{}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if gap {
				f.pages = []wire.ChatPage{{Outcome: wire.PageOutcomeGap, Next: 4}}
			} else {
				f.observe = func(context.Context, string, int64, int64) (wire.ChatPage, error) {
					cancel()
					return wire.ChatPage{}, context.DeadlineExceeded
				}
			}
			cursor := int64(3)
			out, err := o.completeWithChat3(ctx, f, CompleteInput{IncludeReasoning: true, OperationID: "existing", Cursor: &cursor})
			if !gap && (err != nil || out.Outcome != "pending" || out.OperationID != "existing" || out.Cursor != 3) {
				t.Fatalf("deadline %+v %v", out, err)
			}
			if gap && err == nil {
				t.Fatal("gap was presented as complete")
			}
			if len(f.starts) != 0 || f.cancels != 0 {
				t.Fatal("resume started or cancelled work")
			}
		})
	}
}

type chat3ToolFixture struct {
	*fixtureBackend
	calls int
}

func (f *chat3ToolFixture) Complete(context.Context, CompleteInput) (CompleteOutput, error) {
	f.calls++
	return CompleteOutput{State: "ended", Outcome: "completed", Text: "answer", Reasoning: []CompleteReasoning{{Block: 0, Kind: "reasoning", Text: "structured-only"}}}, nil
}

func TestChat3MCPReasoningIsOptInStructuredContentOnly(t *testing.T) {
	b := &chat3ToolFixture{fixtureBackend: &fixtureBackend{principal: "a", ledger: &fixtureLedger{owner: map[string]string{}, state: map[string]string{}}}}
	_, session := connected(t, b, "chat3-test", "2025-11-25")
	for _, enabled := range []bool{false, true} {
		args := map[string]any{"model": "model", "prompt": "prompt", "hosting": "local"}
		if enabled {
			args["include_reasoning"] = true
			args["request_key"] = "key"
		}
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolComplete, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("MCP %+v %v", result, err)
		}
		content, _ := json.Marshal(result.Content)
		structured, _ := json.Marshal(result.StructuredContent)
		if strings.Contains(string(content), "structured-only") {
			t.Fatal("reasoning leaked into answer content")
		}
		if strings.Contains(string(structured), "structured-only") != enabled {
			t.Fatalf("reasoning opt-in %v: %s", enabled, structured)
		}
	}
	before := b.calls
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolComplete, Arguments: map[string]any{"model": "m", "prompt": "p", "hosting": "local", "include_reasoning": true}})
	if err == nil && !result.IsError {
		t.Fatal("reasoning Start without persisted key reached backend")
	}
	if b.calls != before {
		t.Fatal("invalid identity dispatched backend")
	}
}

type chatContextBackend struct {
	*fixtureBackend
	context string
}

func (b chatContextBackend) MessagesContext() string { return b.context }
func (chatContextBackend) MessagesInboxOpen(context.Context, MessagesOpenInput) (messageswire.InboxChange, error) {
	return messageswire.InboxChange{}, nil
}
func (chatContextBackend) MessagesInboxesList(context.Context, MessagesListInput) (messageswire.InboxPage, error) {
	return messageswire.InboxPage{}, nil
}
func (chatContextBackend) MessagesSend(context.Context, MessagesSendInput) (messageswire.SendResult, error) {
	return messageswire.SendResult{}, nil
}
func (chatContextBackend) MessagesWait(context.Context, MessagesWaitInput) (messageswire.Page, error) {
	return messageswire.Page{}, nil
}

// A local call that names no conversation runs under this connection's own
// chat; an explicit label, a resume, a hosted call and a reasoning call keep
// what they sent.
func TestCompleteDefaultsConversationToTheConnectionChat(t *testing.T) {
	chat := chatContextBackend{context: "chat-3f2a"}
	local := CompleteInput{Model: "m", Prompt: "p", Hosting: "local"}
	if got := withChatConversation(t.Context(), chat, local); got.Conversation != "chat-3f2a" {
		t.Fatalf("default label %q", got.Conversation)
	}
	cursor := int64(0)
	for _, in := range []CompleteInput{
		{Model: "m", Prompt: "p", Hosting: "local", Conversation: "mine"},
		{OperationID: "op", Cursor: &cursor},
		{Model: "m", Prompt: "p", Hosting: "hosted", Credential: "openrouter"},
		{Model: "m", Prompt: "p", Hosting: "local", IncludeReasoning: true, RequestKey: "k"},
	} {
		if got := withChatConversation(t.Context(), chat, in); got.Conversation != in.Conversation {
			t.Fatalf("%+v became %q", in, got.Conversation)
		}
	}
	if got := withChatConversation(t.Context(), &fixtureBackend{}, local); got.Conversation != "" {
		t.Fatalf("a connection without a chat labelled %q", got.Conversation)
	}
	for _, label := range []string{"", strings.Repeat("a", 129), "line\nbreak", "\x85"} {
		if validConversation(label) {
			t.Fatalf("label %q admitted", label)
		}
	}
}

// The labelled call is one chat@3 Start carrying the label, a fresh request
// key and the local-only route; its resume continues on chat@3.
func TestCompleteLabelledStartsChat3WithItsConversation(t *testing.T) {
	o := chat3CompletionOwner(t)
	f := &chat3CompleteFixture{epoch: "epoch", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeAccepted, Request: "operation", Model: "qwen"}, pages: []wire.ChatPage{chat3CompletionPage(0)}}
	in := CompleteInput{Model: "m", Prompt: "p", Hosting: "local", MaxOutput: 16, Conversation: "chat-3f2a"}
	out, err := o.completeWithChat3(t.Context(), f, in)
	if err != nil || out.OperationID != "c3.operation" || out.Text != "answer" || out.Model != "qwen" || out.State != "ended" {
		t.Fatalf("labelled completion %+v err=%v", out, err)
	}
	f.pages = []wire.ChatPage{chat3CompletionPage(0)}
	if _, err := o.completeWithChat3(t.Context(), f, in); err != nil {
		t.Fatal(err)
	}
	first, second := f.starts[0], f.starts[1]
	if first.Conversation != "chat-3f2a" || first.Identity.HistoryEpoch != "epoch" || !strings.HasPrefix(first.Identity.Key, "complete-") ||
		first.Identity.Key == second.Identity.Key || len(first.Content.Guarantees) != 1 || first.Content.Guarantees[0] != wire.ChatGuaranteeLocalOnly ||
		first.Content.Options == nil || first.Content.Options.MaxOutput != 16 {
		t.Fatalf("starts %+v / %+v", first, second)
	}
	f.admission = wire.ChatAdmission{Outcome: wire.ChatStartOutcomeNoHost, Reason: "router:unparseable"}
	refused, err := o.completeWithChat3(t.Context(), f, in)
	if err != nil || refused.Outcome != "no_host" || refused.Message == "" {
		t.Fatalf("refusal %+v %v", refused, err)
	}
	// The first page answers the probe; Observe reads without consuming.
	f.pages = []wire.ChatPage{chat3CompletionPage(3), chat3CompletionPage(3)}
	resumed, ok, err := resumeChat3With(t.Context(), f, "operation", 3)
	if !ok || err != nil || resumed.Cursor != 6 {
		t.Fatalf("resume %+v ok=%v err=%v", resumed, ok, err)
	}
	f.pages = []wire.ChatPage{{Outcome: wire.PageOutcomeUnknown}}
	if _, ok, _ := resumeChat3With(t.Context(), f, "chat2-operation", 0); ok {
		t.Fatal("a chat@2 operation resumed on chat@3")
	}
}

func TestChat3CompleteRetriesOnlyTheSamePreacceptRequest(t *testing.T) {
	o := chat3CompletionOwner(t)
	f := &chat3CompleteFixture{epoch: "epoch", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeNotPermitted}}
	ctx := context.WithValue(t.Context(), completionCallKey{}, &completionCall{})
	in := CompleteInput{Model: "m", Prompt: "p", Hosting: "local"}
	if out, err := o.completeWithChat3(ctx, f, in); err != nil || out.Outcome != "not_permitted" {
		t.Fatalf("preaccept %+v %v", out, err)
	}
	f.epoch = "unrelated-epoch"
	f.admission = wire.ChatAdmission{Outcome: wire.ChatStartOutcomeAccepted, Request: "operation"}
	f.pages = []wire.ChatPage{chat3CompletionPage(0)}
	if out, err := o.completeWithChat3(ctx, f, in); err != nil || out.Text != "answer" {
		t.Fatalf("retry %+v %v", out, err)
	}
	if len(f.starts) != 2 || !reflect.DeepEqual(f.starts[0], f.starts[1]) || f.cancels != 0 {
		t.Fatalf("starts %+v cancels %d", f.starts, f.cancels)
	}
}

func TestChat3CompleteNamesRevokedCredential(t *testing.T) {
	for _, mode := range []string{"durable-start", "ephemeral-start", "terminal"} {
		t.Run(mode, func(t *testing.T) {
			o := chat3CompletionOwner(t)
			f := &chat3CompleteFixture{epoch: "epoch", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeNotPermitted, Reason: revokedTestReason}}
			want := "not_permitted"
			if mode == "terminal" {
				f.admission = wire.ChatAdmission{Outcome: wire.ChatStartOutcomeAccepted, Request: "operation"}
				f.pages = []wire.ChatPage{{Outcome: wire.PageOutcomePage, AtEnd: true, Next: 1, Events: []wire.ChatEvent{{
					Sequence: 0, Kind: wire.ChatEventKindEnd, End: &wire.ChatResult{Outcome: wire.ChatResultOutcomeFailed, Cause: revokedTestReason},
				}}}}
				want = "failed"
			}
			var got CompleteOutput
			var err error
			if mode == "ephemeral-start" {
				got, err = o.completeEphemeralChat3(t.Context(), f, "model", "conversation", wire.ChatContentV4{})
			} else {
				got, err = o.completeWithChat3(t.Context(), f, chat3CompletionInput())
			}
			if err != nil || got.State != "ended" || got.Outcome != want || got.Reason != revokedTestReason || got.Message != revokedTestMessage {
				t.Fatalf("completion %+v: %v", got, err)
			}
			if len(f.starts) != 1 || f.cancels != 0 {
				t.Fatalf("started %d, cancelled %d", len(f.starts), f.cancels)
			}
		})
	}
}

type ffMCPBackend struct {
	*fixtureBackend
	owner     *OA
	bound     *chat3CompleteFixture
	questions int
}

func (b *ffMCPBackend) Complete(ctx context.Context, in CompleteInput) (CompleteOutput, error) {
	if _, ok := ctx.Deadline(); ok {
		return CompleteOutput{}, errors.New("test: gateway manufactured a deadline for chat")
	}
	return b.owner.completeWithChat3(ctx, b.bound, in)
}

func (b *ffMCPBackend) AwaitPermissionQuestions(context.Context, []string) (string, error) {
	b.questions++
	return "allowed", nil
}

const ffMCPFixtureBudget = 5 * time.Second

func connectedFFMCP(t *testing.T, f *chat3CompleteFixture, owner *OA, opts *mcp.ClientOptions) (*mcp.ClientSession, *ffMCPBackend, func()) {
	t.Helper()
	backend := &ffMCPBackend{fixtureBackend: &fixtureBackend{principal: "a", ledger: &fixtureLedger{owner: map[string]string{}, state: map[string]string{}}}, owner: owner, bound: f}
	left, right := mcp.NewInMemoryTransports()
	joined := make(chan struct{})
	// The server may still be writing, such as a cancelled call's answer,
	// when the client closes; that write then meets a closed pipe.
	var clientClosed atomic.Bool
	go func() {
		defer close(joined)
		err := chatlifetime.Run(t.Context(), func(ctx context.Context) error {
			return NewServer(backend).Run(ctx, left)
		})
		if err != nil && t.Context().Err() == nil && !(clientClosed.Load() && errors.Is(err, io.ErrClosedPipe)) {
			t.Error(err)
		}
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "ff-chat-fixture", Version: "1"}, opts)
	cs, err := client.Connect(t.Context(), right, nil)
	if err != nil {
		t.Fatal(err)
	}
	closeSession := func() {
		clientClosed.Store(true)
		_ = cs.Close()
		select {
		case <-joined:
		case <-time.After(ffMCPFixtureBudget):
			t.Error("MCP connection did not join")
		}
	}
	t.Cleanup(closeSession)
	return cs, backend, closeSession
}

func ffChatAdmission() wire.ChatAdmission {
	return wire.ChatAdmission{Outcome: wire.ChatStartOutcomeAccepted, Request: "accepted-operation", Model: "qwen"}
}

func ffChatProgress(cursor int64, phase wire.ChatProgressPhase) wire.ChatPage {
	return wire.ChatPage{Outcome: wire.PageOutcomePage, Next: cursor + 1, Events: []wire.ChatEvent{{
		Kind: wire.ChatEventKindProgress, Sequence: cursor, Progress: &wire.ChatProgress{Phase: phase},
	}}}
}

func TestChat3MCPFollowsEachStateOfOneAcceptedOperation(t *testing.T) {
	progress := make(chan string, 8)
	f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission(), pages: []wire.ChatPage{
		ffChatProgress(0, wire.ChatProgressPhaseActivating),
		{Outcome: wire.PageOutcomePage, Next: 1},
		ffChatProgress(1, wire.ChatProgressPhaseAuthorizing),
		chat3CompletionPage(2),
	}}
	cs, _, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			progress <- req.Params.Message
		},
	})
	params := &mcp.CallToolParams{Name: ToolComplete, Arguments: CompleteInput{Model: "m", Prompt: "p", Hosting: "local"}}
	params.SetProgressToken("ff-chat")
	result, err := cs.CallTool(t.Context(), params)
	if err != nil || result.IsError {
		t.Fatalf("completion %+v %v", result, err)
	}
	for _, want := range []string{"Starting the model", "Checking permissions"} {
		select {
		case got := <-progress:
			if !strings.HasPrefix(got, want) {
				t.Fatalf("progress %q, want %q", got, want)
			}
		case <-time.After(ffMCPFixtureBudget):
			t.Fatalf("missing progress %q", want)
		}
	}
	closeSession()
	if len(progress) != 0 || len(f.starts) != 1 || f.cancels != 0 {
		t.Fatalf("extra progress=%d starts=%d cancels=%d", len(progress), len(f.starts), f.cancels)
	}
}

func TestChat3MCPAcceptedRefusalDoesNotReenterPermissionRetry(t *testing.T) {
	question := "pending-question"
	end := wire.ChatResult{Outcome: wire.ChatResultOutcomeFailed, Cause: "rights:not_granted",
		Refusal: &rights.RefusalDetail{Source: rights.RefusalSourceRights, Decision: rights.RefusalDecisionNotGranted,
			Ask: rights.RefusalAskAvailable, Question: question}}
	f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission(), pages: []wire.ChatPage{
		ffChatProgress(0, wire.ChatProgressPhaseAuthorizing),
		{Outcome: wire.PageOutcomePage, Next: 2, AtEnd: true, Events: []wire.ChatEvent{{Kind: wire.ChatEventKindEnd, Sequence: 1, End: &end}}},
	}}
	cs, backend, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), nil)
	result, out := call[CompleteOutput](t, cs, ToolComplete, CompleteInput{Model: "m", Prompt: "p", Hosting: "local"})
	closeSession()
	if !result.IsError || out.Outcome != "failed" || out.OperationID != "c3.accepted-operation" || !reflect.DeepEqual(out.QuestionIDs, []string{question}) ||
		backend.questions != 0 || len(f.starts) != 1 || f.cancels != 0 {
		t.Fatalf("out %+v new questions=%d starts=%d cancels=%d", out, backend.questions, len(f.starts), f.cancels)
	}
}

func TestChat3MCPPreacceptQuestionTextRequiresTypedRefusal(t *testing.T) {
	question := "q1"
	for _, tc := range []struct {
		name    string
		refusal *rights.RefusalDetail
	}{
		{name: "missing typed refusal"},
		{name: "different typed decision", refusal: &rights.RefusalDetail{Source: rights.RefusalSourceRights,
			Decision: rights.RefusalDecisionDenied, Ask: rights.RefusalAskNone, Question: question}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &chat3CompleteFixture{epoch: "epoch", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeNotPermitted,
				Reason: "rights:not_granted rights:question_pending:" + question, Refusal: tc.refusal}}
			cs, backend, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), nil)
			_, out := call[CompleteOutput](t, cs, ToolComplete, CompleteInput{Model: "m", Prompt: "p", Hosting: "local"})
			closeSession()
			if out.Outcome != "not_permitted" || backend.questions != 0 || len(f.starts) != 1 || f.cancels != 0 {
				t.Fatalf("out %+v questions=%d starts=%d cancels=%d", out, backend.questions, len(f.starts), f.cancels)
			}
		})
	}
}

func TestChat3MCPDefaultFollowContinuesAfterObserveDeadline(t *testing.T) {
	const warmup = 21 * time.Second
	synctest.Test(t, func(t *testing.T) {
		f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission()}
		calls := 0
		f.observe = func(_ context.Context, id string, cursor, waitMS int64) (wire.ChatPage, error) {
			calls++
			if id != "accepted-operation" || cursor != 0 || waitMS != 25000 {
				t.Errorf("observe id=%q cursor=%d wait=%d", id, cursor, waitMS)
			}
			if calls == 1 {
				time.Sleep(warmup)
				return wire.ChatPage{}, context.DeadlineExceeded
			}
			return chat3CompletionPage(cursor), nil
		}
		cs, _, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), nil)
		_, out := call[CompleteOutput](t, cs, ToolComplete, CompleteInput{Model: "m", Prompt: "p", Hosting: "local"})
		closeSession()
		if out.Outcome != "completed" || out.Text != "answer" || calls != 2 || len(f.starts) != 1 || f.cancels != 0 {
			t.Fatalf("out %+v observes=%d starts=%d cancels=%d", out, calls, len(f.starts), f.cancels)
		}
	})
}

func TestChat3MCPObservationLossKeepsWorkingHandle(t *testing.T) {
	f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission()}
	observed := false
	f.observe = func(_ context.Context, id string, cursor, _ int64) (wire.ChatPage, error) {
		if id != "accepted-operation" || cursor != 0 {
			t.Errorf("observe id=%q cursor=%d", id, cursor)
		}
		if !observed {
			observed = true
			return wire.ChatPage{}, errors.New("test: observation transport lost")
		}
		return chat3CompletionPage(cursor), nil
	}
	cs, _, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), nil)
	_, held := call[CompleteOutput](t, cs, ToolComplete, CompleteInput{Model: "m", Prompt: "p", Hosting: "local"})
	if held.State != "working" || held.OperationID != "c3.accepted-operation" || held.Cursor != 0 {
		t.Fatalf("lost observation %+v", held)
	}
	_, done := call[CompleteOutput](t, cs, ToolComplete, CompleteInput{OperationID: held.OperationID, Cursor: &held.Cursor})
	closeSession()
	if done.Outcome != "completed" || done.Text != "answer" || len(f.starts) != 1 || f.cancels != 0 {
		t.Fatalf("resumed %+v starts=%d cancels=%d", done, len(f.starts), f.cancels)
	}
}

func TestChat3MCPRequestCancellationCancelsOnlyItsAcceptedHandle(t *testing.T) {
	entered, cancelled := make(chan struct{}), make(chan string, 1)
	f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission()}
	f.observe = func(ctx context.Context, id string, _, _ int64) (wire.ChatPage, error) {
		close(entered)
		<-ctx.Done()
		return wire.ChatPage{}, ctx.Err()
	}
	f.cancel = func(ctx context.Context, id string) {
		if ctx.Err() != nil {
			t.Error("Cancel inherited the expired observation")
		}
		cancelled <- id
	}
	cs, _, closeSession := connectedFFMCP(t, f, chat3CompletionOwner(t), nil)
	caller, stop := context.WithCancel(t.Context())
	defer stop()
	result := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(caller, &mcp.CallToolParams{Name: ToolComplete, Arguments: CompleteInput{Model: "m", Prompt: "p", Hosting: "local"}})
		result <- err
	}()
	select {
	case <-entered:
	case <-time.After(ffMCPFixtureBudget):
		t.Fatal("Observe never began")
	}
	stop()
	select {
	case id := <-cancelled:
		if id != "accepted-operation" {
			t.Fatalf("canceled %q", id)
		}
	case <-time.After(ffMCPFixtureBudget):
		t.Fatal("caller cancellation did not reach the accepted operation")
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("call cancellation: %v", err)
	}
	closeSession()
	if len(f.starts) != 1 || f.cancels != 1 {
		t.Fatalf("starts=%d cancels=%d", len(f.starts), f.cancels)
	}
}

func TestChat3MCPSessionCloseJoinsCancellationOfWorkingHandles(t *testing.T) {
	const userObservation = 10 * time.Millisecond
	for _, loseReceipt := range []bool{false, true} {
		name := map[bool]string{false: "observation budget", true: "receipt save conflict"}[loseReceipt]
		t.Run(name, func(t *testing.T) {
			owner := chat3CompletionOwner(t)
			cancelled := make(chan string, 1)
			f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission()}
			f.cancel = func(_ context.Context, id string) { cancelled <- id }
			f.observe = func(_ context.Context, _ string, cursor, waitMS int64) (wire.ChatPage, error) {
				time.Sleep(time.Duration(waitMS) * time.Millisecond)
				return wire.ChatPage{Outcome: wire.PageOutcomePage, Next: cursor}, nil
			}
			in := CompleteInput{Model: "m", Prompt: "p", Hosting: "local", WaitMS: userObservation.Milliseconds()}
			if loseReceipt {
				in.IncludeReasoning, in.RequestKey = true, "request"
				f.started = func() {
					paths, err := filepath.Glob(filepath.Join(owner.stateDir, "chat3-request-*.json"))
					if err != nil || len(paths) != 1 {
						t.Errorf("fixture receipt %v %v", paths, err)
						return
					}
					if err := os.WriteFile(paths[0], []byte("{}"), 0o600); err != nil {
						t.Error(err)
					}
				}
			}
			cs, _, closeSession := connectedFFMCP(t, f, owner, nil)
			_, out := call[CompleteOutput](t, cs, ToolComplete, in)
			if out.State != "working" || out.OperationID == "" || len(cancelled) != 0 {
				t.Fatalf("working handle lost: %+v cancels=%d", out, len(cancelled))
			}
			closeSession()
			select {
			case id := <-cancelled:
				if id != "accepted-operation" || f.cancels != 1 || len(f.starts) != 1 {
					t.Fatalf("cancel %q starts=%d cancels=%d", id, len(f.starts), f.cancels)
				}
			default:
				t.Fatal("session returned before cancelling the accepted operation")
			}
		})
	}
}

func TestChat3MCPFullCustodyWaitsForAnExplicitFollow(t *testing.T) {
	o := chat3CompletionOwner(t)
	in := CompleteInput{Model: "m", Prompt: "p", Hosting: "local"}
	err := chatlifetime.Run(t.Context(), func(session context.Context) error {
		working := withCallWait(session, 0)
		first := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission(), pages: []wire.ChatPage{chat3CompletionPage(0)}}
		if out, err := o.completeWithChat3(working, first, in); err != nil || out.State != "working" {
			t.Fatalf("initial handle %+v %v", out, err)
		}
		for i := 1; i < 8; i++ {
			f := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission()}
			f.admission.Request = fmt.Sprintf("operation-%d", i)
			if out, err := o.completeWithChat3(working, f, in); err != nil || out.State != "working" {
				t.Fatalf("handle %d: %+v %v", i, out, err)
			}
		}
		ninth := &chat3CompleteFixture{epoch: "epoch", admission: ffChatAdmission()}
		ninth.admission.Request = "next-operation"
		if out, err := o.completeWithChat3(working, ninth, in); err != nil || out.Outcome != "exhausted" || len(ninth.starts) != 0 || len(first.pages) != 1 {
			t.Fatalf("full custody %+v %v starts=%d prior pages=%d", out, err, len(ninth.starts), len(first.pages))
		}
		cursor := int64(0)
		if out, err := o.completeChat3(session, CompleteInput{OperationID: "c3.accepted-operation", Cursor: &cursor}); err != nil || out.Text != "answer" {
			t.Fatalf("explicit follow %+v %v", out, err)
		}
		if out, err := o.completeWithChat3(working, ninth, in); err != nil || out.State != "working" || len(ninth.starts) != 1 {
			t.Fatalf("vacant custody %+v %v starts=%d", out, err, len(ninth.starts))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// MCPG-B1: text inference takes at most 65,536 input bytes and 4,096 output
// tokens, and max_output defaults to 1,024.
func TestChat3CompleteBoundsInputAndOutput(t *testing.T) {
	o := chat3CompletionOwner(t)
	f := &chat3CompleteFixture{epoch: "epoch", admission: wire.ChatAdmission{Outcome: wire.ChatStartOutcomeAccepted, Request: "operation", Model: "qwen"}, pages: []wire.ChatPage{chat3CompletionPage(0)}}
	for name, in := range map[string]CompleteInput{
		"prompt":     {Model: "m", Prompt: strings.Repeat("p", 65537), Hosting: "local"},
		"max_output": {Model: "m", Prompt: "p", Hosting: "local", MaxOutput: 4097},
	} {
		if _, err := o.completeWithChat3(t.Context(), f, in); err == nil {
			t.Fatalf("%s past its bound was accepted", name)
		}
	}
	if len(f.starts) != 0 {
		t.Fatalf("a refused input started a chat: %+v", f.starts)
	}
	if _, err := o.completeWithChat3(t.Context(), f, CompleteInput{Model: "m", Prompt: strings.Repeat("p", 65536), Hosting: "local", MaxOutput: 4096}); err != nil {
		t.Fatal(err)
	}
	f.pages = []wire.ChatPage{chat3CompletionPage(0)}
	if _, err := o.completeWithChat3(t.Context(), f, CompleteInput{Model: "m", Prompt: "p", Hosting: "local"}); err != nil {
		t.Fatal(err)
	}
	if len(f.starts) != 2 || f.starts[0].Content.Options.MaxOutput != 4096 || f.starts[1].Content.Options.MaxOutput != 1024 {
		t.Fatalf("starts %+v", f.starts)
	}
}
