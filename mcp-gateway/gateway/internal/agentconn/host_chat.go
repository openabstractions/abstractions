package agentconn

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/layout"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// HostChat places a plug's tool calls in its agent program's chats.
type HostChat interface {
	// ChatOf reads the chat a tool call came from. meta is the call's MCP
	// "_meta" object as JSON, or "{}" when the call has none. Any error
	// means the call names no chat.
	ChatOf(ctx context.Context, meta []byte) (wire.ChatBinding, error)
}

// HostChatRecorder is a HostChat that reads its program's own record of a
// chat: the title the program shows and the chat it continues.
type HostChatRecorder interface {
	// ChatRecord reads the chat with the host's ID id. Any error means the
	// record is not read now.
	ChatRecord(ctx context.Context, id string) (title, predecessor string, err error)
}

// HostChatLifecycle is a HostChat whose program's host pieces call
// oa_chat_start and oa_chat_end when a chat opens and closes, and refuse a
// model's call to them. Without it neither tool is served and no key
// latches.
type HostChatLifecycle interface {
	ChatLifecycle() bool
}

// chatLifecycleOf reports whether host's host pieces call the lifecycle
// tools.
func chatLifecycleOf(host HostChat) bool {
	lifecycle, ok := host.(HostChatLifecycle)
	return ok && lifecycle.ChatLifecycle()
}

// HostChatResultLimit is a Host whose program limits one tool result to
// ResultLimit tokens; 0 states no limit.
type HostChatResultLimit interface {
	ResultLimit() int
}

// hostResultLimit is host's limit on one tool result in tokens, or 0.
func hostResultLimit(host HostChat) int {
	limit, ok := host.(HostChatResultLimit)
	if !ok {
		return 0
	}
	return max(0, limit.ResultLimit())
}

// HostChatTurnStart is a Host that says whether it states how each chat
// turn started, before the turn's calls answer. A Host without it states none,
// and its chats answer no action approval.
type HostChatTurnStart interface {
	StatesTurnStart() bool
}

// HostChatToolLimit is a Host that says whether a woken turn limits its
// program's own tools. A Host without it is taken to limit them.
type HostChatToolLimit interface {
	LimitsHostTools() bool
}

func hostStatesTurnStart(host HostChat) bool {
	s, ok := host.(HostChatTurnStart)
	return ok && s.StatesTurnStart()
}

// HostChatTurnStarter is a HostChat that can start a turn for a message in
// its open chat. inbox is the chat's mailbox, pointer the text the turn
// starts with, hostChat the host's own ID of the chat, and issued reports
// whether a ticket is one this chat's wakes carried.
type HostChatTurnStarter interface {
	// StartsOpenTurns reports whether the host runs turns for open chats
	// through StartTurn.
	StartsOpenTurns() bool
	StartTurn(ctx context.Context, inbox, pointer, hostChat string, issued WakeIssued) (bool, error)
}

// WakeIssued reports whether ticket is one a wake of this app put in a
// pointer for the chat. An error means it cannot be told now.
type WakeIssued func(ctx context.Context, ticket string) (bool, error)

// startHostChatTurn starts a turn when host supports it. A host without
// StartTurn, or one that leaves the wake to its open chat, changes nothing.
func startHostChatTurn(ctx context.Context, host HostChat, inbox, pointer, hostChat string, issued WakeIssued) (bool, error) {
	starter, ok := host.(HostChatTurnStarter)
	if !ok {
		return false, nil
	}
	return starter.StartTurn(ctx, inbox, pointer, hostChat, issued)
}

// Chat lifecycle tools a host piece calls when a chat opens and closes.
const (
	ToolChatStart = "oa_chat_start"
	ToolChatEnd   = "oa_chat_end"
)

// hostedAgent is the Agent of the one application this process serves as
// a plug.
type hostedAgent struct {
	application string
	agent       Agent
	// formerEnd is set when the plug's Host serves an earlier end tool.
	formerEnd bool
}

var hosted atomic.Pointer[hostedAgent]

// ServeHostChat serves one chat of host's program over standard input and
// output, as application, until ctx ends or the program closes standard
// input. The chat gets the same admission, presence, reply-only rule and
// mailbox as the agents OA ships.
func ServeHostChat(ctx context.Context, host HostChat, application string) error {
	state, err := layout.GatewayState()
	if err != nil {
		return err
	}
	return ServeHostChatOn(ctx, host, application, gatewayMachine(), nil, state)
}

// ServeHostChatOn is ServeHostChat against machine, keeping the gateway's
// records in state. selectRuntime names the same runtime as machine for the
// watch of its readiness; nil selects the installed runtime.
func ServeHostChatOn(ctx context.Context, host HostChat, application string, machine *client.Machine, selectRuntime func(context.Context) (bootstrap.Selection, error), state string) error {
	if host == nil || application == "" {
		return errors.New("agent plug: a chat needs a Host and an application name")
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	backend, err := gateway.NewOA(machine, state)
	if err != nil {
		return err
	}
	_, formerEnd := formerChatEndOf(host)
	hosted.Store(&hostedAgent{application: application, agent: agentValue{serve: hostChatServe(host), personTurn: true, resultLimit: hostResultLimit(host), statesTurnStart: hostStatesTurnStart(host)}, formerEnd: formerEnd})
	record := diagnostic.New(ctx, state, recordProgram(program))
	record.SetParent(ctx)
	defer record.Close()
	ctx = diagnostic.With(ctx, record)
	watched, endWatches := context.WithCancel(ctx)
	defer endWatches()
	recovery := startAgentRuntimeChanges(watched, selectRuntime)
	mode, program, args, environ := hostChatStdio(host, program)
	stdio := startAgentStdio(ctx, program, args, environ, backend.ApplicationsEnrollmentRead, mode, recovery)
	ctx = endWithAgentHost(ctx, stdio)
	go func() {
		select {
		case <-stdio.Transferred():
			endWatches()
		case <-watched.Done():
		}
	}()
	contextName, err := agentContext("")
	if err != nil {
		return err
	}
	status := &messagesInboxStatus{admission: newAgentToolAdmission(), recovery: recovery}
	defer status.admission.Retire()
	messages, err := newMessagesBackendWithStatus(backend, machine, application, "", contextName, status)
	if err == nil {
		messages.(*messagesBackend).agentNames = sessionAgentNames
		err = serveAgentConnection(ctx, func(ctx context.Context) {
			superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
				return stdio.presenceAttempt(func(ready func(string)) error {
					return runNativeAgentPresenceAttempt(ctx, machine, application, contextName, ready, status, readmit, stop)
				})(ready)
			}, status, time.After, time.Now)
		}, messages, func(ctx context.Context, backend gateway.Backend) error {
			server, err := newGatewayServer(ctx, backend, false, false)
			if err != nil {
				return err
			}
			return runNativeMCPServer(ctx, server, backend, state)
		})
	}
	diagnostic.Observe(ctx, "connection_end", err)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}

// hostChatStdio is how a Host's connection is relayed: a plug hands its chat
// to the program at the path it started from, with the arguments and
// environment it started with; a box chat the runtime started stays with
// its process.
func hostChatStdio(host HostChat, running string) (agentStdioMode, string, []string, []string) {
	if owned, ok := host.(HostChatRuntimeOwned); ok && owned.RuntimeOwned() {
		return agentStdioRuntimeOwned, running, nil, nil
	}
	if plugStart.program != "" {
		return agentStdioPlug, plugStart.program, plugStart.args, plugStart.environ
	}
	return agentStdioPlug, running, plugStart.args, plugStart.environ
}

// hostChatServe serves a Host-backed connection: each messages call, and
// oa_chat_start, binds the connection's chat from host's ChatOf; oa_chat_end
// releases the chat's receiver. oa_chat_start, oa_chat_end and
// oa_messages_watch stay listed in every session: a host piece that calls
// through its program's tool list reaches them there.
func hostChatServe(host HostChat) func(context.Context, *mcp.Server, *messagesBackend, agentServe) error {
	return func(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
		lifetime, end := untilTransferred(ctx, agentStdioFrom(ctx))
		defer end()
		_, formerEnd := formerChatEndOf(host)
		chat := &hostChatBinding{host: host, b: b, lifetime: lifetime, lifecycle: chatLifecycleOf(host), formerEnd: formerEnd}
		hostToolsOpen := false
		if limits, ok := host.(HostChatToolLimit); ok && !limits.LimitsHostTools() {
			hostToolsOpen = true
		}
		hostReservesWakes := false
		if starter, ok := host.(HostChatTurnStarter); ok && starter.StartsOpenTurns() {
			hostReservesWakes = true
		}
		b.hostToolsOpen.Store(hostToolsOpen)
		b.waitPointers = &chat.formerForm
		b.hostReservesWakes.Store(hostReservesWakes)
		defer chat.release()
		// The key holder exists before the chat's receiver opens, and the
		// receiver shares it: a host piece that starts the chat without a
		// key and presents one later reaches the receiver's checks.
		b.chatMu.Lock()
		if b.adapter == nil {
			b.adapter = new(messagesAdapter)
		}
		b.chatMu.Unlock()
		chat.latchAdapterAtStart()
		chat.bindAtStart(ctx)
		b.chatMu.Lock()
		b.requireChat = true
		b.chatMu.Unlock()
		if chat.lifecycle {
			gateway.ListHostTool(server, ToolChatStart, ToolChatEnd, gateway.ToolMessagesWatch)
		} else {
			gateway.ListHostTool(server, gateway.ToolMessagesWatch)
		}
		addHostChatTools(server, chat)
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(call context.Context, method string, request mcp.Request) (mcp.Result, error) {
				if tool, ok := request.(*mcp.CallToolRequest); ok && method == "tools/call" && strings.HasPrefix(tool.Params.Name, "oa_messages_") {
					// The chat receiver's wait and the connection's own
					// admission wait share one deadline.
					call, _ = agentAdmissionUntil(call)
					if b.awaitTurnOn(call) {
						return hostChatAdmissionAnswer(b), nil
					}
					receiver, err := chat.bind(call, callMeta(tool))
					if err != nil {
						if receiverErr := (*hostChatReceiverError)(nil); errors.As(err, &receiverErr) {
							log.Printf("agent plug: %s waits for the runtime: %v", tool.Params.Name, err)
							return hostChatAdmissionAnswer(b), nil
						}
						if errors.Is(err, errChatOther) {
							log.Printf("agent plug: %s comes from another chat than the one this connection serves", tool.Params.Name)
							return hostChatOtherThread(), nil
						}
						log.Printf("agent plug: %s names no chat: %v", tool.Params.Name, err)
						return hostChatUnavailable("This call names no chat of the agent program. Use OpenAbstractions from a chat of a connected agent program."), nil
					}
					if tool.Params.Name == "oa_messages_watch" && personTurnCall(tool) {
						readHostChatTitle(call, chat.host, receiver, chat.b.boundChatID())
					}
					if detail := b.status.connectingDetail(); detail != "" {
						return hostChatUnavailable(detail), nil
					}
					if _, ready := b.chatBodyBackend(call); !ready {
						// The runtime can refuse the chat's inbox and keep the
						// connection's own: the call answers that refusal.
						if state, _ := receiver.NativeToolUnavailable(); state == chatpresence.Refused || state == notTurnedOnState {
							return hostChatAdmissionAnswer(receiver), nil
						}
						return hostChatUnavailable("This chat has not connected to OpenAbstractions. Try again shortly. If it still fails, check the agent's connection in the OpenAbstractions Panel."), nil
					}
				}
				return next(call, method, request)
			}
		})
		guardAgentServer(server)
		return server.Run(ctx, c.transport)
	}
}

// hostChatBinding is the one chat a Host-backed connection serves and the
// receiver that follows it.
type hostChatBinding struct {
	host     HostChat
	b        *messagesBackend
	lifetime context.Context

	mu         sync.Mutex
	stop       func()
	loopCancel context.CancelFunc
	loopDone   chan struct{}
	// wakeState is the chat receiver's wake ticket ledger.
	wakeState atomic.Pointer[wakeTicketState]
	// retired fences the chat for this connection's lifetime: no call
	// opens its receiver again.
	retired bool
	// launch is the launch last accepted from ChatOf.
	launch *wire.ChatLaunch
	// dropped is the launch last dropped, logged once.
	dropped wire.ChatLaunch
	// hostLaunch is the launch the host piece reported for its session,
	// which replaces the one ChatOf read for that session.
	hostLaunch atomic.Pointer[wire.ChatLaunch]
	// endStart ends the host's ChatAtStart once a call bound the chat.
	endStart context.CancelFunc
	// startRead closes when the host's ChatAtStart has answered, and
	// startChat is the chat it named, if any.
	startRead chan struct{}
	startChat atomic.Pointer[wire.ChatBinding]
	// boundChat is the chat this receiver recorded on the relay for a
	// successor, cleared when the receiver closes.
	boundChat string
	// opened is set once the chat's inbox has opened.
	opened atomic.Bool
	// lifecycle is set when the host's host pieces call the lifecycle
	// tools; formerEnd when the host serves an earlier end.
	lifecycle, formerEnd bool
	// form is the lifecycle form of the holder's last accepted keyed start
	// or end, formNone before one: formGeneric or formFormer.
	form atomic.Int32
	// formerForm is set while form is formFormer and the host serves an
	// earlier end: the chat's wake pointers take the oa_messages_wait form.
	formerForm atomic.Bool
	// refused is the runtime's last confirmed refusal of the chat's inbox.
	refused *hostChatRefusal
}

// hostChatRefusal is a confirmed refusal of chat's inbox at admission
// generation. The chat's receiver opens again after a change of that
// generation or once agentPresenceRefusedRetry has passed.
type hostChatRefusal struct {
	chat       string
	generation uint64
	at         time.Time
	cause      error
}

// admissionGeneration is the connection's admission generation, 0 without one.
func (h *hostChatBinding) admissionGeneration() uint64 {
	if h.b.status == nil {
		return 0
	}
	return h.b.status.admission.Version()
}

// errHostChatRefused answers a call while the runtime's refusal of the
// chat's inbox stands.
var errHostChatRefused = errors.New("agent plug: the runtime refused this chat's inbox")

// standingRefusalLocked reports the refusal of chat that still stands. The caller
// holds h.mu.
func (h *hostChatBinding) standingRefusalLocked(chat string) bool {
	r := h.refused
	if r == nil || r.chat != chat {
		return false
	}
	if h.admissionGeneration() != r.generation || time.Since(r.at) >= agentPresenceRefusedRetry {
		h.refused = nil
		return false
	}
	return true
}

// bind places the connection in the chat ChatOf reads from meta, opens the
// chat's receiver the first time, and keeps its title current. A
// connection serves one chat: a call that names another is refused.
func (h *hostChatBinding) bind(call context.Context, meta []byte) (*messagesBackend, error) {
	binding, err := h.host.ChatOf(call, meta)
	if err != nil {
		// A call that names no chat serves the chat the host named at
		// start, once the host has named it.
		h.mu.Lock()
		read := h.startRead
		h.mu.Unlock()
		if read == nil {
			return nil, err
		}
		select {
		case <-read:
		case <-call.Done():
			return nil, err
		}
		named := h.startChat.Load()
		if named == nil {
			return nil, err
		}
		binding = *named
	}
	return h.bindChat(call, binding, false)
}

// bindChat places the connection in binding's chat. A binding the host
// named at start is dropped once a call has bound the connection first.
func (h *hostChatBinding) bindChat(call context.Context, binding wire.ChatBinding, atStart bool) (*messagesBackend, error) {
	if !validChatBindingID(binding.ChatID) {
		return nil, errors.New("agent plug: the Host named an invalid chat")
	}
	if reported := h.hostLaunch.Load(); reported != nil && reported.Session == binding.ChatID {
		binding.Launch = reported
	}
	title := hostChatTitle(binding.ChatTitle)
	launch, reason := hostChatLaunch(call, binding.ChatID, binding.Launch)
	// The program's record of the chat is read until the chat's inbox has
	// opened: it names the chat this one continues, and a title the call
	// did not carry.
	var predecessor string
	if recorder, ok := h.host.(HostChatRecorder); ok && !h.opened.Load() {
		if recorded, continues, err := recorder.ChatRecord(call, binding.ChatID); err == nil {
			if title == "" {
				title = hostChatTitle(recorded)
			}
			if continues != binding.ChatID && validChatBindingID(continues) {
				predecessor = continues
			}
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.retired {
		return nil, errors.New("agent plug: the host retired this connection's chat")
	}
	if atStart && h.stop != nil {
		return nil, errChatBoundFirst
	}
	if err := h.b.bindChatID(binding.ChatID); err != nil {
		return nil, err
	}
	if reason != "" && *binding.Launch != h.dropped {
		h.dropped = *binding.Launch
		log.Printf("agent plug: the Host's chat launch is dropped: %s", reason)
	}
	// A dropped launch also retires the one accepted before it: the chat
	// opens without a launch and keeps serving.
	if launch != nil && (h.launch == nil || *launch != *h.launch) || reason != "" && h.launch != nil {
		h.launch = launch
		h.b.chatMu.Lock()
		h.b.chatLaunch = launch
		if h.b.chatReceiver != nil {
			h.b.chatReceiver.status.routingMu.Lock()
			h.b.chatReceiver.status.chatLaunch = launch
			h.b.chatReceiver.status.routingMu.Unlock()
		}
		h.b.chatMu.Unlock()
	}
	if h.stop == nil && h.standingRefusalLocked(binding.ChatID) {
		return nil, &hostChatReceiverError{errHostChatRefused}
	}
	if h.stop == nil {
		if predecessor != "" {
			h.b.setChatPredecessor(predecessor)
		}
		generation := h.admissionGeneration()
		release, err := h.b.followChatReceiver(h.lifetime, func(route context.Context, receiver *messagesBackend) error {
			receiver.status.setChatTitle(title)
			receiver.hostToolsOpen.Store(h.b.hostToolsOpen.Load())
			receiver.hostReservesWakes.Store(h.b.hostReservesWakes.Load())
			receiver.waitPointers = h.b.waitPointers
			// The plug wakes an idle chat with the pointer this ledger
			// reserves. Receiving stays available without it.
			var state *wakeTicketState
			var err error
			if starter, ok := h.host.(HostChatTurnStarter); ok && starter.StartsOpenTurns() {
				state, err = openTurnWakeReceipt(route, h.b.app(), receiver.contextName, binding.ChatID)
			} else {
				state, err = chatWakeReceiptWithRandom(route, h.b.app(), receiver.contextName, binding.ChatID, rand.Reader)
			}
			if err != nil {
				log.Printf("agent plug: the chat's wake ledger is unavailable; an idle chat is not woken: %v", err)
			}
			if err == nil {
				receiver.useWakeState(state)
				h.wakeState.Store(state)
			}
			return nil
		})
		if err != nil {
			if h.lifetime.Err() == nil && chatpresence.Final(call, err) && call.Err() == nil {
				h.refused = &hostChatRefusal{chat: binding.ChatID, generation: generation, at: time.Now(), cause: err}
				log.Printf("agent plug: the runtime refused the chat's inbox: %v; it opens again after a runtime change", err)
			}
			return nil, &hostChatReceiverError{err}
		}
		h.stop = release
		h.opened.Store(true)
		if !h.lifecycle {
			agentStdioFrom(h.lifetime).relay().BindThread(binding.ChatID)
			h.boundChat = binding.ChatID
		}
		if h.endStart != nil {
			h.endStart()
		}
		if starter, ok := h.host.(HostChatTurnStarter); ok && starter.StartsOpenTurns() && h.wakeState.Load() != nil {
			loopCtx, cancel := context.WithCancel(h.lifetime)
			done := make(chan struct{})
			h.loopCancel, h.loopDone = cancel, done
			go func() {
				defer close(done)
				runHostChatWake(loopCtx, h.host, h.b, binding.ChatID, h.wakeState.Load)
			}()
		}
	}
	h.b.chatMu.Lock()
	receiver := h.b.chatReceiver
	h.b.chatMu.Unlock()
	if receiver == nil {
		return nil, errors.New("agent plug: the chat's receiver is not open")
	}
	if title != "" {
		receiver.status.setChatTitle(title)
	}
	return receiver, nil
}

// hostChatLaunch is the launch a Host's ChatOf returned, when the runtime
// admits it: within the wire bounds, its session the chat, its folder an
// absolute local existing directory reached through no link, and its origin
// and mode known words. Any other launch is dropped, with the reason.
func hostChatLaunch(ctx context.Context, chat string, launch *wire.ChatLaunch) (*wire.ChatLaunch, string) {
	if launch == nil {
		return nil, ""
	}
	raw := wire.EncodeChatBinding(&wire.ChatBinding{ChatID: chat, Launch: launch})
	switch decoded, err := wire.DecodeChatBinding(raw); {
	case err != nil || decoded.Launch == nil:
		return nil, "outside the wire bounds"
	case launch.Session != chat:
		return nil, "session is another chat"
	case !filepath.IsAbs(launch.Cwd) || identity.LocalPathContext(ctx, launch.Cwd) != nil:
		return nil, "folder is not an absolute local path"
	case launch.Origin != wire.ChatOriginDesktop && launch.Origin != wire.ChatOriginCli:
		return nil, "unknown origin"
	case launch.Mode != wire.ChatModePlan && launch.Mode != wire.ChatModeReadOnly && launch.Mode != wire.ChatModeDefault && launch.Mode != wire.ChatModeAcceptEdits:
		return nil, "unknown mode"
	}
	if folder, err := fileid.Resolve(ctx, fileid.Self, launch.Cwd, fileid.Options{Links: fileid.RefuseLinks}); err != nil || !folder.IsDir() {
		return nil, "folder is not an existing directory"
	}
	copy := *launch
	return &copy, ""
}

// Lifecycle forms of hostChatBinding.form.
const (
	formNone int32 = iota
	formGeneric
	formFormer
)

// callForm is the lifecycle form of a call.
func callForm(call context.Context) int32 {
	if isFormerCall(call) {
		return formFormer
	}
	return formGeneric
}

// setForm records the chat's lifecycle form.
func (h *hostChatBinding) setForm(form int32) {
	h.form.Store(form)
	h.formerForm.Store(form == formFormer && h.formerEnd)
}

// otherForm reports whether the chat has a form and call's is another.
func (h *hostChatBinding) otherForm(call context.Context) bool {
	form := h.form.Load()
	return form != formNone && form != callForm(call)
}

// presentAdapter latches the host piece's first key and reports whether key
// is the latched one: "accepted" or "refused". A reply-only turn keeps the
// start tool for the host piece, and its model can call it too. The model's
// key would let its turn signal end the reply-only turn, so a first key
// latches only outside one.
func (h *hostChatBinding) presentAdapter(key string) string {
	if !h.lifecycle {
		return "refused"
	}
	h.b.chatMu.Lock()
	adapter := h.b.adapter
	if adapter == nil && !h.b.replyOnly.Active() {
		adapter = new(messagesAdapter)
		h.b.adapter = adapter
	}
	h.b.chatMu.Unlock()
	if adapter == nil || !adapter.latched() && h.b.replyOnly.Active() {
		return "refused"
	}
	return adapter.present(key)
}

// presentAdapterFromCall is presentAdapter for a key a tool call carries.
// The key pairs a host piece with its chat; who answers another app's
// approval the runtime decides from a start it holds. A host that hands its
// key at start latches no first key from a call, which its model can make
// as well: the call only matches the key latched at start.
func (h *hostChatBinding) presentAdapterFromCall(key string) string {
	if handsKeyAtStart(h.host) && !h.adapter().latched() {
		return "refused"
	}
	return h.presentAdapter(key)
}

// adapter is the host piece's latched key holder, or nil.
func (h *hostChatBinding) adapter() *messagesAdapter {
	h.b.chatMu.Lock()
	defer h.b.chatMu.Unlock()
	return h.b.adapter
}

// openReceiver is the chat's open receiver, or nil once the chat ended.
func (h *hostChatBinding) openReceiver() *messagesBackend {
	h.mu.Lock()
	open := !h.retired && h.stop != nil
	h.mu.Unlock()
	if !open {
		return nil
	}
	h.b.chatMu.Lock()
	defer h.b.chatMu.Unlock()
	return h.b.chatReceiver
}

// release closes the chat's receiver. A later bind opens it again.
func (h *hostChatBinding) release() {
	h.close(false)
}

// retire closes the chat's receiver and refuses every later bind.
func (h *hostChatBinding) retire() {
	h.close(true)
}

func (h *hostChatBinding) close(retire bool) {
	h.mu.Lock()
	h.retired = h.retired || retire
	stop := h.stop
	h.stop = nil
	cancel := h.loopCancel
	h.loopCancel = nil
	done := h.loopDone
	h.loopDone = nil
	bound := h.boundChat
	h.boundChat = ""
	h.mu.Unlock()
	if bound != "" {
		agentStdioFrom(h.lifetime).relay().UnbindThread(bound)
	}
	if stop != nil {
		stop()
	}
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// runHostChatWake watches the bound chat's inbox and starts a turn for each
// offered wake through the Host's StartTurn. A refused start is logged and
// the watch resumes for the next message; ctx ends the loop.
func runHostChatWake(ctx context.Context, host HostChat, b *messagesBackend, chatID string, wakeState func() *wakeTicketState) {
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
	progress := new(receiverProgress)
	// A forbidden read ends one run; a second before any good read ends
	// the chat's receiving for this connection.
	forbidden := false
	for ctx.Err() == nil {
		state := wakeState()
		if state == nil {
			return
		}
		b.chatMu.Lock()
		receiver := b.chatReceiver
		b.chatMu.Unlock()
		if receiver == nil {
			return
		}
		binding := receiverBinding{
			context: receiver.contextName,
			thread:  chatID,
			current: func(ctx context.Context) error { return ctx.Err() },
			observe: func(event string) {
				if event == "observed" {
					forbidden = false
				}
				diagnostic.ObserveReceiving(ctx, event, chatID, receiver.contextName)
			},
		}
		run := hostChatWakeRunner(ctx, host, receiver, state, chatID)
		err := runInboxReceiverProgress(ctx, binding, receiver, run, time.Now, pause, progress)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errObservationForbidden) {
			if forbidden {
				log.Printf("agent plug: open chat wake stopped: %v", err)
				return
			}
			forbidden = true
		}
		if err != nil {
			log.Printf("agent plug: open chat wake: %v", err)
			if pause(ctx, time.Second) != nil {
				return
			}
			diagnostic.ObserveReceiving(ctx, "resuming", chatID, receiver.contextName)
		}
	}
}

// hostChatWakeRunner reserves the offered wake's ticket, builds its pointer,
// starts the Host's turn and records the wake only when a turn started.
func hostChatWakeRunner(ctx context.Context, host HostChat, receiver *messagesBackend, state *wakeTicketState, chatID string) setupRunner {
	return func(request context.Context, _, _ string, _ []string) (cliResult, error) {
		page, err := receiver.MessagesWatch(request, gateway.MessagesWatchInput{WaitMs: 0})
		if err != nil || page.Outcome.String() != "page" {
			return cliResult{}, &queueNotStarted{cause: errors.Join(err, errors.New("host chat wake recheck unavailable"))}
		}
		wake := page.Wake
		if wake == "" {
			return cliResult{}, &queueNotStarted{cause: errors.New("host chat wake no longer offered")}
		}
		if state == nil || state.Pointer == nil || state.Reserve == nil {
			return cliResult{}, &queueNotStarted{cause: errors.New("host chat wake state unavailable")}
		}
		// The runtime offers a wake only for messages this chat's turn may
		// read at a level its program can hold.
		// The runtime offers each wake once, for a message newer than the last
		// one it recorded. An earlier pointer may still wait in the program's
		// queue, or its turn may have read without the ticket; this wake gets
		// its own pointer either way, and a turn that finds the inbox read ends.
		ticket, err := state.Reserve(request, wake)
		if err != nil {
			return cliResult{}, &queueNotStarted{cause: err}
		}
		receiver.replyOnly.PointerIssued()
		text, promptErr := state.Pointer(request, ticket, page.WakeSender)
		if promptErr != nil || text == "" {
			return cliResult{}, &queueNotStarted{cause: errors.Join(promptErr, errors.New("host chat wake pointer unavailable"))}
		}
		readHostChatTitle(request, host, receiver, chatID)
		started, err := startHostChatTurn(ctx, host, receiver.contextName, text, chatID, state.Pointed)
		if err != nil || !started {
			if state.Withdraw != nil {
				_ = state.Withdraw(request, wake)
			}
			reason := wire.WakeBlockedWakeUnsupported
			if err != nil {
				reason = wire.WakeBlockedWakeFailed
			}
			log.Printf("agent plug: open chat wake did not start: the Host has no turn for chat %s now (%s: %v); the message waits in the inbox", chatID, reason, err)
			if c, nativeErr := receiver.native(request); nativeErr == nil {
				receiver.turnWakeBlocked(c, reason)
			}
			if err != nil {
				return cliResult{}, &queueNotStarted{cause: err}
			}
			return cliResult{}, nil
		}
		if c, nativeErr := receiver.native(request); nativeErr == nil {
			receiver.turnWake(c, wake)
		}
		return cliResult{}, nil
	}
}

// validChatBindingID reports a chat ID within the native ChatBinding's byte
// and control bounds, its exact value kept.
func validChatBindingID(id string) bool {
	raw, err := json.Marshal(map[string]string{"chat_id": id})
	if err != nil || id == "" {
		return false
	}
	claim, err := wire.DecodeChatBinding(raw)
	return err == nil && claim.ChatID == id
}

// callMeta is a tool call's "_meta" object as JSON, "{}" when it has none.
func callMeta(request *mcp.CallToolRequest) []byte {
	if request.Params != nil {
		if meta := request.Params.GetMeta(); len(meta) != 0 {
			if raw, err := json.Marshal(meta); err == nil {
				return raw
			}
		}
	}
	return []byte("{}")
}

// hostChatReceiverError is a chat's receiver that did not open: the chat
// is known and its connection is not admitted.
type hostChatReceiverError struct{ cause error }

func (e *hostChatReceiverError) Error() string { return e.cause.Error() }

func (e *hostChatReceiverError) Unwrap() error { return e.cause }

// hostChatRefused reports a bind the runtime's confirmed refusal answered.
func hostChatRefused(err error) bool {
	var inbox *chatpresence.InboxOutcomeError
	return errors.Is(err, errHostChatRefused) || errors.As(err, &inbox) && (inbox.Outcome == wire.OutcomeForbidden || inbox.Outcome == wire.OutcomeEnded)
}

// hostChatAdmissionAnswer answers a call whose chat cannot open while the
// connection is not admitted: the typed state of its admission, connecting
// before the runtime answered once, refused after the person refused it.
func hostChatAdmissionAnswer(b *messagesBackend) *mcp.CallToolResult {
	out := map[string]any{"outcome": "unavailable", "reason": "native receiving is being revalidated"}
	if state, detail := b.NativeToolUnavailable(); state != "" {
		out["state"] = state
		if detail != "" {
			out["detail"] = detail
		}
	}
	raw, _ := json.Marshal(out)
	return &mcp.CallToolResult{IsError: true, StructuredContent: out, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

// hostChatOtherThreadReason is the reason a call from another chat of the
// agent program answers, such as a sub-agent's thread.
const hostChatOtherThreadReason = "This thread isn't the chat connected to OpenAbstractions. Ask the main chat to send it."

// hostChatOtherThread answers a call whose _meta names a valid chat other
// than the one the connection serves.
func hostChatOtherThread() *mcp.CallToolResult {
	raw, _ := json.Marshal(map[string]string{"outcome": "not_permitted", "reason": hostChatOtherThreadReason})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

func hostChatUnavailable(detail string) *mcp.CallToolResult {
	raw, _ := json.Marshal(map[string]string{"outcome": "unavailable", "reason": "chat_owner_unavailable", "detail": detail})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

// addHostChatTools adds oa_chat_start and oa_chat_end, which a host piece
// calls when a chat opens and closes. Start binds the chat ChatOf reads from
// the call and answers the chat's mailbox context; end closes its receiver.
func addHostChatTools(server *mcp.Server, chat *hostChatBinding) {
	key := map[string]any{"type": "string", "pattern": messagesAdapterKeyPattern.String()}
	start := map[string]any{"type": "object", "properties": map[string]any{
		"chat_title":  map[string]any{"type": "string", "maxLength": 800},
		"adapter_key": key,
		"headers_watch": map[string]any{"type": "object", "properties": map[string]any{
			"watch": key, "stop": map[string]any{"const": true},
		}, "required": []string{"watch"}, "additionalProperties": false},
	}, "additionalProperties": false}
	answer := func(outcome string, fields map[string]string) *mcp.CallToolResult {
		if fields == nil {
			fields = map[string]string{}
		}
		fields["outcome"] = outcome
		raw, _ := json.Marshal(fields)
		return &mcp.CallToolResult{IsError: outcome != "observed" && outcome != "ended", Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
	}
	startHandler := func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var arguments struct {
			ChatTitle    string `json:"chat_title"`
			AdapterKey   string `json:"adapter_key"`
			HeadersWatch *struct {
				Watch string `json:"watch"`
				Stop  bool   `json:"stop"`
			} `json:"headers_watch"`
		}
		if request.Params != nil && len(request.Params.Arguments) != 0 {
			decoder := json.NewDecoder(strings.NewReader(string(request.Params.Arguments)))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&arguments) != nil || len(arguments.ChatTitle) > 800 ||
				arguments.AdapterKey != "" && !messagesAdapterKeyPattern.MatchString(arguments.AdapterKey) {
				return answer("invalid", nil), nil
			}
		}
		watch := arguments.HeadersWatch
		// A headers watch is the host piece's own: the call's adapter_key
		// proves it, and the watch id is a key of its own.
		// A keyed start of another form than the chat's latches nothing
		// while no key is latched.
		if arguments.AdapterKey != "" && chat.otherForm(call) && !chat.adapter().latched() {
			return answer("refused", map[string]string{"reason": "adapter_key"}), nil
		}
		if watch != nil && (arguments.AdapterKey == "" || !messagesAdapterKeyPattern.MatchString(watch.Watch) || watch.Watch == arguments.AdapterKey) {
			return answer("invalid", nil), nil
		}
		if arguments.AdapterKey != "" && chat.presentAdapterFromCall(arguments.AdapterKey) != "accepted" {
			return answer("refused", map[string]string{"reason": "adapter_key"}), nil
		}
		stdio := currentProcessAgentStdio()
		if watch != nil && watch.Stop && stdio != nil {
			// A host may retire its own hint after losing the answer.
			stdio.stopHeadersWatch(watch.Watch)
		}
		call, until := agentAdmissionUntil(call)
		receiver, err := chat.bind(call, callMeta(request))
		if hostChatRefused(err) {
			return answer("refused", map[string]string{"reason": "inbox_refused"}), nil
		}
		if err != nil {
			return answer("unavailable", nil), nil
		}
		// A chat whose receiver opened while its admission is being made or
		// confirmed waits within the call until that admission is current; a
		// refusal, a closed chat or a final end answers at once.
		if chatReceivingPresence(call, receiver) != nil {
			receiver.status.admission.Await(call, until)
		}
		if chatReceivingPresence(call, receiver) != nil {
			return hostChatAdmissionAnswer(receiver), nil
		}
		// A chat that ended while the start waited is answered as ended; a
		// receiver the runtime replaced meanwhile answers in its place.
		if current := chat.openReceiver(); current == nil {
			return answer("unavailable", map[string]string{"reason": "chat_ended"}), nil
		} else if current != receiver {
			if chatReceivingPresence(call, current) != nil {
				return hostChatAdmissionAnswer(current), nil
			}
			receiver = current
		}
		if arguments.ChatTitle != "" {
			receiver.status.setChatTitle(hostChatTitle(arguments.ChatTitle))
		}
		fields := map[string]string{"context": receiver.contextName}
		switch {
		case stdio == nil:
		case watch == nil:
			fields["headers_watch"] = "available"
		case !watch.Stop && startChatHeadersWatch(chat.b, chat.lifetime, call, stdio, receiver, watch.Watch):
			fields["headers_watch"] = watch.Watch
		}
		if adapter := chat.adapter(); adapter.latched() {
			// The host piece sends adapter_key on oa_messages_watch only
			// after it sees this field.
			fields["adapter"] = "accepted"
		}
		// Only an accepted keyed start sets the form.
		if arguments.AdapterKey != "" {
			chat.setForm(callForm(call))
		}
		return answer("observed", fields), nil
	}
	if chat.lifecycle {
		server.AddTool(&mcp.Tool{Name: ToolChatStart, Description: "Called by the agent program when a chat opens or is renamed. It connects this chat's mailbox; the title is display data and grants nothing.", InputSchema: start}, startHandler)
	}
	addFormerChatStart(server, chat, startHandler)
	endHandler := func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var arguments struct {
			AdapterKey string `json:"adapter_key"`
		}
		if request.Params != nil && len(request.Params.Arguments) != 0 {
			decoder := json.NewDecoder(strings.NewReader(string(request.Params.Arguments)))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&arguments) != nil {
				return answer("invalid", nil), nil
			}
		}
		// A chat whose host piece latched a key ends only by that key, under
		// either name. With no key latched it ends in its form, or in either
		// form while it has none.
		if adapter := chat.adapter(); adapter.latched() {
			if !adapter.admits(arguments.AdapterKey, true) {
				log.Printf("agentconn: oa_chat_end refused: the call does not carry the chat's adapter key")
				return answer("refused", map[string]string{"reason": "adapter_key"}), nil
			}
			chat.setForm(callForm(call))
		} else if chat.otherForm(call) {
			return answer("refused", map[string]string{"reason": "lifecycle_form"}), nil
		}
		chat.release()
		return answer("ended", nil), nil
	}
	if chat.lifecycle {
		server.AddTool(&mcp.Tool{Name: ToolChatEnd, Description: "Called by the agent program when a chat closes. Messages for the chat then wait or wake it.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{"adapter_key": key}, "additionalProperties": false}}, endHandler)
	}
	addFormerChatEnd(server, chat, endHandler)
	addHostHeldActionTool(server, chat)
}

// startChatHeadersWatch starts the headers push an accepted oa_chat_start
// asks for; tests replace it.
var startChatHeadersWatch = (*messagesBackend).startHeadersWatch

// PresenceCadence is the lease and renewal interval every agent connection
// announces its presence with.
func PresenceCadence() (lease, renewal time.Duration) {
	return agentPresenceLease, agentPresenceRenewal
}

// readHostChatTitle reads the Host's record of chatID and gives receiver
// the title it records. A Host without a record, or a record that cannot be
// read now, changes nothing.
func readHostChatTitle(ctx context.Context, host HostChat, receiver *messagesBackend, chatID string) {
	recorder, ok := host.(HostChatRecorder)
	if !ok || receiver == nil || chatID == "" {
		return
	}
	recorded, _, err := recorder.ChatRecord(ctx, chatID)
	if err != nil {
		return
	}
	if title := hostChatTitle(recorded); title != "" {
		receiver.status.setChatTitle(title)
	}
}

// personTurnCall reports whether a watch call signals a person's turn.
func personTurnCall(request *mcp.CallToolRequest) bool {
	if request.Params == nil || len(request.Params.Arguments) == 0 {
		return false
	}
	var in struct {
		Turn string `json:"turn"`
	}
	return json.Unmarshal(request.Params.Arguments, &in) == nil && in.Turn == "person"
}
