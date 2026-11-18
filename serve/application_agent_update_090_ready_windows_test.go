//go:build windows

package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

// writeClaudeSetup090 writes the record 0.9.0's "connect claude" left for
// the helper at program: the 0.9.0 field set, no companion declaration.
func writeClaudeSetup090(t *testing.T, config, program string) {
	t.Helper()
	state := filepath.Join(config, "claude-connections")
	if _, err := os.Stat(state); os.IsNotExist(err) {
		if err := privatedir.Make(state); err != nil {
			t.Fatal(err)
		}
	}
	record := map[string]any{
		"project": "fileid1|1c12816b12814b2a-0000000000000001|" + config,
		"self":    "fileid1|1c12816b12814b2a-0000000000000002|" + program,
		"cli":     "fileid1|1c12816b12814b2a-0000000000000003|" + filepath.Join(config, "claude.exe"),
		"state":   "fileid1|1c12816b12814b2a-0000000000000004|" + state,
		"name":    "OpenAbstractions",
		"active":  true,
		"entry":   map[string]any{"type": "stdio", "command": program, "args": []string{}, "env": map[string]string{}},
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "claude-setup-"+filepath.Base(program)+".json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// A person updating from 0.9.0 has a Claude helper enrolled with no
// companions. The helper update batch reaches Ready with or without the
// setup record 0.9.0's "connect claude" wrote, and the record stays as it was.
func TestNinetyZeroClaudeHelperUpdateReachesReady(t *testing.T) {
	for _, record := range []bool{false, true} {
		t.Run(map[bool]string{false: "no record", true: "0.9.0 record"}[record], func(t *testing.T) {
			config := t.TempDir()
			run, request := agentUpdateFixtureWithImage(t, nil)
			files := map[string][]byte{}
			if record {
				for _, m := range request.Members {
					writeClaudeSetup090(t, config, m.StagedProgram[:len(m.StagedProgram)-len(".staged")])
				}
				files = readTree(t, config)
			}
			forgetKeepFacts(t, run, request)
			prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
			if prepared.Question != "" {
				answer(t, run.f, prepared.Question, "update")
			}
			if prepared.Outcome != applications.OutcomeApplied || prepared.Intent == "" {
				t.Fatal("prepare", prepared)
			}
			publishAgentUpdateFixture(t, request)
			if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent); got.Reason != "updated" {
				t.Fatal("commit", got)
			}
			done := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent)
			if done.Phase == nil || *done.Phase != applications.AgentUpdatePhaseReady {
				t.Fatalf("ready: %+v", done)
			}
			if got := readTree(t, config); !reflect.DeepEqual(got, files) {
				t.Fatal("the 0.9.0 setup records changed")
			}
		})
	}
}

func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		out[path] = raw
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
