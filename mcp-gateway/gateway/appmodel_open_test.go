package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// startingApp is an application whose open answers starting and whose
// startup context reads each phase of phases in turn, the last one for good.
type startingApp struct {
	*appModelFixture
	mu     sync.Mutex
	phases []string
	cause  string
	reads  int
	opens  int
	listed string
	// step is the next phase's index and phase the current one; changes
	// counts app_changes calls and waits their wait_ms.
	step         int
	phase        string
	changes      int
	waits        []int64
	notPermitted bool
	// revokeAfterRead withdraws the read permit once a read answered.
	revokeAfterRead bool
}

func (b *startingApp) ApplicationsOpen(_ context.Context, _ applications.OpenRequest) (applications.OpenResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opens++
	return applications.OpenResult{Result: applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Instance: "live", Title: "ComfyUI",
		Reason: "activation:refused: starting:launching: ComfyUI's server is launching"}}, nil
}

func (b *startingApp) ApplicationsDescribe(_ context.Context, query appmodel.ApplicationsQuery) (applications.DescribeResult, error) {
	if query.Application != "" {
		return applications.DescribeResult{Outcome: applications.OutcomeForbidden, Reason: "only quiet discovery"}, nil
	}
	instance := "live"
	if b.listed != "" {
		instance = b.listed
	}
	ref := appmodel.ContextRef{Instance: instance, Context: "startup", Epoch: "e1"}
	return applications.DescribeResult{Outcome: applications.OutcomePage, Answer: &appmodel.ApplicationListing{Outcome: appmodel.ReadingOutcomePage,
		Applications: []appmodel.ListedApplication{{Application: "comfyui", Title: "ComfyUI", Instances: []appmodel.ListedInstance{
			{Instance: instance, Interface: "abstraction.facade/appmodel@1", Contexts: []appmodel.ContextEntry{{Context: ref, Title: "Backend startup", Revision: "1"}}}}}}}}, nil
}

// ApplicationsCall answers the startup context's reads and waits. Each read
// or answered wait moves to the next phase; once the last phase is reached a
// wait stays quiet for its wait_ms. notPermitted answers every call
// not_permitted, as the gateway does once the read permit is withdrawn.
func (b *startingApp) ApplicationsCall(ctx context.Context, call appmodel.GatewayCall) (applications.CallResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if call.RequireReadPermit == nil || !*call.RequireReadPermit {
		return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "only quiet reads"}, nil
	}
	next := func() string {
		phase := b.phases[min(b.step, len(b.phases)-1)]
		b.step++
		return phase
	}
	switch call.Tool {
	case "app_read":
		request, err := appmodel.DecodeReadRequest([]byte(call.Arguments))
		if err != nil || request.Context.Context != "startup" || request.Context.Epoch != "e1" {
			return applications.CallResult{Outcome: applications.OutcomeInvalid, Reason: "read"}, nil
		}
		b.reads++
		if b.notPermitted {
			return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Snapshot: &appmodel.ContextSnapshot{
				Outcome: appmodel.ReadingOutcomeNotPermitted, Context: request.Context, Entities: []appmodel.Entity{}, Collections: []appmodel.Collection{},
				Selections: []appmodel.Selection{}, Reason: "rights:not_granted"}}}, nil
		}
		b.phase = next()
		b.notPermitted = b.revokeAfterRead
		properties, _ := json.Marshal(map[string]any{"phase": b.phase, "integration_ready": false, "graph_status": "waiting", "cause": b.cause})
		return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Snapshot: &appmodel.ContextSnapshot{
			Outcome: appmodel.ReadingOutcomePage, Context: request.Context, Revision: "r" + strconv.Itoa(b.step),
			Entities:    []appmodel.Entity{{ID: "backend", Kind: "backend", Label: "ComfyUI backend startup", Properties: string(properties)}},
			Collections: []appmodel.Collection{}, Selections: []appmodel.Selection{}}}}, nil
	case "app_changes":
		request, err := appmodel.DecodeChangesRequest([]byte(call.Arguments))
		if err != nil || request.Context.Context != "startup" || request.Context.Epoch != "e1" || request.WaitMs < 0 || request.WaitMs > 30000 {
			return applications.CallResult{Outcome: applications.OutcomeInvalid, Reason: "changes"}, nil
		}
		b.changes++
		b.waits = append(b.waits, request.WaitMs)
		if b.notPermitted {
			return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Changes: &appmodel.ChangeBatch{
				Outcome: appmodel.ReadingOutcomeNotPermitted, Context: request.Context, Changes: []appmodel.Change{}, Reason: "rights:not_granted"}}}, nil
		}
		if request.AfterRevision != "r"+strconv.Itoa(b.step) {
			return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Changes: &appmodel.ChangeBatch{
				Outcome: appmodel.ReadingOutcomeGap, Context: request.Context, Changes: []appmodel.Change{}, Revision: "r" + strconv.Itoa(b.step), Reason: "after_revision"}}}, nil
		}
		if b.step >= len(b.phases) {
			b.mu.Unlock()
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(request.WaitMs) * time.Millisecond):
			}
			b.mu.Lock()
			return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Changes: &appmodel.ChangeBatch{
				Outcome: appmodel.ReadingOutcomePage, Context: request.Context, Changes: []appmodel.Change{}, Revision: request.AfterRevision}}}, nil
		}
		base := "r" + strconv.Itoa(b.step)
		b.phase = next()
		patch, _ := json.Marshal([]map[string]any{{"op": "replace", "path": "/entities/backend/properties/phase", "value": b.phase}})
		revision := "r" + strconv.Itoa(b.step)
		return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Changes: &appmodel.ChangeBatch{
			Outcome: appmodel.ReadingOutcomePage, Context: request.Context, Revision: revision,
			Changes: []appmodel.Change{{BaseRevision: base, Revision: revision, Patch: string(patch)}}}}}, nil
	}
	return applications.CallResult{Outcome: applications.OutcomeForbidden, Reason: "only reads"}, nil
}

func openCall(t *testing.T, session *mcp.ClientSession, args string) (map[string]any, string) {
	t.Helper()
	out, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: ToolApplicationsOpen, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	record, _ := out.StructuredContent.(map[string]any)
	if record == nil {
		t.Fatalf("open answer: %+v", out)
	}
	record["is_error"] = out.IsError
	return record, out.Content[len(out.Content)-1].(*mcp.TextContent).Text
}

type openDefaultsApp struct {
	*appModelFixture
	calls []applications.ActivateRequest
}

func (b *openDefaultsApp) ApplicationsOpen(ctx context.Context, open applications.OpenRequest) (applications.OpenResult, error) {
	request := open.Request
	b.calls = append(b.calls, request)
	if request.DefaultVerb != nil && *request.DefaultVerb {
		if request.Application != "fixture" {
			return applications.OpenResult{Result: applications.ActivationResult{Outcome: applications.ActivationOutcomeInvalid, Reason: "missing_verb"}}, nil
		}
		open.Request.Verb = "open"
	}
	return b.appModelFixture.ApplicationsOpen(ctx, open)
}

func TestOpenSendsDefaultSelectionToNativeActivation(t *testing.T) {
	b := &openDefaultsApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	if got, _ := openCall(t, session, `{"application":"fixture"}`); got["status"] != "opened" {
		t.Fatalf("both fields omitted: %+v", got)
	}
	if got, _ := openCall(t, session, `{"application":"fixture","payload":{"option":true}}`); got["status"] != "opened" {
		t.Fatalf("verb omitted: %+v", got)
	}
	if got, _ := openCall(t, session, `{"application":"fixture","verb":"open"}`); got["status"] != "opened" {
		t.Fatalf("payload omitted: %+v", got)
	}
	for _, name := range []string{"multiple", "read-only", "undisclosed"} {
		if got, sentence := openCall(t, session, `{"application":"`+name+`"}`); got["reason"] != "missing_verb" || !strings.Contains(sentence, "open_verbs") {
			t.Fatalf("%s: %+v %q", name, got, sentence)
		}
	}
	if got, _ := openCall(t, session, `{"application":"fixture","payload":null}`); got["reason"] != "invalid_payload" {
		t.Fatalf("invalid payload: %+v", got)
	}
	if got, _ := openCall(t, session, `{"application":"fixture","verb":"","default_verb":true}`); got["reason"] != "invalid_arguments" {
		t.Fatalf("native selection member supplied by MCP caller: %+v", got)
	}
	if len(b.calls) != 6 {
		t.Fatalf("native requests: %+v", b.calls)
	}
	for i, request := range b.calls {
		if i == 2 {
			if request.DefaultVerb != nil || request.Verb != "open" {
				t.Fatalf("explicit verb was changed: %+v", request)
			}
		} else if request.DefaultVerb == nil || !*request.DefaultVerb || request.Verb != "" {
			t.Fatalf("default request %d: %+v", i, request)
		}
	}
	if len(b.opens) != 3 || b.opens[0].Verb != "open" || b.opens[0].Payload != "{}" ||
		b.opens[1].Verb != "open" || b.opens[1].Payload != `{"option":true}` ||
		b.opens[2].Verb != "open" || b.opens[2].Payload != "{}" {
		t.Fatalf("activation requests: %+v", b.opens)
	}
}

// An open of a starting app answers starting with its phase and a handle
// once wait_ms runs out; the handle follows the same start to opened, and
// the follow asks and starts nothing (ruling 2026-11-12, point 5).
func TestOpenFollowsAStartingAppByHandle(t *testing.T) {
	b := &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}, phases: []string{"loading_custom_nodes", "loading_custom_nodes", "listening", "running"}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	first, sentence := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":0}`)
	handle, _ := first["handle"].(string)
	if first["status"] != "starting" || first["phase"] != "loading custom nodes" || handle == "" || first["is_error"] != false {
		t.Fatalf("first open: %+v", first)
	}
	prefix := "ComfyUI is starting (loading custom nodes). To wait for this start, call oa_applications_open with "
	arguments, ok := strings.CutPrefix(sentence, prefix)
	if !ok {
		t.Fatalf("first sentence: %q", sentence)
	}
	arguments, ok = strings.CutSuffix(arguments, ". This asks the person no question.")
	var next map[string]string
	if !ok || json.Unmarshal([]byte(arguments), &next) != nil || len(next) != 2 ||
		next["application"] != "comfyui" || next["handle"] != handle {
		t.Fatalf("follow-up arguments: %q", arguments)
	}
	_, other := connected(t, b, "other-connection", "2026-07-28")
	if rejected, guidance := openCall(t, other, arguments); rejected["outcome"] != "invalid" ||
		rejected["reason"] != "invalid_handle" || !strings.Contains(guidance, "chat connection that received it") {
		t.Fatalf("cross-connection handle: %+v %q", rejected, guidance)
	}
	opened, sentence := openCall(t, session, arguments)
	if opened["status"] != "opened" || opened["outcome"] != "ready" || opened["instance"] != "live" || opened["is_error"] != false || sentence != "Opened ComfyUI. Use instance live with oa_applications_commands_list." {
		t.Fatalf("followed open: %+v %q", opened, sentence)
	}
	if b.opens != 1 {
		t.Fatalf("the follow opened again: %d opens", b.opens)
	}
	if unknown, _ := openCall(t, session, `{"handle":"not-a-handle"}`); unknown["outcome"] != "invalid" {
		t.Fatalf("unknown handle: %+v", unknown)
	}
}

type deferredStartingApp struct {
	*startingApp
	state         appmodel.OpenHandle
	handleQueries int
}

func (b *deferredStartingApp) ApplicationsOpen(_ context.Context, _ applications.OpenRequest) (applications.OpenResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.opens++
	return applications.OpenResult{Result: applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Reason: "consent", Title: "ComfyUI"},
		Question: "q-1", Handle: "deferred-1"}, nil
}

func (b *deferredStartingApp) ApplicationsDescribeOpen(_ context.Context, query appmodel.OpenHandleQuery) (applications.DescribeResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handleQueries++
	out := &appmodel.ApplicationListing{Outcome: appmodel.ReadingOutcomeNotFound, Applications: []appmodel.ListedApplication{}}
	if query.OpenHandle == b.state.Handle && (query.Application == "" || query.Application == b.state.Application) {
		state := b.state
		out.Outcome, out.Open = appmodel.ReadingOutcomePage, &state
	}
	return applications.DescribeResult{Outcome: applications.OutcomePage, Answer: out}, nil
}

func TestOpenFollowsDeferredBackendOnTheOriginalHandle(t *testing.T) {
	b := &deferredStartingApp{
		startingApp: &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}},
			phases: []string{"loading_custom_nodes", "loading_custom_nodes", "running"}},
		state: appmodel.OpenHandle{Handle: "deferred-1", Application: "comfyui", State: appmodel.OpenHandleStatePending},
	}
	server := NewServer(b)
	firstPeer, session := connectedToServer(t, server, "fixture", "2026-07-28")
	_, other := connectedToServer(t, server, "fixture", "2026-07-28")
	initial, _ := openCall(t, session, `{"application":"comfyui","wait_ms":0}`)
	const handle = "deferred-1"
	const follow = `{"handle":"` + handle + `","wait_ms":0}`
	if initial["status"] != "awaiting_permission" || initial["handle"] != handle {
		t.Fatalf("parked open: %+v", initial)
	}
	stillPending, _ := openCall(t, session, follow)
	if stillPending["status"] != "awaiting_permission" || stillPending["handle"] != handle || stillPending["question"] != "q-1" {
		t.Fatalf("follow while waiting for Allow: %+v", stillPending)
	}
	b.mu.Lock()
	b.state.State = appmodel.OpenHandleStateRefused
	b.state.Instance = "live"
	b.state.Reason = "not_ready:activation:refused: starting:loading_custom_nodes"
	b.listed = "replacement"
	b.mu.Unlock()
	if rejected, _ := openCall(t, other, follow); rejected["reason"] != "invalid_handle" || b.handleQueries != 1 {
		t.Fatalf("another session on the same server followed the handle: %+v, native queries=%d", rejected, b.handleQueries)
	}
	if starting, _ := openCall(t, session, follow); starting["status"] != "starting" || starting["handle"] != handle || b.reads != 0 {
		t.Fatalf("replacement instance was read: %+v, reads=%d", starting, b.reads)
	}
	b.mu.Lock()
	b.listed = ""
	b.mu.Unlock()
	starting, _ := openCall(t, session, follow)
	if starting["status"] != "starting" || starting["handle"] != handle || starting["phase"] != "loading custom nodes" {
		t.Fatalf("actual backend startup: %+v", starting)
	}
	opened, _ := openCall(t, session, `{"handle":"`+handle+`","wait_ms":5000}`)
	if opened["status"] != "opened" || opened["instance"] != "live" || b.opens != 1 || b.changes != 1 {
		t.Fatalf("deferred follow: %+v opens=%d changes=%d", opened, b.opens, b.changes)
	}

	value, ok := disclosures.Load(server)
	if !ok {
		t.Fatal("server has no tool session owner")
	}
	catalogue := value.(*disclosure)
	if _, live := catalogue.sessions.Load(firstPeer); !live {
		t.Fatal("open session was not tracked")
	}
	if err := firstPeer.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(testBound(t))
	for {
		if _, live := catalogue.sessions.Load(firstPeer); !live {
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatal("closed session retained its handles")
		}
		time.Sleep(time.Millisecond)
	}
	if rejected, _ := openCall(t, other, follow); rejected["reason"] != "invalid_handle" {
		t.Fatalf("closed session's handle transferred: %+v", rejected)
	}
	result, listing := call[appmodel.ApplicationListing](t, other, ToolApplicationsDescribe, map[string]string{"open_handle": handle})
	if result.IsError || listing.Open == nil || listing.Open.Handle != handle || listing.Open.Instance != "live" {
		t.Fatalf("Describe fallback: %+v", listing)
	}
}

// A start that fails answers the application's plain cause.
func TestOpenOfAFailedStartSaysWhy(t *testing.T) {
	b := &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}, phases: []string{"launching", "failed"},
		cause: "ComfyUI's server exited: OSError: [Errno 10048] error while attempting to bind on address ('127.0.0.1', 8188)"}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	failed, sentence := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":10000}`)
	if failed["outcome"] != "unavailable" || failed["is_error"] != true ||
		sentence != "ComfyUI did not open: "+b.cause+". Try open again." {
		t.Fatalf("failed open: %+v %q", failed, sentence)
	}
}

func TestOpenFollowDoesNotAdoptAnotherInstance(t *testing.T) {
	b := &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}, listed: "other", phases: []string{"running"}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	first, _ := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":0}`)
	handle, _ := first["handle"].(string)
	if first["status"] != "starting" || handle == "" {
		t.Fatalf("first open: %+v", first)
	}
	follow, _ := openCall(t, session, `{"handle":"`+handle+`","wait_ms":0}`)
	if follow["status"] != "starting" || follow["handle"] != handle || b.reads != 0 || b.opens != 1 {
		t.Fatalf("follow: %+v, reads=%d, opens=%d", follow, b.reads, b.opens)
	}
}

type reconnectingOpen struct {
	*startingApp
	cancel  context.CancelFunc
	dropped bool
}

func (b *reconnectingOpen) BeginNativeTool(ctx context.Context, _ string) (context.Context, func(), bool) {
	call, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	return call, cancel, true
}

func (*reconnectingOpen) NativeToolUnavailable() (string, string) { return "reconnecting", "" }

func (b *reconnectingOpen) ApplicationsCall(ctx context.Context, call appmodel.GatewayCall) (applications.CallResult, error) {
	if b.reads == 1 && !b.dropped {
		b.dropped = true
		b.cancel()
		return applications.CallResult{}, errors.New("fixture admission suspended")
	}
	return b.startingApp.ApplicationsCall(ctx, call)
}

func TestOpenHandlePollSurvivesReconnecting(t *testing.T) {
	b := &reconnectingOpen{startingApp: &startingApp{
		appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}},
		phases:          []string{"launching", "running"},
	}}
	_, session := connected(t, b, "fixture", "2026-07-28")
	first, _ := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":0}`)
	handle, _ := first["handle"].(string)
	if first["status"] != "starting" || handle == "" {
		t.Fatal(first)
	}
	follow, _ := json.Marshal(map[string]any{"handle": handle, "wait_ms": 5000})
	opened, _ := openCall(t, session, string(follow))
	if opened["status"] != "opened" || opened["instance"] != "live" || !b.dropped || b.opens != 1 {
		t.Fatalf("follow=%+v dropped=%v opens=%d", opened, b.dropped, b.opens)
	}
}

// A job followed by {"job": ...} alone takes the call's instance.
func TestAppJobTakesTheCallsInstance(t *testing.T) {
	if got := appJobArguments("app_job", `{"job":"j35"}`, "i1"); got != `{"instance":"i1","job":"j35"}` {
		t.Fatalf("filled: %s", got)
	}
	for _, row := range [][3]string{
		{"app_job", `{"instance":"other","job":"j35"}`, `{"instance":"other","job":"j35"}`},
		{"workflow.run", `{"workflow":"w"}`, `{"workflow":"w"}`},
		{"app_job", `[]`, `[]`},
	} {
		if got := appJobArguments(row[0], row[1], "i1"); got != row[2] {
			t.Fatalf("%s %s: %s", row[0], row[1], got)
		}
	}
}

// personWaitApp records the budget each open's native Activate receives and
// answers that the person has not answered yet.
type personWaitApp struct {
	*appModelFixture
	mu        sync.Mutex
	remaining []time.Duration
	budgets   []time.Duration
}

func (*personWaitApp) BeginNativeTool(ctx context.Context, _ string) (context.Context, func(), bool) {
	call, end := context.WithCancel(ctx)
	return call, end, true
}

func (b *personWaitApp) ApplicationsOpen(ctx context.Context, _ applications.OpenRequest) (applications.OpenResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	deadline, _ := ctx.Deadline()
	b.remaining = append(b.remaining, time.Until(deadline))
	b.budgets = append(b.budgets, appCommandBudget(ctx))
	return applications.OpenResult{Result: applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Reason: "consent", Title: "ComfyUI"}}, nil
}

// Installed check 2026-11-21: the runtime withdrew every "Open ComfyUI?"
// question when its open stopped waiting, 40 s after it was asked, and the
// agent read the bare not_ready/consent as "could not reach ComfyUI". The
// open now waits at least openPersonFloor for the person, or the caller's
// longer wait_ms, and an unanswered question reads awaiting_permission with
// a sentence that says the person has not answered yet.
func TestOpenWaitsMinutesForThePersonAndSaysTheyHaveNotAnswered(t *testing.T) {
	b := &personWaitApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	for _, c := range []struct {
		args string
		want time.Duration
	}{
		{`{"application":"comfyui","verb":"open","payload":{}}`, openPersonFloor},
		{`{"application":"comfyui","verb":"open","payload":{},"wait_ms":120000}`, openPersonFloor},
		{`{"application":"comfyui","verb":"open","payload":{},"wait_ms":420000}`, 7 * time.Minute},
		{`{"application":"comfyui","verb":"open","payload":{},"wait_ms":3600000}`, openWaitMax},
	} {
		got, sentence := openCall(t, session, c.args)
		if got["outcome"] != "not_ready" || got["reason"] != "consent" || got["status"] != "awaiting_permission" || got["is_error"] != false {
			t.Fatalf("%s: %+v", c.args, got)
		}
		if sentence != "The person has not answered OpenAbstractions' question whether to open ComfyUI yet. Ask them in this chat to look for it, then call oa_applications_open again; it asks them once more." {
			t.Fatalf("%s: sentence %q", c.args, sentence)
		}
		b.mu.Lock()
		remaining, budget := b.remaining[len(b.remaining)-1], b.budgets[len(b.budgets)-1]
		b.mu.Unlock()
		if budget != c.want || remaining < c.want-5*time.Second || remaining > c.want {
			t.Fatalf("%s: the native open waits %v with transport budget %v, want %v", c.args, remaining, budget, c.want)
		}
	}
}

// pendingOpenApp answers an open whose question stays up after the call
// (architect ruling 2026-11-22): not_ready/consent with the question id and
// the open handle.
type pendingOpenApp struct {
	*appModelFixture
	mu    sync.Mutex
	waits []*int64
}

func (b *pendingOpenApp) ApplicationsOpen(_ context.Context, request applications.OpenRequest) (applications.OpenResult, error) {
	b.mu.Lock()
	b.waits = append(b.waits, request.WaitMs)
	b.mu.Unlock()
	return applications.OpenResult{Result: applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Reason: "consent", Title: "ComfyUI"}, Question: "q-1", Handle: "h-1"}, nil
}

// The agent's own wait_ms reaches the runtime as the cap on its wait for
// the person; an open without one leaves the runtime's default.
func TestOpenPassesTheCallersWaitToTheRuntime(t *testing.T) {
	b := &pendingOpenApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":5000}`)
	openCall(t, session, `{"application":"comfyui","verb":"open","payload":{}}`)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.waits) != 2 || b.waits[0] == nil || *b.waits[0] != 5000 || b.waits[1] != nil {
		t.Fatalf("waits passed to the runtime: %v", b.waits)
	}
}

// The question outlives the call: the agent hears that the person's later
// Allow opens the app, with the question and handle, and no error.
func TestOpenWhoseQuestionStaysTellsTheAgentTheAllowOpensLater(t *testing.T) {
	b := &pendingOpenApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	got, sentence := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{}}`)
	if got["status"] != "awaiting_permission" || got["is_error"] != false || got["question"] != "q-1" || got["handle"] != "h-1" {
		t.Fatalf("pending open: %+v", got)
	}
	if sentence != `OpenAbstractions asked the person whether to open ComfyUI. The question stays up until they answer, and their Allow opens ComfyUI then. Ask them in this chat to look for it; then call oa_applications_open in this session with {"handle":"h-1"}. If Follow cannot find the handle, check the open with oa_applications_describe and {"open_handle":"h-1"}.` {
		t.Fatalf("sentence %q", sentence)
	}
}

// published080Runtime is an applications@3 runtime before Open: its
// dispatcher answers Open unknown_method.
type published080Runtime struct {
	applications.Applications
	activated []applications.ActivateRequest
}

func (r *published080Runtime) Open(string, applications.OpenRequest) (applications.OpenResult, error) {
	return applications.OpenResult{}, applications.DispatchError("unknown_method")
}

func (r *published080Runtime) Activate(_ string, request applications.ActivateRequest) (applications.ActivationResult, error) {
	r.activated = append(r.activated, request)
	return applications.ActivationResult{Outcome: applications.ActivationOutcomeNotReady, Reason: "consent", Title: "ComfyUI"}, nil
}

// 0.8.1 release blocker (architect ruling 2026-11-23): against a runtime
// before Open, the gateway's open goes through the published Activate,
// without the caller's wait, and reads its handle-less answer.
func TestOpenFallsBackToActivateOnAnEarlierRuntime(t *testing.T) {
	runtime := &published080Runtime{}
	client := applications.NewApplicationsClient(&applications.ApplicationsDispatcher{Handler: runtime})
	wait := int64(5000)
	request := applications.ActivateRequest{Application: "comfyui", Verb: "open", Payload: "{}"}
	out, err := openOrActivate(client, "key-1", applications.OpenRequest{Request: request, WaitMs: &wait})
	if err != nil || out.Result.Outcome != applications.ActivationOutcomeNotReady || out.Question != "" || out.Handle != "" {
		t.Fatalf("fallback open: %+v %v", out, err)
	}
	if len(runtime.activated) != 1 || runtime.activated[0].Application != "comfyui" || runtime.activated[0].Verb != "open" {
		t.Fatalf("Activate received %+v", runtime.activated)
	}
}

// published080Calls is an applications@3 runtime before CallWithDetail: its
// dispatcher answers CallWithDetail unknown_method.
type published080Calls struct {
	applications.Applications
	called []string
}

func (r *published080Calls) CallWithDetail(string, appmodel.GatewayCall) (applications.CallWithDetailResult, error) {
	return applications.CallWithDetailResult{}, applications.DispatchError("unknown_method")
}

func (r *published080Calls) Call(key string, call appmodel.GatewayCall) (applications.CallResult, error) {
	r.called = append(r.called, key)
	return applications.CallResult{Outcome: applications.OutcomeApplied, Answer: &appmodel.Envelope{Result: &appmodel.CommandResult{Outcome: appmodel.CommandOutcomeUnavailable, Reason: "app:page_unresponsive"}}}, nil
}

// Architect ruling 2026-11-27: against a runtime before CallWithDetail the
// gateway calls the published Call once with the same key and shows the
// application's reason alone.
func TestCallFallsBackToCallOnAnEarlierRuntime(t *testing.T) {
	runtime := &published080Calls{}
	client := applications.NewApplicationsClient(&applications.ApplicationsDispatcher{Handler: runtime})
	out, err := callWithDetail(client, "key-1", appmodel.GatewayCall{Application: "comfyui", Instance: "live", Tool: "graph.edit", Arguments: `{}`})
	if err != nil || out.Outcome != applications.OutcomeApplied || out.Answer == nil || out.Answer.Result.Reason != "app:page_unresponsive" || out.Detail != "" {
		t.Fatalf("fallback call: %+v %v", out, err)
	}
	if len(runtime.called) != 1 || runtime.called[0] != "key-1" {
		t.Fatalf("Call received %v", runtime.called)
	}
}

// A start whose phase changes once is followed by one app_read and one
// app_changes, which waits for the open's remaining time (ruling 2026-11-26).
func TestOpenFollowReadsOnceThenWaitsOnChanges(t *testing.T) {
	b := &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}, phases: []string{"launching", "running"}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	opened, _ := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":10000}`)
	if opened["status"] != "opened" || opened["instance"] != "live" {
		t.Fatalf("open: %+v", opened)
	}
	if b.reads != 1 || b.changes != 1 || len(b.waits) != 1 || b.waits[0] <= 5000 || b.waits[0] > 10000 {
		t.Fatalf("reads %d, changes %d, waits %v", b.reads, b.changes, b.waits)
	}
}

// A quiet wait continues from the same revision until the open's time ends;
// each wait asks for no more than the time left.
func TestOpenFollowWaitsQuietlyForTheTimeLeft(t *testing.T) {
	b := &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}, phases: []string{"loading_custom_nodes"}}
	_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
	began := time.Now()
	starting, _ := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":1500}`)
	if starting["status"] != "starting" || starting["phase"] != "loading custom nodes" || starting["handle"] == "" {
		t.Fatalf("open: %+v", starting)
	}
	if elapsed := time.Since(began); elapsed < 1500*time.Millisecond {
		t.Fatalf("the follow ended after %s", elapsed)
	}
	if b.reads != 1 || b.changes < 1 || b.waits[0] > 1500 || b.waits[0] <= 0 {
		t.Fatalf("reads %d, changes %d, waits %v", b.reads, b.changes, b.waits)
	}
}

// A read permit missing at the read, or withdrawn while the follow waits,
// ends the follow with its handle; the follow sends no unconditioned read.
func TestOpenFollowEndsWhenTheReadPermitIsWithdrawn(t *testing.T) {
	for _, revoked := range []string{"before the read", "during the wait"} {
		b := &startingApp{appModelFixture: &appModelFixture{fixtureBackend: &fixtureBackend{}}, phases: []string{"launching", "running"},
			notPermitted: revoked == "before the read", revokeAfterRead: revoked == "during the wait"}
		_, session := connected(t, b, "untrusted-metadata", "2026-07-28")
		began := time.Now()
		starting, _ := openCall(t, session, `{"application":"comfyui","verb":"open","payload":{},"wait_ms":10000}`)
		if starting["status"] != "starting" || starting["handle"] == "" || time.Since(began) > 5*time.Second {
			t.Fatalf("%s: %+v after %s", revoked, starting, time.Since(began))
		}
		changes := 0
		if revoked == "during the wait" {
			changes = 1
		}
		if b.reads != 1 || b.changes != changes {
			t.Fatalf("%s: reads %d, changes %d", revoked, b.reads, b.changes)
		}
	}
}
