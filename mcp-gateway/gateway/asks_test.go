package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
)

// This fixture tests projection only. Actual eligibility is exercised by the
// native runtime's Asks tests, never simulated as authority.
type asksFixture struct {
	messageFixture
	calls           int
	resolutionError error
}

func (*asksFixture) AnswersActionApprovals() bool { return true }
func (*asksFixture) AsksChat() string             { return "chat-fixture" }

func (b *asksFixture) AsksResponder(context.Context) (AsksResponder, error) {
	if b.resolutionError != nil {
		return nil, b.resolutionError
	}
	return b, nil
}
func (b *asksFixture) ListActionApprovals(string, string, int64) (asks.AnswerableActionApprovalPage, error) {
	b.calls++
	return asks.AnswerableActionApprovalPage{Outcome: asks.OperatorPageOutcomePage, Complete: true}, nil
}
func (b *asksFixture) AnswerActionApproval(string, string, string) (asks.ChoiceDecision, error) {
	b.calls++
	return asks.ChoiceDecision{}, nil
}

// actionArgs are valid arguments for one action approval tool.
func actionArgs(name string) map[string]any {
	if name == "oa_asks_list_action_approvals" {
		return map[string]any{"limit": 1}
	}
	return map[string]any{"id": "approval", "option": "once"}
}

// Nil responder methods panic if an action approval tool bypasses the native
// lifecycle middleware.
type suspendedAsksBackend struct {
	suspendedNativeBackend
	AsksBackend
}

func (*suspendedAsksBackend) AnswersActionApprovals() bool { return true }

func TestAsksNativeLifecycleSuspendsAllOperations(t *testing.T) {
	_, session := connected(t, &suspendedAsksBackend{}, "fixture", "2026-07-28")
	for _, name := range ActionApprovalToolNames() {
		out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: actionArgs(name)})
		if err != nil || !out.IsError || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, "native receiving is being revalidated") {
			t.Fatalf("%s bypassed native lifecycle: %+v %v", name, out, err)
		}
	}
}

type asksAdmissionMarkFixture struct {
	asksFixture
	marked bool
}

func (b *asksAdmissionMarkFixture) AsksResponder(context.Context) (AsksResponder, error) {
	b.marked = true
	return &b.asksFixture, nil
}

func (b *asksAdmissionMarkFixture) ReplyOnlyRefusal(_ context.Context, name string, _ json.RawMessage) string {
	if b.marked {
		for _, answer := range ActionApprovalToolNames() {
			if answer == name {
				return "fixture: live reply-only mark"
			}
		}
	}
	return ""
}

func TestAsksDispatchRechecksReplyOnlyMarkAfterAdmission(t *testing.T) {
	for _, name := range ActionApprovalToolNames() {
		t.Run(name, func(t *testing.T) {
			b := &asksAdmissionMarkFixture{asksFixture: asksFixture{
				messageFixture: messageFixture{Backend: &fixtureBackend{}},
			}}
			_, session := connected(t, b, "fixture", "2026-07-28")
			out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: actionArgs(name)})
			if err != nil || !b.marked || !out.IsError || b.calls != 0 ||
				len(out.Content) != 1 || out.Content[0].(*mcp.TextContent).Text != "fixture: live reply-only mark" {
				t.Fatal(out, err, b.marked, b.calls)
			}
		})
	}
}
