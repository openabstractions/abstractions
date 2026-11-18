package plug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// chatsPageMost is the most chats one ChatsResult holds.
const chatsPageMost = 1024

// chatsReplyReserve is the part of an instance frame that the tool answer's
// envelope and the page's cursor take.
const chatsReplyReserve = 4096

// errChatsRequest is a chats call whose arguments do not read.
var errChatsRequest = errors.New("invalid request")

// chats answers the runtime's chats call: one page of the Host's chats,
// newest first, after the request's cursor. The page holds as many chats as
// fit in one instance frame. A Host without HostChats lists none.
func (i *plugInstance) chats(ctx context.Context, arguments json.RawMessage) ([]byte, error) {
	request := &messages.ChatsRequest{}
	if len(arguments) > 0 && string(arguments) != "null" {
		decoded, err := messages.DecodeChatsRequest(arguments)
		if err != nil || decoded == nil {
			return nil, errChatsRequest
		}
		request = decoded
	}
	after, err := parseChatsCursor(request.Cursor)
	if err != nil {
		return nil, errChatsRequest
	}
	i.chatsNoticed.Store(false)
	result := messages.ChatsResult{Chats: []messages.ListedChat{}}
	lister, ok := i.host.(HostChats)
	if !ok {
		return messages.EncodeChatsResult(&result), nil
	}
	page, err := hostCall(ctx, "Chats", func(ctx context.Context) (messages.ChatsResult, error) {
		return chatsPage(ctx, lister, after)
	})
	if err != nil {
		return nil, err
	}
	return messages.EncodeChatsResult(&page), nil
}

// chatsPage reads one page of lister's chats after the cursor after. The
// answer carries the page twice, as structured content and as its escaped
// text, so each chat costs its encoding and its escaped form.
func chatsPage(ctx context.Context, lister HostChats, after *chatsCursor) (messages.ChatsResult, error) {
	page := messages.ChatsResult{Chats: []messages.ListedChat{}}
	budget := instanceFrameLimit - chatsReplyReserve
	for chat, err := range lister.Chats(ctx) {
		if err != nil {
			return messages.ChatsResult{}, err
		}
		if after != nil && !after.before(chat) {
			continue
		}
		encoded, ok := encodeListedChat(ctx, &chat)
		if !ok {
			continue
		}
		escaped, _ := json.Marshal(string(encoded))
		cost := 2*len(encoded) + len(escaped)
		if len(page.Chats) > 0 && (len(page.Chats) == chatsPageMost || cost > budget) {
			last := page.Chats[len(page.Chats)-1]
			page.Cursor = chatsCursor{updated: last.UpdatedUnixMs, id: last.Chat.ChatID}.String()
			return page, nil
		}
		budget -= cost
		page.Chats = append(page.Chats, chat)
	}
	return page, ctx.Err()
}

// chatsCursor is the last chat a page held: its updated time and chat ID.
type chatsCursor struct {
	updated int64
	id      string
}

func (c chatsCursor) String() string { return strconv.FormatInt(c.updated, 10) + ":" + c.id }

// before reports whether chat comes after the cursor's chat in the listing
// order, newest first and then by chat ID.
func (c *chatsCursor) before(chat messages.ListedChat) bool {
	if chat.UpdatedUnixMs != c.updated {
		return chat.UpdatedUnixMs < c.updated
	}
	return chat.Chat.ChatID > c.id
}

// parseChatsCursor reads a cursor; the empty cursor starts at the newest
// chat.
func parseChatsCursor(s string) (*chatsCursor, error) {
	if s == "" {
		return nil, nil
	}
	updated, id, ok := strings.Cut(s, ":")
	n, err := strconv.ParseInt(updated, 10, 64)
	if !ok || err != nil {
		return nil, errChatsRequest
	}
	return &chatsCursor{updated: n, id: id}, nil
}

// encodeListedChat encodes chat. A chat outside the wire's bounds is
// encoded again with no title, which is display data; a chat that still
// does not encode is left out. Each case writes a log line.
func encodeListedChat(ctx context.Context, chat *messages.ListedChat) ([]byte, bool) {
	encoded, err := tryEncodeListedChat(chat)
	if err == nil {
		return encoded, true
	}
	if chat.Chat.ChatTitle != "" {
		untitled := *chat
		untitled.Chat.ChatTitle = ""
		if encoded, again := tryEncodeListedChat(&untitled); again == nil {
			slog.WarnContext(ctx, "agent plug listed a chat without its title: the title is outside the wire's bounds", "chat", chat.Chat.ChatID, "error", err.Error())
			*chat = untitled
			return encoded, true
		}
	}
	slog.WarnContext(ctx, "agent plug left a chat out of its list: it is outside the wire's bounds", "chat", chat.Chat.ChatID, "error", err.Error())
	return nil, false
}

// tryEncodeListedChat encodes chat, or answers why it is outside the wire's
// bounds.
func tryEncodeListedChat(chat *messages.ListedChat) (encoded []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			encoded, err = nil, fmt.Errorf("%v", p)
		}
	}()
	return messages.EncodeListedChatAt(chat, 1), nil
}

// watchChats runs the Host's chat watch for the life of the instance, once,
// when the Host has one. After each change it sends the runtime one
// notifications/resources/list_changed, carrying no chat fact, and no other
// until the runtime's next chats call.
func (i *plugInstance) watchChats(ctx context.Context, write func(any) error) {
	watcher, ok := i.host.(HostChatsWatch)
	if !ok || !i.watching.CompareAndSwap(false, true) {
		return
	}
	go func() {
		err := watcher.WatchChats(ctx, func() {
			if ctx.Err() == nil && i.chatsNoticed.CompareAndSwap(false, true) {
				_ = write(map[string]any{"jsonrpc": "2.0", "method": "notifications/resources/list_changed"})
			}
		})
		if err != nil && ctx.Err() == nil {
			slog.Warn("plug: chats are not watched for this instance", "error", err)
		}
	}()
}
