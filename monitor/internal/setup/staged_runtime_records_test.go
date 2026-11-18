package setup

import (
	"bytes"
	"context"
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// stagedRecordFixture is the PyTorch package's journal record as Setup
// wrote it: phase, and the component root's recorded file identity when
// rooted. ready leaves the provider's Ready sandbox manifest in the root.
func stagedRecordFixture(t *testing.T, phase Phase, rooted, ready bool) (Journal, State, Artifact, string, string) {
	t.Helper()
	j, state, a, inputs, root := pyTorchFixture(t)
	e := state.Effects[pyTorchComponent]
	e.Phase = phase
	if rooted {
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		key, err := identity.FileKey(root)
		if err != nil {
			t.Fatal(err)
		}
		e.ComponentRootKey = key
	}
	if ready {
		writePyTorchReady(t, root)
	}
	state.Effects[pyTorchComponent] = e
	writePyTorchState(t, j, state)
	return j, state, a, inputs, root
}

// A 0.9.0 journal's installed PyTorch record is the staged runtime's own:
// its record keeps its name, the install reads as done, an update passes
// Staged and Checked, and a repeated install runs nothing and changes no
// byte of the journal.
func TestStagedRuntimeKeepsThe090InstalledRecord(t *testing.T) {
	ctx := context.Background()
	j, state, a, inputs, _ := stagedRecordFixture(t, Installed, true, true)
	rt, ok := stagedRuntimeOf("pytorch-engine")
	if !ok || rt.component != "pytorch-engine" || rt.identity != "pt" {
		t.Fatalf("the 0.9.0 record is not a staged runtime: %+v %v", rt, ok)
	}
	if !PyTorchEngineInstalled(ctx, j) || !firstInstallChecked("pytorch-engine") {
		t.Fatal("the 0.9.0 installed record does not read installed")
	}
	before, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	old := pyTorchCLI
	pyTorchCLI = func(context.Context, ...string) error { calls++; return nil }
	t.Cleanup(func() { pyTorchCLI = old })
	if _, err := NewRunner(j, nil).installStagedRuntime(ctx, rt, state, a, inputs, false); err == nil || calls != 0 {
		t.Fatalf("an installed record was installed again: %v, %d provider runs", err, calls)
	}
	if after, err := os.ReadFile(j.Path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the 0.9.0 journal changed: %v", err)
	}
}

// A preview stopped halfway through its staged install resumes from its
// record: staged with no root yet, the install allocates the root and runs
// the provider once; staged with a root the provider never made Ready, a
// retry refuses, runs nothing and keeps the folder and the journal.
func TestStagedRuntimeResumesAnInterruptedPreviewRecord(t *testing.T) {
	ctx := context.Background()
	t.Run("before-root", func(t *testing.T) {
		j, state, a, inputs, root := stagedRecordFixture(t, Staged, false, false)
		calls := 0
		old := pyTorchCLI
		pyTorchCLI = func(context.Context, ...string) error { calls++; writePyTorchReady(t, root); return nil }
		t.Cleanup(func() { pyTorchCLI = old })
		got, err := NewRunner(j, nil).installStagedRuntime(ctx, pyTorchRuntime(), state, a, inputs, false)
		if err != nil || calls != 1 || got.Effects[pyTorchComponent].ComponentRootKey == "" {
			t.Fatalf("the interrupted install did not resume: %v, %d provider runs", err, calls)
		}
	})
	t.Run("root-not-ready", func(t *testing.T) {
		j, state, a, inputs, root := stagedRecordFixture(t, Staged, true, false)
		before, err := os.ReadFile(j.Path)
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		old := pyTorchCLI
		pyTorchCLI = func(context.Context, ...string) error { calls++; return nil }
		t.Cleanup(func() { pyTorchCLI = old })
		if _, err := NewRunner(j, nil).installStagedRuntime(ctx, pyTorchRuntime(), state, a, inputs, true); err == nil || calls != 0 {
			t.Fatalf("a half-made root was reused: %v, %d provider runs", err, calls)
		}
		after, err := os.ReadFile(j.Path)
		if _, statErr := os.Stat(root); err != nil || statErr != nil || !bytes.Equal(before, after) {
			t.Fatalf("the interrupted record or its folder changed: %v %v", err, statErr)
		}
	})
}
