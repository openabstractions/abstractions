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
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// A dedicated helper keeps its host's stdio through a connector update
// (gateway/handover). This file supplies the relay's host parts: the
// published connector to launch, this process's image, the session binding
// tools of the agent apps OA ships, and the agents' observations that
// share the relay's output.

// agentStdio is a dedicated helper's relay with this host's own observations
// of it. The relay's output lock guards headersWatch and claudeBackground.
type agentStdio struct {
	*handover.Relay
	// The output lock also owns the local helper's private header hints.
	headersWatch *headersWatch
	// The old local output and host request share one Claude observation.
	claudeBackgroundEnabled bool
	claudeBackground        *claudeBackgroundRouteWatch
	// parked are the connection's parked long watches, under parkedMu.
	parkedMu sync.Mutex
	parked   map[*parkedHold]struct{}
	// plug marks a plug's connection: a call its hand-over cannot serve yet
	// answers that the chat is moving.
	plug bool
	// firstPresence, on a plug, holds a replayed initialize until the
	// runtime has admitted or refused this process.
	firstPresence *firstPresence
	// unreadPage is the cursor of the last message page this process showed
	// the host, which its next read would acknowledge, or "", and
	// unreadChat the chat that page came from. unreadMixed is set once
	// pages of two chats were shown: no page is carried then.
	unreadMu    sync.Mutex
	unreadPage  string
	unreadChat  string
	unreadMixed bool
}

// notePage records the cursor of the message page of chat this process
// showed the host last, or "" when no shown page waits for
// acknowledgement.
func (s *agentStdio) notePage(chat, cursor string) {
	if s == nil {
		return
	}
	s.unreadMu.Lock()
	defer s.unreadMu.Unlock()
	if s.unreadChat != "" && s.unreadChat != chat {
		s.unreadMixed = true
	}
	s.unreadChat, s.unreadPage = chat, cursor
}

// shownPage is the cursor notePage recorded last, carried only for the one
// chat this process showed pages of.
func (s *agentStdio) shownPage() string {
	s.unreadMu.Lock()
	defer s.unreadMu.Unlock()
	if s.unreadMixed {
		return ""
	}
	return s.unreadPage
}

// parkedHold is one parked long watch: cancel ends it, done closes when it
// has answered.
type parkedHold struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// holdParked records a parked long watch of this connection; release marks
// it answered.
func (s *agentStdio) holdParked(cancel context.CancelFunc) (release func()) {
	hold := &parkedHold{cancel: cancel, done: make(chan struct{})}
	s.parkedMu.Lock()
	if s.parked == nil {
		s.parked = map[*parkedHold]struct{}{}
	}
	s.parked[hold] = struct{}{}
	s.parkedMu.Unlock()
	return func() {
		s.parkedMu.Lock()
		delete(s.parked, hold)
		s.parkedMu.Unlock()
		close(hold.done)
	}
}

// endParked ends every parked long watch and returns a channel that closes
// when all have answered, or nil when none is parked.
func (s *agentStdio) endParked() <-chan struct{} {
	s.parkedMu.Lock()
	holds := make([]*parkedHold, 0, len(s.parked))
	for hold := range s.parked {
		holds = append(holds, hold)
	}
	s.parkedMu.Unlock()
	if len(holds) == 0 {
		return nil
	}
	joined := make(chan struct{})
	for _, hold := range holds {
		hold.cancel()
	}
	go func() {
		for _, hold := range holds {
			<-hold.done
		}
		close(joined)
	}()
	return joined
}

// agentBindingTools record the host's session binding, which a successor needs
// before it can serve the same chat, with the tool that ends it.
var agentBindingTools = map[string]string{
	claudeSessionStartTool: claudeSessionEndTool,
	ToolChatStart:          ToolChatEnd,
}

// agentsByBase maps an integration's base application name to its Agent. The
// agents' servers reach agentFor, so the map is filled in init.
var agentsByBase map[string]Agent

func init() {
	agentsByBase = map[string]Agent{"oa-claude-integration": agentValue{serve: overTransport(runClaudeChatServer), personTurn: true, presence: true, chatTools: addHostSessionTools}}
}

// agentPrivateStart reports a chat start carrying a headers watch: the
// opt-in belongs to this helper occurrence and is never replayed.
func agentPrivateStart(name string, arguments json.RawMessage) bool {
	return name == ToolChatStart && includesHeadersWatch(arguments)
}

// newAgentStdio starts relaying the host's lines from in. launch starts a
// successor; nil disables handover.
func newAgentStdio(in io.Reader, out io.Writer, report func(string), launch func(context.Context) (*handover.Successor, error), moved func() bool) *agentStdio {
	return newAgentStdioBinding(in, out, report, launch, moved, agentBindingTools, agentPrivateStart)
}

// newAgentStdioBinding is newAgentStdio with the binding calls a successor
// receives and the starts that are never replayed.
func newAgentStdioBinding(in io.Reader, out io.Writer, report func(string), launch func(context.Context) (*handover.Successor, error), moved func() bool, binding map[string]string, private func(string, json.RawMessage) bool) *agentStdio {
	s := &agentStdio{}
	if moved == nil {
		moved = ownImageMoved
	}
	options := handover.Options{
		Report:       report,
		Launch:       launch,
		ImageMoved:   moved,
		Names:        integrations.Names{},
		BindingTools: binding,
		PrivateStart: private,
		HostCall: func(message handover.RPC) bool {
			return s.answerReplayedInitialize(message) && s.queueClaudeBackground(message)
		},
		LocalLine:   s.claudeBackgroundReplyLocked,
		Transferred: s.retireLocalLocked,
		UnreadPage:  s.shownPage,
	}
	s.Relay = handover.New(in, out, options)
	return s
}

// retireLocalLocked ends the local helper's private observations as the
// successor takes the connection. It runs under the relay's output lock and
// returns the Claude observation to join, or nil.
func (s *agentStdio) retireLocalLocked() <-chan struct{} {
	s.endHeadersWatchLocked("transferred")
	parked := s.endParked()
	if watch := s.claudeBackground; watch != nil && watch.cancel != nil {
		watch.cancel()
		if parked == nil {
			return watch.done
		}
		both := make(chan struct{})
		go func() {
			<-watch.done
			<-parked
			close(both)
		}()
		return both
	}
	return parked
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

type agentStdioMode uint8

const (
	agentStdioOrdinary agentStdioMode = iota
	agentStdioRuntimeOwned
	// agentStdioPlug is a plug's chat connection: the plug's next release,
	// placed at the path it started from, takes it over.
	agentStdioPlug
)

// startAgentStdio configures a dedicated helper's host connection. The
// runtime-owned connection stays with the exact process the runtime started.
// Ordinary connectors and plugs can transfer their stdio during an image
// change. A plug's successor is the file now at the path the plug started
// from, and it receives the plug's own binding calls.
func startAgentStdio(ctx context.Context, program string, args, environment []string, read agentEnrollmentRead, mode agentStdioMode, recovery ...*agentRuntimeChanges) *agentStdio {
	var launch func(context.Context) (*handover.Successor, error)
	binding, private := agentBindingTools, agentPrivateStart
	if mode == agentStdioOrdinary || mode == agentStdioPlug {
		if agentEnrollmentOverride != nil {
			read = agentEnrollmentOverride
		}
		folder, _ := os.Getwd()
		if mode == agentStdioPlug {
			launch = plugSuccessorLauncher(program, folder, args, environment)
		} else {
			launch = agentSuccessorLauncher(program, folder, args, environment)
		}
	}
	if mode == agentStdioPlug {
		binding, private = plugBindingTools(hostedApplication()), plugPrivateStart
	}
	stdio := newAgentStdioBinding(os.Stdin, stdoutCloser{os.Stdout}, reportStdioLine, launch, nil, binding, private)
	stdio.plug = mode == agentStdioPlug
	if stdio.plug {
		stdio.firstPresence = newFirstPresence()
	}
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

// observeAgentFinalRefusal is called for every final admission refusal in this
// process (agentToolAdmission.refuse). An accepted legacy replacement retires
// one receiver for the runtime's own fresh inbox of the same chat; it is no
// verdict on this program, so the connection's handover stays open.
func observeAgentFinalRefusal(cause error) {
	if errors.Is(cause, errAgentChatLegacyReplaced) {
		return
	}
	if current := currentProcessAgentStdio(); current != nil {
		current.firstPresence.settle(cause)
	}
	fenceAgentHandover(cause)
}

// fenceAgentHandover closes the connection's hand-over after a final
// refusal, unless the refusal is a chat's legacy replacement.
func fenceAgentHandover(cause error) {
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

// noteAgentRelayChange wakes the calls of this process's relay that wait
// for a successor, after a change that can admit one.
func noteAgentRelayChange() {
	if relay := currentProcessAgentStdio().relay(); relay != nil {
		relay.NoteChange()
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
