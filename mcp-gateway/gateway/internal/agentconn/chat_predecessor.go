package agentconn

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
)

// A host chat that continues an earlier one names it in its own session
// record. OA reads only that record (c-7, decisions/PROPOSED-c5-c7-chat-reach.md);
// a title, folder or timing proves nothing.
//
// Claude Code writes {"type":"derived-from","sessionId":<this session>,
// "sessions":[{"type":"claude_code_session","id":...,"via":...}, ...]} near the
// top of the transcript. The list is the session's ancestry; "resume", "fork"
// and "compact" entries carry the conversation on, and "launch", "clear" and
// "subprocess" entries do not (read on the owner's machine, 2026-12-05).
//
// Codex writes the forked thread's parent as forked_from_id in the rollout's
// session_meta line.

// claudeDerivedFromBytes bounds how much of a transcript is read for the
// derived-from line; Claude writes it within the first few lines.
const claudeDerivedFromBytes = 4 << 20

// claudeTranscriptPredecessor returns the session the transcript at path
// continues, the newest continuing entry of its first derived-from line for
// session, or "".
func claudeTranscriptPredecessor(path, session string) string {
	if path == "" {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.LimitReader(f, claudeDerivedFromBytes), 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"derived-from"`)) {
			var record struct {
				Type      string `json:"type"`
				SessionID string `json:"sessionId"`
				Sessions  []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Via  string `json:"via"`
				} `json:"sessions"`
			}
			if json.Unmarshal(line, &record) == nil && record.Type == "derived-from" && record.SessionID == session {
				for i := len(record.Sessions) - 1; i >= 0; i-- {
					s := record.Sessions[i]
					switch s.Via {
					case "resume", "fork", "compact":
						if s.Type == "claude_code_session" && s.ID != session && codexQueueThread.MatchString(s.ID) {
							return s.ID
						}
					}
				}
				return ""
			}
		}
		if err != nil {
			return ""
		}
	}
}

// codexRolloutPredecessor returns the thread a top-level Codex thread was
// forked from, read from its one rollout's session_meta line, or "".
func codexRolloutPredecessor(home, thread string) string {
	path := codexSessionRecordPath(home, thread)
	if path == "" {
		return ""
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	line, err := bufio.NewReaderSize(io.LimitReader(f, codexSessionMetaBytes), 64<<10).ReadBytes('\n')
	if err != nil && err != io.EOF || !codexSessionMetaTopLevel(line, thread) {
		return ""
	}
	var record struct {
		Payload struct {
			ForkedFrom string `json:"forked_from_id"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &record) != nil || record.Payload.ForkedFrom == thread || !codexQueueThread.MatchString(record.Payload.ForkedFrom) {
		return ""
	}
	return record.Payload.ForkedFrom
}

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
