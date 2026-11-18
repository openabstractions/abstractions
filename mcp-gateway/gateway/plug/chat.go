package plug

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	facade "github.com/openabstractions/abstraction-facade/go/client"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// serveChat serves one chat of host's program as the application panel
// names, with the admission, presence and reply-only rule of every agent.
func serveChat(ctx context.Context, host Host, panel registration.PanelManifest, state string) error {
	policy := panelWakePolicy(panel)
	return serveChatOn(ctx, hostChat{host: host, limitsHostTools: policy.limitsHostTools, statesTurnStart: policy.statesTurnStart, signer: policy.signer}, panel.Name, plugruntime.Machine(), plugruntime.Selection, state)
}

// serveChatOn is serveChat against machine, watching the readiness of the
// runtime selectRuntime names.
func serveChatOn(ctx context.Context, chat hostChat, application string, machine *facade.Machine, selectRuntime func(context.Context) (bootstrap.Selection, error), state string) error {
	return agentconn.ServeHostChatOn(ctx, chat, application, machine, selectRuntime, state)
}

// hostChat is a Host as the agent connection reads it. Every call goes
// through hostCall, which logs an unknown error and returns ErrUnavailable.
type hostChat struct {
	host            Host
	limitsHostTools bool
	statesTurnStart bool
	// signer is the publisher every turn's program must be signed by.
	signer string
}

// LimitsHostTools reports whether a woken turn limits the program's own
// tools as well as OpenAbstractions' tools.
func (h hostChat) LimitsHostTools() bool { return h.limitsHostTools }

// StatesTurnStart reports whether the Panel manifest declares that the
// program states how each chat turn started.
func (h hostChat) StatesTurnStart() bool { return h.statesTurnStart }

func (h hostChat) ChatOf(ctx context.Context, meta []byte) (messages.ChatBinding, error) {
	return hostCall(ctx, "ChatOf", func(ctx context.Context) (messages.ChatBinding, error) {
		return h.host.ChatOf(ctx, meta)
	})
}

// ChatRecord reads the Host's record of chat id. A Host without
// HostChatRecord has none.
func (h hostChat) ChatRecord(ctx context.Context, id string) (string, string, error) {
	recorder, ok := h.host.(HostChatRecord)
	if !ok {
		return "", "", ErrNotFound
	}
	record, err := hostCall(ctx, "Chat", func(ctx context.Context) (ChatRecord, error) { return recorder.Chat(ctx, id) })
	return record.Title, record.Predecessor, err
}

// ChatLifecycle reports whether the Host's host pieces call the chat
// lifecycle tools.
func (h hostChat) ChatLifecycle() bool {
	lifecycle, ok := h.host.(HostChatLifecycle)
	return ok && lifecycle.ChatLifecycle()
}

// ResultLimit is the Host's limit on one tool result in tokens, or 0.
func (h hostChat) ResultLimit() int {
	limit, ok := h.host.(HostResultLimit)
	if !ok {
		return 0
	}
	return max(0, limit.ResultLimit())
}

// StartsOpenTurns reports whether the Host turns open chats itself.
func (h hostChat) StartsOpenTurns() bool {
	open, ok := h.host.(HostStartsOpenTurns)
	return ok && open.StartsOpenTurns()
}

// ChatAtStart reads the chat the Host names at the plug's start. A Host
// without ChatAtStart names none.
func (h hostChat) ChatAtStart(ctx context.Context) (messages.ChatBinding, error) {
	start, ok := h.host.(HostChatAtStart)
	if !ok {
		return messages.ChatBinding{}, ErrNotFound
	}
	return hostCall(ctx, "ChatAtStart", start.ChatAtStart)
}

// AdapterKeyAtStart is the key the Host's program handed the plug at start,
// or "".
func (h hostChat) AdapterKeyAtStart() string {
	if start, ok := h.host.(HostAdapterKeyAtStart); ok {
		return start.AdapterKeyAtStart()
	}
	return ""
}

// HandsAdapterKeyAtStart reports whether the Host's program hands the plug
// its key at start.
func (h hostChat) HandsAdapterKeyAtStart() bool {
	_, ok := h.host.(HostAdapterKeyAtStart)
	return ok
}

// FormerChatStart is the Host's translation of its earlier start tool.
func (h hostChat) FormerChatStart() (agentconn.FormerChatStart, bool) {
	former, ok := h.host.(HostFormerChatStart)
	if !ok {
		return agentconn.FormerChatStart{}, false
	}
	f := former.FormerChatStart()
	if f.Schema == nil || f.Arguments == nil || f.Answer == nil {
		return agentconn.FormerChatStart{}, false
	}
	return agentconn.FormerChatStart{Schema: f.Schema, Arguments: f.Arguments, Answer: f.Answer}, true
}

// FormerChatEnd is the Host's translation of its earlier end tool.
func (h hostChat) FormerChatEnd() (agentconn.FormerChatEnd, bool) {
	former, ok := h.host.(HostFormerChatEnd)
	if !ok {
		return agentconn.FormerChatEnd{}, false
	}
	f := former.FormerChatEnd()
	if f.Schema == nil || f.Arguments == nil || f.Answer == nil {
		return agentconn.FormerChatEnd{}, false
	}
	return agentconn.FormerChatEnd{Schema: f.Schema, Arguments: f.Arguments, Answer: f.Answer}, true
}

// StartTurn runs one turn for a message in an open chat, through the host's
// TurnCommand. A host that has no turn command leaves the wake to its open
// chat.
func (h hostChat) StartTurn(ctx context.Context, inbox, pointer, hostChat string, issued agentconn.WakeIssued) (bool, error) {
	turn := Turn{Inbox: inbox, Pointer: pointer, HostChat: hostChat}
	command, err := hostCall(ctx, "TurnCommand", func(ctx context.Context) (Command, error) {
		return h.host.TurnCommand(ctx, turn)
	})
	if errors.Is(err, ErrUnsupported) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	removeQueuedWakes(ctx, h.host, hostChat, pointer, issued)
	if err := startTurn(ctx, command, turnResultOf(h.host), h.signer); err != nil {
		return false, err
	}
	return true, nil
}

// RuntimeOwned reports a box chat, whose connection stays with the process
// the runtime started.
func (h hostChat) RuntimeOwned() bool {
	_, boxed := h.host.(boxChatHost)
	return boxed
}
