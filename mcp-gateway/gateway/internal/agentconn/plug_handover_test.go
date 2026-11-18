package agentconn

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	facademessages "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/personfolders"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// A plug's successor receives the binding call the plug's former-names
// table gives, read from data; a start carrying a headers watch belongs to
// the old process and is not replayed.
func TestHandOverReplaysFormerBindingFromData(t *testing.T) {
	const application = "oa-opencode-integration"
	former := gateway.MessagesBoxFormerToolNames(integrations.NameOf(application))
	if len(former) == 0 {
		t.Fatal("the fixture app has no former-name row")
	}
	binding := plugBindingTools(application, false)
	if binding[former[0]] != ToolChatEnd || binding[ToolChatStart] != ToolChatEnd {
		t.Fatalf("binding calls %v lack oa_chat_start or the former row %s", binding, former[0])
	}
	var mu sync.Mutex
	var received []string
	launch := func(context.Context) (*handover.Successor, error) {
		successorIn, toSuccessor := io.Pipe()
		fromSuccessor, successorOut := io.Pipe()
		exited := make(chan struct{})
		go func() {
			defer successorOut.Close()
			lines := bufio.NewReader(successorIn)
			for {
				line, err := lines.ReadBytes('\n')
				if err != nil {
					return
				}
				mu.Lock()
				received = append(received, string(line))
				mu.Unlock()
				var request handover.RPC
				if json.Unmarshal(line, &request) != nil || len(request.ID) == 0 {
					continue
				}
				result := `{"content":[{"type":"text","text":"{\"outcome\":\"observed\"}"}]}`
				if request.Method == "initialize" {
					result = `{"protocolVersion":"2025-06-18","capabilities":{}}`
				}
				_, _ = successorOut.Write([]byte(`{"jsonrpc":"2.0","id":` + string(request.ID) + `,"result":` + result + "}\n"))
			}
		}()
		var once sync.Once
		return &handover.Successor{In: toSuccessor, Out: fromSuccessor, Exited: exited, Retired: exited, Stop: func() {
			once.Do(func() { close(exited) })
			_ = successorIn.Close()
		}}, nil
	}
	hostIn, host := io.Pipe()
	defer host.Close()
	s := newAgentStdioBinding(hostIn, io.Discard, nil, launch, func() bool { return true }, binding, plugPrivateStart)
	local := bufio.NewReader(s.Transport().Reader)
	answer := func(line string, result string) {
		go func() { _, _ = io.WriteString(host, line+"\n") }()
		got, err := local.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		var request handover.RPC
		if err := json.Unmarshal([]byte(got), &request); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Transport().Writer.Write([]byte(`{"jsonrpc":"2.0","id":` + string(request.ID) + `,"result":` + result + "}\n")); err != nil {
			t.Fatal(err)
		}
	}
	observed := `{"content":[{"type":"text","text":"{\"outcome\":\"observed\"}"}]}`
	answer(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, `{"protocolVersion":"2025-06-18","capabilities":{}}`)
	answer(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"`+former[0]+`","arguments":{"session_id":"former-chat"}}}`, observed)
	answer(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"oa_chat_start","arguments":{"adapter_key":"k","headers_watch":{"watch":"w"}}}}`, observed)
	if err := s.HandOver(testCaller(t)); err != nil || !s.HandedOver() {
		t.Fatal("the hand-over did not complete", err)
	}
	mu.Lock()
	all := strings.Join(received, "")
	mu.Unlock()
	if !strings.Contains(all, former[0]) || !strings.Contains(all, "former-chat") {
		t.Fatalf("the successor did not receive the former-name start: %s", all)
	}
	if strings.Contains(all, "headers_watch") {
		t.Fatalf("the successor received the headers watch start: %s", all)
	}
}

// A plug's successor answers the hand-over's ping only once the runtime
// admitted it: refused, the switch does not commit and the old process
// keeps the host; admitted, it commits. Both for a host that sends
// initialize and for one on a protocol without it.
func TestHandOverCommitsOnlyOnSuccessorAdmission(t *testing.T) {
	for _, initialize := range []bool{true, false} {
		for _, refused := range []bool{true, false} {
			t.Run(fmt.Sprintf("initialize=%v/refused=%v", initialize, refused), func(t *testing.T) {
				handOverToPlugSuccessor(t, initialize, refused)
			})
		}
	}
}

func handOverToPlugSuccessor(t *testing.T, initialize, refused bool) {
	launch := func(context.Context) (*handover.Successor, error) {
		successorIn, toSuccessor := io.Pipe()
		fromSuccessor, successorOut := io.Pipe()
		exited := make(chan struct{})
		next := newAgentStdioBinding(successorIn, successorOut, nil, nil, nil, plugBindingTools("fixture-plug", false), plugPrivateStart)
		next.firstPresence = newFirstPresence()
		go func() {
			// The successor's own MCP server answers every request.
			lines := bufio.NewReader(next.Transport().Reader)
			for {
				line, err := lines.ReadBytes('\n')
				if err != nil {
					return
				}
				var request handover.RPC
				if json.Unmarshal(line, &request) == nil && len(request.ID) != 0 {
					_, _ = next.Transport().Writer.Write([]byte(`{"jsonrpc":"2.0","id":` + string(request.ID) + `,"result":{}}` + "\n"))
				}
			}
		}()
		if refused {
			next.firstPresence.settle(errors.New("forbidden: signed_source"))
		} else {
			next.firstPresence.settle(nil)
		}
		var once sync.Once
		return &handover.Successor{In: toSuccessor, Out: fromSuccessor, Exited: exited, Retired: exited, Stop: func() {
			once.Do(func() { close(exited) })
			_ = successorIn.Close()
			_ = successorOut.Close()
		}}, nil
	}
	hostIn, host := io.Pipe()
	defer host.Close()
	s := newAgentStdioBinding(hostIn, io.Discard, nil, launch, func() bool { return true }, plugBindingTools("fixture-plug", false), plugPrivateStart)
	local := bufio.NewReader(s.Transport().Reader)
	first := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	if !initialize {
		first = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`
	}
	go func() { _, _ = io.WriteString(host, first+"\n") }()
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	err := s.HandOver(testCaller(t))
	if refused {
		if err == nil || s.HandedOver() || !strings.Contains(err.Error(), "signed_source") {
			t.Fatal("a refused successor took the chat", err)
		}
		return
	}
	if err != nil || !s.HandedOver() {
		t.Fatal("an admitted successor did not take the chat", err)
	}
}

// plugSuccessorFixture is a successor process: its relay holds replayed
// requests until settle decides its first presence, and its own server
// answers every request it lets through.
func plugSuccessorFixture(settle func(*firstPresence)) (*handover.Successor, <-chan struct{}) {
	successorIn, toSuccessor := io.Pipe()
	fromSuccessor, successorOut := io.Pipe()
	exited := make(chan struct{})
	next := newAgentStdioBinding(successorIn, successorOut, nil, nil, nil, plugBindingTools("fixture-plug", false), plugPrivateStart)
	next.firstPresence = newFirstPresence()
	go func() {
		lines := bufio.NewReader(next.Transport().Reader)
		for {
			line, err := lines.ReadBytes('\n')
			if err != nil {
				return
			}
			var request handover.RPC
			if json.Unmarshal(line, &request) == nil && len(request.ID) != 0 {
				_, _ = next.Transport().Writer.Write([]byte(`{"jsonrpc":"2.0","id":` + string(request.ID) + `,"result":{}}` + "\n"))
			}
		}
	}()
	settle(next.firstPresence)
	var once sync.Once
	return &handover.Successor{In: toSuccessor, Out: fromSuccessor, Exited: exited, Retired: exited, Stop: func() {
		once.Do(func() { close(exited) })
		_ = successorIn.Close()
		_ = successorOut.Close()
	}}, exited
}

// A successor whose first presence never settles holds the watch's
// hand-over only for the admission wait. The chat stays with the old
// program, the successor is ended, and the next published version is tried.
func TestImageWatchEndsSuccessorThatNeverSettles(t *testing.T) {
	saved := agentToolAdmissionWait
	agentToolAdmissionWait = testBound(t) / 100
	t.Cleanup(func() { agentToolAdmissionWait = saved })
	program := filepath.Join(t.TempDir(), "fixture-plug.exe")
	if err := os.WriteFile(program, []byte("release N+1"), 0o600); err != nil {
		t.Fatal(err)
	}
	launches := make(chan (<-chan struct{}), 2)
	var count int
	var mu sync.Mutex
	launch := func(context.Context) (*handover.Successor, error) {
		mu.Lock()
		count++
		first := count == 1
		mu.Unlock()
		successor, exited := plugSuccessorFixture(func(p *firstPresence) {
			if !first {
				p.settle(nil)
			}
		})
		launches <- exited
		return successor, nil
	}
	hostIn, host := io.Pipe()
	defer host.Close()
	s := newAgentStdioBinding(hostIn, io.Discard, nil, launch, func() bool { return true }, plugBindingTools("fixture-plug", false), plugPrivateStart)
	s.plug = true
	local := bufio.NewReader(s.Transport().Reader)
	go func() {
		_, _ = io.WriteString(host, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
	}()
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	ctx := testCaller(t)
	watched, stop := context.WithCancel(ctx)
	defer stop()
	go watchNativeAgentHandover(watched, s, program, nil, nil)
	var first <-chan struct{}
	select {
	case first = <-launches:
	case <-ctx.Done():
		t.Fatal("the watch started no successor")
	}
	select {
	case <-first:
	case <-ctx.Done():
		t.Fatal("a successor that never settled was not ended")
	}
	if s.HandedOver() {
		t.Fatal("an unsettled successor took the chat")
	}
	// The old program still serves the host.
	go func() {
		_, _ = io.WriteString(host, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`+"\n")
	}()
	if line, err := local.ReadString('\n'); err != nil || !strings.Contains(line, `"id":2`) {
		t.Fatal("the old program lost the chat", line, err)
	}
	// A later version at the same path is tried.
	replacement := program + ".new"
	if err := os.WriteFile(replacement, []byte("release N+2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, program); err != nil {
		t.Fatal(err)
	}
	select {
	case <-launches:
	case <-ctx.Done():
		t.Fatal("the next version was not tried")
	}
	for !s.HandedOver() {
		select {
		case <-ctx.Done():
			t.Fatal("the next version did not take the chat")
		default:
			runtime.Gosched()
		}
	}
}

// A plug's first presence gets an outcome on every path its supervisor
// takes, so a predecessor waiting on it is never held without end. A chat
// receiver's outcome leaves the connection's first presence alone.
func TestFirstPresenceSettlesOnEveryLoss(t *testing.T) {
	invalid := &chatpresence.InboxOutcomeError{Outcome: facademessages.OutcomeInvalid}
	for name, cause := range map[string]error{
		"plain_retry":     errors.New("the runtime pipe was reset"),
		"refused_retry":   invalid,
		"legacy_replaced": errAgentChatLegacyReplaced,
	} {
		for _, receiver := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/receiver=%v", name, receiver), func(t *testing.T) {
				stdio := &agentStdio{firstPresence: newFirstPresence()}
				setProcessAgentStdio(stdio)
				t.Cleanup(func() { setProcessAgentStdio(nil) })
				status := &messagesInboxStatus{admission: newAgentToolAdmission(), chatReceiver: receiver}
				ctx, cancel := context.WithCancel(testCaller(t))
				defer cancel()
				attempts := make(chan struct{})
				done := make(chan struct{})
				elapsed := make(chan time.Time)
				close(elapsed)
				go func() {
					defer close(done)
					superviseAgentPresence(ctx, func(context.Context, func(string), bool, func()) error {
						select {
						case attempts <- struct{}{}:
						case <-ctx.Done():
						}
						return cause
					}, status, func(time.Duration) <-chan time.Time { return elapsed }, time.Now)
				}()
				if receiver {
					// The second attempt, or the supervisor's end, comes after
					// the first loss was handled.
					<-attempts
					select {
					case <-attempts:
					case <-done:
					case <-ctx.Done():
						t.Fatal("the supervisor stopped after one loss")
					}
					select {
					case <-stdio.firstPresence.done:
						t.Fatal("a chat receiver's loss settled the connection's first presence")
					default:
					}
				} else {
					go func() {
						for {
							select {
							case <-attempts:
							case <-done:
								return
							}
						}
					}()
					select {
					case <-stdio.firstPresence.done:
					case <-ctx.Done():
						t.Fatal("the first presence never got an outcome")
					}
					if stdio.firstPresence.err == nil {
						t.Fatal("a loss settled the first presence as admitted")
					}
				}
				cancel()
				<-done
			})
		}
	}
}

// A final refusal of one chat's receiver leaves the connection's first
// presence to the connection's own outcome.
func TestOtherChatsFinalRefusalLeavesHandOver(t *testing.T) {
	hostIn, host := io.Pipe()
	defer host.Close()
	stdio := newAgentStdioBinding(hostIn, io.Discard, nil, func(context.Context) (*handover.Successor, error) {
		return nil, errors.New("unused")
	}, func() bool { return false }, plugBindingTools("fixture-plug", false), plugPrivateStart)
	stdio.firstPresence = newFirstPresence()
	setProcessAgentStdio(stdio)
	t.Cleanup(func() { setProcessAgentStdio(nil) })
	newChatReceiverAdmission().Refuse(errors.New("forbidden: another chat"), true)
	select {
	case <-stdio.firstPresence.done:
		t.Fatal("another chat's refusal settled this connection's first presence")
	default:
	}
	newAgentToolAdmission().Refuse(errors.New("forbidden: this program"), true)
	select {
	case <-stdio.firstPresence.done:
	default:
		t.Fatal("the connection's own final refusal did not settle its first presence")
	}
}

// After the successor takes the chat, the old process ends its presence
// and keeps serving only as the relay.
func TestHandOverEndsTheOldPresence(t *testing.T) {
	launch := func(context.Context) (*handover.Successor, error) {
		successor, _ := plugSuccessorFixture(func(p *firstPresence) { p.settle(nil) })
		return successor, nil
	}
	hostIn, host := io.Pipe()
	defer host.Close()
	s := newAgentStdioBinding(hostIn, io.Discard, nil, launch, func() bool { return true }, plugBindingTools("fixture-plug", false), plugPrivateStart)
	local := bufio.NewReader(s.Transport().Reader)
	go func() {
		_, _ = io.WriteString(host, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
	}()
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(withAgentStdio(testCaller(t), s))
	defer cancel()
	presenceEnded := make(chan struct{})
	serving := make(chan struct{})
	served := make(chan error, 1)
	go func() {
		served <- serveAgentConnection(ctx, func(presence context.Context) {
			<-presence.Done()
			close(presenceEnded)
		}, &agentMCPFixtureBackend{}, func(ctx context.Context, _ gateway.Backend) error {
			close(serving)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-serving
	if err := s.HandOver(ctx); err != nil || !s.HandedOver() {
		t.Fatal("the successor did not take the chat", err)
	}
	select {
	case <-presenceEnded:
	case <-ctx.Done():
		t.Fatal("the old process kept its presence after the hand-over")
	}
	select {
	case err := <-served:
		t.Fatal("the relay's process stopped serving", err)
	default:
	}
	cancel()
	<-served
}

type plugHostFixture struct{ owned bool }

func (plugHostFixture) ChatOf(context.Context, []byte) (facademessages.ChatBinding, error) {
	return facademessages.ChatBinding{}, errors.New("no chat")
}

func (h plugHostFixture) RuntimeOwned() bool { return h.owned }

// A plug relays from the path it started from, with its start's arguments
// and environment; a box chat the runtime started never hands over.
func TestHostChatStdioPicksProgramAndMode(t *testing.T) {
	mode, program, args, environ := hostChatStdio(plugHostFixture{}, "running.exe")
	if mode != agentStdioPlug || program != plugStart.program || program == "" || !slices.Equal(args, plugStart.args) || !slices.Equal(environ, plugStart.environ) {
		t.Fatalf("a plug relays as mode %d from %q with %v", mode, program, args)
	}
	mode, program, args, environ = hostChatStdio(plugHostFixture{owned: true}, "running.exe")
	if mode != agentStdioRuntimeOwned || program != "running.exe" || args != nil || environ != nil {
		t.Fatalf("a box chat relays as mode %d from %q with %v %v", mode, program, args, environ)
	}
	t.Cleanup(func() { setProcessAgentStdio(nil) })
	box := startAgentStdio(testCaller(t), program, nil, nil, nil, mode)
	if box.CanLaunch() || box.Request(testCaller(t)) || box.HandedOver() {
		t.Fatal("a box chat can hand its connection over")
	}
}

// The predecessor's ping reaches the successor before the successor's
// first presence has an outcome. The successor holds it, and answers it
// only once its presence is admitted, or refuses it with the reason.
func TestSuccessorHoldsTheReplayUntilItsPresenceSettles(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%v", refused), func(t *testing.T) {
			var presence *firstPresence
			successor, _ := plugSuccessorFixture(func(p *firstPresence) { presence = p })
			defer successor.Close()
			answers := make(chan string, 1)
			go func() {
				line, _ := bufio.NewReader(successor.Out).ReadString('\n')
				answers <- line
			}()
			ping := `{"jsonrpc":"2.0","id":"` + handover.ReplayIDPrefix + `2","method":"ping","params":{}}` + "\n"
			if _, err := io.WriteString(successor.In, ping); err != nil {
				t.Fatal(err)
			}
			select {
			case line := <-answers:
				t.Fatal("the successor answered before its presence settled", line)
			default:
			}
			if refused {
				presence.settle(errors.New("forbidden: signed_source"))
			} else {
				presence.settle(nil)
			}
			ctx := testCaller(t)
			select {
			case line := <-answers:
				if refused != strings.Contains(line, `"error"`) || refused && !strings.Contains(line, "signed_source") {
					t.Fatal("the held ping was answered", line)
				}
			case <-ctx.Done():
				t.Fatal("the held ping was never answered")
			}
		})
	}
}

// A successor the runtime refuses for good is tried once. Each refused try
// registers itself and so writes the enrollment mark file; a write that
// leaves the enrollment's revision and state as they were starts no new try.
// A real change of the enrollment does.
func TestImageWatchTriesRefusedSuccessorOnlyAfterEnrollmentChange(t *testing.T) {
	if err := personfolders.Under(t.TempDir(), t.Setenv); err != nil {
		t.Fatal(err)
	}
	marks, err := enrollmentMarkFolder()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(marks, 0o700); err != nil {
		t.Fatal(err)
	}
	markFile := filepath.Join(marks, "self-registered.json")
	program := filepath.Join(t.TempDir(), "fixture-plug.exe")
	if err := os.WriteFile(program, []byte("release N+1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	launches, reads, revision := 0, 0, "first"
	tried := make(chan struct{}, 16)
	launch := func(context.Context) (*handover.Successor, error) {
		mu.Lock()
		launches++
		mu.Unlock()
		successor, _ := plugSuccessorFixture(func(p *firstPresence) { p.settle(errors.New("forbidden: agent inbox")) })
		// The refused successor registered itself: the mark file is written.
		_ = os.WriteFile(markFile, []byte(`{}`), 0o600)
		select {
		case tried <- struct{}{}:
		default:
		}
		return successor, nil
	}
	read := func(context.Context, string) (applications.AgentEnrollmentResult, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		select {
		case tried <- struct{}{}:
		default:
		}
		return applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &applications.AgentEnrollment{
			Application: "fixture-plug", Revision: revision, State: applications.AgentEnrollmentStatePending}}, nil
	}
	counts := func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		return launches, reads
	}
	hostIn, host := io.Pipe()
	defer host.Close()
	s := newAgentStdioBinding(hostIn, io.Discard, nil, launch, func() bool { return true }, plugBindingTools("fixture-plug", false), plugPrivateStart)
	s.plug = true
	local := bufio.NewReader(s.Transport().Reader)
	go func() {
		_, _ = io.WriteString(host, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
	}()
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	ctx := testCaller(t)
	watched, stop := context.WithCancel(ctx)
	defer stop()
	go watchNativeAgentHandover(watched, s, program, read, nil)
	// waitAfter waits until the watch read the enrollment again after a
	// write, or launched again.
	waitAfter := func(launched, read int) {
		for {
			l, r := counts()
			if l > launched || r > read {
				return
			}
			select {
			case <-tried:
			case <-ctx.Done():
				t.Fatal("the watch neither read the enrollment nor tried again")
			}
		}
	}
	waitAfter(0, 0)
	for l, _ := counts(); l == 0; l, _ = counts() {
		select {
		case <-tried:
		case <-ctx.Done():
			t.Fatal("the watch started no successor")
		}
	}
	for i := range 3 {
		l, r := counts()
		if err := os.WriteFile(markFile, []byte(fmt.Sprintf(`{"write":%d}`, i)), 0o600); err != nil {
			t.Fatal(err)
		}
		waitAfter(l, r)
		if l, _ := counts(); l != 1 {
			t.Fatalf("a mark write with the same enrollment started try %d", l)
		}
	}
	mu.Lock()
	revision = "second"
	mu.Unlock()
	l, _ := counts()
	if err := os.WriteFile(markFile, []byte(`{"changed":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for now, _ := counts(); now == l; now, _ = counts() {
		select {
		case <-tried:
		case <-ctx.Done():
			t.Fatal("a changed enrollment was not tried")
		}
	}
}
