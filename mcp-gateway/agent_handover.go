package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
)

// A connector update publishes over a running helper (owner R16, 2026-11-09).
// Windows then names this process by its moved image, and the runtime denies
// it every admission, so its tools stay refused until the agent app starts a
// new helper. The person never restarts an agent app to fix messaging (owner,
// 2026-11-10). The helper therefore keeps the host's stdio and hands the
// connection to a successor: the published connector at the path this process
// started from, which the runtime reads enrolled at that path (and, on a
// signed build, signed by the moved image's publisher), run with the
// arguments and environment this process started with. The
// successor receives the host's recorded initialize and the latest host
// session binding the old helper observed, then every later line; the old
// process relays bytes and holds no admission of its own. A Codex host binds
// through each request's _meta.threadId, and its newest top-level thread is
// replayed as an oa_codex_session_start call carrying that metadata.

// agentHandoverID prefixes the JSON-RPC ids of the requests the old process
// replays to its successor. Their responses never reach the host.
const agentHandoverID = "oa-handover-"

var errAgentReplayExit = errors.New("successor exited before replay completed")

// errAgentRetirementPending is a handover tried before the previous
// candidate's exit is confirmed. The attempt is tried again at that exit.
var errAgentRetirementPending = errors.New("handover: prior successor exit is unconfirmed")
var errAgentPublicationPending = errors.New("successor image publication is pending")

// errAgentHandoverRefused marks a handover that cannot succeed for this
// connection: no published connector to hand to, another publisher's
// signature, or a runtime verdict on this program. Only then does a tool call
// name the restart.
var errAgentHandoverRefused = errors.New("handover refused")

// agentHandoverSentence answers a tool call whose own deadline ended before
// the moved helper handed the connection to its successor.
const agentHandoverSentence = "OpenAbstractions updated this connector and is moving this chat to it. Try again in a few seconds; nothing was done."

const agentHandoverParkedSentence = "OpenAbstractions updated this connector. This chat is waiting for verified reconnection. Nothing was done."

// agentHandoverSendSentence answers the retry of a Send whose outcome the old
// helper left uncertain. The successor cannot reconcile it.
const agentHandoverSendSentence = "OpenAbstractions reconnected since this send, so its outcome cannot be reconciled on this connection. Do not send again; tell the person the outcome is not known."

// agentSuccessor is one started successor process: its stdin and stdout, and
// stop, which ends it when the handover fails.
type agentSuccessor struct {
	in             io.WriteCloser
	out            io.ReadCloser
	stop           func()
	stopOnce       sync.Once
	exited         <-chan struct{}
	retired        <-chan struct{}
	replayDeadline func(time.Time) error
}

type agentRejectedSuccessor struct{ retired <-chan struct{} }

func (*agentRejectedSuccessor) Error() string {
	return "handover: the started successor is not the verified connector"
}

func (s *agentSuccessor) close() {
	s.stopOnce.Do(func() {
		if s.replayDeadline != nil {
			_ = s.replayDeadline(time.Now())
		}
		if s.stop != nil {
			s.stop()
		}
		_ = s.in.Close()
		_ = s.out.Close()
	})
}

// agentBindingTools record the host's session binding, which a successor needs
// before it can serve the same chat, with the tool that ends it. A Codex
// helper binds from each call's thread metadata; its successor receives
// oa_codex_session_start with the newest top-level thread the host named.
var agentBindingTools = map[string]string{
	claudeSessionStartTool: claudeSessionEndTool,
	openCodeChatStartTool:  "",
}

// agentHandoverThreads bounds the distinct host threads a helper remembers
// for a Codex successor.
const agentHandoverThreads = 8

// agentStdio is a dedicated helper's stdio for the whole host connection.
// Host lines go to the local MCP server until a handover, then to the
// successor. Whole lines from either reach the host's stdout one at a time.
type agentStdio struct {
	hostOut io.Writer
	outMu   sync.Mutex
	// The output lock also owns the local helper's private header hints.
	headersWatch *openCodeHeadersWatch
	// The old local output and host request share one Claude observation.
	claudeBackgroundEnabled bool
	claudeBackground        *claudeBackgroundRouteWatch
	// report logs a host line this relay answered itself; nil logs nothing.
	report func(string)

	localIn io.ReadCloser

	// routeMu orders host lines with a handover.
	routeMu    sync.Mutex
	local      *io.PipeWriter
	successor  io.WriteCloser
	retiring   <-chan struct{}
	switching  atomic.Bool
	routeMoved atomic.Bool
	ended      chan struct{}
	inputEnded chan struct{}
	// hostDone closes after hostEnded has ended the local server.
	hostDone chan struct{}
	// hostEnds run when the host closes stdin, before the local server ends.
	hostEnds   []func()
	now        func() time.Time
	launch     func(context.Context) (*agentSuccessor, error)
	imageMoved func() bool
	// change closes, and is replaced, when a switch completes or a
	// native watch reports the published connector, its enrollment or the
	// runtime changed. A tool call waiting for the successor wakes on it.
	changeMu sync.Mutex
	change   chan struct{}
	// forwards are the calls this helper passes to its successor for the
	// moved local server, by replay id key.
	forwardSeq atomic.Uint64
	forwards   map[string]chan agentRPC

	// recMu guards what the old helper observed of its own connection.
	recMu      sync.Mutex
	hostSeen   bool
	initialize json.RawMessage
	binding    json.RawMessage
	// The SDK has one tools/list_changed subscription per server session.
	// Retain the host's acknowledged request until it ends or is transferred.
	toolListens           map[string]*agentToolListen
	transferredToolListen string
	// codexBound is the thread this process's Codex receiving bound; the
	// successor receives it. threads are the valid _meta.threadId values of
	// host requests, newest last; with no bound thread, a Codex successor
	// receives the newest proven top-level.
	codexBound string
	threads    []string
	// starts and sends are host calls awaiting the local server's answer.
	starts map[string]json.RawMessage
	sends  map[string]string
	// running counts the Sends the local server runs, by identity.
	running map[string]int
	// uncertain are the sends whose local answer was unknown or unavailable.
	uncertain map[string]bool
	// noReplay latches after the host retired its session binding; fenced
	// latches after a final refusal of this process's current image.
	noReplay bool
	fenced   bool
	// Parked admissions may be retried only by a native generation wake.
	parked     map[*agentToolAdmission]struct{}
	parkChange chan struct{}

	// codex marks a Codex helper, whose successor is bound by thread
	// metadata. codexTopLevel selects the thread to replay; nil reads Codex's
	// own records, as the receiving connection does.
	codex         bool
	codexTopLevel func(string) bool
}

// newAgentStdio starts reading host lines from in. launch starts a successor;
// nil disables handover.
func newAgentStdio(in io.Reader, out io.Writer, report func(string), launch func(context.Context) (*agentSuccessor, error)) *agentStdio {
	reader, writer := io.Pipe()
	s := &agentStdio{hostOut: out, report: report, localIn: reader, local: writer, ended: make(chan struct{}), inputEnded: make(chan struct{}), hostDone: make(chan struct{}), now: time.Now, launch: launch, imageMoved: ownImageMoved,
		starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
	go func() {
		err := copyJSONRPCLines(in, hostLineWriter{s}, s.writeHost, report)
		s.recMu.Lock()
		close(s.inputEnded)
		ends := s.hostEnds
		s.hostEnds = nil
		s.recMu.Unlock()
		for _, end := range ends {
			end()
		}
		s.hostEnded(err)
		close(s.hostDone)
	}()
	return s
}

// transport is the local MCP server's stdio.
func (s *agentStdio) transport() *mcp.IOTransport {
	return &mcp.IOTransport{Reader: s.localIn, Writer: &agentLineWriter{stdio: s}, MaxLineLength: agentStdioLineLimit + 1}
}

// agentRPC is the part of one JSON-RPC line the relay reads.
type agentRPC struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type agentCallParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// agentRequestKey is a request id's canonical JSON, the same for a host's
// request and the server's response to it.
func agentRequestKey(id json.RawMessage) string {
	var value any
	if len(id) == 0 || json.Unmarshal(id, &value) != nil || value == nil {
		return ""
	}
	key, _ := json.Marshal(value)
	return string(key)
}

// agentSendIdentity names a Send the way the gateway reconciles it: a
// one-call Send by receiver and content, an explicit Send by its key.
func agentSendIdentity(arguments json.RawMessage) string {
	var in gateway.MessagesSendInput
	if json.Unmarshal(arguments, &in) != nil {
		return ""
	}
	if in.Receiver != "" {
		key, _ := json.Marshal([]string{gateway.MessageReceiverName(in.Receiver), in.Context, in.Kind, in.Subject, in.Body})
		return "receiver:" + string(key)
	}
	if in.IdempotencyKey != "" {
		return "key:" + in.IdempotencyKey
	}
	return ""
}

type hostLineWriter struct{ s *agentStdio }

// Write receives exactly one validated host line from copyJSONRPCLines.
func (w hostLineWriter) Write(line []byte) (int, error) {
	s := w.s
	var message agentRPC
	_ = json.Unmarshal(line, &message)
	if message.Method == "notifications/cancelled" {
		s.cancelToolListen(message.Params)
	}
	call := message.Method == "tools/call" && agentRequestKey(message.ID) != ""
	// A switch holds the route only to commit or roll back. A call that
	// reaches the local server while the switch runs waits for it in the
	// moved-image middleware by the call's own deadline.
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.successor != nil {
		if call && s.uncertainSend(message.Params) {
			s.answerHost(message.ID, agentUncertainSendResult())
			return len(line), nil
		}
		// A successor that stopped reading has ended, and its copier ends
		// the process. The host's request ends with an error response.
		if _, err := s.successor.Write(line); err != nil {
			s.successorLost(message, err)
		}
		return len(line), nil
	}
	if !s.queueClaudeBackground(message) {
		return len(line), nil
	}
	s.recordHost(message)
	return s.local.Write(line)
}

// agentSuccessorLost is the JSON-RPC error message a host request gets when
// the successor stopped reading before the request reached it.
const agentSuccessorLost = "OpenAbstractions' updated connector stopped before this request reached it; nothing was done"

// successorLost answers a host line the successor did not take: a request
// gets a JSON-RPC error response, and every such line is reported.
func (s *agentStdio) successorLost(message agentRPC, cause error) {
	id := requestID(message.ID)
	if message.Method == "" || id == nil {
		if s.report != nil {
			s.report(fmt.Sprintf("a host line for the updated connector was not delivered: %v", cause))
		}
		return
	}
	rejectHostLine(s.writeHost, s.report, stdioRejection{id: id, code: jsonrpc.CodeInternalError, message: fmt.Sprintf("%s: %v", agentSuccessorLost, cause)})
}

// uncertainSend reports a Send call the old helper left uncertain.
func (s *agentStdio) uncertainSend(params json.RawMessage) bool {
	var call agentCallParams
	if json.Unmarshal(params, &call) != nil || call.Name != gateway.ToolMessagesSend {
		return false
	}
	identity := agentSendIdentity(call.Arguments)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	return identity != "" && s.uncertain[identity]
}

// keepPendingSendsUncertainLocked marks each Send the local server is
// running at the switch uncertain, like an answered-uncertain one: it may
// have been accepted. A Send that waits for the successor has not run and
// stays as it was. The host request's entry stays, so a late local answer
// still settles it. Call with recMu held.
func (s *agentStdio) keepPendingSendsUncertainLocked() {
	for identity, n := range s.running {
		if n > 0 {
			s.uncertain[identity] = true
		}
	}
}

// sendRunsLocally counts a Send of params while the local server runs it,
// and returns the release for when it returns. Other calls are not counted.
func (s *agentStdio) sendRunsLocally(params json.RawMessage) func() {
	var call agentCallParams
	if json.Unmarshal(params, &call) != nil || call.Name != gateway.ToolMessagesSend {
		return func() {}
	}
	identity := agentSendIdentity(call.Arguments)
	if identity == "" {
		return func() {}
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.running == nil {
		s.running = map[string]int{}
	}
	s.running[identity]++
	return func() {
		s.recMu.Lock()
		defer s.recMu.Unlock()
		if s.running[identity]--; s.running[identity] <= 0 {
			delete(s.running, identity)
		}
	}
}

// recordHost keeps what a successor needs from the host: its initialize
// request, when its protocol version has one, and the calls whose local
// answers decide the binding and the uncertain Sends. A host on protocol
// 2026-07-28 or later carries its client facts in each request's metadata
// and sends no initialize.
func (s *agentStdio) recordHost(message agentRPC) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.hostSeen = true
	if message.Method == "tools/call" || message.Method == "initialize" {
		s.noteThreadLocked(message.Params)
	}
	id := agentRequestKey(message.ID)
	switch message.Method {
	case "initialize":
		if id != "" {
			s.initialize = append(json.RawMessage(nil), message.Params...)
		}
	case agentSubscribeListen:
		if listen := readAgentToolListen(message); listen != nil {
			if s.toolListens == nil {
				s.toolListens = make(map[string]*agentToolListen)
			}
			s.toolListens[agentToolListenKey(listen.id)] = listen
		}
	case "tools/call":
		var call agentCallParams
		if id == "" || json.Unmarshal(message.Params, &call) != nil {
			return
		}
		if _, ok := agentBindingTools[call.Name]; ok {
			if call.Name == openCodeChatStartTool && includesOpenCodeHeadersWatch(call.Arguments) {
				return // A private opt-in belongs to this helper occurrence.
			}
			s.starts[id] = append(json.RawMessage(nil), message.Params...)
			return
		}
		if call.Name == gateway.ToolMessagesSend {
			if identity := agentSendIdentity(call.Arguments); identity != "" {
				s.sends[id] = identity
			}
			return
		}
		for _, end := range agentBindingTools {
			if end == "" || call.Name != end {
				continue
			}
			// The host ended its association: a later observed start binds
			// again. A retired association is never replayed.
			s.binding = nil
			var arguments struct {
				Retire bool `json:"retire"`
			}
			if json.Unmarshal(call.Arguments, &arguments) == nil && arguments.Retire {
				s.noReplay = true
			}
		}
	}
}

// noteThreadLocked keeps the host's _meta.threadId of one request, the
// metadata the Codex receiving middleware binds from. Call with recMu held.
func (s *agentStdio) noteThreadLocked(params json.RawMessage) {
	var request struct {
		Meta struct {
			Thread any `json:"threadId"`
		} `json:"_meta"`
	}
	if json.Unmarshal(params, &request) != nil {
		return
	}
	thread, ok := request.Meta.Thread.(string)
	if !ok || !codexQueueThread.MatchString(thread) {
		return
	}
	kept := make([]string, 0, len(s.threads)+1)
	for _, seen := range s.threads {
		if seen != thread {
			kept = append(kept, seen)
		}
	}
	kept = append(kept, thread)
	if len(kept) > agentHandoverThreads {
		kept = kept[len(kept)-agentHandoverThreads:]
	}
	s.threads = kept
}

// observeCodexBinding records the thread this process's Codex receiving bound.
// A connection's binding never retargets, so the first one stays.
func observeCodexBinding(thread string) {
	s := currentProcessAgentStdio()
	if s == nil {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.codexBound == "" {
		s.codexBound = thread
	}
}

// codexHandoverThread is the thread a Codex successor receives: the one this
// helper's receiving bound, else the newest host thread proven top-level
// (ruling 3, 2026-11-22), else "". The successor applies its own proof when
// the replayed start reaches it.
func (s *agentStdio) codexHandoverThread(bound string, threads []string) string {
	if bound != "" {
		return bound
	}
	topLevel := s.codexTopLevel
	if topLevel == nil {
		topLevel = func(thread string) bool {
			//unchecked: an unknown Codex folder reads as "", and codexProvenTopLevel proves no thread under a home that is not absolute
			home, _ := codexReceivingHome()
			return codexThreadTopLevel(home, thread)
		}
	}
	for n := len(threads) - 1; n >= 0; n-- {
		if topLevel(threads[n]) {
			return threads[n]
		}
	}
	return ""
}

type agentStartOutcome struct {
	Outcome string `json:"outcome"`
}

// agentResultOutcome reads a tool result's outcome word: its structured
// content's, else its first text's.
func agentResultOutcome(result json.RawMessage) (string, bool) {
	var answer struct {
		IsError           bool              `json:"isError"`
		StructuredContent agentStartOutcome `json:"structuredContent"`
		Content           []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(result, &answer) != nil {
		return "", false
	}
	if answer.StructuredContent.Outcome != "" {
		return answer.StructuredContent.Outcome, answer.IsError
	}
	if len(answer.Content) != 0 {
		var text agentStartOutcome
		if json.Unmarshal([]byte(answer.Content[0].Text), &text) == nil {
			return text.Outcome, answer.IsError
		}
	}
	return "", answer.IsError
}

// observeLocal reads the local server's answers to the recorded calls: an
// observed start becomes the binding to replay, and a Send's answer settles
// or keeps its uncertainty, as the gateway's own reconciliation does.
func (s *agentStdio) observeLocal(line []byte) bool {
	var message agentRPC
	if json.Unmarshal(line, &message) != nil {
		return true
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if message.Method != "" {
		if message.Method == agentSubscribeAck || message.Method == "notifications/tools/list_changed" {
			key, tools := agentToolNotification(message)
			if key != "" && key == s.transferredToolListen {
				return false
			}
			if listen := s.toolListens[key]; message.Method == agentSubscribeAck && listen != nil {
				if tools {
					listen.acknowledged = true
				} else {
					s.retireToolListenLocked(key)
				}
			}
		}
		return true
	}
	id := agentRequestKey(message.ID)
	if id == "" {
		return true
	}
	listenKey := agentToolListenKey(message.ID)
	if listenKey != "" && listenKey == s.transferredToolListen {
		return false
	}
	s.retireToolListenLocked(listenKey)
	if params, ok := s.starts[id]; ok {
		delete(s.starts, id)
		if outcome, failed := agentResultOutcome(message.Result); !failed && outcome == "observed" && !s.noReplay {
			s.binding = params
		}
		return true
	}
	if identity, ok := s.sends[id]; ok {
		delete(s.sends, id)
		if len(message.Result) == 0 {
			return true
		}
		if agentSendUncertain(message.Result) {
			s.uncertain[identity] = true
		} else {
			delete(s.uncertain, identity)
		}
	}
	return true
}

func agentSendUncertain(result json.RawMessage) bool {
	var answer struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(result, &answer) != nil {
		return false
	}
	for _, content := range answer.Content {
		if len(content.Text) >= len(gateway.SendUncertainLead) && content.Text[:len(gateway.SendUncertainLead)] == gateway.SendUncertainLead {
			return true
		}
	}
	return false
}

// noteFinalRefusal records a final refusal of this process's admission. While
// its image is current the refusal is the runtime's word on this program (a
// revoked enrollment, or the chat another process took), so no successor may
// take the connection over.
func (s *agentStdio) noteFinalRefusal(moved func() bool) {
	if s == nil || moved() {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.fenced = true
}

func (s *agentStdio) setParkedRecovery(admission *agentToolAdmission, parked bool) {
	if s == nil || admission == nil {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	_, exists := s.parked[admission]
	if exists == parked {
		return
	}
	if parked {
		if s.parked == nil {
			s.parked = make(map[*agentToolAdmission]struct{})
		}
		s.parked[admission] = struct{}{}
	} else {
		delete(s.parked, admission)
	}
	if s.parkChange != nil {
		close(s.parkChange)
		s.parkChange = nil
	}
}

func (s *agentStdio) parkedRecovery() (bool, <-chan struct{}) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.parkChange == nil {
		s.parkChange = make(chan struct{})
	}
	return len(s.parked) != 0, s.parkChange
}

// canHandOver reports whether a handover may be tried now.
func (s *agentStdio) canHandOver() bool {
	if s == nil || s.launch == nil || s.switching.Load() {
		return false
	}
	s.recMu.Lock()
	ready := s.hostSeen && !s.fenced && len(s.parked) == 0
	s.recMu.Unlock()
	if !ready {
		return false
	}
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	return s.successor == nil && s.retirementComplete()
}

// retirementComplete runs under routeMu. A stopped candidate that still
// lacks an exit receipt cannot be replaced by another candidate.
func (s *agentStdio) retirementComplete() bool {
	if s.retiring == nil {
		return true
	}
	select {
	case <-s.retiring:
		s.retiring = nil
		return true
	default:
		return false
	}
}

func (s *agentStdio) rollbackSuccessor(successor *agentSuccessor) {
	if successor != nil {
		s.retiring = successor.retired
		if s.retiring == nil {
			s.retiring = successor.exited
		}
		successor.close()
	}
}

// retirement closes when the stopped candidate's exit is confirmed; it is
// closed when none is pending.
func (s *agentStdio) retirement() <-chan struct{} {
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.retirementComplete() {
		done := make(chan struct{})
		close(done)
		return done
	}
	return s.retiring
}

// handedOver reports whether a successor serves the host.
func (s *agentStdio) handedOver() bool {
	if s == nil {
		return false
	}
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	return s.successor != nil
}

// handOver starts a successor, replays the host's initialize and binding to
// it, and routes every later host line to it. Host lines meanwhile go to the
// local server. On failure the successor is stopped and the
// local server keeps the host.
func (s *agentStdio) handOver(ctx context.Context) error {
	return s.transferToSuccessor(ctx, false)
}

func (s *agentStdio) transferToSuccessor(ctx context.Context, recovery bool) error {
	if s == nil || s.launch == nil {
		return errors.New("handover unavailable")
	}
	if !s.switching.CompareAndSwap(false, true) {
		return nil
	}
	defer s.switching.Store(false)
	// A completed switch wakes the calls waiting for it. A failed one wakes
	// nobody: they retry on the next native change.
	defer func() {
		if s.handedOver() {
			s.noteChange()
		}
	}()
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.successor != nil {
		return nil
	}
	if !s.retirementComplete() {
		return errAgentRetirementPending
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.recMu.Lock()
	hostSeen, fenced, noReplay := s.hostSeen, s.fenced, s.noReplay
	parked := len(s.parked) != 0
	s.keepPendingSendsUncertainLocked()
	initialize, binding := s.initialize, s.binding
	recordedBinding := binding
	bound, threads := s.codexBound, append([]string(nil), s.threads...)
	listen, ambiguous := s.toolListenLocked()
	s.recMu.Unlock()
	if !hostSeen || fenced || parked && !recovery {
		return fmt.Errorf("%w for this connection", errAgentHandoverRefused)
	}
	if ambiguous {
		return errors.New("handover: host tool subscription is still unsettled")
	}
	if noReplay {
		binding = nil
	}
	var codexStart json.RawMessage
	thread := ""
	if s.codex && binding == nil {
		if thread = s.codexHandoverThread(bound, threads); thread != "" {
			codexStart, _ = json.Marshal(map[string]any{"name": codexSessionStartTool, "arguments": map[string]any{}, "_meta": map[string]any{"threadId": thread}})
		}
	}
	if recovery && (noReplay || binding == nil && (bound == "" || thread != bound)) {
		return errors.New("handover: parked connection has no retained chat binding")
	}
	// The launch and the replays have no time limit of their own. Host lines
	// meanwhile go to the local server, and the route is held again only to
	// commit or roll back.
	s.routeMu.Unlock()
	successor, err := s.launch(ctx)
	if err != nil {
		s.routeMu.Lock()
		if successor == nil && errors.Is(err, errAgentPublicationPending) {
			// Setup can move the previous image before its replacement exists.
			// No image was tried, so the launch cooldown has not started.
			return err
		}
		s.rollbackSuccessor(successor)
		var rejected *agentRejectedSuccessor
		if errors.As(err, &rejected) {
			s.retiring = rejected.retired
		}
		return err
	}
	lines := bufio.NewReaderSize(successor.out, 64<<10)
	replay := func(n int, method string, params json.RawMessage) (agentRPC, error) {
		id := fmt.Sprintf("%s%d", agentHandoverID, n)
		request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if err != nil {
			return agentRPC{}, err
		}
		want := agentRequestKey(json.RawMessage(`"` + id + `"`))
		return successor.exchangeReplay(ctx, lines, request, s.inputEnded, nil, func(message agentRPC) bool {
			return message.Method == "" && agentRequestKey(message.ID) == want
		})
	}
	var answer agentRPC
	if initialize != nil {
		answer, err = replay(1, "initialize", initialize)
		if err == nil && len(answer.Error) != 0 && string(answer.Error) != "null" {
			err = errors.New("successor refused the host's initialize")
		}
		if err == nil {
			_, err = successor.exchangeReplay(ctx, lines, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), s.inputEnded, nil, nil)
		}
	}
	// The successor's start waits for its own presence admission before it
	// answers. An unavailable answer ends this attempt; a later call or
	// native change tries the handover again.
	n := 1
	bind := func(params json.RawMessage) (string, error) {
		var pause time.Duration
		for {
			n++
			started := s.now()
			answer, err := replay(n, "tools/call", params)
			if err != nil {
				return "", err
			}
			if len(answer.Error) != 0 && string(answer.Error) != "null" {
				return "refused", nil
			}
			outcome, failed := agentResultOutcome(answer.Result)
			if !failed && outcome == "observed" || outcome != "unavailable" {
				return outcome, nil
			}
			// The successor still admits its presence. Each repeat waits
			// twice as long as the one before, starting from the exchange's
			// own time. The repeats end at the caller's deadline, the
			// successor's exit or the host's end.
			pause = max(2*pause, s.now().Sub(started))
			if deadline, ok := ctx.Deadline(); ok && s.now().Add(pause).After(deadline) {
				return outcome, nil
			}
			timer := time.NewTimer(pause)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return "", ctx.Err()
			case <-s.inputEnded:
				timer.Stop()
				return "", io.EOF
			case <-successor.exited:
				timer.Stop()
				return "", errAgentReplayExit
			}
		}
	}
	if err == nil && binding != nil {
		// A binding the successor does not observe would leave the chat
		// unbound behind a live-looking connection.
		var outcome string
		if outcome, err = bind(binding); err == nil && outcome != "observed" {
			err = fmt.Errorf("successor did not bind the chat (%s)", outcome)
		}
	}
	if err == nil && codexStart != nil {
		// The successor binds the thread only after its own top-level proof.
		// An unbound Codex successor still serves the host, and the host's
		// next call from the chat binds it.
		var outcome string
		if outcome, err = bind(codexStart); err == nil && outcome != "observed" {
			if recovery {
				err = fmt.Errorf("successor did not re-admit the retained Codex chat (%s)", outcome)
			} else {
				//unchecked: diagnostic for an unbound successor; stderr has no fallback destination
				fmt.Fprintf(os.Stderr, "OA_CODEX_RECEIVING handover_unbound thread=%s outcome=%s\n", thread, outcome)
			}
		}
	}
	if err == nil && listen != nil {
		err = replayAgentToolListen(ctx, successor, lines, listen, s.inputEnded)
	}
	s.routeMu.Lock()
	if err != nil {
		s.rollbackSuccessor(successor)
		return fmt.Errorf("handover: %w", err)
	}
	// Serialize transfer with old output so an old terminal line cannot end
	// the host request after the successor takes ownership of that same ID.
	s.outMu.Lock()
	s.recMu.Lock()
	current, ambiguous := s.toolListenLocked()
	bindingChanged := !bytes.Equal(s.binding, recordedBinding) || s.noReplay != noReplay ||
		s.codex && (s.codexBound != bound || !slices.Equal(s.threads, threads))
	if ambiguous || current != listen || bindingChanged || s.fenced ||
		ctx.Err() != nil || replayAborted(s.inputEnded, nil, successor.exited) != nil {
		s.recMu.Unlock()
		s.outMu.Unlock()
		s.rollbackSuccessor(successor)
		return errors.New("handover: host connection changed during replay")
	}
	s.keepPendingSendsUncertainLocked()
	var transferred string
	if listen != nil {
		transferred = agentToolListenKey(listen.id)
		s.transferredToolListen = transferred
	}
	s.successor = successor.in
	s.recMu.Unlock()
	// A receiving host can rebind as soon as it reads the transfer hint.
	// Calls can now queue on routeMu for the successor. Retain the output
	// order so it cannot send anything before the old token is retired.
	claudeDone := s.retireLocalHeadersLocked()
	// The successor is the updated connector, and its tools and schemas may
	// differ from the ones the host listed. Its disclosure starts at core.
	_, _ = s.hostOut.Write(agentToolListReset(listen))
	s.outMu.Unlock()
	go s.relaySuccessor(lines, successor, transferred)
	if claudeDone != nil {
		// Native cleanup may need the old server or its route. Both relay
		// locks must be free while joining that exact operation.
		s.routeMu.Unlock()
		<-claudeDone
		s.routeMu.Lock()
	}
	return nil
}

func (s *agentStdio) retireLocalHeadersLocked() <-chan struct{} {
	s.routeMoved.Store(true)
	s.endHeadersWatchLocked("transferred")
	if watch := s.claudeBackground; watch != nil && watch.cancel != nil {
		watch.cancel()
		return watch.done
	}
	return nil
}

// agentToolsChanged tells the host to list the tools again (MCP
// notifications/tools/list_changed; the server declares tools.listChanged).
const agentToolsChanged = `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`

const (
	agentSubscribeListen = "subscriptions/listen"
	agentSubscribeAck    = "notifications/subscriptions/acknowledged"
)

type agentToolListen struct {
	id           json.RawMessage
	meta         json.RawMessage
	acknowledged bool
	cancelled    chan struct{}
}

func agentToolListenKey(raw json.RawMessage) string {
	var id any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&id) != nil {
		return ""
	}
	switch value := id.(type) {
	case string:
		quoted, _ := json.Marshal(value)
		return string(quoted)
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return fmt.Sprint(n)
		}
	}
	return ""
}

func readAgentToolListen(message agentRPC) *agentToolListen {
	if agentToolListenKey(message.ID) == "" {
		return nil
	}
	var params struct {
		Meta          json.RawMessage               `json:"_meta"`
		Notifications mcp.NotificationSubscriptions `json:"notifications"`
	}
	if json.Unmarshal(message.Params, &params) != nil || !params.Notifications.ToolsListChanged {
		return nil
	}
	return &agentToolListen{id: message.ID, meta: params.Meta, cancelled: make(chan struct{})}
}

// Let a matching cancellation interrupt a blocked replay before the host's
// line takes routeMu. The line itself still goes to its actual owner.
func (s *agentStdio) cancelToolListen(raw json.RawMessage) {
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return
	}
	key := agentToolListenKey(params.RequestID)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if key != s.transferredToolListen {
		s.retireToolListenLocked(key)
	}
}

func (s *agentStdio) retireToolListenLocked(key string) {
	if listen := s.toolListens[key]; listen != nil {
		delete(s.toolListens, key)
		close(listen.cancelled)
	}
}

func agentToolNotification(message agentRPC) (key string, tools bool) {
	var params struct {
		Meta          map[string]json.RawMessage    `json:"_meta"`
		Notifications mcp.NotificationSubscriptions `json:"notifications"`
	}
	if json.Unmarshal(message.Params, &params) != nil {
		return "", false
	}
	return agentToolListenKey(params.Meta[mcp.MetaKeySubscriptionID]), params.Notifications.ToolsListChanged
}

// The SDK assigns one tools subscriber to this session. Keep the old
// connection while pending or overlapping requests obscure that ownership.
// Call under recMu.
func (s *agentStdio) toolListenLocked() (*agentToolListen, bool) {
	if len(s.toolListens) > 1 {
		return nil, true
	}
	for _, listen := range s.toolListens {
		if !listen.acknowledged {
			return nil, true
		}
		return listen, false
	}
	return nil, false
}

func replayAgentToolListen(ctx context.Context, successor *agentSuccessor, lines *bufio.Reader, listen *agentToolListen, inputEnded <-chan struct{}) error {
	// Retain the host's request identity and negotiated metadata. Replay
	// the tools notification that the old session actually acknowledged.
	params := map[string]any{"notifications": mcp.NotificationSubscriptions{ToolsListChanged: true}}
	if len(listen.meta) != 0 {
		params["_meta"] = listen.meta
	}
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": listen.id, "method": agentSubscribeListen, "params": params})
	if err != nil {
		return err
	}
	want := agentToolListenKey(listen.id)
	answer, err := successor.exchangeReplay(ctx, lines, raw, inputEnded, listen.cancelled, func(message agentRPC) bool {
		if message.Method == "" {
			return agentToolListenKey(message.ID) == want
		}
		key, _ := agentToolNotification(message)
		return message.Method == agentSubscribeAck && key == want
	})
	if err != nil {
		return err
	}
	if _, tools := agentToolNotification(answer); answer.Method != agentSubscribeAck || !tools {
		return errors.New("successor did not acknowledge the host tool subscription")
	}
	return nil
}

func agentToolListReset(listen *agentToolListen) []byte {
	if listen == nil {
		return []byte(agentToolsChanged + "\n")
	}
	// json.Marshal copies this validated raw JSON request ID without changing
	// its type. This is the same correlation the SDK uses on its notifications.
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed",
		"params": map[string]any{"_meta": map[string]json.RawMessage{mcp.MetaKeySubscriptionID: listen.id}}})
	return append(line, '\n')
}

func agentToolListenReply(line []byte, transferred string) bool {
	var message agentRPC
	return transferred != "" && json.Unmarshal(line, &message) == nil && message.Method == "" && agentToolListenKey(message.ID) == transferred
}

// readAgentLine reads one successor line of at most agentStdioLineLimit
// bytes; a longer line is dropped whole and reported as nil.
func readAgentLine(lines *bufio.Reader) ([]byte, error) {
	var line []byte
	overlong := false
	for {
		chunk, err := lines.ReadSlice('\n')
		if !overlong && len(line)+len(chunk) <= agentStdioLineLimit+1 {
			line = append(line, chunk...)
		} else {
			overlong, line = true, nil
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if overlong {
			return nil, err
		}
		return line, err
	}
}

func replayAborted(inputEnded, cancelled, exited <-chan struct{}) error {
	select {
	case <-inputEnded:
		return io.EOF
	case <-cancelled:
		return context.Canceled
	case <-exited:
		return errAgentReplayExit
	default:
		return nil
	}
}

// exchangeReplay bounds only what the caller bounds. An abort interrupts and
// joins the parent pipe operation independently of the child's exit.
func (s *agentSuccessor) exchangeReplay(ctx context.Context, lines *bufio.Reader, request []byte, inputEnded, cancelled <-chan struct{}, matches func(agentRPC) bool) (agentRPC, error) {
	if err := errors.Join(ctx.Err(), replayAborted(inputEnded, cancelled, s.exited)); err != nil {
		return agentRPC{}, err
	}
	if deadline, ok := ctx.Deadline(); ok && s.replayDeadline != nil {
		if err := s.replayDeadline(deadline); err != nil {
			return agentRPC{}, err
		}
	}
	type found struct {
		answer agentRPC
		err    error
	}
	result := make(chan found, 1)
	go func() {
		frame := append(request, '\n')
		n, err := s.in.Write(frame)
		if err != nil || n != len(frame) {
			if err == nil {
				err = io.ErrShortWrite
			}
			result <- found{err: err}
			return
		}
		if matches == nil {
			result <- found{}
			return
		}
		for {
			line, err := readAgentLine(lines)
			var message agentRPC
			if len(line) != 0 && json.Unmarshal(line, &message) == nil && matches(message) {
				result <- found{answer: message}
				return
			}
			if err != nil {
				result <- found{err: err}
				return
			}
		}
	}()
	var err error
	select {
	case r := <-result:
		if err := errors.Join(r.err, ctx.Err(), replayAborted(inputEnded, cancelled, s.exited)); err != nil {
			return agentRPC{}, err
		}
		if s.replayDeadline != nil {
			return r.answer, s.replayDeadline(time.Time{})
		}
		return r.answer, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-inputEnded:
		err = io.EOF
	case <-cancelled:
		err = context.Canceled
	case <-s.exited:
		err = errAgentReplayExit
	}
	if s.replayDeadline != nil {
		err = errors.Join(err, s.replayDeadline(time.Now()))
	} else {
		// In-process fixture pipes interrupt a pending operation on Close.
		s.close()
	}
	<-result
	return agentRPC{}, err
}

// agentReplayAnswer reports a successor line answering one of the replayed
// requests.
func agentReplayAnswer(line []byte) bool {
	var message agentRPC
	if json.Unmarshal(line, &message) != nil || message.Method != "" {
		return false
	}
	var id string
	return json.Unmarshal(message.ID, &id) == nil && len(id) > len(agentHandoverID) && id[:len(agentHandoverID)] == agentHandoverID
}

// relaySuccessor copies successor lines to the host until the successor
// ends, then ends the local server, which ends this process.
func (s *agentStdio) relaySuccessor(lines *bufio.Reader, successor *agentSuccessor, transferred string) {
	if successor.exited != nil && successor.replayDeadline != nil {
		go func() {
			select {
			case <-successor.exited:
				_ = successor.replayDeadline(time.Now())
			case <-s.ended:
			}
		}()
	}
	for {
		line, err := readAgentLine(lines)
		if len(bytes.TrimSpace(line)) != 0 && !s.forwardAnswer(line) && (!agentReplayAnswer(line) || agentToolListenReply(line, transferred)) {
			if line[len(line)-1] != '\n' {
				line = append(line, '\n')
			}
			s.writeHost(line)
		}
		if err != nil {
			break
		}
	}
	successor.close()
	s.local.Close()
	close(s.ended)
}

// hostEnded runs once the host closed its side of stdio. It closes the
// successor's stdin, which ends a successor that follows its host, and ends
// the local server, which ends this process. The host's end comes first, so
// nothing waits for a successor that keeps its stdout open.
func (s *agentStdio) hostEnded(err error) {
	s.routeMu.Lock()
	successor := s.successor
	s.routeMu.Unlock()
	if successor != nil {
		successor.Close()
	}
	s.local.CloseWithError(err)
}

// answerHost writes the relay's own answer to one host call.
func (s *agentStdio) answerHost(id json.RawMessage, result *mcp.CallToolResult) {
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err == nil {
		s.writeHost(append(raw, '\n'))
	}
}

// writeHost writes one whole line to the host's stdout.
func (s *agentStdio) writeHost(line []byte) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, err := s.hostOut.Write(line)
	return err
}

func (s *agentStdio) writeLocal(line []byte) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	line = s.claudeBackgroundReplyLocked(line)
	if !s.observeLocal(line) {
		return nil
	}
	_, err := s.hostOut.Write(line)
	return err
}

// agentLineWriter passes the local server's output to the host one whole line
// at a time, so a successor's lines never interleave with it, and lets the
// relay read the answers to the calls it recorded.
type agentLineWriter struct {
	stdio   *agentStdio
	pending []byte
}

func (w *agentLineWriter) Write(data []byte) (int, error) {
	w.pending = append(w.pending, data...)
	for {
		end := bytes.IndexByte(w.pending, '\n')
		if end < 0 {
			return len(data), nil
		}
		line := append([]byte(nil), w.pending[:end+1]...)
		w.pending = w.pending[end+1:]
		if err := w.stdio.writeLocal(line); err != nil {
			return 0, err
		}
	}
}

func (w *agentLineWriter) Close() error { return nil }

// agentEnrollmentRead reads an application's agent enrollment from the
// runtime, as Applications ReadAgentEnrollment answers this process.
type agentEnrollmentRead func(context.Context, string) (applications.AgentEnrollmentResult, error)

// agentEnrollmentOverride replaces the runtime's read in fixtures that run
// without a runtime.
var agentEnrollmentOverride agentEnrollmentRead

// agentEnrollmentHolds requires the runtime to read application enrolled at
// exactly the held candidate's path (CONNECTOR-HANDOVER-AUTH step 2). Any
// other answer, or none, refuses the handover.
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
		return fmt.Errorf("%w: the runtime keeps this connector at another path", errAgentHandoverRefused)
	}
	return nil
}

type agentStdioMode uint8

const (
	agentStdioOrdinary agentStdioMode = iota
	agentStdioRuntimeOwned
)

// startAgentStdio configures a dedicated helper's host connection. The
// runtime-owned connection stays with the exact process the runtime started.
// Ordinary connectors can transfer their stdio during a Setup image change.
func startAgentStdio(ctx context.Context, program string, args, environment []string, read agentEnrollmentRead, mode agentStdioMode, recovery ...*agentRuntimeChanges) *agentStdio {
	var launch func(context.Context) (*agentSuccessor, error)
	if mode == agentStdioOrdinary {
		if agentEnrollmentOverride != nil {
			read = agentEnrollmentOverride
		}
		folder, _ := os.Getwd()
		launch = agentSuccessorLauncher(program, folder, args, environment, read)
	}
	stdio := newAgentStdio(os.Stdin, stdoutCloser{os.Stdout}, reportStdioLine, launch)
	stdio.codex = nativecli.AgentApplicationBase(dedicatedAgentApplication(program)) == "oa-codex-integration"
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

// observeAgentFinalRefusal is called for every final admission refusal in this
// process (agentToolAdmission.refuse). An accepted legacy replacement retires
// one receiver for the runtime's own fresh inbox of the same chat; it is no
// verdict on this program, so the connection's handover stays open.
func observeAgentFinalRefusal(cause error) {
	if errors.Is(cause, errAgentChatLegacyReplaced) {
		return
	}
	if stdio := currentProcessAgentStdio(); stdio != nil {
		var inbox *agentInboxOutcomeError
		if errors.Is(cause, errAgentChatContextChanged) || errors.As(cause, &inbox) && inbox.outcome == wire.OutcomeEnded {
			stdio.noteFinalRefusal(func() bool { return false })
		} else {
			stdio.noteFinalRefusal(stdio.imageMoved)
		}
	}
}

func observeAgentParkedRefusal(admission *agentToolAdmission) {
	currentProcessAgentStdio().setParkedRecovery(admission, true)
}

func endAgentParkedRecovery(admission *agentToolAdmission) {
	currentProcessAgentStdio().setParkedRecovery(admission, false)
}

// requestAgentHandover tries one handover when this connection allows it,
// and reports whether one ran, is running or is done.
func requestAgentHandover(ctx context.Context, s *agentStdio) bool {
	if s == nil {
		return false
	}
	if s.switching.Load() || s.handedOver() {
		return true
	}
	if !s.canHandOver() {
		return false
	}
	if err := s.handOver(ctx); err != nil && !errors.Is(err, errAgentPublicationPending) {
		//unchecked: diagnostic for a failed handover; stderr has no fallback destination
		fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: %v\n", os.Getpid(), err)
	}
	return true
}
