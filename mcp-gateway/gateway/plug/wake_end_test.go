package plug

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
)

// wakeEndRun drives one plug instance over its framed channel and hands each
// answer to the caller of its id.
type wakeEndRun struct {
	t       *testing.T
	i       *plugInstance
	host    *heldTurnHost
	in      *io.PipeWriter
	mu      sync.Mutex
	next    int
	answers map[int]chan string
}

func startWakeEndRun(t *testing.T) *wakeEndRun {
	panel := registration.PanelManifest{Name: "agent", AgentHost: &registration.AgentHost{Tested: &registration.TestedVersions{Lowest: "1.0", Highest: "1.9"}}}
	host := &heldTurnHost{outcomeHost: outcomeHost{version: "1.2"}, dir: t.TempDir()}
	r := &wakeEndRun{t: t, host: host, answers: map[int]chan string{},
		i: &plugInstance{host: host, instance: "inst-1", policy: panelWakePolicy(panel), application: testApplication, state: t.TempDir()}}
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(host.dir, "release"), nil, 0o600) })
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	r.in = inW
	done := make(chan error, 1)
	go func() { done <- r.i.serve(t.Context(), inR, outW) }()
	go func() {
		for {
			frame, err := listen.ReadFrameFrom(outR, instanceFrameLimit)
			if err != nil {
				return
			}
			var reply struct {
				ID     int `json:"id"`
				Result struct {
					Content []struct{ Text string } `json:"content"`
				} `json:"result"`
			}
			_ = json.Unmarshal(frame, &reply)
			text := string(frame)
			if len(reply.Result.Content) == 1 {
				text = reply.Result.Content[0].Text
			}
			r.mu.Lock()
			answer := r.answers[reply.ID]
			r.mu.Unlock()
			if answer != nil {
				answer <- text
			}
		}
	}()
	t.Cleanup(func() { inW.Close(); outR.Close(); <-done })
	return r
}

// send writes one call and returns its id and the channel of its answer.
func (r *wakeEndRun) send(tool string, arguments any) (int, chan string) {
	r.t.Helper()
	r.mu.Lock()
	r.next++
	id := r.next
	answer := make(chan string, 1)
	r.answers[id] = answer
	r.mu.Unlock()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": arguments}})
	if err := listen.WriteFrameTo(r.in, raw, instanceFrameLimit); err != nil {
		r.t.Fatal(err)
	}
	return id, answer
}

func (r *wakeEndRun) await(answer chan string) string {
	r.t.Helper()
	select {
	case text := <-answer:
		return text
	case <-r.t.Context().Done():
		r.t.Fatal("no answer")
		return ""
	}
}

func (r *wakeEndRun) result(answer chan string) applications.HostActivationResult {
	r.t.Helper()
	got, err := applications.DecodeHostActivationResult([]byte(r.await(answer)))
	if err != nil {
		r.t.Fatal(err)
	}
	return *got
}

func wakeArguments(context, chat, pointer string) map[string]any {
	return map[string]any{"context": context, "pointer": pointer, "chat": map[string]any{"chat_id": chat}, "limit_host_tools": false}
}

func (r *wakeEndRun) release() {
	if err := os.WriteFile(filepath.Join(r.host.dir, "release"), nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// A wake_end for another pointer, context or chat answers unknown_turn at
// once. Two wake_end calls for the started turn wait while other calls are
// answered, and both get applied once the turn ended well.
func TestWakeEndAnswersOnlyItsOwnTurn(t *testing.T) {
	r := startWakeEndRun(t)
	if _, a := r.send(wakeVerb, wakeArguments("ctx", "chat-1", "p1")); r.result(a).Outcome != applications.HostActivationOutcomeApplied {
		t.Fatal("the wake did not start a turn")
	}
	for _, other := range []map[string]any{wakeArguments("ctx", "chat-1", "p2"), wakeArguments("other", "chat-1", "p1"), wakeArguments("ctx", "chat-2", "p1")} {
		_, a := r.send(wakeEndVerb, other)
		if got := r.result(a); got.Outcome != applications.HostActivationOutcomeUnavailable || got.Reason != "unknown_turn" {
			t.Fatalf("wake_end for %v: %+v", other, got)
		}
	}
	_, first := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1"))
	_, second := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1"))
	read := appmodel.EncodeReadRequest(&appmodel.ReadRequest{Context: appmodel.ContextRef{Instance: "inst-1", Context: connectionContext, Epoch: instanceEpoch}, Entities: []string{hostEntity}, Limit: 1})
	if _, a := r.send("app_read", json.RawMessage(read)); !strings.Contains(r.await(a), `"host_version":"1.2"`) {
		t.Fatal("app_read beside the waiting wake_end calls")
	}
	select {
	case text := <-first:
		t.Fatalf("wake_end answered while the turn runs: %s", text)
	default:
	}
	r.release()
	for _, a := range []chan string{second, first} {
		if got := r.result(a); got.Outcome != applications.HostActivationOutcomeApplied || got.Reason != "" {
			t.Fatalf("wake_end after the turn ended: %+v", got)
		}
	}
	if _, a := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1")); r.result(a).Outcome != applications.HostActivationOutcomeApplied {
		t.Fatal("a later wake_end for the ended turn got another answer")
	}
}

// A plug that restarted started no turn: its wake_end answers unknown_turn.
func TestWakeEndAfterAPlugRestartAnswersUnknownTurn(t *testing.T) {
	r := startWakeEndRun(t)
	_, a := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1"))
	if got := r.result(a); got.Outcome != applications.HostActivationOutcomeUnavailable || got.Reason != "unknown_turn" {
		t.Fatalf("wake_end in a new plug: %+v", got)
	}
}

// Cancelling a waiting wake_end ends only the wait: it gets no answer, and
// the turn runs on until it ends; a later wake_end gets its end.
func TestWakeEndCancelledLeavesTheTurnRunning(t *testing.T) {
	r := startWakeEndRun(t)
	if _, a := r.send(wakeVerb, wakeArguments("ctx", "chat-1", "p1")); r.result(a).Outcome != applications.HostActivationOutcomeApplied {
		t.Fatal("the wake did not start a turn")
	}
	id, cancelled := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1"))
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": id}})
	if err := listen.WriteFrameTo(r.in, raw, instanceFrameLimit); err != nil {
		t.Fatal(err)
	}
	// The instance reads frames in order: an answer to a later call shows
	// the cancel was read.
	if _, a := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "other")); r.result(a).Reason != "unknown_turn" {
		t.Fatal("the call after the cancel")
	}
	r.i.turnMu.Lock()
	running := r.i.turns
	r.i.turnMu.Unlock()
	if running != 1 {
		t.Fatalf("turns running after the cancel: %d", running)
	}
	_, later := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1"))
	r.release()
	if got := r.result(later); got.Outcome != applications.HostActivationOutcomeApplied {
		t.Fatalf("wake_end after the cancel: %+v", got)
	}
	select {
	case text := <-cancelled:
		t.Fatalf("the cancelled wake_end was answered: %s", text)
	default:
	}
}

// A turn handed over to the program is not seen to end: wake_end answers
// unknown_turn for it, and the runtime keeps the next-Wait rule.
func TestHandedOffTurnKeepsTheNextWaitRule(t *testing.T) {
	r := startWakeEndRun(t)
	r.host.handsOver = true
	r.release()
	if _, a := r.send(wakeVerb, wakeArguments("ctx", "chat-1", "p1")); r.result(a).Outcome != applications.HostActivationOutcomeApplied {
		t.Fatal("the wake did not hand the turn over")
	}
	_, a := r.send(wakeEndVerb, wakeArguments("ctx", "chat-1", "p1"))
	if got := r.result(a); got.Outcome != applications.HostActivationOutcomeUnavailable || got.Reason != "unknown_turn" {
		t.Fatalf("wake_end for a handed-over turn: %+v", got)
	}
}
