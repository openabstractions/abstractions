package agentconn

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

// Every launcher on the owned-start channel answers a finished turn only
// when its process exited with code 0 and Claude's own result reported
// success. A spending limit, an error result, a missing result and a
// nonzero exit all answer failed, so the runtime offers the page again.
// The launchers are the in-place resume (resumed) and the copy (copy).
func TestEveryLauncherAnswersReadyOnlyAfterItsTurnSucceeded(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("owned process fixture is Windows-only")
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launchers := []struct {
		delivery string
		running  bool
	}{{agentDeliveryResumed, false}, {agentDeliveryCopy, true}}
	for _, launcher := range launchers {
		for _, outcome := range []string{"success", "spending_limit", "error", "no_result", "exit"} {
			t.Run(launcher.delivery+"/"+outcome, func(t *testing.T) {
				cwd := t.TempDir()
				key, err := identity.FileKey(cwd)
				if err != nil {
					t.Fatal(err)
				}
				launch := &msg.ChatLaunch{Session: "11111111-1111-4111-8111-111111111111", Origin: msg.ChatOriginDesktop, Cwd: cwd, Mode: msg.ChatModeAcceptEdits}
				chat := "chat-" + strings.Repeat("a", 48)
				cold := &startprofile.Resume{Context: chat, Host: key, Revision: strings.Repeat("b", 64), Binding: string(msg.EncodeChatBinding(&msg.ChatBinding{ChatID: launch.Session, Launch: launch}))}
				configuration := t.TempDir()
				original := filepath.Join(configuration, "projects", claudeProjectName(cwd), launch.Session+".jsonl")
				if err := os.MkdirAll(filepath.Dir(original), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(original, []byte("{}\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				state := t.TempDir()
				p := startprofile.Profile{Name: "claude-v1", Context: "recipe-inbox", Folder: state, StateDir: state, CLIFileID: "fixture", Model: "fixture", TimeoutMS: 10000, OutputBytes: 4096, MemoryBytes: fixtureAgentMemory, BudgetCents: 100}
				helper := filepath.Join(t.TempDir(), "oa-claude-integration.exe")
				environment := append(os.Environ(), "OA_COLD_CLAUDE_FIXTURE=1", "OA_COLD_CLAUDE_MARKER="+filepath.Join(t.TempDir(), "argv.json"), "OA_COLD_CLAUDE_OUTCOME="+outcome)
				prior := claudeRunning
				claudeRunning = func(context.Context) (bool, error) { return launcher.running, nil }
				t.Cleanup(func() { claudeRunning = prior })
				custody := fixtureAgentCustody(t, p, program)
				custody.target, custody.cold = chat, cold
				var held []setupIdentityRef
				r, err := resolveSelectedColdClaudeStart(t.Context(), p, helper, configuration, &fixtureAgentStartCLI{program: program}, environment, custody, "2.1.317", func(context.Context) error { return nil }, func() error { return nil }, &held)
				if err != nil {
					t.Fatal(err)
				}
				r.capture = func(context.Context, agentStartExitMetadata) (string, error) { return "retained", nil }
				result := runAgentStart(t.Context(), p.Name, p.Context, func(context.Context, string, string) (*agentStartRecipe, error) { return r, nil })
				if result.Delivery != launcher.delivery {
					t.Fatalf("delivery %q, want %q", result.Delivery, launcher.delivery)
				}
				if ready := result.Outcome == "exited"; ready != (outcome == "success") {
					t.Fatalf("a turn that ended %s answered %+v", outcome, result)
				}
			})
		}
	}
}
