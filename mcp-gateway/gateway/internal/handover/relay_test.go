package handover

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The tests bind with a start and an end tool, as a host's chat binding
// does, and with thread metadata, as a thread-bound host does.
const (
	testStartTool    = "oa_test_session_start"
	testEndTool      = "oa_test_session_end"
	testThreadStart  = "oa_test_thread_start"
	testMainThread   = "01a1fdec-0000-7000-8000-000000000001"
	testWorkerThread = "01a1fdec-0000-7000-8000-000000000002"
	testOtherThread  = "01a1fdec-0000-7000-8000-000000000003"
)

var testThreadID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// testNames is a host with one agent app, titled Peer.
type testNames struct{}

func (testNames) AgentTitles() []string { return []string{"Peer"} }

func (testNames) AgentReceiver(label string) string {
	if strings.EqualFold(label, "peer") {
		return "oa-peer-integration"
	}
	return ""
}

func (testNames) AgentTitle(app string) (string, bool) {
	return "Peer", app == "oa-peer-integration"
}

// testOptions are a host's parts of a relay under test.
func testOptions() Options {
	return Options{Names: testNames{}, BindingTools: map[string]string{testStartTool: testEndTool},
		Thread: &ThreadBinding{Valid: testThreadID.MatchString, StartTool: testThreadStart}}
}

// testRelay is a relay with its records and no stdio.
func testRelay() *Relay {
	return &Relay{opts: testOptions(), starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

func rpcLine(id any, method string, params any) RPC {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	var message RPC
	_ = json.Unmarshal(raw, &message)
	return message
}

func resultLine(id any, result *mcp.CallToolResult) []byte {
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	return append(raw, '\n')
}

// The binding a successor receives is the latest start the local helper
// answered observed; an ended association is dropped and a retired one is
// never replayed again. Send answers keep or settle uncertainty.
func TestAgentResultOutcomePreservesMCPDecoding(t *testing.T) {
	for _, test := range []struct {
		name, result string
		outcome      string
		failed       bool
	}{
		{"structured takes precedence", `{"structuredContent":{"outcome":"refused"},"content":[{"text":"{\"outcome\":\"observed\"}"}]}`, "refused", false},
		{"structured error", `{"isError":true,"structuredContent":{"outcome":"observed"}}`, "observed", true},
		{"empty structured falls back", `{"structuredContent":{"outcome":""},"content":[{"text":"{\"outcome\":\"observed\"}"}]}`, "observed", false},
		{"malformed first text", `{"isError":true,"content":[{"text":"{"},{"text":"{\"outcome\":\"observed\"}"}]}`, "", true},
		{"malformed structured rejects envelope", `{"isError":true,"structuredContent":{"outcome":5},"content":[{"text":"{\"outcome\":\"observed\"}"}]}`, "", false},
		{"malformed content rejects envelope", `{"isError":true,"structuredContent":{"outcome":"observed"},"content":[{"text":5}]}`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			outcome, failed := resultOutcome(json.RawMessage(test.result))
			if outcome != test.outcome || failed != test.failed {
				t.Fatalf("outcome %q, failed %t; want %q, %t", outcome, failed, test.outcome, test.failed)
			}
		})
	}
}

func TestAgentStdioRecordsObservedBindingAndUncertainSends(t *testing.T) {
	s := testRelay()
	s.recordHost(rpcLine(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}))
	s.recordHost(rpcLine(2, "tools/call", map[string]any{"name": testStartTool, "arguments": map[string]any{"chat_title": "a"}}))
	if s.binding != nil || !strings.Contains(string(s.initialize), "2025-06-18") {
		t.Fatal("a start was kept before its answer", string(s.binding))
	}
	s.observeLocal(resultLine(2, &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unavailable"}`}}}))
	if s.binding != nil {
		t.Fatal("an unavailable start became the binding")
	}
	s.recordHost(rpcLine("b", "tools/call", map[string]any{"name": testStartTool, "arguments": map[string]any{"chat_title": "b"}}))
	s.observeLocal(resultLine("b", &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))
	if !strings.Contains(string(s.binding), `"chat_title":"b"`) {
		t.Fatal("an observed start was not kept", string(s.binding))
	}
	s.recordHost(rpcLine(3, "tools/call", map[string]any{"name": testEndTool, "arguments": map[string]any{}}))
	if s.binding != nil || s.noReplay {
		t.Fatal("an ended association would be replayed")
	}
	s.recordHost(rpcLine(4, "tools/call", map[string]any{"name": testEndTool, "arguments": map[string]any{"retire": true}}))
	s.recordHost(rpcLine(5, "tools/call", map[string]any{"name": testStartTool, "arguments": map[string]any{}}))
	s.observeLocal(resultLine(5, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))
	if s.binding != nil || !s.noReplay {
		t.Fatal("a retired association was kept for replay")
	}
	send := map[string]any{"name": gateway.ToolMessagesSend, "arguments": map[string]any{"receiver": "peer", "body": "x"}}
	s.recordHost(rpcLine(6, "tools/call", send))
	s.observeLocal(resultLine(6, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unknown"}`}, &mcp.TextContent{Text: gateway.SendUncertainLead + "; call again."}}}))
	params, _ := json.Marshal(map[string]any{"name": gateway.ToolMessagesSend, "arguments": map[string]any{"receiver": "peer", "body": "x"}})
	if !s.uncertainSend(params) {
		t.Fatal("an uncertain one-call send was not kept under its receiver word")
	}
	s.recordHost(rpcLine(7, "tools/call", send))
	s.observeLocal(resultLine(7, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unavailable","next":"Nothing was sent."}`}}}))
	if s.uncertainSend(params) {
		t.Fatal("a Prepare refusal kept the send uncertain")
	}
}

// A switch that begins between a Send's host line and its call keeps it
// certain: the call waits for the successor and is sent once. A Send the
// local server runs at the switch is uncertain after it, and a late local
// answer still settles it.
func TestAgentStdioSwitchKeepsOnlyRunningSendsUncertain(t *testing.T) {
	s := testRelay()
	send := map[string]any{"name": gateway.ToolMessagesSend, "arguments": map[string]any{"receiver": "peer", "body": "pending"}}
	params, _ := json.Marshal(send)
	markPending := func() {
		s.recMu.Lock()
		s.keepPendingSendsUncertainLocked()
		s.recMu.Unlock()
	}
	s.recordHost(rpcLine(1, "tools/call", send))
	markPending()
	if s.uncertainSend(params) {
		t.Fatal("a send that had not run was uncertain after the switch began")
	}
	release := s.SendRunsLocally(params)
	markPending()
	release()
	if !s.uncertainSend(params) {
		t.Fatal("a send running locally at the switch was not kept uncertain")
	}
	s.observeLocal(resultLine(1, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"sent"}`}}}))
	if s.uncertainSend(params) {
		t.Fatal("a late sent answer did not settle the send")
	}
}

func TestAgentHandoverToolListenKeepsAcknowledgedRequest(t *testing.T) {
	const id = 17
	ack := func(id any, tools bool) []byte {
		raw, err := json.Marshal(rpcLine(nil, subscribeAck, map[string]any{
			"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
			"notifications": map[string]bool{"toolsListChanged": tools},
		}))
		if err != nil {
			t.Fatal(err)
		}
		return append(raw, '\n')
	}
	s := testRelay()
	s.recordHost(rpcLine(id, subscribeListen, map[string]any{
		"_meta":         map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28"},
		"notifications": map[string]bool{"toolsListChanged": true, "resourcesListChanged": true},
	}))
	s.observeLocal(ack("17", true))
	if listen, ambiguous := s.toolListenLocked(); listen != nil || !ambiguous {
		t.Fatal("an acknowledgment with a differently typed ID was accepted")
	}
	s.observeLocal(ack(id, true))
	listen, ambiguous := s.toolListenLocked()
	if listen == nil || ambiguous {
		t.Fatal("the exact tool subscription was not retained")
	}
	var replay bytes.Buffer
	successor := &Successor{In: nopCloser{&replay}}
	refused := bufio.NewReader(bytes.NewReader(ack(id, false)))
	if err := replayToolListen(testCaller(t), successor, refused, listen, nil); err == nil {
		t.Fatal("the successor's refusal qualified the subscription")
	}
	replay.Reset()
	next := bufio.NewReader(bytes.NewReader(append(ack("17", true), ack(id, true)...)))
	if err := replayToolListen(testCaller(t), successor, next, listen, nil); err != nil {
		t.Fatal(err)
	}
	var sent RPC
	if err := json.Unmarshal(replay.Bytes(), &sent); err != nil || sent.Method != subscribeListen || string(sent.ID) != "17" ||
		strings.Contains(string(sent.Params), "resourcesListChanged") || !strings.Contains(string(sent.Params), "2026-07-28") {
		t.Fatalf("replay changed the accepted request: %+v, %v", sent, err)
	}
	var reset RPC
	if err := json.Unmarshal(toolListReset(listen), &reset); err != nil {
		t.Fatal(err)
	}
	if key, _ := toolNotification(reset); key != "17" || reset.Method != "notifications/tools/list_changed" {
		t.Fatalf("reset did not use the acknowledged numeric ID: %+v", reset)
	}
	s.transferredToolListen = "17"
	terminal := []byte(`{"jsonrpc":"2.0","id":17,"result":{}}`)
	if s.observeLocal(terminal) || !toolListenReply(terminal, "17") {
		t.Fatal("the old listener can end the successor's request or its own terminal cannot pass")
	}
	s.transferredToolListen = ""
	s.cancelToolListen(rpcLine(nil, "notifications/cancelled", map[string]any{"requestId": id}).Params)
	if listen, ambiguous := s.toolListenLocked(); listen != nil || ambiguous {
		t.Fatal("a cancelled subscription remained eligible for replay")
	}
}

type replayPipeProbe struct {
	io.WriteCloser
	entered, returned chan struct{}
}

func (w replayPipeProbe) Write(p []byte) (int, error) {
	close(w.entered)
	defer close(w.returned)
	return w.WriteCloser.Write(p)
}

func TestAgentHandoverToolListenAbortKeepsLocalRoute(t *testing.T) {
	for _, mode := range []string{"nonreader-cancel", "caller-context", "missing-ack-exit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testCaller(t)
			fromHost, toHelper := io.Pipe()
			fromHelper, toChild := io.Pipe()
			fromChild, toParent := io.Pipe()
			t.Cleanup(func() {
				_ = toHelper.Close()
				_ = fromHelper.Close()
				_ = toParent.Close()
			})
			probe := replayPipeProbe{WriteCloser: toChild, entered: make(chan struct{}), returned: make(chan struct{})}
			exited := make(chan struct{})
			var stops atomic.Int32
			s := New(fromHost, io.Discard, Options{Names: testNames{}, Launch: func(context.Context) (*Successor, error) {
				return &Successor{In: pingAnswerer{probe, toParent}, Out: fromChild, Exited: exited, Stop: func() {
					stops.Add(1)
					_ = fromHelper.Close()
					_ = toParent.Close()
				}}, nil
			}})
			local := make(chan RPC, 2)
			localDone := make(chan struct{})
			go func() {
				defer close(localDone)
				lines := bufio.NewScanner(s.localIn)
				for lines.Scan() {
					var frame RPC
					if json.Unmarshal(lines.Bytes(), &frame) == nil {
						local <- frame
					}
				}
			}()
			// Close both the fixture's old host and local ends on failure.
			t.Cleanup(func() {
				_ = toHelper.Close()
				_ = s.localIn.Close()
				<-localDone
			})
			childRead := make(chan error, 1)
			if mode == "missing-ack-exit" {
				go func() {
					_, err := bufio.NewReader(fromHelper).ReadString('\n')
					childRead <- err
				}()
			}
			const id = 21
			s.recordHost(rpcLine(id, subscribeListen, map[string]any{
				"_meta":         map[string]string{"io.modelcontextprotocol/protocolVersion": "2026-07-28"},
				"notifications": map[string]bool{"toolsListChanged": true},
			}))
			ack, err := json.Marshal(rpcLine(nil, subscribeAck, map[string]any{
				"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
				"notifications": map[string]bool{"toolsListChanged": true},
			}))
			if err != nil {
				t.Fatal(err)
			}
			s.observeLocal(ack)
			caller, cancelCaller := context.WithCancel(ctx)
			defer cancelCaller()
			result := make(chan error, 1)
			go func() { result <- s.HandOver(caller) }()
			select {
			case <-probe.entered:
			case <-ctx.Done():
				t.Fatal("the replay never began its actual pipe write")
			}
			if mode == "missing-ack-exit" {
				select {
				case err := <-childRead:
					if err != nil {
						t.Fatal("the child did not take the whole replay", err)
					}
				case <-ctx.Done():
					t.Fatal("the child did not read the replay")
				}
			}
			writeHost := func(frame string) {
				t.Helper()
				written := make(chan error, 1)
				go func() { _, err := io.WriteString(toHelper, frame+"\n"); written <- err }()
				select {
				case err := <-written:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("host input did not resume")
				}
			}
			var want error
			switch mode {
			case "nonreader-cancel":
				want = context.Canceled
				writeHost(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":21}}`)
			case "caller-context":
				// The caller's wait ends; the hand-over goes on until the
				// successor's exit.
				cancelCaller()
				select {
				case err := <-result:
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("the caller's wait ended with %v, want its cancellation", err)
					}
				case <-ctx.Done():
					t.Fatal("the caller's wait did not end at its cancellation")
				}
				if stops.Load() != 0 {
					t.Fatal("the caller's cancellation stopped the successor")
				}
				attempt := s.runningAttempt()
				close(exited)
				want = errReplayExit
				go func() { <-attempt.done; result <- attempt.err }()
			default:
				close(exited)
				want = errReplayExit
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("handover ended with %v, want %v", err, want)
				}
			case <-ctx.Done():
				t.Fatal("the blocked replay did not abort")
			}
			select {
			case <-probe.returned:
			default:
				t.Fatal("the handover returned before its replay write joined")
			}
			if s.HandedOver() || stops.Load() != 1 {
				t.Fatalf("aborted handover replaced the old route or stopped the child %d times", stops.Load())
			}
			if mode == "nonreader-cancel" {
				select {
				case got := <-local:
					if got.Method != "notifications/cancelled" || string(got.Params) != `{"requestId":21}` {
						t.Fatalf("cancellation did not reach its original owner: %+v", got)
					}
				case <-ctx.Done():
					t.Fatal("the original route did not receive cancellation")
				}
			}
			writeHost(`{"jsonrpc":"2.0","id":22,"method":"tools/list"}`)
			select {
			case got := <-local:
				if got.Method != "tools/list" || string(got.ID) != "22" {
					t.Fatalf("unexpected frame on original route after rollback: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("the original route stopped receiving after rollback")
			}
		})
	}
}

// A host call during a switch answers at once; a line longer than the limit
// from the successor is dropped.
func TestAgentStdioSwitchingPassesCallsAndLineLimit(t *testing.T) {
	var out bytes.Buffer
	fromHost, local := io.Pipe()
	s := testRelay()
	s.hostOut, s.local = &out, local
	// While the switch launches and replays, the call reaches the local
	// server, whose moved-image route waits for the successor.
	s.switching.Store(true)
	call := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"oa_messages_send","arguments":{}}}` + "\n"
	go hostLineWriter{s}.Write([]byte(call))
	got, err := bufio.NewReader(fromHost).ReadString('\n')
	if err != nil || got != call || out.Len() != 0 {
		t.Fatal("a call during the switch did not reach the local server", got, err, out.String())
	}
	long := append(bytes.Repeat([]byte("x"), LineLimit+10), '\n')
	reader := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(long), strings.NewReader("{\"ok\":1}\n")), 64<<10)
	if line, err := readLine(reader); line != nil || err != nil {
		t.Fatal("an overlong line passed", len(line), err)
	}
	if line, err := readLine(reader); string(line) != "{\"ok\":1}\n" || err != nil {
		t.Fatal(string(line), err)
	}
}

// A host request written after the successor stopped reading ends with a
// JSON-RPC error response carrying its id, and the line is logged. A host
// notification has no response and is logged.
func TestAgentHandoverStoppedSuccessorAnswersHostRequest(t *testing.T) {
	fromHost, toHelper := io.Pipe()
	fromHelper, toHost := io.Pipe()
	successorIn, toSuccessor := io.Pipe()
	fromSuccessor, successorOut := io.Pipe()
	t.Cleanup(func() { _ = toHelper.Close(); _ = successorOut.Close(); _ = fromHelper.Close() })
	reports := make(chan string, 8)
	report := func(problem string) { reports <- problem }
	stdio := New(fromHost, toHost, Options{Report: report, Names: testNames{}, Launch: func(context.Context) (*Successor, error) {
		return &Successor{In: pingAnswerer{toSuccessor, successorOut}, Out: fromSuccessor, Stop: func() { _ = toSuccessor.Close() }}, nil
	}})
	replies := make(chan RPC, 8)
	go func() {
		lines := bufio.NewScanner(fromHelper)
		for lines.Scan() {
			var reply RPC
			if json.Unmarshal(lines.Bytes(), &reply) == nil {
				replies <- reply
			}
		}
		close(replies)
	}()
	next := func(step string) RPC {
		t.Helper()
		select {
		case reply, ok := <-replies:
			if !ok {
				t.Fatalf("%s: the host's stdout closed", step)
			}
			return reply
		case <-time.After(testBound(t)):
			t.Fatalf("%s: no line reached the host", step)
		}
		return RPC{}
	}
	write := func(line string) {
		t.Helper()
		if _, err := io.WriteString(toHelper, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	// The local server reads the host's first line, which the relay recorded
	// before passing it on.
	local := bufio.NewReader(stdio.localIn)
	if _, err := local.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, local) }()
	if err := stdio.HandOver(testCaller(t)); err != nil {
		t.Fatal(err)
	}
	if changed := next("tools changed"); changed.Method != "notifications/tools/list_changed" {
		t.Fatalf("the host read %+v", changed)
	}
	// The successor stops reading.
	_ = successorIn.Close()
	write(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	write(`{"jsonrpc":"2.0","id":"lost-1","method":"tools/call","params":{"name":"oa_models_list","arguments":{}}}`)
	answer := next("the lost request's answer")
	var fault struct {
		Code    int64  `json:"code"`
		Message string `json:"message"`
	}
	if string(answer.ID) != `"lost-1"` || json.Unmarshal(answer.Error, &fault) != nil || fault.Code != -32603 || !strings.HasPrefix(fault.Message, successorLostSentence) {
		t.Fatalf("the host read id %s error %s", answer.ID, answer.Error)
	}
	// The relay logs each line it answered, the request after its answer.
	for _, want := range []string{"was not delivered", successorLostSentence} {
		select {
		case logged := <-reports:
			if !strings.Contains(logged, want) {
				t.Fatalf("logged %q, want %q", logged, want)
			}
		case <-time.After(testBound(t)):
			t.Fatalf("no log line for %q", want)
		}
	}
}

// The relay keeps the distinct valid threads of host requests, newest last
// and bounded, and replays the newest one proven top-level.
func TestAgentStdioKeepsNewestHostThreads(t *testing.T) {
	s := testRelay()
	call := func(id int, thread any) {
		s.recordHost(rpcLine(id, "tools/call", map[string]any{"name": gateway.ToolModels, "arguments": map[string]any{}, "_meta": map[string]any{"threadId": thread}}))
	}
	call(1, testMainThread)
	call(2, testWorkerThread)
	call(3, 5)
	call(4, "not-a-thread")
	s.recordHost(rpcLine(5, "tools/call", map[string]any{"name": gateway.ToolModels, "arguments": map[string]any{"threadId": testMainThread}}))
	if fmt.Sprint(s.threads) != fmt.Sprint([]string{testMainThread, testWorkerThread}) {
		t.Fatal("host threads", s.threads)
	}
	s.opts.Thread.TopLevel = func(thread string) bool { return thread == testMainThread }
	if got := s.handoverThread("", s.threads); got != testMainThread {
		t.Fatal("the newest top-level thread was not chosen", got)
	}
	s.opts.Thread.TopLevel = func(string) bool { return false }
	if got := s.handoverThread("", s.threads); got != "" {
		t.Fatal("an unproven thread was chosen", got)
	}
	if got := s.handoverThread(testOtherThread, s.threads); got != testOtherThread {
		t.Fatal("the bound thread was not chosen", got)
	}
	call(6, testMainThread)
	if s.threads[len(s.threads)-1] != testMainThread || len(s.threads) != 2 {
		t.Fatal("a repeated thread did not become the newest", s.threads)
	}
	for n := range 2 * threadMemory {
		call(10+n, fmt.Sprintf("%08x-0000-4000-8000-%012x", n, n))
	}
	if newest := fmt.Sprintf("%08x-0000-4000-8000-%012x", 2*threadMemory-1, 2*threadMemory-1); len(s.threads) != threadMemory || s.threads[len(s.threads)-1] != newest {
		t.Fatal("host threads are not bounded newest last", s.threads)
	}
}

// A successor that keeps its stdout open never pins the host's end: the host
// closing stdin closes the successor's stdin and ends the local server.
func TestHostEndDoesNotWaitForOpenSuccessor(t *testing.T) {
	fromHost, hostWriter := io.Pipe()
	stdio := New(fromHost, io.Discard, Options{})
	successorIn, toSuccessor := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, successorIn) }()
	// The successor's stdout stays open for the whole test.
	stdio.routeMu.Lock()
	stdio.successor = toSuccessor
	stdio.routeMu.Unlock()
	if err := hostWriter.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stdio.hostDone:
	case <-testCaller(t).Done():
		t.Fatal("an open successor pinned the host's end")
	}
	if _, err := io.ReadAll(stdio.localIn); err != nil {
		t.Fatal("the local server did not end with the host", err)
	}
	if _, err := toSuccessor.Write([]byte("{}\n")); err == nil {
		t.Fatal("the successor's stdin stayed open after the host ended")
	}
}

func TestSuccessorEOFBetweenAckAndSwap(t *testing.T) {
	assertSuccessorCannotSwap(t, func(ctx context.Context, s *Relay, toHelper *io.PipeWriter) {
		_ = toHelper.Close()
		select {
		case <-s.inputEnded:
		case <-ctx.Done():
			t.Fatal("old host EOF was not observed")
		}
	})
}

func TestSuccessorDisplacedBindingBetweenAckAndSwap(t *testing.T) {
	t.Run("late-start", func(t *testing.T) {
		assertSuccessorCannotSwap(t, func(_ context.Context, s *Relay, _ *io.PipeWriter) {
			s.observeLocal(resultLine(41, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))
		})
	})
	t.Run("final-refusal", func(t *testing.T) {
		assertSuccessorCannotSwap(t, func(_ context.Context, s *Relay, _ *io.PipeWriter) {
			s.NoteFinalRefusal(func() bool { return false })
		})
	})
}

func assertSuccessorCannotSwap(t *testing.T, displace func(context.Context, *Relay, *io.PipeWriter)) {
	t.Helper()
	ctx := testCaller(t)
	in, childIn := net.Pipe()
	out, childOut := net.Pipe()
	defer func() {
		_ = in.Close()
		_ = out.Close()
		_ = childIn.Close()
		_ = childOut.Close()
	}()
	ackMatched := make(chan struct{})
	stopped := make(chan struct{})
	cleared := 0
	successor := &Successor{In: pingAnswerer{in, childOut}, Out: out, Stop: func() { close(stopped) },
		ReplayDeadline: func(deadline time.Time) error {
			err := errors.Join(in.SetWriteDeadline(deadline), out.SetReadDeadline(deadline))
			// The ping's answer clears the deadline first, the
			// acknowledgment second.
			if err == nil && deadline.IsZero() {
				if cleared++; cleared == 2 {
					close(ackMatched)
				}
			}
			return err
		}}
	fromHost, toHelper := io.Pipe()
	defer toHelper.Close()
	opts := testOptions()
	opts.Launch = func(context.Context) (*Successor, error) { return successor, nil }
	s := New(fromHost, io.Discard, opts)
	defer s.localIn.Close()
	s.recordHost(rpcLine(41, "tools/call", map[string]any{"name": testStartTool, "arguments": map[string]any{}}))
	const id = 42
	s.recordHost(rpcLine(id, subscribeListen, map[string]any{"notifications": map[string]bool{"toolsListChanged": true}}))
	ack, err := json.Marshal(rpcLine(nil, subscribeAck, map[string]any{
		"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
		"notifications": map[string]bool{"toolsListChanged": true},
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.observeLocal(ack)
	peer := make(chan error, 1)
	go func() {
		// The successor acknowledges after the first replayed line and keeps
		// reading, as an operating-system pipe buffers the rest.
		lines := bufio.NewReader(childIn)
		_, err := lines.ReadString('\n')
		if err == nil {
			_, err = childOut.Write(append(ack, '\n'))
		}
		peer <- err
		_, _ = io.Copy(io.Discard, lines)
	}()
	s.outMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.outMu.Unlock()
		}
	}()
	result := make(chan error, 1)
	go func() { result <- s.HandOver(ctx) }()
	select {
	case <-ackMatched:
	case <-ctx.Done():
		t.Fatal("never matched successor acknowledgment")
	}
	displace(ctx, s, toHelper)
	s.outMu.Unlock()
	locked = false
	select {
	case err := <-result:
		if err == nil || s.HandedOver() {
			t.Fatal("the changed host state did not fence the acknowledged successor")
		}
	case <-ctx.Done():
		t.Fatal("the displaced successor did not finish rollback")
	}
	if err := <-peer; err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	default:
		t.Fatal("the uncommitted successor stayed open")
	}
}
