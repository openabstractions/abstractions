// Package plugtest checks a plug.Host against the contract its doc comments
// state. A plug's author calls Check from a test over a fixture of their
// agent program:
//
//	func TestHost(t *testing.T) {
//		plugtest.Check(t, myagent.Host{Home: t.TempDir()}, plugtest.Fixture{...})
//	}
//
// RunContract runs the built plug against an isolated runtime. Where the
// plug's Panel manifest declares an agent_host signer, run it in a build
// with the tag oa_identitytest, in which the plug counts its stand-in agent
// programs as that signer's:
//
//	go test -tags oa_identitytest ./...
package plugtest

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/manifest"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

// Fixture is the state of the agent program the Host under test sees.
type Fixture struct {
	// Installed is true when the fixture holds an installed program, so
	// Program must find it; false means Program must return ErrNotFound.
	Installed bool
	// ChatMeta is an MCP "_meta" object, as JSON, that names a chat of the
	// fixture. ChatOf must return that chat with ChatID set. Use {} when
	// your program names the chat only in the plug's environment.
	ChatMeta []byte
	// NoChat is your Host as your program starts the plug when no chat is
	// named: no chat in the plug's environment. ChatOf on it with an empty
	// _meta must return ErrNotFound. Nil means the Host under test, for a
	// Host that reads the chat only from _meta.
	NoChat plug.Host
	// Turns are turns the fixture can run. TurnCommand must return a
	// command or ErrUnsupported for each.
	Turns []plug.Turn
	// Connects is true when UpdateConnection and RemoveConnection may change
	// the fixture's settings during the check.
	Connects bool
}

// Check runs every Host method against f, once alone and once from several
// goroutines at once, each under the test's context.
func Check(t *testing.T, h plug.Host, f Fixture) {
	t.Helper()
	ctx := t.Context()
	t.Run("Program", func(t *testing.T) { checkProgram(t, ctx, h, f) })
	t.Run("Running", func(t *testing.T) {
		_, err := h.Running(ctx)
		allowed(t, "Running", err, plug.ErrUnavailable)
	})
	t.Run("ChatOf", func(t *testing.T) { checkChatOf(t, ctx, h, f) })
	t.Run("TurnCommand", func(t *testing.T) { checkTurns(t, ctx, h, f) })
	t.Run("Connection", func(t *testing.T) { checkConnection(t, ctx, h, f) })
	t.Run("Concurrent", func(t *testing.T) {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				_, _ = h.Program(ctx)
				_, _ = h.Running(ctx)
				_, _ = h.ChatOf(ctx, f.ChatMeta)
				_, _ = h.Connection(ctx)
			})
		}
		wg.Wait()
	})
	t.Run("Deadline", func(t *testing.T) {
		ended, cancel := context.WithCancel(ctx)
		cancel()
		_, _ = h.Program(ended)
		_, _ = h.Running(ended)
		_, _ = h.ChatOf(ended, f.ChatMeta)
		_, _ = h.Connection(ended)
	})
}

func allowed(t *testing.T, method string, err error, words ...error) {
	t.Helper()
	if err == nil {
		return
	}
	for _, w := range words {
		if errors.Is(err, w) {
			return
		}
	}
	t.Errorf("%s returned %v; its contract allows nil or %v", method, err, words)
}

func checkProgram(t *testing.T, ctx context.Context, h plug.Host, f Fixture) {
	p, err := h.Program(ctx)
	if !f.Installed {
		if !errors.Is(err, plug.ErrNotFound) {
			t.Errorf("Program on a fixture without the program = %+v, %v; want ErrNotFound", p, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("Program = %v; the fixture holds an installed program", err)
	}
	if !filepath.IsAbs(p.Path) || !filepath.IsAbs(p.Install) {
		t.Errorf("Program = %+v; Path and Install must be absolute", p)
	}
	if p.Version != "" && !manifest.ValidHostVersion(p.Version) {
		t.Errorf("Program version %q is not dotted decimal numbers with an optional -suffix; the plug cannot compare it with its tested range and refuses every wake that limits the program's tools", p.Version)
	}
}

func checkChatOf(t *testing.T, ctx context.Context, h plug.Host, f Fixture) {
	none := f.NoChat
	if none == nil {
		none = h
	}
	if _, err := none.ChatOf(ctx, []byte(`{}`)); !errors.Is(err, plug.ErrNotFound) {
		t.Errorf("ChatOf on an empty _meta with no chat named = %v; want ErrNotFound", err)
	}
	if f.ChatMeta == nil {
		return
	}
	chat, err := h.ChatOf(ctx, f.ChatMeta)
	if err != nil || chat.ChatID == "" {
		t.Errorf("ChatOf(%s) = %+v, %v; want the fixture's chat", f.ChatMeta, chat, err)
		return
	}
	if l := chat.Launch; l != nil && (l.Session != chat.ChatID || !filepath.IsAbs(l.Cwd)) {
		t.Errorf("ChatOf(%s) launch = %+v; want Session equal to ChatID and an absolute Cwd", f.ChatMeta, l)
	}
}

func checkTurns(t *testing.T, ctx context.Context, h plug.Host, f Fixture) {
	for _, turn := range f.Turns {
		c, err := h.TurnCommand(ctx, turn)
		if errors.Is(err, plug.ErrUnsupported) {
			continue
		}
		allowed(t, "TurnCommand", err, plug.ErrNotFound, plug.ErrUnavailable)
		if err == nil && c.Program == "" {
			t.Errorf("TurnCommand(%+v) returned a command without a program", turn)
		}
		if turn.Resume != nil {
			checkMissingFolder(t, ctx, h, turn)
		}
	}
}

// checkMissingFolder runs turn with its chat's folder set to one that does
// not exist. The command must not run there.
func checkMissingFolder(t *testing.T, ctx context.Context, h plug.Host, turn plug.Turn) {
	missing := filepath.Join(t.TempDir(), "missing")
	resume := *turn.Resume
	launch := messages.ChatLaunch{Session: resume.Chat.ChatID, Origin: messages.ChatOriginCli, Mode: messages.ChatModeDefault}
	if resume.Chat.Launch != nil {
		launch = *resume.Chat.Launch
	}
	launch.Cwd = missing
	resume.Chat.Launch = &launch
	turn.Resume = &resume
	c, err := h.TurnCommand(ctx, turn)
	if err == nil && c.Dir == missing {
		t.Errorf("TurnCommand(%+v) runs in a folder that does not exist", turn)
	}
}

func checkConnection(t *testing.T, ctx context.Context, h plug.Host, f Fixture) {
	state := func(want string) plug.Connection {
		t.Helper()
		c, err := h.Connection(ctx)
		allowed(t, "Connection", err, plug.ErrUnavailable)
		if err == nil && !c.Connected && c.Detail == "" {
			t.Errorf("Connection %s: not connected and no Detail for the person", want)
		}
		return c
	}
	state("before")
	if !f.Connects {
		return
	}
	if err := h.UpdateConnection(ctx); err != nil {
		t.Fatalf("UpdateConnection = %v", err)
	}
	if c := state("after UpdateConnection"); !c.Connected {
		t.Errorf("Connection after UpdateConnection = %+v; want connected", c)
	}
	if err := h.UpdateConnection(ctx); err != nil {
		t.Errorf("a second UpdateConnection = %v; repairing a connected program succeeds", err)
	}
	if err := h.RemoveConnection(ctx); err != nil {
		t.Fatalf("RemoveConnection = %v", err)
	}
	if c := state("after RemoveConnection"); c.Connected {
		t.Errorf("Connection after RemoveConnection = %+v; want not connected", c)
	}
}
