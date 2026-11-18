package plug

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type startTurnHost struct {
	turnHost
	calls int
	run   func(turn Turn) (Command, error)
}

func (h *startTurnHost) TurnCommand(_ context.Context, t Turn) (Command, error) {
	h.calls++
	if h.run == nil {
		return Command{}, ErrUnsupported
	}
	return h.run(t)
}

func TestStandInTurn(t *testing.T) {
	marker := os.Getenv("OA_STANDIN_MARKER")
	if marker == "" {
		return
	}
	// The waiting test reads the marker as soon as it has its name.
	if err := os.WriteFile(marker+".new", []byte("ran\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(marker+".new", marker); err != nil {
		t.Fatal(err)
	}
}

func TestStartTurnOpenChat(t *testing.T) {
	ctx := t.Context()
	t.Run("unsupported host does not claim open turns", func(t *testing.T) {
		if (hostChat{host: &startTurnHost{}}).StartsOpenTurns() {
			t.Fatal("a host without StartsOpenTurns claims open turns")
		}
	})
	t.Run("unsupported host changes nothing", func(t *testing.T) {
		h := &startTurnHost{}
		if started, err := (hostChat{host: h}).StartTurn(ctx, "inbox", "pointer", "chat-1", nil); err != nil || started {
			t.Fatalf("StartTurn on an unsupported host = %v, %v", started, err)
		}
		if h.calls != 1 {
			t.Fatalf("TurnCommand calls = %d, want 1", h.calls)
		}
	})
	t.Run("codex host gets one turn", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "marker")
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		h := &startTurnHost{run: func(turn Turn) (Command, error) {
			if turn.Inbox != "inbox" || turn.Pointer != "pointer" || turn.HostChat != "chat-1" || turn.Resume != nil {
				t.Fatalf("turn = %+v", turn)
			}
			return Command{
				Program: exe,
				Args:    []string{"-test.run=^TestStandInTurn$"},
				Env:     []string{"OA_STANDIN_MARKER=" + marker},
			}, nil
		}}
		if started, err := (hostChat{host: h}).StartTurn(ctx, "inbox", "pointer", "chat-1", nil); err != nil || !started {
			t.Fatalf("StartTurn on a Codex host = %v, %v", started, err)
		}
		if h.calls != 1 {
			t.Fatalf("TurnCommand calls = %d, want 1", h.calls)
		}
		// Keep the original child startup ceiling within the parent test budget.
		const startupLimit = 10 * time.Second
		deadline := time.Now().Add(startupLimit)
		if end, ok := t.Deadline(); ok && end.Before(deadline) {
			deadline = end
		}
		for {
			if raw, err := os.ReadFile(marker); err == nil {
				if string(raw) != "ran\n" {
					t.Fatalf("marker = %q", raw)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the stand-in turn did not run")
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	t.Run("refused start returns the error", func(t *testing.T) {
		h := &startTurnHost{run: func(Turn) (Command, error) {
			return Command{}, errors.New("refused")
		}}
		if started, err := (hostChat{host: h}).StartTurn(ctx, "inbox", "pointer", "chat-1", nil); err == nil || started {
			t.Fatalf("StartTurn with a refused start = %v, %v", started, err)
		}
	})
}
