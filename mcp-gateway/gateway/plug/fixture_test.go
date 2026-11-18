package plug

import (
	"context"

	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"os"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
)

// metaHost reads the chat from the call's _meta keys example/chat and
// example/title.
type metaHost struct{ turnHost }

// ChatLifecycle: the fixture's host calls oa_chat_start as a host piece does.
func (*metaHost) ChatLifecycle() bool { return true }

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
	// The protocol owns standard output: the fixture leaves with its own
	// exit code before the test framework writes its result there.
	defer protocolFixtureExit(t)
	var cfg struct {
		Endpoint, State, Application string
		Server                       listen.ServerExpectation
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.Endpoint == "" || cfg.State == "" || cfg.Application == "" {
		fixtureFatal(t, "fixture configuration")
	}
	if err := serveChatOn(t.Context(), hostChat{host: &metaHost{}, limitsHostTools: true}, cfg.Application, facade.NewVerified(cfg.Endpoint, cfg.Server), func(context.Context) (bootstrap.Selection, error) {
		return bootstrap.Selection{Endpoint: cfg.Endpoint, Server: cfg.Server, EndpointFromEnvironment: true}, nil
	}, cfg.State); err != nil && t.Context().Err() == nil {
		fixtureFatal(t, err)
	}
}

// fixtureFatal ends a protocol fixture: its reason goes to standard error,
// which the parent test keeps, and never to standard output.
func fixtureFatal(t *testing.T, v ...any) {
	t.Helper()
	//unchecked: standard error is the fixture's only report
	_, _ = fmt.Fprintln(os.Stderr, v...)
	t.FailNow()
}

func fixtureFatalf(t *testing.T, format string, v ...any) {
	t.Helper()
	fixtureFatal(t, fmt.Sprintf(format, v...))
}

// protocolFixtureExit leaves the fixture process with its outcome, so the
// test framework writes no result line onto the protocol's output.
func protocolFixtureExit(t *testing.T) {
	if t.Failed() {
		os.Exit(1)
	}
	os.Exit(0)
}
