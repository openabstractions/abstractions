package agentconn

import (
	"context"
	"errors"
	"log"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A host chat that continues an earlier one names it in its own session
// record; the host's plug reads that record and passes the earlier chat.

// setChatPredecessor records the chat this connection's chat continues. The
// first binding of the chat carries it to the runtime.
func (b *messagesBackend) setChatPredecessor(predecessor string) {
	if predecessor == "" {
		return
	}
	b.chatMu.Lock()
	if b.chatPredecessor == "" {
		b.chatPredecessor = predecessor
	}
	b.chatMu.Unlock()
}

// chatPredecessorOpener opens a chat inbox naming the chat it continues.
type chatPredecessorOpener interface {
	InboxOpenChatWithPredecessor(instance, sourceContext, status string, binding wire.ChatBinding, predecessor *string) (wire.ChatInboxChange, error)
}

// openChatInbox binds a host chat. A predecessor travels as InboxOpenChat's
// trailing argument (decisions/RULING-2026-12-05-chat-predecessor.md). A
// client that cannot carry it opens the chat at its own address.
func openChatInbox(c interface {
	InboxOpenChat(string, string, string, wire.ChatBinding) (wire.ChatInboxChange, error)
}, instance, sourceContext, status string, binding wire.ChatBinding, predecessor string) (wire.ChatInboxChange, error) {
	if predecessor != "" {
		if opener, ok := c.(chatPredecessorOpener); ok {
			return opener.InboxOpenChatWithPredecessor(instance, sourceContext, status, binding, &predecessor)
		}
	}
	return c.InboxOpenChat(instance, sourceContext, status, binding)
}

// nativeMessagesClient is the generated Messages client of the runtime's
// local endpoint.
type nativeMessagesClient struct {
	*wire.MessagesClient
	transport listen.FrameClient
	ctx       context.Context
}

func newNativeMessagesClient(ctx context.Context, transport listen.FrameClient) nativeMessagesClient {
	return nativeMessagesClient{MessagesClient: wire.NewMessagesClient(transport.WithContext(ctx)), transport: transport, ctx: ctx}
}

type sessionFrames struct {
	session *listen.FrameSession
	ctx     context.Context
}

func (f sessionFrames) ExchangeFrame(frame []byte) ([]byte, error) {
	return f.session.ExchangeFrameContext(f.ctx, frame)
}

// ExchangeFrameTimed carries the caller's remaining time to a server that
// reads timeout_ms.
func (f sessionFrames) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	return f.session.ExchangeFrameTimedContext(f.ctx, frame, timed)
}

// InboxOpenChatWithPredecessor sends the predecessor on a dedicated session
// whose Describe result names the argument. A runtime without it, or one that
// declines sessions, opens the chat at its own address.
func (c nativeMessagesClient) InboxOpenChatWithPredecessor(instance, sourceContext, status string, binding wire.ChatBinding, predecessor *string) (wire.ChatInboxChange, error) {
	if predecessor == nil {
		return c.InboxOpenChat(instance, sourceContext, status, binding)
	}
	client, done, err := c.describedClient()
	if errors.Is(err, listen.ErrNoSession) {
		log.Printf("messages: the runtime keeps no session; chat %s opens without its predecessor", binding.ChatID)
		return c.InboxOpenChat(instance, sourceContext, status, binding)
	}
	if err != nil {
		return wire.ChatInboxChange{}, err
	}
	defer done()
	opened, err := client.InboxOpenChatWithPredecessor(instance, sourceContext, status, binding, predecessor)
	if err == wire.DispatchError("unknown_field") {
		log.Printf("messages: the runtime reads no chat predecessor; chat %s opens at its own address", binding.ChatID)
		return client.InboxOpenChat(instance, sourceContext, status, binding)
	}
	return opened, err
}

// describedClient is a Messages client on a dedicated session whose Describe
// result names the runtime's optional arguments. done closes the session.
func (c nativeMessagesClient) describedClient() (*wire.MessagesClient, func(), error) {
	session, err := c.transport.OpenSession(c.ctx)
	if err != nil {
		return nil, nil, err
	}
	frames := sessionFrames{session: session, ctx: c.ctx}
	described, err := registration.NewEndpointV2Client(frames).Describe()
	if err != nil {
		session.Close()
		return nil, nil, err
	}
	description := wire.EndpointDescription{Outcome: wire.EndpointDescriptionOutcome(described.Outcome)}
	for _, service := range described.Services {
		description.Services = append(description.Services, wire.EndpointServiceState{
			Service:      service.Service,
			Readiness:    wire.EndpointServiceReadiness(service.Readiness),
			Capabilities: service.Capabilities,
		})
	}
	return wire.NewMessagesClient(frames).WithDescription(description), func() { session.Close() }, nil
}

// TurnWakeWithBlocked states that this inbox's program could not start a
// turn, on a dedicated session whose Describe result names the argument. A
// runtime without it answers unknown_field, and the statement stays a log
// line.
func (c nativeMessagesClient) TurnWakeWithBlocked(instance, sourceContext, wake string, blocked *wire.WakeBlocked) (wire.TurnWakeResult, error) {
	client, done, err := c.describedClient()
	if err != nil {
		return wire.TurnWakeResult{}, err
	}
	defer done()
	return client.TurnWakeWithBlocked(instance, sourceContext, wake, blocked)
}
