//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
)

func TestOpenCodeRefusesPhysicalBoxSettingsUnreadableAtFinalCommit(t *testing.T) {
	state := t.TempDir()
	path := appBoxPath(state)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"apps":{"opencode":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	choice, err := appBoxSelection(t.Context(), state, openCodeBoxApplication)
	if err != nil || !choice.boxed {
		t.Fatalf("initial choice unavailable: %+v %v", choice, err)
	}
	saved := path + ".fixture"
	if err := os.Rename(path, saved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	effects := 0
	effect := func() error { effects++; return nil }
	err = withCurrentBoxChoice(t.Context(), state, openCodeBoxApplication, choice, effect)
	if !errors.Is(err, errBoxSettingsUnreadable) || err.Error() != "waiting for your sandbox settings to be readable" || effects != 0 {
		t.Fatalf("unreadable final choice crossed the effect gate: effects %d, error %v", effects, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(saved, path); err != nil {
		t.Fatal(err)
	}
	if err := withCurrentBoxChoice(t.Context(), state, openCodeBoxApplication, choice, effect); err != nil || effects != 1 {
		t.Fatalf("restored choice did not admit the next launch: effects %d, error %v", effects, err)
	}
}

// TestAnotherProgramCannotSetABoxState runs a program of the same account
// that is none of the runtime's operator programs, an app or an agent's
// helper, against the real runtime. Setting another app's box state, and
// reading it, are refused, and the adopter's declaration stays in force.
// The boxed caller's refusal is TestBoxedCallerIsRefusedEveryOperatorVerb.
func TestAnotherProgramCannotSetABoxState(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	startGroupRuntime(t, options)
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	binding, err := boxStateBinding(t, ctx, options.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{applicationsOperatorContract: binding})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	program := copyTestBinaryTo(t, filepath.Join(dir, "bin"), "another-app")
	out := filepath.Join(dir, "operators.json")
	cmd := exec.CommandContext(ctx, program)
	cmd.Env = append(os.Environ(), boxOperatorMode+"=operators", boxOperatorEndpoints+"="+string(raw), boxOperatorOut+"="+out)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("another program: %v\n%s", err, output)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var seen map[string]string
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatalf("probe result %q: %v", data, err)
	}
	for _, row := range []string{"applications operator@1 SetBox", "applications operator@1 ReadBox"} {
		if seen[row] != "forbidden" {
			t.Errorf("%s from another program = %q, want forbidden", row, seen[row])
		}
	}
	if choice, err := appBoxSelection(ctx, options.stateDir, "opencode"); err != nil || choice.source != applications.BoxSourceNone {
		t.Fatalf("after the refused SetBox, appBoxSelection(opencode) = %+v, %v", choice, err)
	}
}

func boxStateBinding(t *testing.T, ctx context.Context, endpoint string) (string, error) {
	t.Helper()
	binding, err := client.NewVerified(endpoint, runtimeExpectation(t)).ResolveService(ctx, "abstraction.facade/applications@3", local)
	if err != nil {
		return "", err
	}
	return binding.Reference().Endpoint, nil
}
