package main

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// commandCallMCP connects the real MCP gateway to the native applications@3
// gateway of a ComfyUI-shaped fixture app. Its core refuses a revision its
// context has moved past, as conflict.
type commandCallMCP struct {
	a       *commandCallApp
	backend *applicationV3MCPBackend
	cs      *mcp.ClientSession
	n       int
}

func newCommandCallMCP(t *testing.T, a *commandCallApp) *commandCallMCP {
	t.Helper()
	a.f.mu.Lock()
	served := a.f.answer
	a.f.answer = func(tool string, arguments json.RawMessage) []byte {
		if invocation, err := appmodel.DecodeInvocation(arguments); err == nil && invocation.Mode == appmodel.InvokeModeApply && invocation.ExpectedRevision != "" {
			current := map[string]string{"view": "r1", "other": "r5"}[invocation.Context.Context]
			if invocation.ExpectedRevision != current {
				a.mu.Lock()
				a.received = append(a.received, receivedInvocation{tool, *invocation})
				a.mu.Unlock()
				raw, _ := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeConflict, Revision: current, Reason: "revision"})
				return raw
			}
		}
		return served(tool, arguments)
	}
	a.f.mu.Unlock()
	// A gateway call crosses the MCP gateway and the native host; how long it
	// takes is the host's load. The client's per-call bound is the test's.
	backend := &applicationV3MCPBackend{c: a.f.client(time.Until(testWaitDeadline(t)))}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := gateway.NewServer(backend).Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "revision-fixture", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return &commandCallMCP{a: a, backend: backend, cs: cs, n: 600}
}

func (m *commandCallMCP) invoke(t *testing.T, arguments map[string]any) (*appmodel.CommandResult, *mcp.CallToolResult) {
	t.Helper()
	m.n++
	m.backend.key = receiptKey(m.n, time.Now())
	arguments["application"], arguments["instance"] = "fixture", m.a.f.instance
	got, err := m.cs.CallTool(t.Context(), &mcp.CallToolParams{Name: gateway.ToolApplicationsCall, Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	result, err := appmodel.DecodeCommandResult([]byte(got.Content[0].(*mcp.TextContent).Text))
	if err != nil {
		t.Fatal(err)
	}
	return result, got
}

func lastSentence(got *mcp.CallToolResult) string {
	text, _ := got.Content[len(got.Content)-1].(*mcp.TextContent)
	if text == nil {
		return ""
	}
	return text.Text
}

// Through oa_applications_command_call, a kept agent's edit and commit
// without a revision are refused invalid with the sentence that says what to
// do next, and its commit at the revision it read applies. The gateway decides
// from the kept manifest: no call lists commands or raises a question, and the
// agent holds no command.read permit.
func TestApplicationV3GatewayMCPAgentChangeNeedsRevision(t *testing.T) {
	a, permission := newCommandCallAppFor(t, true, "edit", "commit")
	m := newCommandCallMCP(t, a)

	for _, call := range []struct{ tool, arguments string }{{"node.set_widget", `{"node":"5","value":30}`}, {"workflow.run", `{"workflow":"w"}`}} {
		got, raw := m.invoke(t, map[string]any{"tool": call.tool, "arguments": json.RawMessage(call.arguments), "idempotency_key": call.tool + "-1"})
		if got.Outcome != appmodel.CommandOutcomeInvalid || got.Reason != "expected_revision" || got.IdempotencyKey != call.tool+"-1" || !raw.IsError ||
			lastSentence(raw) != "Read the app first; pass the revision you read." {
			t.Fatalf("%s without expected_revision: %+v %+v", call.tool, got, raw.Content)
		}
	}
	if sent := a.sent(); len(sent) != 0 {
		t.Fatalf("a refused change reached the application: %+v", sent)
	}
	got, _ := m.invoke(t, map[string]any{"tool": "workflow.run", "arguments": json.RawMessage(`{"workflow":"w"}`), "expected_revision": "r1"})
	sent := a.sent()
	if got.Outcome != appmodel.CommandOutcomeApplied || len(sent) != 1 || sent[0].invocation.ExpectedRevision != "r1" || sent[0].invocation.Mode != appmodel.InvokeModeApply {
		t.Fatalf("commit at the revision read: %+v sent %+v", got, sent)
	}
	if pending := permission.a.book.List(true); len(pending) != 0 {
		t.Fatalf("the calls raised questions: %+v", pending)
	}
	a.f.mu.Lock()
	records := append([]appmodel.CallRecord(nil), a.f.records...)
	a.f.mu.Unlock()
	if len(records) != 3 || records[0].Command != "node.set_widget" || records[0].Reason != "expected_revision" ||
		records[1].Command != "workflow.run" || records[1].Reason != "expected_revision" || records[2].Command != "workflow.run" || records[2].Reason != "" {
		t.Fatalf("the gateway made other calls than the three: %+v", records)
	}
}

// The agent's own revision reaches the app unchanged: a stale one is the
// app's conflict and the current one applies. A caller the runtime does not
// classify as a kept agent keeps FAC-M32's default revision for an edit.
func TestApplicationV3GatewayMCPAgentRevisionStaleAndNative(t *testing.T) {
	a := newCommandCallApp(t)
	m := newCommandCallMCP(t, a)
	got, _ := m.invoke(t, map[string]any{"tool": "node.set_widget", "arguments": json.RawMessage(`{"node":"5","value":30}`), "expected_revision": "r0"})
	sent := a.sent()
	if got.Outcome != appmodel.CommandOutcomeConflict || got.Revision != "r1" || sent[len(sent)-1].invocation.ExpectedRevision != "r0" {
		t.Fatalf("stale revision: %+v sent %+v", got, sent)
	}
	got, _ = m.invoke(t, map[string]any{"tool": "node.set_widget", "arguments": json.RawMessage(`{"node":"5","value":30}`), "expected_revision": "r1"})
	sent = a.sent()
	if inv := sent[len(sent)-1].invocation; got.Outcome != appmodel.CommandOutcomeApplied || inv.Mode != appmodel.InvokeModeApply || inv.ExpectedRevision != "r1" {
		t.Fatalf("current revision: %+v sent %+v", got, inv)
	}
	got, _ = m.invoke(t, map[string]any{"tool": "node.set_widget", "arguments": json.RawMessage(`{"node":"5","value":31}`), "mode": "propose"})
	if got.Outcome != appmodel.CommandOutcomeProposed {
		t.Fatalf("a propose needs no revision: %+v", got)
	}

	// A caller that is no kept agent edits under the person's once answer.
	native, permission := newCommandCallAppFor(t, false, "read", "edit", "commit", "propose")
	done := make(chan callReceived, 1)
	go func() {
		r, err := native.f.c.Call(receiptKey(700, time.Now()), appmodel.GatewayCall{Application: "fixture", Instance: native.f.instance, Tool: "node.set_widget", Arguments: `{"node":"5","value":32}`, IdempotencyKey: "native-edit"})
		done <- callReceived{r, err}
	}()
	answerCall(t, permission.a, pendingCallQuestion(t, permission.a.book, done).ID, "once")
	received := waitCall(t, done)
	sent = native.sent()
	if received.err != nil || received.result.Answer == nil || received.result.Answer.Result == nil || received.result.Answer.Result.Outcome != appmodel.CommandOutcomeApplied ||
		len(sent) != 1 || sent[0].invocation.Mode != appmodel.InvokeModeApply || sent[0].invocation.ExpectedRevision != "r1" {
		t.Fatalf("native caller: %+v %v sent %+v", received.result, received.err, sent)
	}
}
