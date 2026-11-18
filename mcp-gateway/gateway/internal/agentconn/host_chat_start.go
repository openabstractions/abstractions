package agentconn

import (
	"context"
	"errors"
	"log"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// HostChatAtStart is a HostChat that names its chat when the helper starts.
type HostChatAtStart interface {
	// ChatAtStart reads the chat the helper was started for. Any error
	// means the host names none, and the chat binds from calls.
	ChatAtStart(ctx context.Context) (wire.ChatBinding, error)
}

// errChatBoundFirst drops a start binding that a call's binding came before.
var errChatBoundFirst = errors.New("agent plug: a call bound the chat first")

// bindAtStart binds the chat the host names at the helper's start, beside
// serving. Its reading ends with the connection or when a call binds the
// chat first, and a late result is dropped.
func (h *hostChatBinding) bindAtStart(lifetime context.Context) {
	start, ok := h.host.(HostChatAtStart)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(lifetime)
	read := make(chan struct{})
	h.mu.Lock()
	h.endStart = cancel
	h.startRead = read
	h.mu.Unlock()
	go func() {
		defer cancel()
		binding, err := start.ChatAtStart(ctx)
		if err == nil {
			h.startChat.Store(&binding)
		}
		close(read)
		if err != nil || ctx.Err() != nil {
			return
		}
		call, _ := agentAdmissionUntil(ctx)
		if _, err := h.bindChat(call, binding, true); err != nil && !errors.Is(err, errChatBoundFirst) {
			log.Printf("agent plug: the chat named at start did not bind: %v", err)
		}
	}()
}
