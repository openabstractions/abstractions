package agentconn

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

func TestAgentStartCaptureSubmissionAndFailureRemainIncomplete(t *testing.T) {
	for _, failed := range []bool{false, true} {
		resolver := fixtureStartRecipe(func(context.Context, string, io.Writer, uint64) error { return nil })
		result := runAgentStart(context.Background(), "fixture", "queue-1", func(ctx context.Context, p, c string) (*agentStartRecipe, error) {
			r, e := resolver(ctx, p, c)
			r.capture = func(context.Context, agentStartExitMetadata) (string, error) {
				if failed {
					return "", errors.New("sink down")
				}
				return "submitted_unconfirmed", nil
			}
			return r, e
		})
		want := "submitted_unconfirmed"
		if failed {
			want = "incomplete"
		}
		if result.Capture != want {
			t.Fatal(result)
		}
	}
}

func TestAgentStartDirectInvocationHasNoRuntimeAdmission(t *testing.T) {
	folder := t.TempDir()
	p := startprofile.Profile{Name: "claude-v1", Context: "registered-inbox", Folder: folder, StateDir: filepath.Join(folder, "state"), CLIFileID: "registered-saved-image", Model: "registered-model", TimeoutMS: 1000, OutputBytes: 4096, MemoryBytes: fixtureAgentMemory, BudgetCents: 100}
	// Even the complete canonical operator recipe carries no invocation permit.
	resolve := registeredAgentStartResolver(p.Arguments())
	if r, err := resolve(context.Background(), p.Name, p.Context); r != nil || err == nil || err.Error() != "runtime_start_admission_unavailable" {
		t.Fatal(r, err)
	}
	if runtime.GOOS != "windows" {
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(folder, "oa-claude-integration.exe")
	if err := os.WriteFile(helper, raw, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(helper, p.Arguments()...)
	cmd.Env = append(os.Environ(), "OA_RECEIVER_START_DIRECT_FIXTURE=1")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 || len(output) != 0 {
		t.Fatal("direct unadmitted helper invocation", string(output), err)
	}
}
