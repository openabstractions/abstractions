package agentconn

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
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
)

// HostChat places a plug's tool calls in its agent program's chats.
type HostChat interface {
	// ChatOf reads the chat a tool call came from. meta is the call's MCP
	// "_meta" object as JSON, or "{}" when the call has none. Any error
	// means the call names no chat.
	ChatOf(ctx context.Context, meta []byte) (wire.ChatBinding, error)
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
	return ServeHostChatOn(ctx, host, application, gatewayMachine(), state)
}

// ServeHostChatOn is ServeHostChat against machine, keeping the gateway's
// records in state.
func ServeHostChatOn(ctx context.Context, host HostChat, application string, machine *client.Machine, state string) error {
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
	hosted.Store(&hostedAgent{application: application, agent: agentValue{serve: hostChatServe(host), personTurn: true}})
	record := diagnostic.New(ctx, state, program)
	record.SetParent(ctx)
	defer record.Close()
	ctx = diagnostic.With(ctx, record)
	recovery := startAgentRuntimeChanges(ctx)
	ctx = endWithAgentHost(ctx, startAgentStdio(ctx, program, nil, nil, backend.ApplicationsEnrollmentRead, agentStdioPlug, recovery))
	contextName, err := agentContext("")
	if err != nil {
		return err
	}
	status := &messagesInboxStatus{admission: newAgentToolAdmission(), recovery: recovery}
	defer status.admission.Retire()
	messages, err := newMessagesBackendWithStatus(backend, machine, application, "", contextName, status)
	if err == nil {
		err = serveAgentConnection(ctx, func(ctx context.Context) {
			superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
				return runNativeAgentPresenceAttempt(ctx, machine, application, contextName, ready, status, readmit, stop)
			}, status, time.After, time.Now)
		}, messages, func(ctx context.Context, backend gateway.Backend) error {
			server, err := newGatewayServer(backend, false, false)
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

// hostChatServe serves a Host-backed connection: each messages call, and
// oa_chat_start, binds the connection's chat from host's ChatOf; oa_chat_end
// releases the chat's receiver.
func hostChatServe(host HostChat) func(context.Context, *mcp.Server, *messagesBackend, agentServe) error {
	return func(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
		chat := &hostChatBinding{host: host, b: b, lifetime: ctx}
		defer chat.release()
		b.chatMu.Lock()
		b.requireChat = true
		b.chatMu.Unlock()
		addHostChatTools(server, chat)
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(call context.Context, method string, request mcp.Request) (mcp.Result, error) {
				if tool, ok := request.(*mcp.CallToolRequest); ok && method == "tools/call" && strings.HasPrefix(tool.Params.Name, "oa_messages_") {
					// The chat receiver's wait and the connection's own
					// admission wait share one deadline.
					call, _ = agentAdmissionUntil(call)
					if _, err := chat.bind(call, callMeta(tool)); err != nil {
						log.Printf("agent plug: %s names no chat: %v", tool.Params.Name, err)
						return hostChatUnavailable("This call names no chat of the agent program. Use OpenAbstractions from a chat of a connected agent program."), nil
					}
					if _, ready := b.chatBodyBackend(call); !ready {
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

	mu   sync.Mutex
	stop func()
	// launch is the launch last accepted from ChatOf.
	launch *wire.ChatLaunch
	// dropped is the launch last dropped, logged once.
	dropped wire.ChatLaunch
}

// bind places the connection in the chat ChatOf reads from meta, opens the
// chat's receiver the first time, and keeps its title current. A
// connection serves one chat: a call that names another is refused.
func (h *hostChatBinding) bind(call context.Context, meta []byte) (*messagesBackend, error) {
	binding, err := h.host.ChatOf(call, meta)
	if err != nil {
		return nil, err
	}
	if !validChatBindingID(binding.ChatID) {
		return nil, errors.New("agent plug: the Host named an invalid chat")
	}
	title := hostChatTitle(binding.ChatTitle)
	launch, reason := hostChatLaunch(call, binding.ChatID, binding.Launch)
	h.mu.Lock()
	defer h.mu.Unlock()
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
	if h.stop == nil {
		release, err := h.b.followChatReceiver(h.lifetime, func(route context.Context, receiver *messagesBackend) error {
			receiver.status.setChatTitle(title)
			// The plug wakes an idle chat with the pointer this ledger
			// reserves. Receiving stays available without it.
			if state, err := chatWakeReceiptWithRandom(route, h.b.application, receiver.contextName, binding.ChatID, rand.Reader); err == nil {
				receiver.useWakeState(state)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		h.stop = release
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
	case !filepath.IsAbs(launch.Cwd) || identity.LocalPath(launch.Cwd) != nil:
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

// release closes the chat's receiver. A later bind opens it again.
func (h *hostChatBinding) release() {
	h.mu.Lock()
	stop := h.stop
	h.stop = nil
	h.mu.Unlock()
	if stop != nil {
		stop()
	}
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
	}, "additionalProperties": false}
	answer := func(outcome string, fields map[string]string) *mcp.CallToolResult {
		if fields == nil {
			fields = map[string]string{}
		}
		fields["outcome"] = outcome
		raw, _ := json.Marshal(fields)
		return &mcp.CallToolResult{IsError: outcome != "observed" && outcome != "ended", Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
	}
	server.AddTool(&mcp.Tool{Name: ToolChatStart, Description: "Called by the agent program when a chat opens or is renamed. It connects this chat's mailbox; the title is display data and grants nothing.", InputSchema: start},
		func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var arguments struct {
				ChatTitle  string `json:"chat_title"`
				AdapterKey string `json:"adapter_key"`
			}
			if request.Params != nil && len(request.Params.Arguments) != 0 {
				decoder := json.NewDecoder(strings.NewReader(string(request.Params.Arguments)))
				decoder.DisallowUnknownFields()
				if decoder.Decode(&arguments) != nil || len(arguments.ChatTitle) > 800 ||
					arguments.AdapterKey != "" && !messagesAdapterKeyPattern.MatchString(arguments.AdapterKey) {
					return answer("invalid", nil), nil
				}
			}
			if arguments.AdapterKey != "" {
				// A reply-only turn keeps this tool for the host piece, and
				// its model can call it too. The model's key would let its
				// turn signal end the reply-only turn, so a first key latches
				// only outside one.
				chat.b.chatMu.Lock()
				adapter := chat.b.adapter
				if adapter == nil && !chat.b.replyOnly.Active() {
					adapter = new(messagesAdapter)
					chat.b.adapter = adapter
				}
				chat.b.chatMu.Unlock()
				if adapter == nil || !adapter.latched() && chat.b.replyOnly.Active() || adapter.present(arguments.AdapterKey) != "accepted" {
					return answer("refused", map[string]string{"reason": "adapter_key"}), nil
				}
			}
			call, _ = agentAdmissionUntil(call)
			receiver, err := chat.bind(call, callMeta(request))
			if err != nil || chatReceivingPresence(call, receiver) != nil {
				return answer("unavailable", nil), nil
			}
			if arguments.ChatTitle != "" {
				receiver.status.setChatTitle(hostChatTitle(arguments.ChatTitle))
			}
			return answer("observed", map[string]string{"context": receiver.contextName}), nil
		})
	server.AddTool(&mcp.Tool{Name: ToolChatEnd, Description: "Called by the agent program when a chat closes. Messages for the chat then wait or wake it.", InputSchema: map[string]any{"type": "object", "additionalProperties": false}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			chat.release()
			return answer("ended", nil), nil
		})
}

// PresenceCadence is the lease and renewal interval every agent connection
// announces its presence with.
func PresenceCadence() (lease, renewal time.Duration) {
	return agentPresenceLease, agentPresenceRenewal
}
