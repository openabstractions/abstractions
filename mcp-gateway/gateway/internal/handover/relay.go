// Package handover keeps an agent host's stdio connection while the helper
// serving it is replaced by an updated connector.
//
// A connector update publishes over a running helper. The OS then names the
// running process by its moved image, and the runtime refuses it every
// admission, so its tools stay refused until the agent app starts a new
// helper. A Relay keeps the host's stdio instead and hands the connection to
// a successor: the published connector the host supplies through
// Options.Launch. The successor receives the host's recorded initialize and
// the latest session binding the old helper observed, then every later line;
// the old process relays bytes and holds no admission of its own. A host that
// binds through each request's _meta.threadId has its newest top-level
// thread replayed through Options.Thread.
//
// The host supplies the launch, the image check, its binding tools and its
// own line observers. The relay names no agent app.
package handover

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// ReplayIDPrefix prefixes the JSON-RPC ids of the requests the old process
// replays to its successor. Their responses never reach the host.
const ReplayIDPrefix = "oa-handover-"

var errReplayExit = errors.New("successor exited before replay completed")

// errRetirementPending is a handover tried before the previous
// candidate's exit is confirmed. The attempt is tried again at that exit.
var errRetirementPending = errors.New("handover: prior successor exit is unconfirmed")

// ErrPublicationPending is a launch that found no published image yet.
// Setup can move the previous image before its replacement exists; the
// next native change tries again.
var ErrPublicationPending = errors.New("successor image publication is pending")

// ErrHandoverRefused marks a handover that cannot succeed for this connection: no
// published connector to hand to, another publisher's signature, or a
// runtime verdict on this program. Only then does a tool call name the
// restart.
var ErrHandoverRefused = errors.New("handover refused")

// MovingSentence answers a tool call whose own deadline ended before the
// moved helper handed the connection to its successor.
const MovingSentence = "OpenAbstractions updated this connector and is moving this chat to it. Try again in a few seconds; nothing was done."

// ParkedSentence answers a tool call of a connection whose chat waits for a
// verified reconnection.
const ParkedSentence = "OpenAbstractions updated this connector. This chat is waiting for verified reconnection. Nothing was done."

// SendSentence answers the retry of a Send whose outcome the old
// helper left uncertain. The successor cannot reconcile it.
const SendSentence = "OpenAbstractions reconnected since this send, so its outcome cannot be reconciled on this connection. Do not send again; tell the person the outcome is not known."

// Successor is one started successor process: its stdin and stdout, Stop,
// which ends it when the handover fails, the channel that closes at its exit
// and the one that closes once that exit is confirmed. ReplayDeadline bounds
// a replay exchange on its pipes; nil leaves it to the context.
type Successor struct {
	In             io.WriteCloser
	Out            io.ReadCloser
	Stop           func()
	Exited         <-chan struct{}
	Retired        <-chan struct{}
	ReplayDeadline func(time.Time) error
	stopOnce       sync.Once
}

// RejectedSuccessor is a launch whose started candidate is not the verified
// connector. Retired closes once that candidate's exit is confirmed.
type RejectedSuccessor struct{ Retired <-chan struct{} }

func (*RejectedSuccessor) Error() string {
	return "handover: the started successor is not the verified connector"
}

// Close stops a successor once: it ends the replay deadline, stops the
// process and closes its pipes.
func (s *Successor) Close() {
	s.stopOnce.Do(func() {
		if s.ReplayDeadline != nil {
			_ = s.ReplayDeadline(time.Now())
		}
		if s.Stop != nil {
			s.Stop()
		}
		_ = s.In.Close()
		_ = s.Out.Close()
	})
}

// threadMemory bounds the distinct host threads a relay remembers for a
// thread-bound successor.
const threadMemory = 8

// ThreadBinding is a host that binds a chat through each request's
// _meta.threadId. Its successor receives StartTool carrying the thread the
// old helper bound, else the newest host thread TopLevel proves.
type ThreadBinding struct {
	// Valid accepts a thread id the host's metadata may carry.
	Valid func(string) bool
	// StartTool is the tool a successor binds a thread with.
	StartTool string
	// TopLevel proves a host thread is a person's chat and no worker.
	TopLevel func(string) bool
	// Unbound reports a successor that did not bind the replayed thread; the
	// successor still serves the host. nil reports nothing.
	Unbound func(thread, outcome string)
}

// Options are the host's parts of a relay.
type Options struct {
	// Report logs a host line the relay answered itself; nil logs nothing.
	Report func(string)
	// Launch starts a successor; nil disables handover.
	Launch func(context.Context) (*Successor, error)
	// ImageMoved reports that this process's image was moved aside.
	ImageMoved func() bool
	// Names reads a Send's receiver the way the gateway reconciles it.
	Names gateway.AgentNames
	// BindingTools are the tools that record the host's session binding,
	// each with the tool that ends it ("" for none).
	BindingTools map[string]string
	// PrivateStart reports a binding call whose binding belongs to this
	// helper occurrence and is never replayed.
	PrivateStart func(name string, arguments json.RawMessage) bool
	// Thread is set for a host that binds through request metadata.
	Thread *ThreadBinding
	// HostCall sees each host message before the local server does, and
	// reports false when it answered the message itself.
	HostCall func(RPC) bool
	// LocalLine may replace a local server line before the host reads it.
	// It runs under the output lock.
	LocalLine func([]byte) []byte
	// Transferred runs under the output lock as the successor takes the
	// connection, and returns the channel of local work to join, or nil.
	Transferred func() <-chan struct{}
	// UnreadPage is the cursor of the last message page the local server
	// showed the host, which this process's next read would have
	// acknowledged, or "". The successor's first read acknowledges it.
	UnreadPage func() string
}

// Relay is a dedicated helper's stdio for the whole host connection.
// Host lines go to the local MCP server until a handover, then to the
// successor. Whole lines from either reach the host's stdout one at a time.
type Relay struct {
	hostOut io.Writer
	outMu   sync.Mutex
	opts    Options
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
	// transferred closes when the successor takes the host's connection.
	transferred chan struct{}
	// hostEnds run when the host closes stdin, before the local server ends.
	hostEnds   []func()
	now        func() time.Time
	launch     func(context.Context) (*Successor, error)
	imageMoved func() bool
	// change closes, and is replaced, when a switch completes or a
	// native watch reports the published connector, its enrollment or the
	// runtime changed. A tool call waiting for the successor wakes on it.
	changeMu sync.Mutex
	change   chan struct{}
	// forwards are the calls this helper passes to its successor for the
	// moved local server, by replay id key.
	forwardSeq atomic.Uint64
	forwards   map[string]chan RPC

	// recMu guards what the old helper observed of its own connection.
	recMu      sync.Mutex
	hostSeen   bool
	initialize json.RawMessage
	binding    json.RawMessage
	// The SDK has one tools/list_changed subscription per server session.
	// Retain the host's acknowledged request until it ends or is transferred.
	toolListens           map[string]*toolListen
	transferredToolListen string
	// bound is the thread this process's receiving bound; the successor
	// receives it. threads are the valid _meta.threadId values of host
	// requests, newest last; with no bound thread, a thread-bound successor
	// receives the newest proven top-level.
	bound   string
	threads []string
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
	parked     map[any]struct{}
	parkChange chan struct{}
	// pageRead latches at the first message read the successor receives.
	pageRead atomic.Bool
	// attempt is the hand-over that runs now, or nil. attemptMu guards it.
	attemptMu sync.Mutex
	attempt   *transferAttempt
}

// transferAttempt is one running hand-over: done closes at its end, and err
// is its outcome then.
type transferAttempt struct {
	done chan struct{}
	err  error
}

// New starts reading host lines from in and writes whole lines to out.
func New(in io.Reader, out io.Writer, opts Options) *Relay {
	reader, writer := io.Pipe()
	moved := opts.ImageMoved
	if moved == nil {
		moved = func() bool { return false }
	}
	s := &Relay{hostOut: out, opts: opts, report: opts.Report, localIn: reader, local: writer, ended: make(chan struct{}), transferred: make(chan struct{}), inputEnded: make(chan struct{}), hostDone: make(chan struct{}), now: time.Now, launch: opts.Launch, imageMoved: moved,
		starts: map[string]json.RawMessage{}, sends: map[string]string{}, uncertain: map[string]bool{}}
	go func() {
		err := copyJSONRPCLines(in, hostLineWriter{s}, s.writeHost, s.report)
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

// Transport is the local MCP server's stdio.
func (s *Relay) Transport() *mcp.IOTransport {
	return &mcp.IOTransport{Reader: s.localIn, Writer: &lineWriter{stdio: s}, MaxLineLength: LineLimit + 1}
}

// RPC is the part of one JSON-RPC line the relay reads.
type RPC struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type callParams struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// requestKey is a request id's canonical JSON, the same for a host's
// request and the server's response to it.
func requestKey(id json.RawMessage) string {
	var value any
	if len(id) == 0 || json.Unmarshal(id, &value) != nil || value == nil {
		return ""
	}
	key, _ := json.Marshal(value)
	return string(key)
}

// sendIdentity names a Send the way the gateway reconciles it: a
// one-call Send by receiver and content, an explicit Send by its key.
func (s *Relay) sendIdentity(arguments json.RawMessage) string {
	var in gateway.MessagesSendInput
	if json.Unmarshal(arguments, &in) != nil {
		return ""
	}
	if in.Receiver != "" {
		key, _ := json.Marshal([]string{gateway.ReceiverName(s.opts.Names, in.Receiver), in.Context, in.Kind, in.Subject, in.Body})
		return "receiver:" + string(key)
	}
	if in.IdempotencyKey != "" {
		return "key:" + in.IdempotencyKey
	}
	return ""
}

type hostLineWriter struct{ s *Relay }

// Write receives exactly one validated host line from copyJSONRPCLines.
func (w hostLineWriter) Write(line []byte) (int, error) {
	s := w.s
	var message RPC
	_ = json.Unmarshal(line, &message)
	if message.Method == "notifications/cancelled" {
		s.cancelToolListen(message.Params)
	}
	call := message.Method == "tools/call" && requestKey(message.ID) != ""
	// A switch holds the route only to commit or roll back. A call that
	// reaches the local server while the switch runs waits for it in the
	// moved-image middleware by the call's own deadline.
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.successor != nil {
		if call && s.uncertainSend(message.Params) {
			s.answerHost(message.ID, uncertainSendResult())
			return len(line), nil
		}
		forward := line
		if call {
			forward = s.carryUnreadPageLine(line, message.Params)
		}
		// A successor that stopped reading has ended, and its copier ends
		// the process. The host's request ends with an error response.
		if _, err := s.successor.Write(forward); err != nil {
			s.successorLost(message, err)
		}
		return len(line), nil
	}
	if s.opts.HostCall != nil && !s.opts.HostCall(message) {
		return len(line), nil
	}
	s.recordHost(message)
	return s.local.Write(line)
}

// successorLostSentence is the JSON-RPC error message a host request gets when
// the successor stopped reading before the request reached it.
const successorLostSentence = "OpenAbstractions' updated connector stopped before this request reached it; nothing was done"

// successorLost answers a host line the successor did not take: a request
// gets a JSON-RPC error response, and every such line is reported.
func (s *Relay) successorLost(message RPC, cause error) {
	id := requestID(message.ID)
	if message.Method == "" || id == nil {
		if s.report != nil {
			s.report(fmt.Sprintf("a host line for the updated connector was not delivered: %v", cause))
		}
		return
	}
	rejectHostLine(s.writeHost, s.report, stdioRejection{id: id, code: jsonrpc.CodeInternalError, message: fmt.Sprintf("%s: %v", successorLostSentence, cause)})
}

// uncertainSend reports a Send call the old helper left uncertain.
func (s *Relay) uncertainSend(params json.RawMessage) bool {
	var call callParams
	if json.Unmarshal(params, &call) != nil || call.Name != gateway.ToolMessagesSend {
		return false
	}
	identity := s.sendIdentity(call.Arguments)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	return identity != "" && s.uncertain[identity]
}

// keepPendingSendsUncertainLocked marks each Send the local server is
// running at the switch uncertain, like an answered-uncertain one: it may
// have been accepted. A Send that waits for the successor has not run and
// stays as it was. The host request's entry stays, so a late local answer
// still settles it. Call with recMu held.
func (s *Relay) keepPendingSendsUncertainLocked() {
	for identity, n := range s.running {
		if n > 0 {
			s.uncertain[identity] = true
		}
	}
}

// SendRunsLocally counts a Send of params while the local server runs it,
// and returns the release for when it returns. Other calls are not counted.
func (s *Relay) SendRunsLocally(params json.RawMessage) func() {
	var call callParams
	if json.Unmarshal(params, &call) != nil || call.Name != gateway.ToolMessagesSend {
		return func() {}
	}
	identity := s.sendIdentity(call.Arguments)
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
func (s *Relay) recordHost(message RPC) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.hostSeen = true
	if message.Method == "tools/call" || message.Method == "initialize" {
		s.noteThreadLocked(message.Params)
	}
	id := requestKey(message.ID)
	switch message.Method {
	case "initialize":
		if id != "" {
			s.initialize = append(json.RawMessage(nil), message.Params...)
		}
	case subscribeListen:
		if listen := readToolListen(message); listen != nil {
			if s.toolListens == nil {
				s.toolListens = make(map[string]*toolListen)
			}
			s.toolListens[ListenKey(listen.id)] = listen
		}
	case "tools/call":
		var call callParams
		if id == "" || json.Unmarshal(message.Params, &call) != nil {
			return
		}
		if _, ok := s.opts.BindingTools[call.Name]; ok {
			if s.opts.PrivateStart != nil && s.opts.PrivateStart(call.Name, call.Arguments) {
				return // A private opt-in belongs to this helper occurrence.
			}
			s.starts[id] = append(json.RawMessage(nil), message.Params...)
			return
		}
		if call.Name == gateway.ToolMessagesSend {
			if identity := s.sendIdentity(call.Arguments); identity != "" {
				s.sends[id] = identity
			}
			return
		}
		for _, end := range s.opts.BindingTools {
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
// metadata a thread-bound host binds from. Call with recMu held.
func (s *Relay) noteThreadLocked(params json.RawMessage) {
	if s.opts.Thread == nil {
		return
	}
	var request struct {
		Meta struct {
			Thread any `json:"threadId"`
		} `json:"_meta"`
	}
	if json.Unmarshal(params, &request) != nil {
		return
	}
	thread, ok := request.Meta.Thread.(string)
	if !ok || s.opts.Thread.Valid == nil || !s.opts.Thread.Valid(thread) {
		return
	}
	kept := make([]string, 0, len(s.threads)+1)
	for _, seen := range s.threads {
		if seen != thread {
			kept = append(kept, seen)
		}
	}
	kept = append(kept, thread)
	if len(kept) > threadMemory {
		kept = kept[len(kept)-threadMemory:]
	}
	s.threads = kept
}

// BindThread records the thread this connection's receiving bound. A
// connection's binding never retargets, so the first one stays.
func (s *Relay) BindThread(thread string) {
	if s == nil {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.bound == "" {
		s.bound = thread
	}
}

// UnbindThread forgets thread when it is the one this connection's
// receiving bound, as when that receiver closes; the next bind is recorded.
func (s *Relay) UnbindThread(thread string) {
	if s == nil {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.bound == thread {
		s.bound = ""
	}
}

// BoundThread is the thread this connection's receiving bound, or "".
func (s *Relay) BoundThread() string {
	if s == nil {
		return ""
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	return s.bound
}

// handoverThread is the thread a thread-bound successor receives: the one
// this helper's receiving bound, else the newest host thread proven
// top-level, else "". The successor applies its own proof when the replayed
// start reaches it.
func (s *Relay) handoverThread(bound string, threads []string) string {
	if bound != "" {
		return bound
	}
	if s.opts.Thread == nil || s.opts.Thread.TopLevel == nil {
		return ""
	}
	for n := len(threads) - 1; n >= 0; n-- {
		if s.opts.Thread.TopLevel(threads[n]) {
			return threads[n]
		}
	}
	return ""
}

type startOutcome struct {
	Outcome string `json:"outcome"`
}

// resultOutcome reads a tool result's outcome word: its structured
// content's, else its first text's.
func resultOutcome(result json.RawMessage) (string, bool) {
	var answer struct {
		IsError           bool         `json:"isError"`
		StructuredContent startOutcome `json:"structuredContent"`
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
		var text startOutcome
		if json.Unmarshal([]byte(answer.Content[0].Text), &text) == nil {
			return text.Outcome, answer.IsError
		}
	}
	return "", answer.IsError
}

// observeLocal reads the local server's answers to the recorded calls: an
// observed start becomes the binding to replay, and a Send's answer settles
// or keeps its uncertainty, as the gateway's own reconciliation does.
func (s *Relay) observeLocal(line []byte) bool {
	var message RPC
	if json.Unmarshal(line, &message) != nil {
		return true
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if message.Method != "" {
		if message.Method == subscribeAck || message.Method == "notifications/tools/list_changed" {
			key, tools := toolNotification(message)
			if key != "" && key == s.transferredToolListen {
				return false
			}
			if listen := s.toolListens[key]; message.Method == subscribeAck && listen != nil {
				if tools {
					listen.acknowledged = true
				} else {
					s.retireToolListenLocked(key)
				}
			}
		}
		return true
	}
	id := requestKey(message.ID)
	if id == "" {
		return true
	}
	listenKey := ListenKey(message.ID)
	if listenKey != "" && listenKey == s.transferredToolListen {
		return false
	}
	s.retireToolListenLocked(listenKey)
	if params, ok := s.starts[id]; ok {
		delete(s.starts, id)
		if outcome, failed := resultOutcome(message.Result); !failed && outcome == "observed" && !s.noReplay {
			s.binding = params
		}
		return true
	}
	if identity, ok := s.sends[id]; ok {
		delete(s.sends, id)
		if len(message.Result) == 0 {
			return true
		}
		if sendUncertain(message.Result) {
			s.uncertain[identity] = true
		} else {
			delete(s.uncertain, identity)
		}
	}
	return true
}

func sendUncertain(result json.RawMessage) bool {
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

// NoteFinalRefusal records a final refusal of this process's admission. While
// moved reports the image current, the refusal is the runtime's word on this
// program (a revoked enrollment, or the chat another process took), so no
// successor may take the connection over.
func (s *Relay) NoteFinalRefusal(moved func() bool) {
	if s == nil || moved() {
		return
	}
	s.recMu.Lock()
	defer s.recMu.Unlock()
	s.fenced = true
}

// Park marks one of the host's admissions parked or no longer parked. A
// parked connection hands over only through a recovery.
func (s *Relay) Park(admission any, parked bool) {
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
			s.parked = make(map[any]struct{})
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

// Parked reports whether an admission is parked, and the channel that
// closes at the next change.
func (s *Relay) Parked() (bool, <-chan struct{}) {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if s.parkChange == nil {
		s.parkChange = make(chan struct{})
	}
	return len(s.parked) != 0, s.parkChange
}

// ParkedAdmissions are the admissions Park holds parked now.
func (s *Relay) ParkedAdmissions() []any {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	admissions := make([]any, 0, len(s.parked))
	for admission := range s.parked {
		admissions = append(admissions, admission)
	}
	return admissions
}

// canHandOver reports whether a handover may be tried now.
func (s *Relay) canHandOver() bool {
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
func (s *Relay) retirementComplete() bool {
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

func (s *Relay) rollbackSuccessor(successor *Successor) {
	if successor != nil {
		s.retiring = successor.Retired
		if s.retiring == nil {
			s.retiring = successor.Exited
		}
		successor.Close()
	}
}

// retirement closes when the stopped candidate's exit is confirmed; it is
// closed when none is pending.
func (s *Relay) retirement() <-chan struct{} {
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.retirementComplete() {
		done := make(chan struct{})
		close(done)
		return done
	}
	return s.retiring
}

// HandedOver reports whether a successor serves the host.
func (s *Relay) HandedOver() bool {
	if s == nil {
		return false
	}
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	return s.successor != nil
}

// HandOver starts a successor, replays the host's initialize and binding to
// it, and routes every later host line to it. Host lines meanwhile go to the
// local server. On failure the successor is stopped and the
// local server keeps the host.
func (s *Relay) HandOver(ctx context.Context) error {
	return s.transfer(ctx, false)
}

// Recover hands a parked connection over: its retained chat binding must
// reach the successor, or the attempt fails.
func (s *Relay) Recover(ctx context.Context) error {
	return s.transfer(ctx, true)
}

// transfer starts a hand-over, or joins the one that runs, and waits for its
// end by ctx. The hand-over outlives the caller's wait: the successor's
// arrival commits it however late, and only the successor's exit or the
// host's end stops it. Host lines meanwhile go to the local server.
func (s *Relay) transfer(ctx context.Context, recovery bool) error {
	if s == nil || s.launch == nil {
		return errors.New("handover unavailable")
	}
	s.attemptMu.Lock()
	attempt := s.attempt
	if attempt == nil {
		attempt = &transferAttempt{done: make(chan struct{})}
		s.attempt = attempt
		run := context.WithoutCancel(ctx)
		go func() {
			err := s.transferToSuccessor(run, recovery)
			s.attemptMu.Lock()
			attempt.err = err
			s.attempt = nil
			s.attemptMu.Unlock()
			close(attempt.done)
		}()
	}
	s.attemptMu.Unlock()
	select {
	case <-attempt.done:
		return attempt.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Relay) transferToSuccessor(ctx context.Context, recovery bool) error {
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
		if s.HandedOver() {
			s.NoteChange()
		}
	}()
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if s.successor != nil {
		return nil
	}
	if !s.retirementComplete() {
		return errRetirementPending
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.inputEnded:
		return fmt.Errorf("%w: the host ended its connection", ErrHandoverRefused)
	default:
	}
	s.recMu.Lock()
	hostSeen, fenced, noReplay := s.hostSeen, s.fenced, s.noReplay
	parked := len(s.parked) != 0
	s.keepPendingSendsUncertainLocked()
	initialize, binding := s.initialize, s.binding
	recordedBinding := binding
	bound, threads := s.bound, append([]string(nil), s.threads...)
	listen, ambiguous := s.toolListenLocked()
	s.recMu.Unlock()
	if !hostSeen || fenced || parked && !recovery {
		return fmt.Errorf("%w for this connection", ErrHandoverRefused)
	}
	if ambiguous {
		return errors.New("handover: host tool subscription is still unsettled")
	}
	if noReplay {
		binding = nil
	}
	var threadStart json.RawMessage
	thread := ""
	if s.opts.Thread != nil && binding == nil {
		if thread = s.handoverThread(bound, threads); thread != "" {
			threadStart, _ = json.Marshal(map[string]any{"name": s.opts.Thread.StartTool, "arguments": map[string]any{}, "_meta": map[string]any{"threadId": thread}})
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
		if successor == nil && errors.Is(err, ErrPublicationPending) {
			// Setup can move the previous image before its replacement exists.
			// No image was tried, so the launch cooldown has not started.
			return err
		}
		s.rollbackSuccessor(successor)
		var rejected *RejectedSuccessor
		if errors.As(err, &rejected) {
			s.retiring = rejected.Retired
		}
		return err
	}
	lines := bufio.NewReaderSize(successor.Out, 64<<10)
	replay := func(n int, method string, params json.RawMessage) (RPC, error) {
		id := fmt.Sprintf("%s%d", ReplayIDPrefix, n)
		request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if err != nil {
			return RPC{}, err
		}
		want := requestKey(json.RawMessage(`"` + id + `"`))
		return successor.exchangeReplay(ctx, lines, request, s.inputEnded, nil, func(message RPC) bool {
			return message.Method == "" && requestKey(message.ID) == want
		})
	}
	var answer RPC
	if initialize != nil {
		answer, err = replay(1, "initialize", initialize)
		if err == nil && len(answer.Error) != 0 && string(answer.Error) != "null" {
			err = fmt.Errorf("successor refused the host's initialize: %s", answer.Error)
		}
		if err == nil {
			_, err = successor.exchangeReplay(ctx, lines, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`), s.inputEnded, nil, nil)
		}
	}
	// The successor answers the ping only once the runtime has admitted
	// it; the switch commits only on that answer.
	if err == nil {
		answer, err = replay(2, "ping", json.RawMessage(`{}`))
		if err == nil && len(answer.Error) != 0 && string(answer.Error) != "null" {
			err = fmt.Errorf("successor refused: %s", answer.Error)
		}
	}
	// The successor's start waits for its own presence admission before it
	// answers. An unavailable answer ends this attempt; a later call or
	// native change tries the handover again.
	n := 2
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
			outcome, failed := resultOutcome(answer.Result)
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
			case <-successor.Exited:
				timer.Stop()
				return "", errReplayExit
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
	if err == nil && threadStart != nil {
		// The successor binds the thread only after its own top-level proof.
		// An unbound successor still serves the host, and the host's next
		// call from the chat binds it.
		var outcome string
		if outcome, err = bind(threadStart); err == nil && outcome != "observed" {
			if recovery {
				err = fmt.Errorf("successor did not re-admit the retained chat thread (%s)", outcome)
			} else if s.opts.Thread.Unbound != nil {
				s.opts.Thread.Unbound(thread, outcome)
			}
		}
	}
	if err == nil && listen != nil {
		err = replayToolListen(ctx, successor, lines, listen, s.inputEnded)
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
		s.opts.Thread != nil && (s.bound != bound || !slices.Equal(s.threads, threads))
	if ambiguous || current != listen || bindingChanged || s.fenced ||
		ctx.Err() != nil || replayAborted(s.inputEnded, nil, successor.Exited) != nil {
		s.recMu.Unlock()
		s.outMu.Unlock()
		s.rollbackSuccessor(successor)
		return errors.New("handover: host connection changed during replay")
	}
	s.keepPendingSendsUncertainLocked()
	var transferred string
	if listen != nil {
		transferred = ListenKey(listen.id)
		s.transferredToolListen = transferred
	}
	s.successor = successor.In
	s.recMu.Unlock()
	// A receiving host can rebind as soon as it reads the transfer hint.
	// Calls can now queue on routeMu for the successor. Retain the output
	// order so it cannot send anything before the old token is retired.
	localDone := s.retireLocalLocked()
	// The successor is the updated connector, and its tools and schemas may
	// differ from the ones the host listed. Its disclosure starts at core.
	_, _ = s.hostOut.Write(toolListReset(listen))
	s.outMu.Unlock()
	go s.relaySuccessor(lines, successor, transferred)
	if localDone != nil {
		// Native cleanup may need the old server or its route. Both relay
		// locks must be free while joining that exact operation.
		s.routeMu.Unlock()
		<-localDone
		s.routeMu.Lock()
	}
	return nil
}

// retireLocalLocked ends the local route under the output lock and returns
// the host's local work to join, or nil.
func (s *Relay) retireLocalLocked() <-chan struct{} {
	if !s.routeMoved.Swap(true) {
		close(s.transferred)
	}
	if s.opts.Transferred != nil {
		return s.opts.Transferred()
	}
	return nil
}

// toolsChanged tells the host to list the tools again (MCP
// notifications/tools/list_changed; the server declares tools.listChanged).
const toolsChanged = `{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`

const (
	subscribeListen = "subscriptions/listen"
	subscribeAck    = "notifications/subscriptions/acknowledged"
)

type toolListen struct {
	id           json.RawMessage
	meta         json.RawMessage
	acknowledged bool
	cancelled    chan struct{}
}

func ListenKey(raw json.RawMessage) string {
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

func readToolListen(message RPC) *toolListen {
	if ListenKey(message.ID) == "" {
		return nil
	}
	var params struct {
		Meta          json.RawMessage               `json:"_meta"`
		Notifications mcp.NotificationSubscriptions `json:"notifications"`
	}
	if json.Unmarshal(message.Params, &params) != nil || !params.Notifications.ToolsListChanged {
		return nil
	}
	return &toolListen{id: message.ID, meta: params.Meta, cancelled: make(chan struct{})}
}

// Let a matching cancellation interrupt a blocked replay before the host's
// line takes routeMu. The line itself still goes to its actual owner.
func (s *Relay) cancelToolListen(raw json.RawMessage) {
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(raw, &params) != nil {
		return
	}
	key := ListenKey(params.RequestID)
	s.recMu.Lock()
	defer s.recMu.Unlock()
	if key != s.transferredToolListen {
		s.retireToolListenLocked(key)
	}
}

func (s *Relay) retireToolListenLocked(key string) {
	if listen := s.toolListens[key]; listen != nil {
		delete(s.toolListens, key)
		close(listen.cancelled)
	}
}

func toolNotification(message RPC) (key string, tools bool) {
	var params struct {
		Meta          map[string]json.RawMessage    `json:"_meta"`
		Notifications mcp.NotificationSubscriptions `json:"notifications"`
	}
	if json.Unmarshal(message.Params, &params) != nil {
		return "", false
	}
	return ListenKey(params.Meta[mcp.MetaKeySubscriptionID]), params.Notifications.ToolsListChanged
}

// The SDK assigns one tools subscriber to this session. Keep the old
// connection while pending or overlapping requests obscure that ownership.
// Call under recMu.
func (s *Relay) toolListenLocked() (*toolListen, bool) {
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

func replayToolListen(ctx context.Context, successor *Successor, lines *bufio.Reader, listen *toolListen, inputEnded <-chan struct{}) error {
	// Retain the host's request identity and negotiated metadata. Replay
	// the tools notification that the old session actually acknowledged.
	params := map[string]any{"notifications": mcp.NotificationSubscriptions{ToolsListChanged: true}}
	if len(listen.meta) != 0 {
		params["_meta"] = listen.meta
	}
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": listen.id, "method": subscribeListen, "params": params})
	if err != nil {
		return err
	}
	want := ListenKey(listen.id)
	answer, err := successor.exchangeReplay(ctx, lines, raw, inputEnded, listen.cancelled, func(message RPC) bool {
		if message.Method == "" {
			return ListenKey(message.ID) == want
		}
		key, _ := toolNotification(message)
		return message.Method == subscribeAck && key == want
	})
	if err != nil {
		return err
	}
	if _, tools := toolNotification(answer); answer.Method != subscribeAck || !tools {
		return errors.New("successor did not acknowledge the host tool subscription")
	}
	return nil
}

func toolListReset(listen *toolListen) []byte {
	if listen == nil {
		return []byte(toolsChanged + "\n")
	}
	// json.Marshal copies this validated raw JSON request ID without changing
	// its type. This is the same correlation the SDK uses on its notifications.
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed",
		"params": map[string]any{"_meta": map[string]json.RawMessage{mcp.MetaKeySubscriptionID: listen.id}}})
	return append(line, '\n')
}

func toolListenReply(line []byte, transferred string) bool {
	var message RPC
	return transferred != "" && json.Unmarshal(line, &message) == nil && message.Method == "" && ListenKey(message.ID) == transferred
}

// readLine reads one successor line of at most LineLimit
// bytes; a longer line is dropped whole and reported as nil.
func readLine(lines *bufio.Reader) ([]byte, error) {
	var line []byte
	overlong := false
	for {
		chunk, err := lines.ReadSlice('\n')
		if !overlong && len(line)+len(chunk) <= LineLimit+1 {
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
		return errReplayExit
	default:
		return nil
	}
}

// exchangeReplay bounds only what the caller bounds. An abort interrupts and
// joins the parent pipe operation independently of the child's exit.
func (s *Successor) exchangeReplay(ctx context.Context, lines *bufio.Reader, request []byte, inputEnded, cancelled <-chan struct{}, matches func(RPC) bool) (RPC, error) {
	if err := errors.Join(ctx.Err(), replayAborted(inputEnded, cancelled, s.Exited)); err != nil {
		return RPC{}, err
	}
	if deadline, ok := ctx.Deadline(); ok && s.ReplayDeadline != nil {
		if err := s.ReplayDeadline(deadline); err != nil {
			return RPC{}, err
		}
	}
	type found struct {
		answer RPC
		err    error
	}
	result := make(chan found, 1)
	go func() {
		frame := append(request, '\n')
		n, err := s.In.Write(frame)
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
			line, err := readLine(lines)
			var message RPC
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
		if err := errors.Join(r.err, ctx.Err(), replayAborted(inputEnded, cancelled, s.Exited)); err != nil {
			return RPC{}, err
		}
		if s.ReplayDeadline != nil {
			return r.answer, s.ReplayDeadline(time.Time{})
		}
		return r.answer, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-inputEnded:
		err = io.EOF
	case <-cancelled:
		err = context.Canceled
	case <-s.Exited:
		err = errReplayExit
	}
	if s.ReplayDeadline != nil {
		err = errors.Join(err, s.ReplayDeadline(time.Now()))
	} else {
		// In-process fixture pipes interrupt a pending operation on Close.
		s.Close()
	}
	<-result
	return RPC{}, err
}

// replayAnswer reports a successor line answering one of the replayed
// requests.
func replayAnswer(line []byte) bool {
	var message RPC
	if json.Unmarshal(line, &message) != nil || message.Method != "" {
		return false
	}
	var id string
	return json.Unmarshal(message.ID, &id) == nil && len(id) > len(ReplayIDPrefix) && id[:len(ReplayIDPrefix)] == ReplayIDPrefix
}

// relaySuccessor copies successor lines to the host until the successor
// ends, then ends the local server, which ends this process.
func (s *Relay) relaySuccessor(lines *bufio.Reader, successor *Successor, transferred string) {
	if successor.Exited != nil && successor.ReplayDeadline != nil {
		go func() {
			select {
			case <-successor.Exited:
				_ = successor.ReplayDeadline(time.Now())
			case <-s.ended:
			}
		}()
	}
	for {
		line, err := readLine(lines)
		if len(bytes.TrimSpace(line)) != 0 && !s.forwardAnswer(line) && (!replayAnswer(line) || toolListenReply(line, transferred)) {
			if line[len(line)-1] != '\n' {
				line = append(line, '\n')
			}
			s.writeHost(line)
		}
		if err != nil {
			break
		}
	}
	successor.Close()
	s.local.Close()
	close(s.ended)
}

// hostEnded runs once the host closed its side of stdio. It closes the
// successor's stdin, which ends a successor that follows its host, and ends
// the local server, which ends this process. The host's end comes first, so
// nothing waits for a successor that keeps its stdout open.
func (s *Relay) hostEnded(err error) {
	s.routeMu.Lock()
	successor := s.successor
	s.routeMu.Unlock()
	if successor != nil {
		successor.Close()
	}
	s.local.CloseWithError(err)
}

// answerHost writes the relay's own answer to one host call.
func (s *Relay) answerHost(id json.RawMessage, result *mcp.CallToolResult) {
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err == nil {
		s.writeHost(append(raw, '\n'))
	}
}

// writeHost writes one whole line to the host's stdout.
func (s *Relay) writeHost(line []byte) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	_, err := s.hostOut.Write(line)
	return err
}

func (s *Relay) writeLocal(line []byte) error {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.opts.LocalLine != nil {
		line = s.opts.LocalLine(line)
	}
	if !s.observeLocal(line) {
		return nil
	}
	_, err := s.hostOut.Write(line)
	return err
}

// lineWriter passes the local server's output to the host one whole line
// at a time, so a successor's lines never interleave with it, and lets the
// relay read the answers to the calls it recorded.
type lineWriter struct {
	stdio   *Relay
	pending []byte
}

func (w *lineWriter) Write(data []byte) (int, error) {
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

func (w *lineWriter) Close() error { return nil }

// Request tries one handover when this connection allows it, and reports
// whether one ran, is running or is done.
func (s *Relay) Request(ctx context.Context) bool {
	if s == nil {
		return false
	}
	if s.switching.Load() || s.HandedOver() {
		return true
	}
	if !s.canHandOver() {
		return false
	}
	if err := s.HandOver(ctx); err != nil && !errors.Is(err, ErrPublicationPending) && s.report != nil {
		s.report(err.Error())
	}
	return true
}

// OnHostEnd runs end when the host closes stdin, before the local server
// ends. It reports false when the host already closed it.
func (s *Relay) OnHostEnd(end func()) bool {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	select {
	case <-s.inputEnded:
		return false
	default:
	}
	s.hostEnds = append(s.hostEnds, end)
	return true
}

// CanLaunch reports whether this connection has a successor to hand to.
func (s *Relay) CanLaunch() bool { return s != nil && s.launch != nil }

// ImageMoved reports that this process's image was moved aside.
func (s *Relay) ImageMoved() bool { return s.imageMoved() }

// Moved reports that the local route ended: the successor serves the host.
func (s *Relay) Moved() bool { return s.routeMoved.Load() }

// Transferred closes when the successor takes the host's connection. The
// process then keeps only the relay.
func (s *Relay) Transferred() <-chan struct{} { return s.transferred }

// LockOutput takes the output lock, so a host's own line never interleaves
// with the relay's. HostOut is valid until UnlockOutput.
func (s *Relay) LockOutput() { s.outMu.Lock() }

// UnlockOutput releases the output lock.
func (s *Relay) UnlockOutput() { s.outMu.Unlock() }

// HostOut is the host's stdout. Write to it only under the output lock.
func (s *Relay) HostOut() io.Writer { return s.hostOut }

// Owns reports whether transport is this relay's local stdio.
func (s *Relay) Owns(transport mcp.Transport) bool {
	native, ok := transport.(*mcp.IOTransport)
	if s == nil || !ok || s.localIn == nil || native.Reader != s.localIn {
		return false
	}
	writer, ok := native.Writer.(*lineWriter)
	return ok && writer.stdio == s
}

// Fenced reports a final refusal of this process's current image: no
// successor may take the connection over.
func (s *Relay) Fenced() bool {
	s.recMu.Lock()
	defer s.recMu.Unlock()
	return s.fenced
}

// Done closes once the host closed stdin and the local server's input ended.
func (s *Relay) Done() <-chan struct{} { return s.hostDone }

// carryUnreadPage gives the successor's first message read the cursor of the
// page this process showed the host, so that read acknowledges the page as
// this process's next read would have. It returns the tools/call params to
// send. A read that names its own cursor, and every other call, passes
// unchanged.
func (s *Relay) carryUnreadPage(params json.RawMessage) json.RawMessage {
	var call callParams
	if json.Unmarshal(params, &call) != nil || call.Name != gateway.ToolMessagesWait && call.Name != gateway.ToolMessagesRead {
		return params
	}
	if !s.pageRead.CompareAndSwap(false, true) || s.opts.UnreadPage == nil {
		return params
	}
	cursor := s.opts.UnreadPage()
	if cursor == "" {
		return params
	}
	arguments := map[string]json.RawMessage{}
	if len(call.Arguments) != 0 && string(call.Arguments) != "null" && json.Unmarshal(call.Arguments, &arguments) != nil {
		return params
	}
	var after string
	if raw, ok := arguments["after"]; ok && (json.Unmarshal(raw, &after) != nil || after != "") {
		return params
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(params, &fields) != nil {
		return params
	}
	var err error
	if arguments["after"], err = json.Marshal(cursor); err != nil {
		return params
	}
	if fields["arguments"], err = json.Marshal(arguments); err != nil {
		return params
	}
	carried, err := json.Marshal(fields)
	if err != nil {
		return params
	}
	return carried
}

// carryUnreadPageLine is carryUnreadPage for one whole host line.
func (s *Relay) carryUnreadPageLine(line []byte, params json.RawMessage) []byte {
	carried := s.carryUnreadPage(params)
	if bytes.Equal(carried, params) {
		return line
	}
	var whole map[string]json.RawMessage
	if json.Unmarshal(line, &whole) != nil {
		return line
	}
	whole["params"] = carried
	out, err := json.Marshal(whole)
	if err != nil {
		return line
	}
	return append(out, '\n')
}
