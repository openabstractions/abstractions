package plug

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
)

// metaHost reads the chat from the call's _meta keys example/chat and
// example/title.
type metaHost struct{ turnHost }

func (*metaHost) ChatOf(_ context.Context, meta []byte) (messages.ChatBinding, error) {
	var m struct {
		Chat  string `json:"example/chat"`
		Title string `json:"example/title"`
	}
	if json.Unmarshal(meta, &m) != nil || m.Chat == "" {
		return messages.ChatBinding{}, ErrNotFound
	}
	return messages.ChatBinding{ChatID: m.Chat, ChatTitle: m.Title}, nil
}

// TestPlugChatFixture is a plug's chat process for serve's tests: with
// OA_PLUG_CHAT_FIXTURE set it serves one chat of a fixture Host on standard
// input and output against the runtime the configuration names.
func TestPlugChatFixture(t *testing.T) {
	raw := os.Getenv("OA_PLUG_CHAT_FIXTURE")
	if raw == "" {
		return
	}
	var cfg struct {
		Endpoint, State, Application string
		Server                       listen.ServerExpectation
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.Endpoint == "" || cfg.State == "" || cfg.Application == "" {
		t.Fatal("fixture configuration")
	}
	if err := serveChatOn(t.Context(), &metaHost{}, cfg.Application, facade.NewVerified(cfg.Endpoint, cfg.Server), cfg.State); err != nil && t.Context().Err() == nil {
		t.Fatal(err)
	}
}
