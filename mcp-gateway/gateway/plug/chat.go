package plug

import (
	"context"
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
