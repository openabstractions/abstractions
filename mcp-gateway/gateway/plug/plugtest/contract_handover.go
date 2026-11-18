package plugtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/go/recordfile"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// plugStartedLine begins the line every plug process writes as it starts.
const plugStartedLine = "agent plug started"

// handoverFailedLine is in the line a plug writes for each hand-over that
// did not complete.
const handoverFailedLine = "handover: successor refused"

// openChatMovesToNextRelease: with both chats open and a message waiting
// for the second, the plug's file is moved aside and its next release is
// placed at its path, as an installer replaces it. The waiting message and
// a new one reach the second chat through the next release's processes,
// each chat keeps its inbox, and the person is asked nothing.
//
// A next release the runtime does not admit at that path, as an unsigned
// build in a folder the person can write, leaves both chats with the
// running plug until the person acts: each call answers that the chat is
// moving or goes on over the old connection. With NextPlugAllowed the
// person answers Allow to the question about the new program; otherwise
// the question stays open, the person presses Connect on the app's page,
// which is that question's Allow, and every question about that program and
// image closes.
func (r *contractRun) openChatMovesToNextRelease(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("a plug hands its chat over where its running file can be moved aside: Windows")
	}
	contexts := [2]string{r.chats[0].context, r.chats[1].context}
	started := r.plugLogs(plugStartedLine)
	// The second chat reads a message and is answering it while the plug
	// is replaced and the person connects the next release. A message sent
	// after that read waits unread across the move.
	answering := "contract answering " + fmt.Sprint(time.Now().UnixNano())
	r.mustSend(t, answering)
	answeringID, readCursor := r.messageIDInSecondChat(t, answering)
	waiting := "contract waiting " + fmt.Sprint(time.Now().UnixNano())
	r.mustSend(t, waiting)
	turns := r.plugLogs(plugTurnStartedLine)
	asked := r.questions.Load()
	refused := r.c.NextPlug != "" && !r.c.NextPlugAdmitted
	if refused && !r.c.NextPlugAllowed {
		r.holdReview.Store(true)
	}
	raw, err := r.nextRelease()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.replaceRunningPlug(t, raw); err != nil {
		t.Fatal(err)
	}
	if refused && !r.c.NextPlugAllowed {
		r.refusedReleaseKeepsTheChat(t)
		r.connectNextRelease(t)
	}
	r.readInSecondChatOnce(t, waiting, answering, readCursor)
	r.answerOnce(t, answering, answeringID, turns)
	after := "contract moved " + fmt.Sprint(time.Now().UnixNano())
	r.mustSend(t, after)
	r.readInSecondChat(t, after)
	if n := r.plugLogs(plugStartedLine) - started; n < 2 {
		t.Fatalf("%d next-release plug processes started, want one for each open chat", n)
	}
	for i, chat := range r.chats {
		mine := ""
		list, err := chat.call(t.Context(), gateway.ToolMessagesInboxesList, map[string]any{})
		if err != nil {
			t.Fatalf("chat %d %s: %v", i, gateway.ToolMessagesInboxesList, err)
		}
		inboxes, _ := list["inboxes"].([]any)
		for _, inbox := range inboxes {
			if m, _ := inbox.(map[string]any); m["mine"] == true {
				mine, _ = m["context"].(string)
			}
		}
		if mine != contexts[i] {
			t.Fatalf("chat %d's inbox is %q after the move, want %q", i, mine, contexts[i])
		}
	}
	switch n := r.questions.Load() - asked; {
	case refused && r.c.NextPlugAllowed:
		if n == 0 {
			t.Fatal("the person answered no question about the new program")
		}
	case refused:
		// The Connect while the question about the new program stood is
		// that question's Allow: every permit stays, and no permission the
		// person answered before the move is asked again. A question asked
		// for the first time, as the full-tools question a waiting message
		// raises when a helper of the chat offers it a turn, is a new one.
		r.answeredMu.Lock()
		split := len(r.answered) - min(int(n), len(r.answered))
		before, after := slices.Clone(r.answered[:split]), slices.Clone(r.answered[split:])
		r.answeredMu.Unlock()
		for _, q := range after {
			if strings.HasPrefix(q, "rights.first_use ") && slices.Contains(before, q) {
				t.Fatalf("after the Connect the person was asked %q again; the Connect keeps every permit: %q", q, after)
			}
		}
	case n != 0:
		t.Fatalf("the move asked the person %d questions", n)
	}
	if r.holdReview.Load() {
		r.heldQuestionsClose(t)
		r.holdReview.Store(false)
	}
}

// plugTurnStartedLine begins the line a plug writes for each turn it
// starts.
const plugTurnStartedLine = "agent plug turn started"

// messageIDInSecondChat waits until the second chat reads body and returns
// its message ID and the cursor of the page that held it.
func (r *contractRun) messageIDInSecondChat(t *testing.T, body string) (string, string) {
	t.Helper()
	id, cursor := "", ""
	waitFor(t, "the message in the open chat", func(ctx context.Context) (bool, string) {
		out, err := r.chats[1].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
		if err != nil {
			return false, err.Error()
		}
		id = messageIDWith(out["messages"], body)
		cursor, _ = out["cursor"].(string)
		raw, _ := json.Marshal(out)
		return id != "", string(raw)
	})
	return id, cursor
}

// messageIDWith is the message_id of the message in list whose text holds
// body, "" for none.
func messageIDWith(list any, body string) string {
	messages, _ := list.([]any)
	for _, m := range messages {
		raw, _ := json.Marshal(m)
		if !strings.Contains(string(raw), body) {
			continue
		}
		if id := findMessageID(m); id != "" {
			return id
		}
	}
	return ""
}

func findMessageID(v any) string {
	switch v := v.(type) {
	case map[string]any:
		if id, ok := v["message_id"].(string); ok && id != "" {
			return id
		}
		for _, inner := range v {
			if id := findMessageID(inner); id != "" {
				return id
			}
		}
	case []any:
		for _, inner := range v {
			if id := findMessageID(inner); id != "" {
				return id
			}
		}
	}
	return ""
}

// answerOnce: the message the second chat was answering across the move
// stays its own and is seen once: the chat's reply after the move reaches
// the first chat exactly once, the second chat's reads no longer list the
// message, a second reply is refused, and no turn started for it.
func (r *contractRun) answerOnce(t *testing.T, body, id string, turns int) {
	t.Helper()
	reply := "contract reply " + fmt.Sprint(time.Now().UnixNano())
	if out, err := r.chats[1].call(t.Context(), gateway.ToolMessagesReply, map[string]any{"message_id": id, "body": reply}); err != nil || out["outcome"] != "sent" {
		t.Fatalf("the reply to the message the chat was answering: %v %v", out, err)
	}
	seen := 0
	waitFor(t, "the reply in the first chat", func(ctx context.Context) (bool, string) {
		out, err := r.chats[0].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
		if err != nil {
			return false, err.Error()
		}
		raw, _ := json.Marshal(out)
		seen += strings.Count(string(raw), reply)
		return seen > 0, string(raw)
	})
	again, err := r.chats[0].call(t.Context(), gateway.ToolMessagesWait, map[string]any{"wait_ms": 0})
	if err != nil {
		t.Fatalf("the first chat's next read: %v", err)
	}
	raw, _ := json.Marshal(again)
	if seen += strings.Count(string(raw), reply); seen != 1 {
		t.Fatalf("the first chat holds the reply %d times, want once: %s", seen, raw)
	}
	listed, err := r.chats[1].call(t.Context(), gateway.ToolMessagesWait, map[string]any{"wait_ms": 0})
	if err != nil {
		t.Fatalf("the second chat's next read: %v", err)
	}
	if openQuestionWith(listed["messages"], body) {
		raw, _ := json.Marshal(listed)
		t.Fatalf("the second chat is offered the question it answered again: %s", raw)
	}
	if out, err := r.chats[1].call(t.Context(), gateway.ToolMessagesReply, map[string]any{"message_id": id, "body": reply + " again"}); err == nil && out["outcome"] == "sent" {
		t.Fatalf("a second reply to the answered message was sent: %v", out)
	}
	if n := r.plugLogs(plugTurnStartedLine) - turns; n != 0 {
		t.Fatalf("%d turns started for a message the open chat was answering", n)
	}
}

// readInSecondChatOnce waits until the second chat reads body. Each read
// passes the cursor of the chat's last page as after, as a host that
// follows the page's notice does; the first passes after, the page that
// showed read before the move. That cursor is the host's proof it read
// the page, and no read offers read again as an open question. A gap page
// names its messages as possibly read already and is exempt.
func (r *contractRun) readInSecondChatOnce(t *testing.T, body, read, after string) {
	t.Helper()
	waitFor(t, "the message in the open chat", func(ctx context.Context) (bool, string) {
		args := map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()}
		if after != "" {
			args["after"] = after
		}
		out, err := r.chats[1].call(ctx, gateway.ToolMessagesWait, args)
		if err != nil {
			return false, err.Error()
		}
		if next, _ := out["cursor"].(string); next != "" {
			after = next
		}
		raw, _ := json.Marshal(out)
		if out["outcome"] != "gap" && openQuestionWith(out["messages"], read) {
			t.Fatalf("after the move the chat is offered again the question it read before: %s", raw)
		}
		return strings.Contains(string(raw), body), string(raw)
	})
}

// openQuestionWith reports whether list offers a message whose text holds
// body as a question still waiting for its answer. A state event that names
// the question finished is no offer.
func openQuestionWith(list any, body string) bool {
	messages, _ := list.([]any)
	for _, m := range messages {
		raw, _ := json.Marshal(m)
		if !strings.Contains(string(raw), body) {
			continue
		}
		header, _ := m.(map[string]any)["header"].(map[string]any)
		switch header["task_state"] {
		case "completed", "failed", "canceled", "rejected":
			continue
		}
		return true
	}
	return false
}

// refusedReleaseKeepsTheChat waits until the running plug wrote a line for
// a refused hand-over. Each call meanwhile answers that the chat is moving.
func (r *contractRun) refusedReleaseKeepsTheChat(t *testing.T) {
	failed := r.plugLogs(handoverFailedLine)
	waitFor(t, "a line for the refused hand-over", func(ctx context.Context) (bool, string) {
		_, err := r.chats[1].call(ctx, gateway.ToolMessagesInboxesList, map[string]any{})
		if ctx.Err() == nil && err != nil && !strings.Contains(err.Error(), "moving this chat") {
			t.Fatalf("a call during the refused hand-over answered %v, want that the chat is moving or an answer", err)
		}
		return r.plugLogs(handoverFailedLine) > failed, "no line"
	})
}

// nextRelease is the next release's bytes: NextPlug with the plug's
// manifests stamped in, or Plug's own bytes.
func (r *contractRun) nextRelease() ([]byte, error) {
	if r.c.NextPlug == "" {
		return os.ReadFile(r.c.Plug)
	}
	raw, err := os.ReadFile(r.c.NextPlug)
	if err != nil {
		return nil, err
	}
	application, panel, err := ContractDocuments(r.c.Application, r.c.Panel)
	if err != nil {
		return nil, err
	}
	staged := filepath.Join(r.work, "next-release.exe")
	if err := os.WriteFile(staged, raw, 0o700); err != nil {
		return nil, err
	}
	if err := StampManifests(staged, application, panel); err != nil {
		return nil, err
	}
	return os.ReadFile(staged)
}

// replaceRunningPlug moves the file at Plug aside and places raw there. A
// file another process holds for a moment is moved as the package update
// moves it: tried again under recordfile.RetryHeld within the test's
// deadline. The holders Restart Manager lists at the first refusal, and how
// long the move waited, go into the log and into a failure.
func (r *contractRun) replaceRunningPlug(t *testing.T, raw []byte) error {
	aside := fmt.Sprintf("%s.%d.previous", r.c.Plug, time.Now().UnixNano())
	began := time.Now()
	holders := ""
	err := recordfile.RetryHeld(t.Context(), r.c.Plug, func() error {
		err := os.Rename(r.c.Plug, aside)
		if err != nil && holders == "" {
			holders = fileHolders(r.c.Plug)
			t.Logf("the running plug is held by %s; the move waits", holders)
		}
		return err
	})
	if holders != "" {
		t.Logf("the running plug was held by %s; the move waited %s", holders, time.Since(began).Round(time.Millisecond))
	}
	if err != nil {
		return fmt.Errorf("move the running plug aside (held by %s): %w", holders, err)
	}
	return os.WriteFile(r.c.Plug, raw, 0o700)
}

// readInSecondChat waits until the second chat reads body.
func (r *contractRun) readInSecondChat(t *testing.T, body string) {
	t.Helper()
	waitFor(t, "the message in the open chat", func(ctx context.Context) (bool, string) {
		out, err := r.chats[1].call(ctx, gateway.ToolMessagesWait, map[string]any{"wait_ms": pollEvery(t, 0).Milliseconds()})
		if err != nil {
			return false, err.Error()
		}
		raw, _ := json.Marshal(out)
		return strings.Contains(string(raw), body), string(raw)
	})
}

// connectNextRelease is the person's Connect on the app's page, as the
// Panel's button sends it: the operator Connect at the entry's current
// revision. It turns the new build on and keeps its agent connection.
func (r *contractRun) connectNextRelease(t *testing.T) {
	// The old release's enrollment still reads enrolled: the stage waits
	// for an enrollment of another revision, written by the Connect.
	before := ""
	if client, err := r.applications(t.Context()); err == nil {
		if read, err := client.ReadAgentEnrollment(r.app); err == nil && read.Enrollment != nil {
			before = read.Enrollment.Revision
		}
	}
	pressed := false
	waitFor(t, "the new build's kept connection", func(ctx context.Context) (bool, string) {
		client, err := r.applications(ctx)
		if err != nil {
			return false, err.Error()
		}
		read, err := client.ReadAgentEnrollment(r.app)
		if err != nil || read.Enrollment == nil {
			return false, fmt.Sprint(read, err)
		}
		if pressed && read.Enrollment.State == applications.AgentEnrollmentStateEnrolled && read.Enrollment.Revision != before {
			return true, ""
		}
		// A host call starts the next build, which registers itself.
		_, _ = r.chats[1].call(ctx, gateway.ToolMessagesInboxesList, map[string]any{})
		page, err := client.Observe(applications.Query{Limit: 64})
		if err != nil {
			return false, err.Error()
		}
		revision := ""
		for _, reg := range page.Registrations {
			if len(reg.Spec.Applications) > 0 && reg.Spec.Applications[0].Name == r.app {
				revision = reg.Revision
			}
		}
		operator, err := r.operator(ctx)
		if err != nil {
			return false, err.Error()
		}
		result, err := operator.Connect(applications.ChangeRequest{Application: r.app, ExpectedRevision: revision})
		if err == nil && (result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged) {
			pressed = true
		}
		return false, fmt.Sprint(read.Enrollment.State, " ", read.Enrollment.Revision, " ", result, err)
	})
}

// heldQuestionsClose waits until no question the person left open about
// the new program is still waiting: the Connect settled them.
func (r *contractRun) heldQuestionsClose(t *testing.T) {
	waitFor(t, "the held questions to close after Connect", func(ctx context.Context) (bool, string) {
		r.openMu.Lock()
		defer r.openMu.Unlock()
		for _, q := range r.open {
			if strings.HasPrefix(q, "registry.program.review ") || strings.HasPrefix(q, "application.agent_enrollment ") {
				return false, q
			}
		}
		return true, ""
	})
}
