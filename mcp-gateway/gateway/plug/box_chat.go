package plug

import (
	"context"
	"encoding/json"
	"iter"
	"os"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// boxChatArgument is the command line the runtime starts a plug with for
// one boxed chat it started. The chat and the key the box's host piece
// sends as adapter_key arrive in the box chat variables.
const boxChatArgument = "--box-chat"

// The variables of a box chat start.
const (
	boxChatVariable   = "OA_BOX_CHAT_ID"
	boxHelperVariable = "OA_BOX_HELPER"
)

// boxChatHost is host serving one boxed chat: its chat and key are the ones
// the runtime started the plug with. Every other method is host's.
type boxChatHost struct {
	Host
	chat, key string
}

// boxChatOf reads and unsets the box chat variables and wraps host with
// them. ok is false when either is missing.
func boxChatOf(host Host) (boxChatHost, bool) {
	chat, key := os.Getenv(boxChatVariable), os.Getenv(boxHelperVariable)
	_ = os.Unsetenv(boxChatVariable)
	_ = os.Unsetenv(boxHelperVariable)
	return boxChatHost{Host: host, chat: chat, key: key}, chat != "" && key != ""
}

func (h boxChatHost) ChatAtStart(context.Context) (messages.ChatBinding, error) {
	return messages.ChatBinding{ChatID: h.chat}, nil
}

func (h boxChatHost) AdapterKeyAtStart() string { return h.key }

// FormerChatStart is host's, with each answer naming the boxed chat as
// session_id.
func (h boxChatHost) FormerChatStart() FormerChatStart {
	former, ok := h.Host.(HostFormerChatStart)
	if !ok {
		return FormerChatStart{}
	}
	start := former.FormerChatStart()
	if start.Answer == nil {
		return start
	}
	answer := start.Answer
	start.Answer = func(generic json.RawMessage) json.RawMessage {
		out := answer(generic)
		var fields map[string]any
		if json.Unmarshal(out, &fields) != nil || fields == nil {
			return out
		}
		fields["session_id"] = h.chat
		named, err := json.Marshal(fields)
		if err != nil {
			return out
		}
		return named
	}
	return start
}

// ChatLifecycle is host's answer.
func (h boxChatHost) ChatLifecycle() bool {
	lifecycle, ok := h.Host.(HostChatLifecycle)
	return ok && lifecycle.ChatLifecycle()
}

// ResultLimit is host's answer.
func (h boxChatHost) ResultLimit() int {
	limit, ok := h.Host.(HostResultLimit)
	if !ok {
		return 0
	}
	return limit.ResultLimit()
}

func (h boxChatHost) StartsOpenTurns() bool {
	open, ok := h.Host.(HostStartsOpenTurns)
	return ok && open.StartsOpenTurns()
}

func (h boxChatHost) Chats(ctx context.Context) iter.Seq2[messages.ListedChat, error] {
	if lister, ok := h.Host.(HostChats); ok {
		return lister.Chats(ctx)
	}
	return func(func(messages.ListedChat, error) bool) {}
}
