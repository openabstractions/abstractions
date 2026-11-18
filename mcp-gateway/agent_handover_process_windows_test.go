package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
	"golang.org/x/sys/windows"
)

// copyHelperImage writes this test binary, plus extra bytes, to to.
func copyHelperImage(t *testing.T, to string, extra ...byte) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err == nil && len(extra) != 0 {
		_, err = out.Write(extra)
	}
	if err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// publishHelperImage is Setup's update over a running helper: the running
// image is renamed aside, and the new connector, written beside it, is
// renamed into its path.
func publishHelperImage(t *testing.T, image string, extra ...byte) {
	t.Helper()
	if err := os.Rename(image, image+".0123456789abcdef.tmp.previous"); err != nil {
		t.Fatal(err)
	}
	completeHelperImagePublication(t, image, extra...)
}

func completeHelperImagePublication(t *testing.T, image string, extra ...byte) {
	t.Helper()
	staged := image + ".fedcba9876543210.tmp"
	copyHelperImage(t, staged, extra...)
	if err := os.Rename(staged, image); err != nil {
		t.Fatal(err)
	}
}

type processHost struct {
	t       *testing.T
	session *mcp.ClientSession
	exited  chan error
	state   string
	ctx     context.Context
	record  *hostRecord
}

// startProcessHelper runs image as a helper with env added, in its own
// folder, and connects one host session to it.
func startProcessHelper(t *testing.T, image string, env ...string) *processHost {
	t.Helper()
	return startProcessHelperWithArgs(t, image, nil, env...)
}

func startProcessHelperWithArgs(t *testing.T, image string, args []string, env ...string) *processHost {
	t.Helper()
	return startProcessHelperHost(t, image, args, "2025-11-25", nil, env...)
}

func startProcessHelperHost(t *testing.T, image string, args []string, protocol string, clientOptions *mcp.ClientOptions, env ...string) *processHost {
	t.Helper()
	state := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(state); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(image, append([]string{"--state-dir", state}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(append(os.Environ(), env...), "OA_HANDOVER_STATE="+state)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &processHost{t: t, exited: make(chan error, 1), state: state}
	go func() { p.exited <- cmd.Wait() }()
	p.ctx = testCaller(t)
	ctx := p.ctx
	reader := stdout
	if clientOptions != nil {
		p.record = &hostRecord{out: io.Discard}
		reader = struct {
			io.Reader
			io.Closer
		}{Reader: io.TeeReader(stdout, p.record), Closer: stdout}
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "agent-app", Version: "1"}, clientOptions).Connect(ctx, &mcp.IOTransport{Reader: reader, Writer: stdin}, &mcp.ClientSessionOptions{ProtocolVersion: protocol})
	if err != nil {
		_ = cmd.Process.Kill()
		t.Fatal("initialize", err)
	}
	p.session = session
	t.Cleanup(func() {
		_ = session.Close()
		select {
		case <-p.exited:
		case <-time.After(testBound(t)):
			_ = cmd.Process.Kill()
			t.Error("the helper did not exit after stdio EOF")
		}
	})
	return p
}

func (p *processHost) call(name string, arguments map[string]any) string {
	p.t.Helper()
	out, err := p.session.CallTool(p.ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		p.t.Fatal("the host session failed", err)
	}
	return out.Content[0].(*mcp.TextContent).Text
}

func (p *processHost) wait() string {
	return p.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0})
}

// rows waits until the shared lifecycle record holds want helpers. A helper's
// start, and its successor's, take as long as the host's load makes them; the
// wait ends at the test's deadline.
func (p *processHost) rows(want int) {
	p.t.Helper()
	for {
		rows := readAgentDiagnostics(context.Background(), p.state)
		if len(rows) == want {
			return
		}
		select {
		case <-p.ctx.Done():
			p.t.Fatalf("lifecycle rows: want %d, got %+v", want, rows)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func integrationsImage(t *testing.T, base string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "agent-integrations")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(dir, base+".exe")
	copyHelperImage(t, image)
	return image
}

func absentRuntime(n int) string {
	return fmt.Sprintf(`ABSTRACTION_RUNTIME_ENDPOINT=\\.\pipe\oa-handover-%d-%d-absent`, os.Getpid(), n)
}

// The real helper process, as Setup's connector update finds it: running
// from agent-integrations while its image is renamed aside and the new
// connector is renamed into its path. The same host session then reaches the
// published connector, which answers as a fresh helper does; the lifecycle
// record proves a second process answered. No runtime listens on the isolated
// endpoint, so nothing reaches an installed runtime. Test images are
// unsigned, as the owner's previews are: the fixture's runtime reads the
// connector enrolled at the published path (CONNECTOR-HANDOVER-AUTH ruling c).
func TestAgentHandoverRealProcessAfterImageMovedAside(t *testing.T) {
	image := integrationsImage(t, "oa-claude-integration")
	p := startProcessHelper(t, image, "OA_AGENT_HELPER_PROCESS_FIXTURE=1", "OA_HANDOVER_TEST_ENROLLED=published", "CLAUDE_CODE_SESSION_ID=local_process_handover", absentRuntime(1))
	if text := p.wait(); !strings.Contains(text, agentToolConnecting) {
		t.Fatal("unexpected first answer", text)
	}
	if err := os.Rename(image, image+".0123456789abcdef.tmp.previous"); err != nil {
		t.Fatal(err)
	}
	// This tool arrives between moving the running image and publishing its
	// replacement. It waits by its own deadline, and the published connector
	// answers it once Setup publishes.
	answered := make(chan string, 1)
	go func() { answered <- p.wait() }()
	select {
	case text := <-answered:
		t.Fatal("a call in the rename gap answered before publication", text)
	case <-time.After(handoverWaitObservation):
	}
	completeHelperImagePublication(t, image)
	if text := <-answered; !strings.Contains(text, agentToolConnecting) {
		t.Fatal("the published connector did not answer the waiting call", text)
	}
	p.rows(2)
}

func TestClaudeHelperToolDisclosureAfterModernHandover(t *testing.T) {
	image := integrationsImage(t, "oa-claude-integration")
	changed := make(chan struct{}, 8)
	h := startProcessHelperHost(t, image, nil, "2026-07-28", &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	}, "OA_AGENT_HELPER_PROCESS_FIXTURE=1", "OA_HANDOVER_TEST_ENROLLED=published",
		"CLAUDE_CODE_SESSION_ID=local_disclosure_handover", absentRuntime(10))
	trace := func() []agentRPC {
		var frames []agentRPC
		for _, line := range strings.Split(h.record.text(), "\n") {
			var frame agentRPC
			if json.Unmarshal([]byte(line), &frame) == nil {
				frames = append(frames, frame)
			}
		}
		return frames
	}
	waitFor := func(after int, method string) (agentRPC, int) {
		t.Helper()
		for {
			frames := trace()
			for i := after; i < len(frames); i++ {
				if frames[i].Method == method {
					return frames[i], i + 1
				}
			}
			select {
			case <-h.ctx.Done():
				t.Fatalf("no %s on the native helper wire", method)
			case <-time.After(handoverRetryPoll):
			}
		}
	}
	ack, after := waitFor(0, agentSubscribeAck)
	key, tools := agentToolNotification(ack)
	if key == "" || !tools {
		t.Fatalf("the helper did not acknowledge a tools subscription: %+v", ack)
	}
	waitChange := func() {
		t.Helper()
		frame, next := waitFor(after, "notifications/tools/list_changed")
		after = next
		if got, _ := agentToolNotification(frame); got != key {
			t.Fatalf("list_changed is for %q, want original subscription %q", got, key)
		}
		select {
		case <-changed:
		case <-h.ctx.Done():
			t.Fatal("the client did not receive list_changed")
		}
	}
	listed := func(name string) bool {
		t.Helper()
		page, err := h.session.ListTools(h.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(page.Tools, func(tool *mcp.Tool) bool { return tool.Name == name })
	}
	add := func() {
		t.Helper()
		after = len(trace())
		added := toolsMore(h.ctx, t, h.session, map[string]any{"group": "applications"})
		var applicationSchema bool
		for _, tool := range added.Tools {
			if tool.Name == gateway.ToolApplications && tool.InputSchema != nil {
				applicationSchema = true
			}
		}
		if added.Outcome != "added" || !applicationSchema {
			t.Fatalf("applications did not add its schemas: %+v", added)
		}
		waitChange()
		if !listed(gateway.ToolApplications) {
			t.Fatal("applications missing from the refreshed catalogue")
		}
	}
	if !listed(gateway.ToolToolsMore) || listed(gateway.ToolApplications) {
		t.Fatal("the fresh helper did not start with the core")
	}
	add()
	after = len(trace())
	publishHelperImage(t, image)
	waitChange()
	h.rows(2)
	if !listed(gateway.ToolToolsMore) || listed(gateway.ToolApplications) {
		t.Fatal("the successor did not start with the core")
	}
	add()
	if again := toolsMore(h.ctx, t, h.session, map[string]any{"group": "applications"}); again.Outcome != "listed" {
		t.Fatalf("applications was not retained on the successor: %+v", again)
	}
	acks := 0
	for _, frame := range trace() {
		if frame.Method == agentSubscribeAck {
			acks++
		}
	}
	if acks != 1 {
		t.Fatalf("the host saw %d subscription acknowledgments, want one", acks)
	}
}

func TestWindowsAgentSuccessorPipeCancelsWithOppositeEndHeld(t *testing.T) {
	for _, parentReads := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent_reads=%t", parentReads), func(t *testing.T) {
			parent, opposite, err := agentSuccessorPipe(parentReads)
			if err != nil {
				t.Fatal(err)
			}
			defer parent.Close()
			defer opposite.Close()
			ctx := testCaller(t)
			done := make(chan error, 1)
			go windowsAgentSuccessorFixtureIO(parent, parentReads, done)
			waitForWindowsAgentSuccessorIO(t, ctx, parentReads)
			if err := parent.SetDeadline(time.Now()); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, os.ErrDeadlineExceeded) {
					t.Fatalf("expected interruption while the opposite end stayed open: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("the native operation still held the parent pipe")
			}
		})
	}
}

func windowsAgentSuccessorFixtureIO(parent *os.File, parentReads bool, done chan<- error) {
	if parentReads {
		_, err := parent.Read(make([]byte, 1))
		done <- err
		return
	}
	_, err := parent.Write(make([]byte, 16<<10))
	done <- err
}

func waitForWindowsAgentSuccessorIO(t *testing.T, ctx context.Context, parentReads bool) {
	t.Helper()
	operation := "internal/poll.(*FD).Write"
	if parentReads {
		operation = "internal/poll.(*FD).Read"
	}
	// Go's Windows poller parks in wait only after the native operation
	// submitted. Identify this fixture's exact Read/Write stack while the
	// other end stays open and sends no data or reads nothing.
	stack := make([]byte, 1<<20)
	for {
		n := runtime.Stack(stack, true)
		for _, g := range strings.Split(string(stack[:n]), "\n\n") {
			header, _, _ := strings.Cut(g, "\n")
			if strings.Contains(header, "[IO wait") && strings.Contains(g, "internal/poll.runtime_pollWait") &&
				strings.Contains(g, operation) && strings.Contains(g, ".windowsAgentSuccessorFixtureIO(") {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("the fixture pipe never submitted a pending native operation")
		case <-time.After(handoverRetryPoll):
		}
	}
}

func TestWindowsAgentSuccessorInertChild(t *testing.T) {
	switch os.Getenv("OA_B10_INERT_CHILD") {
	case "1":
		<-testCaller(t).Done()
	case "exit-on-byte":
		if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWindowsAgentSuccessorStopRefusalKeepsOldRoute(t *testing.T) {
	ctx := testCaller(t)
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	key, err := agentChildImageKey(context.Background(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(image, "-test.run=^TestWindowsAgentSuccessorInertChild$")
	cmd.Env = append(os.Environ(), "OA_B10_INERT_CHILD=1")
	stopped := make(chan int, 1)
	successor, err := startWindowsAgentSuccessor(cmd, func(p *os.Process) error {
		stopped <- p.Pid
		return errors.New("fixture stop refused")
	}, func(pid int) bool {
		got, err := agentChildImageKey(context.Background(), pid)
		return err == nil && got == key
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		successor.close()
		_ = cmd.Process.Kill()
		select {
		case <-successor.retired:
		case <-ctx.Done():
			t.Error("owned fixture child was not reaped")
		}
	})
	probe := agentReplayPipeProbe{WriteCloser: successor.in, entered: make(chan struct{}), returned: make(chan struct{})}
	successor.in = probe
	fromHost, toHelper := io.Pipe()
	defer toHelper.Close()
	var launches atomic.Int32
	s := newAgentStdio(fromHost, io.Discard, nil, func(context.Context) (*agentSuccessor, error) {
		launches.Add(1)
		return successor, nil
	})
	defer s.localIn.Close()
	const id = 31
	s.recordHost(rpcLine(id, agentSubscribeListen, map[string]any{
		"_meta":         map[string]string{"fixture": strings.Repeat("d", 16<<10)},
		"notifications": map[string]bool{"toolsListChanged": true},
	}))
	ack, err := json.Marshal(rpcLine(nil, agentSubscribeAck, map[string]any{
		"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
		"notifications": map[string]bool{"toolsListChanged": true},
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.observeLocal(ack)
	result := make(chan error, 1)
	go func() { result <- s.handOver(testCaller(t)) }()
	select {
	case <-probe.entered:
	case <-ctx.Done():
		t.Fatal("native replay never started its write")
	}
	local := bufio.NewReader(s.localIn)
	assertLocal := func(frame, want string) {
		t.Helper()
		answered := make(chan error, 1)
		go func() {
			if _, err := io.WriteString(toHelper, frame+"\n"); err != nil {
				answered <- err
				return
			}
			line, err := local.ReadString('\n')
			if err == nil && !strings.Contains(line, want) {
				err = fmt.Errorf("unexpected local frame: %q", line)
			}
			answered <- err
		}()
		select {
		case err := <-answered:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("the old route stopped receiving frames")
		}
	}
	assertLocal(`{"jsonrpc":"2.0","method":"tools/list","id":30}`, `"id":30`)
	assertLocal(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":31}}`, `"requestId":31`)
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("native rollback did not return")
	}
	select {
	case <-probe.returned:
	default:
		t.Fatal("rollback returned before native write completion")
	}
	select {
	case pid := <-stopped:
		if pid != cmd.Process.Pid {
			t.Fatal("stop addressed a different child")
		}
	case <-ctx.Done():
		t.Fatal("stop was never attempted")
	}
	var live bool
	if err := cmd.Process.WithHandle(func(handle uintptr) {
		result, err := windows.WaitForSingleObject(windows.Handle(handle), 0)
		live = err == nil && result == uint32(windows.WAIT_TIMEOUT)
	}); err != nil || !live {
		t.Fatalf("fixture child must still be alive after refused Stop: %t, %v", live, err)
	}
	if s.handedOver() || s.handOver(testCaller(t)) == nil || launches.Load() != 1 {
		t.Fatal("unconfirmed exit allowed another successor")
	}
	assertLocal(`{"jsonrpc":"2.0","method":"tools/list","id":32}`, `"id":32`)
}

func TestWindowsAgentSuccessorUsesExactExitReceiptWhenStopRaces(t *testing.T) {
	ctx := testCaller(t)
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	key, err := agentChildImageKey(context.Background(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(image, "-test.run=^TestWindowsAgentSuccessorInertChild$")
	cmd.Env = append(os.Environ(), "OA_B10_INERT_CHILD=exit-on-byte")
	var asked atomic.Int32
	successor, err := startWindowsAgentSuccessor(cmd, func(p *os.Process) error {
		asked.Add(1)
		return p.Kill()
	}, func(pid int) bool {
		got, err := agentChildImageKey(context.Background(), pid)
		return err == nil && got == key
	})
	if err != nil {
		t.Fatal(err)
	}
	defer successor.close()
	defer cmd.Process.Kill()
	called := false
	err = stopWindowsAgentSuccessor(cmd.Process, successor.exited, func(p *os.Process) error {
		called = true
		if p != cmd.Process {
			return errors.New("stop addressed a different child")
		}
		deadline, _ := ctx.Deadline()
		if err := successor.replayDeadline(deadline); err != nil {
			return err
		}
		if _, err := successor.in.Write([]byte{1}); err != nil {
			return err
		}
		select {
		case <-successor.retired:
			return syscall.EINVAL // Windows returns EINVAL after Wait releases the handle.
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil || !called {
		t.Fatalf("stop racing a verified exit ended with %v, attempted %t", err, called)
	}
	successor.close()
	if asked.Load() != 0 {
		t.Fatal("close requested Stop after the exact exit receipt")
	}
}

func TestWindowsAgentSuccessorEOFBetweenAckAndSwap(t *testing.T) {
	assertWindowsAgentSuccessorCannotSwap(t, func(ctx context.Context, s *agentStdio, toHelper *io.PipeWriter) {
		_ = toHelper.Close()
		select {
		case <-s.inputEnded:
		case <-ctx.Done():
			t.Fatal("old host EOF was not observed")
		}
	})
}

func TestWindowsAgentSuccessorDisplacedBindingBetweenAckAndSwap(t *testing.T) {
	t.Run("late-start", func(t *testing.T) {
		assertWindowsAgentSuccessorCannotSwap(t, func(_ context.Context, s *agentStdio, _ *io.PipeWriter) {
			s.observeLocal(resultLine(41, &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}))
		})
	})
	t.Run("final-refusal", func(t *testing.T) {
		assertWindowsAgentSuccessorCannotSwap(t, func(_ context.Context, s *agentStdio, _ *io.PipeWriter) {
			s.noteFinalRefusal(func() bool { return false })
		})
	})
}

func assertWindowsAgentSuccessorCannotSwap(t *testing.T, displace func(context.Context, *agentStdio, *io.PipeWriter)) {
	t.Helper()
	ctx := testCaller(t)
	in, childIn, err := agentSuccessorPipe(false)
	if err != nil {
		t.Fatal(err)
	}
	out, childOut, err := agentSuccessorPipe(true)
	if err != nil {
		_ = in.Close()
		_ = childIn.Close()
		t.Fatal(err)
	}
	defer func() {
		_ = in.Close()
		_ = out.Close()
		_ = childIn.Close()
		_ = childOut.Close()
	}()
	ackMatched := make(chan struct{})
	stopped := make(chan struct{})
	successor := &agentSuccessor{in: in, out: out, stop: func() { close(stopped) },
		replayDeadline: func(deadline time.Time) error {
			err := errors.Join(in.SetWriteDeadline(deadline), out.SetReadDeadline(deadline))
			if err == nil && deadline.IsZero() {
				close(ackMatched)
			}
			return err
		}}
	fromHost, toHelper := io.Pipe()
	defer toHelper.Close()
	s := newAgentStdio(fromHost, io.Discard, nil, func(context.Context) (*agentSuccessor, error) { return successor, nil })
	defer s.localIn.Close()
	s.recordHost(rpcLine(41, "tools/call", map[string]any{"name": claudeSessionStartTool, "arguments": map[string]any{}}))
	const id = 42
	s.recordHost(rpcLine(id, agentSubscribeListen, map[string]any{"notifications": map[string]bool{"toolsListChanged": true}}))
	ack, err := json.Marshal(rpcLine(nil, agentSubscribeAck, map[string]any{
		"_meta":         map[string]any{mcp.MetaKeySubscriptionID: id},
		"notifications": map[string]bool{"toolsListChanged": true},
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.observeLocal(ack)
	peer := make(chan error, 1)
	go func() {
		_, err := bufio.NewReader(childIn).ReadString('\n')
		if err == nil {
			_, err = childOut.Write(append(ack, '\n'))
		}
		peer <- err
	}()
	s.outMu.Lock()
	locked := true
	defer func() {
		if locked {
			s.outMu.Unlock()
		}
	}()
	result := make(chan error, 1)
	go func() { result <- s.handOver(ctx) }()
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
		if err == nil || s.handedOver() {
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

// A published file the runtime does not keep for this connector is never
// started: an enrollment read no runtime answers, or the connector kept at
// another path. The runtime keeping it elsewhere is a refusal, and the moved
// helper names the restart. An unanswered read can still succeed once the
// updated runtime starts: the call waits by its own deadline and starts
// nothing.
func TestAgentHandoverRealProcessRefusesUnkeptConnector(t *testing.T) {
	t.Run("unanswered read", func(t *testing.T) {
		image := integrationsImage(t, "oa-claude-integration")
		p := startProcessHelper(t, image, "OA_AGENT_HELPER_PROCESS_FIXTURE=1", "CLAUDE_CODE_SESSION_ID=local_unkept", absentRuntime(2))
		p.wait()
		publishHelperImage(t, image)
		call, cancel := context.WithTimeout(p.ctx, handoverWaitObservation)
		defer cancel()
		if out, err := p.session.CallTool(call, &mcp.CallToolParams{Name: gateway.ToolMessagesWait, Arguments: map[string]any{"wait_ms": 0}}); err == nil {
			t.Fatal("an unanswered enrollment read answered the waiting call", out.Content[0].(*mcp.TextContent).Text)
		}
		p.rows(1)
	})
	for _, tc := range []struct {
		name string
		kept string
	}{
		{"kept elsewhere", `OA_HANDOVER_TEST_ENROLLED=C:\elsewhere\agent-integrations\oa-claude-integration.exe`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := integrationsImage(t, "oa-claude-integration")
			env := []string{"OA_AGENT_HELPER_PROCESS_FIXTURE=1", "CLAUDE_CODE_SESSION_ID=local_unkept", absentRuntime(2)}
			if tc.kept != "" {
				env = append(env, tc.kept)
			}
			p := startProcessHelper(t, image, env...)
			p.wait()
			publishHelperImage(t, image)
			restart := nativecli.MovedAgentImageSentence("Claude")
			deadline := time.Now().Add(testBound(t))
			for text := p.wait(); text != restart; text = p.wait() {
				if text != agentHandoverSentence || time.Now().After(deadline) {
					t.Fatal("the refused handover did not name the restart", text)
				}
				time.Sleep(handoverRetryPoll)
			}
			for range 5 {
				if text := p.wait(); text != restart {
					t.Fatal("an unverified connector took the connection", text)
				}
				time.Sleep(500 * time.Millisecond)
			}
			p.rows(1)
		})
	}
}

func TestRuntimeOwnedOpenCodeNeverHandsOffAfterImageUpdate(t *testing.T) {
	const observation = 2 * handoverWaitObservation
	image := integrationsImage(t, "oa-opencode-integration")
	p := startProcessHelperWithArgs(t, image, []string{"--" + nativecli.RuntimeOwnedOpenCodeFlag},
		"OA_HANDOVER_OPENCODE_FIXTURE=1", "OA_HANDOVER_TEST_ENROLLED=published",
		"OA_OPENCODE_ADAPTER_KEY=0123456789abcdef0123456789abcdef", "OA_OPENCODE_HOST_CHAT_ID=owned_opencode_chat")
	for {
		answer := p.call(openCodeChatStartTool, map[string]any{})
		if strings.Contains(answer, "observed") {
			break
		}
		if p.ctx.Err() != nil {
			t.Fatalf("native OpenCode fixture did not bind: %s", answer)
		}
		time.Sleep(50 * time.Millisecond)
	}
	publishHelperImage(t, image)
	deadline := time.Now().Add(observation)
	for time.Now().Before(deadline) {
		if got := p.wait(); got != nativecli.MovedAgentImageSentence("OpenCode") {
			t.Fatalf("runtime-owned stdio switched away from its original helper: %s", got)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rows := readAgentDiagnostics(p.ctx, p.state); len(rows) != 1 {
		t.Fatalf("Setup's new image started outside the owner: %+v", rows)
	}
}

// The original OpenCode stdio keeps its canonical inbox and adapter key
// across a real image replacement. The host only watches after publication;
// the relay must supply the successor's binding from the original start.
func TestAgentHandoverOpenCodeSuccessorKeepsAdapterKey(t *testing.T) {
	image := integrationsImage(t, "oa-opencode-integration")
	const chat = "opencode_handover_chat"
	const key = "0123456789abcdef0123456789abcdef"
	p := startProcessHelper(t, image, "OA_HANDOVER_OPENCODE_FIXTURE=1", "OA_HANDOVER_TEST_ENROLLED=published", "OA_OPENCODE_ADAPTER_KEY="+key, "OA_OPENCODE_HOST_CHAT_ID="+chat)
	var binding struct{ Outcome, Context, Adapter string }
	deadline := time.Now().Add(testBound(t))
	for {
		text := p.call(openCodeChatStartTool, map[string]any{})
		if json.Unmarshal([]byte(text), &binding) == nil && binding.Outcome == "observed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the OpenCode chat was not observed", text)
		}
		time.Sleep(handoverRetryPoll)
	}
	if binding.Context != fixtureNativeChatContext(chat) || binding.Adapter != "accepted" {
		t.Fatalf("original OpenCode binding: %+v", binding)
	}
	watch := func() (string, string, string, string) {
		text := p.call("oa_messages_watch", map[string]any{"turn": "ended", "adapter_key": key, "wait_ms": 0})
		var page struct{ Outcome, Context, Reason string }
		_ = json.Unmarshal([]byte(text), &page)
		return page.Outcome, page.Context, page.Reason, text
	}
	if outcome, context, _, text := watch(); outcome != "page" || context != binding.Context {
		t.Fatal("the original Watch did not reach its inbox", text)
	}
	publishHelperImage(t, image)
	p.rows(2)
	deadline = time.Now().Add(testBound(t))
	for {
		outcome, context, reason, text := watch()
		if outcome == "page" && context == binding.Context {
			break
		}
		if outcome == "page" || outcome == "invalid" || reason == "adapter_key" || time.Now().After(deadline) {
			t.Fatal("the successor Watch did not reach the original inbox", text)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// The Codex helper process, bound to its chat by host thread metadata, hands
// that binding to the published connector across a real image replacement:
// with no further host call, the successor's lifecycle row is bound to the
// thread (owner's PC, 2026-11-28: the successor sat on missing_thread_metadata).
func TestAgentHandoverCodexSuccessorKeepsThreadAfterImageMovedAside(t *testing.T) {
	image := integrationsImage(t, "oa-codex-integration")
	p := startProcessHelper(t, image, "OA_HANDOVER_CODEX_FIXTURE=1", "OA_HANDOVER_TEST_ENROLLED=published")
	deadline := time.Now().Add(testBound(t))
	for {
		out, err := p.session.CallTool(p.ctx, &mcp.CallToolParams{Name: codexSessionStartTool, Arguments: map[string]any{}, Meta: mcp.Meta{"threadId": codexMainThreadV7}})
		if err != nil {
			t.Fatal("the host session failed", err)
		}
		if !out.IsError && outcomeOf(out) == "observed" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Codex chat was not bound", out.Content[0].(*mcp.TextContent).Text)
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.rows(1)
	old := readAgentDiagnostics(context.Background(), p.state)[0].PID
	publishHelperImage(t, image)
	p.rows(2)
	deadline = time.Now().Add(testBound(t))
	for {
		for _, row := range readAgentDiagnostics(context.Background(), p.state) {
			if row.PID != old && row.Receiving != nil && row.Receiving.Thread == codexMainThreadV7 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the successor is not bound to the thread: %+v", readAgentDiagnostics(context.Background(), p.state))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// echoCandidate places a copy of this binary at agent-integrations, the
// published path, and returns a launcher that reads the runtime's answer
// from read and runs the candidate as an echo.
func echoCandidate(t *testing.T, read func(string) agentEnrollmentRead) (string, func(context.Context) (*agentSuccessor, error)) {
	t.Helper()
	image := integrationsImage(t, "oa-claude-integration")
	return image, agentSuccessorLauncher(image, t.TempDir(), nil, append(os.Environ(), "OA_HANDOVER_ECHO_FIXTURE=1"), read(image))
}

func restoreSuccessorSeams(t *testing.T) {
	signed, authentic, before, key := agentImageSigned, agentSuccessorAuthentic, agentSuccessorBeforeStart, agentChildImageKey
	t.Cleanup(func() {
		agentImageSigned, agentSuccessorAuthentic, agentSuccessorBeforeStart, agentChildImageKey = signed, authentic, before, key
	})
}

// An unsigned successor the runtime keeps at the held path starts, and the
// held candidate cannot be swapped between the check and the start.
func TestAgentSuccessorLauncherStartsTheKeptUnsignedFile(t *testing.T) {
	restoreSuccessorSeams(t)
	if agentImageSigned(ownImagePath()) {
		t.Skip("this test binary is signed")
	}
	image, launch := echoCandidate(t, enrolledAt)
	var swaps []error
	agentSuccessorBeforeStart = func(candidate string) {
		swaps = append(swaps, os.Rename(candidate, candidate+".swapped"), os.WriteFile(candidate, []byte("swapped"), 0o600))
	}
	successor, err := launch(testCaller(t))
	if err != nil {
		t.Fatal(err)
	}
	defer successor.stop()
	if len(swaps) != 2 || swaps[0] == nil || swaps[1] == nil {
		t.Fatal("the held candidate could be replaced before its start", swaps)
	}
	ping := `{"ping":1}` + "\n"
	if _, err := successor.in.Write([]byte(ping)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(successor.out).ReadString('\n')
	if err != nil || line != ping {
		t.Fatal("the started successor did not run", line, err)
	}
	if _, err := os.Stat(image); err != nil {
		t.Fatal("the candidate moved", err)
	}
}

// CONNECTOR-HANDOVER-AUTH refusals: the runtime keeping the connector at
// another path, a state other than enrolled, a refused or failed read, and on
// a signed build another signer even when enrolled, start nothing. A started
// process whose image is not the held file is stopped before anything
// reaches it.
func TestAgentSuccessorLauncherRefusesUnkeptCandidates(t *testing.T) {
	restoreSuccessorSeams(t)
	started := 0
	agentSuccessorBeforeStart = func(string) { started++ }
	state := func(state applications.AgentEnrollmentState) func(string) agentEnrollmentRead {
		return func(image string) agentEnrollmentRead {
			return enrollmentAnswer(applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &applications.AgentEnrollment{Application: "oa-claude-integration", Program: image, State: state}}, nil)
		}
	}
	for name, read := range map[string]func(string) agentEnrollmentRead{
		"kept elsewhere": func(image string) agentEnrollmentRead { return enrolledAt(image + ".other.exe") },
		"none":           state(applications.AgentEnrollmentStateNone),
		"pending":        state(applications.AgentEnrollmentStatePending),
		"refused read": func(string) agentEnrollmentRead {
			return enrollmentAnswer(applications.AgentEnrollmentResult{Outcome: applications.OutcomeForbidden}, nil)
		},
		"failed read": func(string) agentEnrollmentRead {
			return enrollmentAnswer(applications.AgentEnrollmentResult{}, errors.New("runtime unavailable"))
		},
	} {
		_, launch := echoCandidate(t, read)
		if successor, err := launch(testCaller(t)); err == nil || successor != nil || started != 0 {
			t.Fatal(name, "started an unkept connector", err, started)
		}
	}
	// A signed build also requires the moved image's signer.
	agentImageSigned = func(string) bool { return true }
	agentSuccessorAuthentic = func(string, string) bool { return false }
	_, launch := echoCandidate(t, enrolledAt)
	if successor, err := launch(testCaller(t)); err == nil || successor != nil || started != 0 {
		t.Fatal("a differently signed connector started", err, started)
	}
	agentSuccessorAuthentic = func(string, string) bool { return true }
	agentChildImageKey = func(context.Context, int) (string, error) { return "another-file", nil }
	_, launch = echoCandidate(t, enrolledAt)
	if successor, err := launch(testCaller(t)); err == nil || successor != nil || started != 1 {
		t.Fatal("a successor running another image was kept", err, started)
	}
}

// handoverRetryPoll spaces a test's repeated tool calls while a handover runs;
// the helper answers each call at once, so the poll only paces the loop.
const handoverRetryPoll = 100 * time.Millisecond

// handoverWaitObservation is how long a test watches a moved helper for an// answer it must not give. The helper answers a refusal within one enrollment// read, under 50 ms on the owner's PC; two seconds is a fortyfold margin.const handoverWaitObservation = 2 * time.Second

// handoverWaitObservation is how long a test watches a moved helper for an
// answer it must not give. The helper answers a refusal within one enrollment
// read, under 50 ms on the owner's PC; two seconds is a fortyfold margin.
const handoverWaitObservation = 2 * time.Second
