package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// integrationChatsTool is the runtime's call to an agent integration's
// instance for its program's chats. Public Call never delivers it.
const integrationChatsTool = "chats"

// errIntegrationChatsUnknown is an instance that does not know the chats
// tool: a plug of an earlier release, or one whose Host lists no chats.
var errIntegrationChatsUnknown = errors.New("integration: no chats tool")

// integrationChatLister is an integrationInstances that lists chats.
type integrationChatLister interface {
	chats(ctx context.Context, account, desktop, name, cursor string) (*msg.ChatsResult, error)
}

// chats asks the integration's instance for one page of its chats, starting
// the instance through its HostRecipe when none runs. The page call lasts at
// most the instance's declared readiness deadline. An instance that answered
// that it has no chats tool is not asked again for the same registration
// revision.
func (g *applicationV3Gateway) chats(ctx context.Context, account, desktop, name, cursor string) (*msg.ChatsResult, error) {
	k, err := g.load(ctx, nil, name)
	if err != nil {
		return nil, err
	}
	revision := k.revision
	k.close()
	if known, ok := g.chatsUnknown.Load(name); ok && known == revision {
		return nil, errIntegrationChatsUnknown
	}
	k, s, authorize, err := g.integrationSession(ctx, account, desktop, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(k.manifest.Host.ReadinessDeadlineMs)*time.Millisecond)
	defer cancel()
	payload, err := encodeChatsRequest(&msg.ChatsRequest{Cursor: cursor})
	if err != nil {
		return nil, err
	}
	call := appmodel.GatewayCall{Application: name, Instance: s.bindingValue().instance, Tool: integrationChatsTool, Arguments: appmodel.Raw(payload)}
	text, err := s.call(ctx, &call, func(raw []byte) error { _, err := msg.DecodeChatsResult(raw); return err }, func(ctx context.Context, _ ownedApplicationBinding, _ *appmodel.GatewayCall) error {
		return authorize(ctx)
	})
	var rpc *ownedApplicationRPCError
	if errors.As(err, &rpc) && rpc.code == -32602 {
		if previous, _ := g.chatsUnknown.Swap(name, k.revision); previous != k.revision {
			log.Printf("messages: %s's instance has no chats tool; its chats come from its start recipe, if it has one", name)
		}
		return nil, errIntegrationChatsUnknown
	}
	if err != nil {
		return nil, err
	}
	return msg.DecodeChatsResult(text)
}

// encodeChatsRequest encodes v and checks it with the generated reader.
func encodeChatsRequest(v *msg.ChatsRequest) (payload []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			payload, err = nil, fmt.Errorf("chats request: %v", p)
		}
	}()
	return msg.EncodeChatsRequest(v), nil
}

// integrationChatSessions lists an integration's chats through its
// instance, page by page until its cursor is empty, names a page already
// read, or a page brings no new chat, each named by its chat-* context. Each page ends at the caller's context or the instance's
// readiness deadline, whichever comes first.
func (d *applicationDirectory) integrationChatSessions(ctx context.Context, target applicationMessageStartRequest, name func(program, chat string) string) ([]applicationAttachSession, error) {
	if d.integrationChats == nil {
		return nil, errIntegrationChatsUnknown
	}
	var out []applicationAttachSession
	seen := map[string]bool{}
	cursors := map[string]bool{"": true}
	cursor := ""
	for {
		page, err := d.integrationChats(ctx, target.Account, target.Session, target.Application, cursor)
		if err != nil {
			return nil, err
		}
		before := len(out)
		for _, c := range page.Chats {
			if !validChatID(c.Chat.ChatID) || seen[c.Chat.ChatID] {
				continue
			}
			seen[c.Chat.ChatID] = true
			origin, mode := "", ""
			if c.Chat.Launch != nil {
				origin, mode = string(c.Chat.Launch.Origin), string(c.Chat.Launch.Mode)
			}
			out = append(out, discoveredSession(name(target.Program, c.Chat.ChatID), c.Chat.ChatID, c.Chat.ChatTitle, c.Cwd, c.UpdatedUnixMs, origin, mode))
		}
		switch {
		case page.Cursor == "":
			return out, nil
		case cursors[page.Cursor]:
			log.Printf("messages: %s's chat list named a page it had already given; the list ends with %d chats", target.Application, len(out))
			return out, nil
		case len(out) == before:
			log.Printf("messages: %s's chat list gave a page without a new chat; the list ends with %d chats", target.Application, len(out))
			return out, nil
		}
		cursors[page.Cursor] = true
		cursor = page.Cursor
	}
}

// launcherMessageStart is the receiver's stored start recipe, whose
// launcher lists chats for an integration whose instance lists none.
func (d *applicationDirectory) launcherMessageStart(ctx context.Context, application string) (applicationMessageStartRequest, error) {
	if d.messageStartProfile == nil {
		return applicationMessageStartRequest{}, errMessageStartIneligible
	}
	base, _, _, err := d.messageStartBase(ctx, application)
	if err != nil {
		return applicationMessageStartRequest{}, err
	}
	r, err := d.messageStartProfile(ctx, base.Descriptor)
	if err != nil {
		return applicationMessageStartRequest{}, err
	}
	if r.Session == "" || r.Context == "" || r.ProfileFingerprint == "" || r.Validate == nil {
		return applicationMessageStartRequest{}, errMessageStartIneligible
	}
	return withMessageStartBase(r, base), nil
}
