package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"os"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// A dedicated helper keeps its host's stdio through a connector update
// (gateway/handover). This file supplies the relay's host parts: the
// published connector to launch, this process's image, the session binding
// tools of the agent apps OA ships, the Codex thread binding, and the
// Claude and OpenCode observations that share the relay's output.

// agentStdio is a dedicated helper's relay with this host's own observations
// of it. The relay's output lock guards headersWatch and claudeBackground.
type agentStdio struct {
	*handover.Relay
	// The output lock also owns the local helper's private header hints.
	headersWatch *openCodeHeadersWatch
	// The old local output and host request share one Claude observation.
	claudeBackgroundEnabled bool
	claudeBackground        *claudeBackgroundRouteWatch
	// codexTopLevel replaces Codex's own records for a test; nil reads them,
	// as the receiving connection does.
	codexTopLevel func(string) bool
}

// agentBindingTools record the host's session binding, which a successor needs
// before it can serve the same chat, with the tool that ends it. A Codex
// helper binds from each call's thread metadata; its successor receives
// oa_codex_session_start with the newest top-level thread the host named.
var agentBindingTools = map[string]string{
	claudeSessionStartTool: claudeSessionEndTool,
	openCodeChatStartTool:  "",
	ToolChatStart:          ToolChatEnd,
}

// agentsByBase maps an integration's base application name to its Agent. The
// agents' servers reach agentFor, so the map is filled in init.
var agentsByBase map[string]Agent

func init() {
	agentsByBase = map[string]Agent{"oa-claude-integration": agentValue{serve: overTransport(runClaudeChatServer), personTurn: true}, "oa-codex-integration": agentValue{serve: runNativeMCPConnection, hostTools: true, presence: true, relay: true}, "oa-opencode-integration": agentValue{serve: overTransport(runOpenCodeChatServer)}}
}

// agentPrivateStart reports an OpenCode start carrying a headers watch: the
// opt-in belongs to this helper occurrence and is never replayed.
func agentPrivateStart(name string, arguments json.RawMessage) bool {
	return name == openCodeChatStartTool && includesOpenCodeHeadersWatch(arguments)
}

// newAgentStdio starts relaying the host's lines from in. launch starts a
// successor; nil disables handover. codex marks a Codex helper, whose
// successor is bound by thread metadata.
func newAgentStdio(in io.Reader, out io.Writer, report func(string), launch func(context.Context) (*handover.Successor, error), codex bool, moved func() bool) *agentStdio {
	s := &agentStdio{}
	if moved == nil {
		moved = ownImageMoved
	}
	options := handover.Options{
		Report:       report,
		Launch:       launch,
		ImageMoved:   moved,
		Names:        integrations.Names{},
		BindingTools: agentBindingTools,
		PrivateStart: agentPrivateStart,
		HostCall:     s.queueClaudeBackground,
		LocalLine:    s.claudeBackgroundReplyLocked,
		Transferred:  s.retireLocalLocked,
	}
	if codex {
		options.Thread = &handover.ThreadBinding{
			Valid:     codexQueueThread.MatchString,
			StartTool: codexSessionStartTool,
			TopLevel:  s.codexThreadProven,
			Unbound: func(thread, outcome string) {
				//unchecked: diagnostic for an unbound successor; stderr has no fallback destination
				fmt.Fprintf(os.Stderr, "OA_CODEX_RECEIVING handover_unbound thread=%s outcome=%s\n", thread, outcome)
			},
		}
	}
	s.Relay = handover.New(in, out, options)
	return s
}

// codexThreadProven is a Codex thread's top-level proof from Codex's own
// records, or the test's replacement.
func (s *agentStdio) codexThreadProven(thread string) bool {
	if s.codexTopLevel != nil {
		return s.codexTopLevel(thread)
	}
	//unchecked: an unknown Codex folder reads as "", and codexProvenTopLevel proves no thread under a home that is not absolute
	home, _ := codexReceivingHome()
	return codexThreadTopLevel(home, thread)
}

// retireLocalLocked ends the local helper's private observations as the
// successor takes the connection. It runs under the relay's output lock and
// returns the Claude observation to join, or nil.
func (s *agentStdio) retireLocalLocked() <-chan struct{} {
	s.endHeadersWatchLocked("transferred")
	if watch := s.claudeBackground; watch != nil && watch.cancel != nil {
		watch.cancel()
		return watch.done
	}
	return nil
}

type agentStdioKey struct{}

// withAgentStdio marks ctx as serving the host connection s relays. The
// moved-image route reads it from each request context.
func withAgentStdio(ctx context.Context, s *agentStdio) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, agentStdioKey{}, s)
}

func agentStdioFrom(ctx context.Context) *agentStdio {
	s, _ := ctx.Value(agentStdioKey{}).(*agentStdio)
	return s
}

// agentEnrollmentRead reads an application's agent enrollment from the
// runtime, as Applications ReadAgentEnrollment answers this process.
type agentEnrollmentRead func(context.Context, string) (applications.AgentEnrollmentResult, error)

// agentEnrollmentOverride replaces the runtime's read in fixtures that run
// without a runtime.
var agentEnrollmentOverride agentEnrollmentRead

// agentEnrollmentHolds requires the runtime to read application enrolled at
// exactly the held candidate's path. Any other answer, or none, refuses the
// handover.
func agentEnrollmentHolds(ctx context.Context, read agentEnrollmentRead, application, candidate string) error {
	result, err := read(ctx, application)
	if err != nil {
		return fmt.Errorf("handover: the runtime did not read this connector's enrollment: %w", err)
	}
	if result.Outcome != applications.OutcomePage || result.Enrollment == nil {
		return fmt.Errorf("handover: the runtime answered this connector's enrollment read %s", result.Outcome.String())
	}
	if result.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		return fmt.Errorf("handover: this connector's enrollment is %s", result.Enrollment.State.String())
	}
	if !identity.SameSubjectProgram(result.Enrollment.Program, candidate) {
		return fmt.Errorf("%w: the runtime keeps this connector at another path", handover.ErrHandoverRefused)
	}
	return nil
}

type agentStdioMode uint8

const (
	agentStdioOrdinary agentStdioMode = iota
	agentStdioRuntimeOwned
	// agentStdioPlug is a plug's chat connection: the plug's own program
	// serves it, so no OA successor takes it over.
	agentStdioPlug
)

// startAgentStdio configures a dedicated helper's host connection. The
// runtime-owned connection stays with the exact process the runtime started.
// Ordinary connectors can transfer their stdio during a Setup image change.
func startAgentStdio(ctx context.Context, program string, args, environment []string, read agentEnrollmentRead, mode agentStdioMode, recovery ...*agentRuntimeChanges) *agentStdio {
	var launch func(context.Context) (*handover.Successor, error)
	if mode == agentStdioOrdinary {
		if agentEnrollmentOverride != nil {
			read = agentEnrollmentOverride
		}
		folder, _ := os.Getwd()
		launch = agentSuccessorLauncher(program, folder, args, environment, read)
	}
	agent := agentFor(dedicatedAgentApplication(program))
	threadBound := agent != nil && agent.Relay()
	stdio := newAgentStdio(os.Stdin, stdoutCloser{os.Stdout}, reportStdioLine, launch, threadBound, nil)
	setProcessAgentStdio(stdio)
	if launch != nil {
		var ready *agentRuntimeChanges
		if len(recovery) != 0 {
			ready = recovery[0]
		}
		go watchNativeAgentHandover(ctx, stdio, program, read, ready)
	}
	return stdio
}

// processAgentStdio is this process's dedicated helper stdio, when it has one.
var processAgentStdio struct {
	mu    sync.Mutex
	stdio *agentStdio
}

func setProcessAgentStdio(s *agentStdio) {
	processAgentStdio.mu.Lock()
	defer processAgentStdio.mu.Unlock()
	processAgentStdio.stdio = s
}

func currentProcessAgentStdio() *agentStdio {
	processAgentStdio.mu.Lock()
	defer processAgentStdio.mu.Unlock()
	return processAgentStdio.stdio
}

// relay is this helper's relay, or nil.
func (s *agentStdio) relay() *handover.Relay {
	if s == nil {
		return nil
	}
	return s.Relay
}

// observeCodexBinding records the thread this process's Codex receiving bound.
func observeCodexBinding(thread string) {
	currentProcessAgentStdio().relay().BindThread(thread)
}

// observeAgentFinalRefusal is called for every final admission refusal in this
// process (agentToolAdmission.refuse). An accepted legacy replacement retires
// one receiver for the runtime's own fresh inbox of the same chat; it is no
// verdict on this program, so the connection's handover stays open.
func observeAgentFinalRefusal(cause error) {
	if errors.Is(cause, errAgentChatLegacyReplaced) {
		return
	}
	if stdio := currentProcessAgentStdio().relay(); stdio != nil {
		var inbox *chatpresence.InboxOutcomeError
		if errors.Is(cause, chatpresence.ErrContextChanged) || errors.As(cause, &inbox) && inbox.Outcome == wire.OutcomeEnded {
			stdio.NoteFinalRefusal(func() bool { return false })
		} else {
			stdio.NoteFinalRefusal(stdio.ImageMoved)
		}
	}
}

func observeAgentParkedRefusal(admission *agentToolAdmission) {
	if stdio := currentProcessAgentStdio().relay(); stdio != nil && admission != nil {
		stdio.Park(admission, true)
	}
}

func endAgentParkedRecovery(admission *agentToolAdmission) {
	if stdio := currentProcessAgentStdio().relay(); stdio != nil && admission != nil {
		stdio.Park(admission, false)
	}
}

// guardedStdioTransport is the helper's stdio: stdin through the line guard,
// stdout shared with the guard's answers and never closed by the transport.
// A dedicated helper's stdio can hand the connection to a successor.
func guardedStdioTransport() *mcp.IOTransport {
	if s := currentProcessAgentStdio(); s != nil {
		return s.Transport()
	}
	return handover.Guarded(os.Stdin, stdoutCloser{os.Stdout}, reportStdioLine)
}

type stdoutCloser struct{ io.Writer }

func (stdoutCloser) Close() error { return nil }

func reportStdioLine(problem string) {
	//unchecked: diagnostic for a refused host line; stderr has no fallback destination
	fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: %s\n", os.Getpid(), problem)
}
