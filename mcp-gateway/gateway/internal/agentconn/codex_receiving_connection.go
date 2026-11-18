package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"log"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/setupio"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/chatlifetime"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// Host request metadata supplies routing only. Native enrollment and message
// rights retain authority; tool arguments and session-tree IDs never bind it.
type codexReceivingConnection struct {
	mu              sync.Mutex
	ctx             context.Context
	cancel          context.CancelFunc
	thread          string
	started, closed bool
	done            chan struct{}
	run             func(context.Context, string) error
	report          func(string)
	binding         func(bool)
	bindChat        func(string) error
	// bound learns each thread this connection binds; nil learns nothing.
	bound func(string)
	// topLevel proves a thread top-level before host metadata binds it.
	topLevel func(string) bool
	// initializeProof keeps the initial metadata ahead of later calls until
	// it is proven, refused, or past its deadline.
	initializeProof *codexInitializeProof
}

const codexInitializeProofBudget = 5 * time.Second

type codexInitializeProof struct {
	thread string
	ctx    context.Context
	cancel context.CancelFunc
}

func newCodexReceivingConnection(ctx context.Context, run func(context.Context, string) error, report func(string)) *codexReceivingConnection {
	ctx, cancel := context.WithCancel(ctx)
	r := &codexReceivingConnection{ctx: ctx, cancel: cancel, done: make(chan struct{}), run: run, report: report}
	receivingHome, topLevel := codexReceivingHome, codexThreadTopLevel
	r.topLevel = func(thread string) bool {
		//unchecked: an unknown Codex folder reads as "", and codexProvenTopLevel proves no thread under a home that is not absolute
		home, _ := receivingHome()
		return topLevel(home, thread)
	}
	r.report("unavailable_missing_thread_metadata")
	return r
}

// proveAfterInitialize gives the initial thread one proof attempt without
// holding the initialize response. The connection owns the attempt when
// the request ends. Its deadline cannot outlast an explicit caller deadline.
func (r *codexReceivingConnection) proveAfterInitialize(ctx context.Context, meta map[string]any) {
	thread, ok := meta["threadId"].(string)
	if !ok || !codexQueueThread.MatchString(thread) || ctx.Err() != nil {
		return
	}
	r.mu.Lock()
	if r.started || r.closed || r.ctx.Err() != nil || r.initializeProof != nil || r.topLevel == nil {
		r.mu.Unlock()
		return
	}
	deadline := time.Now().Add(codexInitializeProofBudget)
	if caller, ok := ctx.Deadline(); ok && caller.Before(deadline) {
		deadline = caller
	}
	proofCtx, cancel := context.WithDeadline(r.ctx, deadline)
	proof := &codexInitializeProof{thread: thread, ctx: proofCtx, cancel: cancel}
	r.initializeProof = proof
	topLevel := r.topLevel
	r.mu.Unlock()
	go r.completeInitializeProof(proof, topLevel)
}

func (r *codexReceivingConnection) completeInitializeProof(proof *codexInitializeProof, topLevel func(string) bool) {
	defer proof.cancel()
	var proven bool
	func() {
		// The request guard cannot catch a fault in the detached proof.
		defer func() {
			if recover() != nil {
				log.Print("gateway: Codex initialize thread proof failed")
			}
		}()
		proven = proof.ctx.Err() == nil && topLevel(proof.thread)
	}()
	r.mu.Lock()
	r.initializeProof = nil
	if !proven || proof.ctx.Err() != nil || r.closed || r.started {
		r.mu.Unlock()
		return
	}
	r.startLocked(proof.thread)
}

// observe binds the first valid host thread proven top-level and reports
// whether a call comes from another thread. One Codex helper serves a chat
// and its sub-agent threads, so a call with missing, invalid or another
// thread's metadata leaves the binding and its receiver running; the
// middleware refuses only that call's chat-bound messaging (AB-1p ruling
// 2026-11-22). The binding never retargets or restarts. A thread not proven
// top-level (ruling 3, 2026-11-22) leaves the connection unbound and its call
// is handled as another thread's; the main chat binds on its next call.
func (r *codexReceivingConnection) observe(ctx context.Context, meta map[string]any) (foreign bool) {
	thread, ok := meta["threadId"].(string)
	valid := ok && codexQueueThread.MatchString(thread)
	r.mu.Lock()
	for r.initializeProof != nil && r.initializeProof.ctx.Err() == nil && !r.started && !r.closed {
		if !valid {
			r.mu.Unlock()
			return true
		}
		pending := r.initializeProof.ctx.Done()
		r.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return true
		}
		r.mu.Lock()
	}
	if r.started {
		foreign = !valid || thread != r.thread
		r.mu.Unlock()
		return foreign
	}
	if r.closed || ctx.Err() != nil || r.ctx.Err() != nil {
		r.mu.Unlock()
		return true
	}
	if !valid {
		r.mu.Unlock()
		return false
	}
	// An expired proof may still be in an OS read. A later request can
	// prove a different thread. Avoid a duplicate read of the same thread.
	if r.initializeProof != nil && r.initializeProof.thread == thread {
		r.mu.Unlock()
		return true
	}
	topLevel := r.topLevel
	r.mu.Unlock()
	if topLevel == nil || !topLevel(thread) {
		return true
	}
	r.mu.Lock()
	if r.started {
		foreign = thread != r.thread
		r.mu.Unlock()
		return foreign
	}
	if r.closed || ctx.Err() != nil || r.ctx.Err() != nil {
		r.mu.Unlock()
		return true
	}
	r.startLocked(thread)
	return false
}

// ended reports receiving that has stopped while the connection is open: its
// receiver returned for good, or the binding was refused or stopped.
func (r *codexReceivingConnection) ended() bool {
	r.mu.Lock()
	closed, started := r.closed, r.started
	r.mu.Unlock()
	if closed {
		return true
	}
	if !started {
		return false
	}
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// restore binds a thread the host app has loaded for this connection before
// any request carried its metadata. It never replaces a binding: a connection
// already bound, or closed, ignores it. Later host metadata must name the same
// thread, as for any binding.
func (r *codexReceivingConnection) restore(thread string) bool {
	if !codexQueueThread.MatchString(thread) {
		return false
	}
	r.mu.Lock()
	if r.closed || r.started {
		r.mu.Unlock()
		return false
	}
	r.startLocked(thread)
	r.mu.Lock()
	bound := r.started && r.thread == thread && !r.closed
	r.mu.Unlock()
	return bound
}

// settled reports a connection that is bound or closed; restoring ends then.
func (r *codexReceivingConnection) settled() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started || r.closed
}

// startLocked is entered with r.mu held and releases it.
func (r *codexReceivingConnection) startLocked(thread string) {
	r.thread, r.started = thread, true
	if r.bindChat != nil {
		if err := r.bindChat(thread); err != nil {
			r.started = false
			r.mu.Unlock()
			r.stop("unavailable_chat_metadata")
			return
		}
	}
	if r.initializeProof != nil {
		r.initializeProof.cancel()
	}
	if r.binding != nil {
		r.binding(true)
	}
	if r.bound != nil {
		r.bound(thread)
	}
	go func() {
		defer close(r.done)
		if err := r.run(r.ctx, thread); err != nil && r.ctx.Err() == nil {
			r.report("unavailable_receiver_stopped")
		}
	}()
	r.mu.Unlock()
}

func (r *codexReceivingConnection) stop(reason string) {
	r.mu.Lock()
	first := !r.closed
	r.closed = true
	if first && r.binding != nil {
		r.binding(false)
	}
	r.cancel()
	started := r.started
	r.mu.Unlock()
	if first {
		r.report(reason)
	}
	if started {
		<-r.done
	}
}

// codexChatBoundTools act as the bound chat: they read its inbox, watch it,
// or send with its context and return route. On a Codex helper every send,
// reply and prepare uses that route once the chat is bound.
var codexChatBoundTools = map[string]bool{
	gateway.ToolMessagesInboxOpen: true,
	gateway.ToolMessagesWait:      true,
	gateway.ToolMessagesRead:      true,
	"oa_messages_watch":           true,
	gateway.ToolMessagesSend:      true,
	gateway.ToolMessagesReply:     true,
	gateway.ToolMessagesPrepare:   true,
	// It asks the person about the bound chat's own reply-only turn.
	gateway.ToolMessagesRequestFullTools: true,
}

// codexChatReads report a receiving state when receiving has ended.
var codexChatReads = map[string]bool{gateway.ToolMessagesInboxOpen: true, gateway.ToolMessagesWait: true, gateway.ToolMessagesRead: true, "oa_messages_watch": true}

const (
	codexForeignThreadReason  = "This thread isn't the Codex chat connected to OpenAbstractions. Ask the main chat to send it."
	codexReceivingEndedReason = "receiving ended for this connection; restart the OA connection in Codex"
)

type codexForeignThreadKey struct{}

func codexForeignThread(ctx context.Context) bool {
	foreign, _ := ctx.Value(codexForeignThreadKey{}).(bool)
	return foreign
}

func codexChatRefusal(outcome, reason string) *mcp.CallToolResult {
	raw, _ := json.Marshal(map[string]string{"outcome": outcome, "reason": reason})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

// codexBareUnavailable reports a tool answer of unavailable with no state or
// reason.
func codexBareUnavailable(result mcp.Result) bool {
	out, ok := result.(*mcp.CallToolResult)
	if !ok || out == nil {
		return false
	}
	var raw []byte
	switch structured := out.StructuredContent.(type) {
	case json.RawMessage:
		raw = structured
	case nil:
		if len(out.Content) != 0 {
			if text, ok := out.Content[0].(*mcp.TextContent); ok {
				raw = []byte(text.Text)
			}
		}
	default:
		raw, _ = json.Marshal(structured)
	}
	var answer map[string]any
	if json.Unmarshal(raw, &answer) != nil {
		return false
	}
	_, state := answer["state"]
	reason, _ := answer["reason"].(string)
	return answer["outcome"] == "unavailable" && !state && reason == ""
}

func (r *codexReceivingConnection) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		if method == "initialize" {
			result, err := next(ctx, method, request)
			if err == nil && request.GetParams() != nil {
				r.proveAfterInitialize(ctx, request.GetParams().GetMeta())
			}
			return result, err
		}
		if method == "tools/call" && request.GetParams() != nil {
			foreign := r.observe(ctx, request.GetParams().GetMeta())
			if tool, ok := request.(*mcp.CallToolRequest); ok && method == "tools/call" && tool.Params != nil {
				name := tool.Params.Name
				if foreign {
					if codexChatBoundTools[name] {
						//unchecked: bounded routing label; stderr has no fallback destination
						fmt.Fprintf(os.Stderr, "OA_CODEX_RECEIVING foreign_thread_refused tool=%s\n", name)
						return codexChatRefusal("not_permitted", codexForeignThreadReason), nil
					}
					ctx = gateway.WithOtherThread(context.WithValue(ctx, codexForeignThreadKey{}, true))
				} else if codexChatReads[name] {
					// A bare unavailable read after receiving ended names that
					// state; admission and runtime answers keep their own.
					result, err := next(ctx, method, request)
					if err == nil && codexBareUnavailable(result) && r.ended() {
						return codexChatRefusal("unavailable", codexReceivingEndedReason), nil
					}
					return result, err
				}
			}
		}
		return next(ctx, method, request)
	}
}

const codexSessionStartTool = "oa_codex_session_start"

// This private tool is installed only by the dedicated native Codex owner.
// Its empty arguments carry no identity. The ordinary receiving middleware
// observes host-supplied request metadata before this handler is reached.
func (r *codexReceivingConnection) addSessionStartTool(server *mcp.Server, b *messagesBackend) {
	server.AddTool(&mcp.Tool{Name: codexSessionStartTool, Description: "Internal session-start binding; no ordinary model call is needed. Host request metadata supplies routing; this grants no permissions.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		r.mu.Lock()
		bound := r.started && !r.closed
		r.mu.Unlock()
		if codexForeignThread(ctx) {
			// A worker or other chat's thread never binds this connection.
			return codexChatRefusal("not_permitted", codexForeignThreadReason), nil
		}
		if !bound || codexReceivingPresence(ctx, b) != nil {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"unavailable"}`}}}, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"outcome":"observed"}`}}}, nil
	})
}

func codexReceivingPresence(ctx context.Context, b *messagesBackend) error {
	if nativecli.AgentApplicationBase(b.application) != "oa-codex-integration" {
		return errors.New("Codex native receiving unavailable")
	}
	return chatReceivingPresence(ctx, b)
}

func chatReceivingPresence(ctx context.Context, b *messagesBackend) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.status == nil || b.status.admission == nil {
		return errors.New("Codex native receiving unavailable")
	}
	a := b.status.admission
	state := a.Snapshot()
	if state.Closed || state.Final || !state.Within(time.Now()) {
		return errors.New("Codex native receiving unavailable")
	}
	if !state.Ready {
		return errCodexReceivingSuspended
	}
	return nil
}

func codexReceivingQueue(ctx context.Context, b *messagesBackend, cli codexReceiverCLI, thread string, driver setupRunner, states ...*wakeTicketState) setupRunner {
	return func(request context.Context, program, directory string, args []string) (cliResult, error) {
		call, done, admitted := b.BeginNativeTool(request, "oa_messages_watch")
		defer done()
		if !admitted {
			err := codexReceivingPresence(request, b)
			if err == nil || errors.Is(err, errCodexReceivingSuspended) {
				err = errCodexReceivingSuspended
			}
			return cliResult{}, &queueNotStarted{cause: err}
		}
		if err := cli.Check(call); err != nil {
			return cliResult{}, &queueNotStarted{cause: err}
		}
		var wake string
		if len(states) != 0 {
			page, err := b.MessagesWatch(call, gateway.MessagesWatchInput{WaitMs: 0})
			if err != nil || page.Outcome.String() != "page" {
				return cliResult{}, &queueNotStarted{cause: errors.Join(err, errors.New("Codex wake recheck unavailable"))}
			}
			if states[0] == nil || states[0].Pointer == nil || states[0].Reserve == nil {
				return cliResult{}, &queueNotStarted{cause: errors.New("Codex wake state unavailable")}
			}
			// The runtime offers this wake once; with none offered now there
			// is nothing to queue.
			if wake = page.Wake; wake == "" {
				return cliResult{}, &queueNotStarted{cause: errors.New("Codex wake no longer offered")}
			}
			ticket, err := states[0].Reserve(call, wake)
			if errors.Is(err, errWakeAlreadyIssued) {
				// An earlier attempt queued this wake and the runtime did not
				// record it, for example because it restarted. Record it now
				// instead of queueing the wake a second time.
				fmt.Fprintf(messagesCauseLog, "OA_CODEX_RECEIVING wake_already_queued thread=%s\n", thread)
				if c, nativeErr := b.native(call); nativeErr == nil {
					b.turnWake(c, wake)
				}
				return cliResult{}, nil
			}
			if err != nil {
				return cliResult{}, &queueNotStarted{cause: err}
			}
			text, promptErr := states[0].Pointer(call, ticket, page.WakeSender)
			if promptErr != nil || text == "" {
				return cliResult{}, &queueNotStarted{cause: errors.Join(promptErr, errors.New("Codex wake pointer unavailable"))}
			}
			// The new wake replaces every OA wake still queued in the thread.
			b.chatMu.Lock()
			host := b.hostQueue
			b.chatMu.Unlock()
			withdrawQueuedWakes(call, host, ticket)
			args = codexQueueArguments(thread, text)
		}
		diagnostic.ObserveReceiving(ctx, "queue_attempt", thread, b.contextName)
		result, err := driver(call, program, directory, args)
		if result.NotStarted {
			// The pointer never reached the queue: a later attempt carries
			// this wake again.
			if wake != "" && states[0].Withdraw != nil {
				_ = states[0].Withdraw(call, wake)
			}
			return result, &queueNotStarted{cause: errors.Join(err, errors.New("Codex queue process did not start"))}
		}
		if err != nil || result.Code != 0 || len(result.Diagnostic) != 0 && !codexQueueWarningOnly(result) {
			diagnostic.ObserveReceiving(ctx, "queue_unknown", thread, b.contextName)
			// Only closed facts: vendor output and error text stay out of the log.
			fmt.Fprintf(os.Stderr, "OA_CODEX_RECEIVING queue_unknown thread=%s code=%d diagnostic_bytes=%d driver_error=%t\n", thread, result.Code, len(result.Diagnostic), err != nil)
		} else {
			diagnostic.ObserveReceiving(ctx, "queue_accepted", thread, b.contextName)
		}
		// A started queue may have taken effect: the chat's record covers
		// this wake, so the runtime offers it no second time.
		if wake != "" {
			if c, nativeErr := b.native(call); nativeErr == nil {
				b.turnWake(c, wake)
			}
		}
		return result, err
	}
}

// Run returns only after the listener is cancelled and joined. Its caller's
// admitted-agent owner then withdraws the original native inbox association.
func runNativeMCPServer(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string) error {
	return runNativeMCPServerWithCodexDriver(ctx, server, backend, directory, runCodexSetupCLI)
}

// The driver seam permits the actual listener composition to be qualified with
// an inert queue sink. Production always supplies the ordinary bounded runner.
func runNativeMCPServerWithCodexDriver(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string, driver setupRunner) error {
	return runNativeMCPServerTransport(ctx, server, backend, directory, driver, nativeCodexReceiverCLI, guardedStdioTransport())
}

// guardAgentServer makes a handler panic a typed error. It is added last, so it
// is the outermost middleware and covers the Codex receiving middleware too.
func guardAgentServer(server *mcp.Server) {
	gateway.GuardServer(server, func(method string, recovered any, stack []byte) {
		//unchecked: diagnostic on a recovered fault; stderr has no fallback destination
		fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: recovered panic in %s: %v\n%s", os.Getpid(), method, recovered, stack)
	})
}

// The pause before a stopped receiver starts again grows from one second to
// thirty. receiverPauseDivisor is 1 in production; the chaos tests
// shorten every receiver pause with it.
var (
	codexReceiverResumeFirst = time.Second
	codexReceiverResumeMax   = 30 * time.Second
	receiverPauseDivisor     = time.Duration(1)
)

// codexReceiverCLISelection selects the CLI the receiver queues through and
// returns its release. Production uses the native selection.
type codexReceiverCLISelection func(context.Context, func(context.Context, string) ([]byte, error)) (codexReceiverCLI, func() error, error)

func nativeCodexReceiverCLI(ctx context.Context, probe func(context.Context, string) ([]byte, error)) (codexReceiverCLI, func() error, error) {
	cli, err := nativecli.SelectCodexCLI(ctx, probe)
	if err != nil {
		return nil, nil, err
	}
	if err := checkCodexQueueResume(ctx, cli, "", runCodexSetupCLI); err != nil {
		return nil, nil, errors.Join(err, cli.Close())
	}
	return cli, cli.Close, nil
}

// superviseCodexReceiver keeps the wake receiver of one bound thread running
// for the whole connection. A run that stops, after a presence loss, a lost
// read, an expired recovery, a failed CLI selection or a queue whose effect is
// unknown, starts again with backoff once native admission is current. The
// progress it carries prevents another wake for incoming messages already
// queued or whose queue outcome is unknown, with revision fallback for pages
// without incoming message IDs. A first forbidden observation
// ends its run and retries after current admission; a successful observation
// clears that confirmation. A second forbidden before success, final admission
// refusal, connection end or invalidated thread binding ends receiving.
func superviseCodexReceiver(receiving context.Context, b *messagesBackend, once func(context.Context, func()) error, observe func(string), pause func(context.Context, time.Duration) error, now func() time.Time) error {
	delay := codexReceiverResumeFirst
	forbidden := false
	for {
		if codexReceivingRetired(b) {
			return errors.New("Codex native receiving retired")
		}
		if waited, err := waitCodexReceivingUpgrade(receiving, b); err != nil {
			return err
		} else if waited {
			delay, forbidden = codexReceiverResumeFirst, false
			observe("resuming")
			continue
		}
		started := now()
		err := func() (err error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					diagnostic.Panic("codex receiver", recovered)
					err = fmt.Errorf("Codex receiver panic: %v", recovered)
				}
			}()
			return once(receiving, func() { forbidden = false })
		}()
		if receiving.Err() != nil {
			return receiving.Err()
		}
		if waited, parkErr := waitCodexReceivingUpgrade(receiving, b); parkErr != nil {
			return parkErr
		} else if waited {
			delay, forbidden = codexReceiverResumeFirst, false
			observe("resuming")
			continue
		}
		if errors.Is(err, errCodexObservationForbidden) {
			if forbidden {
				return err
			}
			forbidden = true
		}
		if codexReceivingRetired(b) {
			return errors.Join(err, errors.New("Codex native receiving retired"))
		}
		if now().Sub(started) > time.Minute {
			delay = codexReceiverResumeFirst
		}
		if err := pause(receiving, delay); err != nil {
			return err
		}
		if delay *= 2; delay > codexReceiverResumeMax {
			delay = codexReceiverResumeMax
		}
		for {
			current := codexReceivingPresence(receiving, b)
			if current == nil {
				break
			}
			if codexReceivingRetired(b) {
				return errors.Join(err, current)
			}
			if waited, parkErr := waitCodexReceivingUpgrade(receiving, b); parkErr != nil {
				return parkErr
			} else if waited {
				delay, forbidden = codexReceiverResumeFirst, false
				continue
			}
			if err := pause(receiving, time.Second); err != nil {
				return err
			}
		}
		observe("resuming")
	}
}

// waitCodexReceivingUpgrade keeps the receiver and its progress in place while
// either gate waits for a verified runtime change. Ordinary reconnects keep
// their existing bounded retry behavior.
func waitCodexReceivingUpgrade(ctx context.Context, b *messagesBackend) (bool, error) {
	if b.status == nil || b.status.recovery == nil {
		return false, nil
	}
	upstream, err := b.status.chatSourceAdmission.WaitAfterPark(ctx)
	if err != nil {
		return upstream, err
	}
	parked, err := b.status.admission.WaitAfterPark(ctx)
	if err != nil {
		return upstream || parked, err
	}
	if upstream || parked {
		return true, errors.Join(b.status.chatSourceAdmission.FinalError(), b.status.admission.FinalError())
	}
	return false, nil
}

func codexReceivingRetired(b *messagesBackend) bool {
	if b.status == nil || b.status.admission == nil {
		return true
	}
	state := b.status.admission.Snapshot()
	return state.Closed || state.Final
}

// codexReceivingHome names the Codex folder whose locks and session index
// the receiver reads. Tests point it away from the person's own Codex.
var codexReceivingHome = setupio.CodexHome

func runNativeMCPServerTransport(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string, driver setupRunner, selectCLI codexReceiverCLISelection, transport mcp.Transport) error {
	return chatlifetime.Run(ctx, func(ctx context.Context) error {
		return serveNativeMCPConnection(ctx, server, backend, directory, driver, selectCLI, transport)
	})
}

// agentServe is the connection an Agent serves: the state folder, the setup
// driver and host program selection, and the MCP transport.
type agentServe struct {
	directory string
	driver    setupRunner
	selectCLI codexReceiverCLISelection
	transport mcp.Transport
}

// serveNativeMCPConnection serves one MCP connection: through the connection's
// agent when the backend has one, and as a plain app connection otherwise.
func serveNativeMCPConnection(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string, driver setupRunner, selectCLI codexReceiverCLISelection, transport mcp.Transport) error {
	if b, ok := backend.(*messagesBackend); ok {
		if agent := agentFor(b.application); agent != nil {
			return agent.Serve(ctx, server, b, agentServe{directory: directory, driver: driver, selectCLI: selectCLI, transport: transport})
		}
	}
	guardAgentServer(server)
	return server.Run(ctx, transport)
}

// runNativeMCPConnection runs a connection with its thread receiver.
func runNativeMCPConnection(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
	directory, driver, selectCLI, transport := c.directory, c.driver, c.selectCLI, c.transport
	report := func(reason string) {
		diagnostic.ObserveReceiving(ctx, reason, "", b.contextName)
		fmt.Fprintln(os.Stderr, "OA_CODEX_RECEIVING "+reason)
	}
	pause := func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d / receiverPauseDivisor)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
	home, homeErr := codexReceivingHome()
	// The thread lock and restore goroutines end with the connection.
	// The transport returns after they have released the thread lock in
	// directory, so a caller can remove or reuse that folder at once.
	var background sync.WaitGroup
	defer background.Wait()
	r := newCodexReceivingConnection(ctx, func(receiving context.Context, thread string) error {
		// A helper bound by host metadata keeps restoring helpers of the same
		// app-server off its thread; a restored binding already holds this lock.
		background.Go(func() { holdCodexThread(receiving, directory, thread, time.After) })
		// A runtime-verified replacement retires the route while this thread
		// keeps its original connection and lock.
		runRoute := func(receiving context.Context) (bool, error) {
			receiving, cancelRoute := context.WithCancel(receiving)
			defer cancelRoute()
			var wakeState *wakeTicketState
			var chat *messagesBackend
			var stop func()
			var err error
			for {
				chat, stop, err = b.newChatReceiver(receiving, func(candidate *messagesBackend) error {
					if homeErr == nil {
						candidate.status.setChatTitle(codexThreadTitle(home, thread))
					}
					var err error
					wakeState, err = openTurnWakeReceipt(receiving, b.application, candidate.contextName, thread)
					if err != nil {
						return err
					}
					candidate.useWakeState(wakeState)
					candidate.hostQueue = newCodexHostQueue(thread)
					return nil
				})
				if !errors.Is(err, errChatSourceAdmissionUnavailable) || receiving.Err() != nil || codexReceivingRetired(b) {
					break
				}
				if waited, parkErr := waitCodexReceivingUpgrade(receiving, b); parkErr != nil {
					err = parkErr
					break
				} else if waited {
					continue
				}
				// Initial host metadata can precede runtime/source admission. Keep
				// this original connection alive under its existing bounded retry.
				if err = pause(receiving, codexReceiverResumeFirst); err != nil {
					break
				}
			}
			if err != nil {
				return false, err
			}
			var routeWorkers sync.WaitGroup
			defer func() {
				cancelRoute()
				routeWorkers.Wait()
				stop()
			}()
			if replaced := chat.status.chatReplaced; replaced != nil {
				routeWorkers.Go(func() {
					select {
					case <-replaced:
						cancelRoute()
					case <-receiving.Done():
					}
				})
			}
			if homeErr == nil {
				routeWorkers.Go(func() { followCodexThreadTitle(receiving, chat.status, home, thread, time.After) })
			}
			progress := &receiverProgress{}
			headers := &codexInboxHeaders{owner: receiving, chat: chat}
			defer headers.close()
			once := func(receiving context.Context, observed func()) error {
				diagnostic.ObserveReceiving(ctx, "selecting_cli", thread, chat.contextName)
				selection, cancel := context.WithTimeout(receiving, 10*time.Second)
				cli, release, err := selectCLI(selection, func(ctx context.Context, program string) ([]byte, error) {
					result, err := driver(ctx, program, directory, []string{"--version"})
					if err == nil && result.Code != 0 {
						err = errors.New("Codex version unavailable")
					}
					return result.Output, err
				})
				cancel()
				if err != nil {
					diagnostic.ObserveReceiving(ctx, "cli_unavailable", thread, chat.contextName)
					return err
				}
				defer release()
				defer chat.hostQueue.use(cli.Program(), directory)()
				binding := receiverBinding{context: chat.contextName, thread: thread, directory: directory, cli: cli, current: func(ctx context.Context) error { return codexReceivingPresence(ctx, chat) }, observe: func(event string) {
					switch event {
					case "observed":
						observed()
					case "queue_not_started":
						// The host keeps this server's stderr; a waiting or unstarted
						// wake is otherwise invisible in the bounded lifecycle row.
						fmt.Fprintf(os.Stderr, "OA_CODEX_RECEIVING %s thread=%s context=%s\n", event, thread, chat.contextName)
					}
					diagnostic.ObserveReceiving(ctx, event, thread, chat.contextName)
				}}
				run := codexReceivingQueue(receiving, chat, cli, thread, driver, wakeState)

				// Only our bounded routing labels are recorded; never dump request
				// metadata, tool arguments, vendor output, or conversation contents.
				fmt.Fprintf(os.Stderr, "OA_CODEX_RECEIVING binding thread=%s context=%s\n", thread, chat.contextName)
				return runInboxReceiverProgress(receiving, binding, headers, run, time.Now, pause, progress)
			}
			err = superviseCodexReceiver(receiving, chat, once, func(event string) {
				diagnostic.ObserveReceiving(ctx, event, thread, chat.contextName)
				fmt.Fprintln(os.Stderr, "OA_CODEX_RECEIVING "+event)
			}, pause, time.Now)
			select {
			case <-chat.status.chatReplaced:
				diagnostic.ObserveReceiving(ctx, "legacy_replaced", thread, chat.contextName)
				return true, nil
			default:
				return false, err
			}
		}
		for receiving.Err() == nil {
			replaced, err := runRoute(receiving)
			if !replaced {
				return err
			}
			b.chatMu.Lock()
			sameThread := b.chatID == thread
			b.chatMu.Unlock()
			if !sameThread {
				return chatpresence.ErrContextChanged
			}
		}
		return receiving.Err()
	}, report)
	b.chatMu.Lock()
	b.requireChat = true
	b.chatMu.Unlock()
	r.bindChat = b.bindChat
	// A connector update hands this binding to the published connector.
	r.bound = observeCodexBinding
	defer r.stop("unavailable_connection_closed")
	r.addSessionStartTool(server, b)
	if homeErr == nil {
		restoring, cancelRestore := context.WithCancel(ctx)
		defer cancelRestore()
		background.Go(func() { restoreCodexThread(restoring, r, home, directory, time.After) })
	}
	server.AddReceivingMiddleware(r.middleware)
	guardAgentServer(server)
	return server.Run(ctx, transport)
}
