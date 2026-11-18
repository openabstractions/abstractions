package plug

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	facade "github.com/openabstractions/abstraction-facade/go/client"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// serveChat serves one chat of host's program as the application panel
// names, with the admission, presence and reply-only rule of every agent.
func serveChat(ctx context.Context, host Host, panel registration.PanelManifest, state string) error {
	return serveChatOn(ctx, host, panel.Name, plugruntime.Machine(), state)
}

// serveChatOn is serveChat against machine.
func serveChatOn(ctx context.Context, host Host, application string, machine *facade.Machine, state string) error {
	return agentconn.ServeHostChatOn(ctx, hostChat{host: host}, application, machine, state)
}

// hostChat is a Host as the agent connection reads it. Every call goes
// through hostCall, which logs an unknown error and returns ErrUnavailable.
type hostChat struct {
	host Host
}

func (h hostChat) ChatOf(ctx context.Context, meta []byte) (messages.ChatBinding, error) {
	return hostCall(ctx, "ChatOf", func(ctx context.Context) (messages.ChatBinding, error) {
		return h.host.ChatOf(ctx, meta)
	})
}

// StartsOpenTurns reports whether the Host turns open chats itself.
func (h hostChat) StartsOpenTurns() bool {
	open, ok := h.host.(interface{ StartsOpenTurns() bool })
	return ok && open.StartsOpenTurns()
}

// StartTurn runs one turn for a message in an open chat, through the host's
// TurnCommand. A host that has no turn command leaves the wake to its open
// chat.
func (h hostChat) StartTurn(ctx context.Context, inbox, pointer, hostChat string) (bool, error) {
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
	if err := startTurn(ctx, command); err != nil {
		return false, err
	}
	return true, nil
}
