package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

func TestPanelConfigurationFailureExplainsStageWithoutVendorData(t *testing.T) {
	for _, reason := range []struct {
		cause error
		want  string
	}{
		{context.DeadlineExceeded, "timed out"},
		{context.Canceled, "was canceled"},
		{fmt.Errorf("private/profile API_KEY=do-not-expose"), "could not be completed"},
	} {
		err := &panelConfigurationError{stage: "command_exit", cause: reason.cause, exitCode: 1, pluginOperation: "validate", pluginReason: "exit"}
		text := err.Error()
		for _, want := range []string{reason.want, "command_exit", "exit: 1", "validate", "reason: exit"} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q: %s", want, text)
			}
		}
		if strings.Contains(text, "private") || strings.Contains(text, "API_KEY") {
			t.Fatal("vendor data exposed", text)
		}
	}
}

func TestPanelPluginDiagnosticRefusesUntrustedOrAmbiguousValues(t *testing.T) {
	for _, tc := range []struct{ raw, operation, reason string }{
		{"vendor output contains a secret\nOA_CLAUDE_PLUGIN_ERROR validate exit\nmore private output", "validate", "exit"},
		{"OA_CLAUDE_PLUGIN_ERROR update deadline", "update", "deadline"},
		{"OA_CLAUDE_PLUGIN_ERROR private/profile exit", "", ""},
		{"OA_CLAUDE_PLUGIN_ERROR validate API_KEY=secret", "", ""},
		{"OA_CLAUDE_PLUGIN_ERROR validate exit secret", "", ""},
		{"OA_CLAUDE_PLUGIN_ERROR validate exit\nOA_CLAUDE_PLUGIN_ERROR update deadline", "", ""},
	} {
		operation, reason := panelPluginDiagnostic([]byte(tc.raw))
		if operation != tc.operation || reason != tc.reason {
			t.Fatalf("got %q/%q, want %q/%q", operation, reason, tc.operation, tc.reason)
		}
	}
}

func TestPanelConfigurationEnvironmentChild(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-1] != "oa-env-child" {
		return
	}
	value, _ := json.Marshal(map[string]string{"codex": os.Getenv("CODEX_HOME"), "claude": os.Getenv("CLAUDE_CONFIG_DIR")})
	fmt.Print(string(value))
	os.Exit(0)
}

func TestPanelConfigurationRunnerPreservesOnlySelectedVendorHome(t *testing.T) {
	codex, claude := t.TempDir(), t.TempDir()
	t.Setenv("CODEX_HOME", codex)
	t.Setenv("CLAUDE_CONFIG_DIR", claude)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, isCodex := range []bool{true, false} {
		args := []string{"-test.run=^TestPanelConfigurationEnvironmentChild$", "--", "oa-env-child"}
		raw, err := runPanelConfigurationCommand(t.Context(), program, args, isCodex)
		if runtime.GOOS != "windows" {
			if !errors.Is(err, supervision.ErrUnsupported) {
				t.Fatalf("unsupported command runner returned %v", err)
			}
			// Verify projection through the same child without Windows process supervision.
			cmd := exec.CommandContext(t.Context(), program, args...)
			cmd.Env, err = panelConfigurationEnvironment(t.TempDir(), isCodex)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = cmd.Output()
		}
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err, string(raw))
		}
		if isCodex && (got["codex"] != codex || got["claude"] != "") {
			t.Fatal(got)
		}
		if !isCodex && (got["claude"] != claude || got["codex"] != "") {
			t.Fatal(got)
		}
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "relative-config")
	if _, err := panelConfigurationEnvironment(t.TempDir(), false); err == nil {
		t.Fatal("relative Claude configuration directory admitted")
	}
}
