package setup

// Copy this fixture to monitor/internal/setup in an isolated source tree
// at 405b956601036bb223f92450db83ef1067fa7898. The caller supplies its own
// empty temporary output directory and retains it through the current
// receiver. The fixture uses the old journal owner and never calls Remove.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const test73Preview2Source = "405b956601036bb223f92450db83ef1067fa7898"

type test73Preview2Marker struct {
	SHA256        string
	ComponentRoot string
}

func TestCapturePreview2EngineRemovalMarkers(t *testing.T) {
	output := os.Getenv("OA_TEST73_PREVIEW2_MARKER_OUTPUT_DIR")
	if output == "" {
		t.Skip("the isolated .2 fixture needs an empty temporary output directory")
	}
	if !filepath.IsAbs(output) {
		t.Fatal("the fixture output must be absolute")
	}
	info, err := os.Lstat(output)
	if err != nil || !info.IsDir() {
		t.Fatalf("the fixture output is unavailable: %v", err)
	}
	names, err := os.ReadDir(output)
	if err != nil || len(names) != 0 {
		t.Fatalf("the fixture output must start empty: %v", err)
	}
	for name, expected := range map[string]string{
		"pytorch_bridge.go":  "8cbb9eb0bb5a5258da9ae2a38da791e7ec3880aacf5d0cca641e4a33792af743",
		"journal.go":         "dc212f8c7dc2e67e76d936a2c311d812cb222952adac76da1243ce8c1017ca5e",
		"thenoise_bridge.go": "fdd986e1a7ebcbaa7af71424ef347562abce7ba3c526f1425ed2beb5520ac88b",
	} {
		raw, err := os.ReadFile(name)
		digest := sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))
		if err != nil || hex.EncodeToString(digest[:]) != expected {
			t.Fatalf("the checked-out .2 journal source differs: %s (%v)", name, err)
		}
	}
	receipt := struct {
		Source  string
		Markers map[string]test73Preview2Marker
	}{Source: test73Preview2Source, Markers: map[string]test73Preview2Marker{}}
	for _, phase := range []Phase{Staged, Checked} {
		for _, files := range []string{"present", "missing"} {
			name := string(phase) + "-" + files
			receipt.Markers[name] = capturePreview2PyTorchRemovalMarker(t, filepath.Join(output, name), phase, files == "present")
		}
	}
	for _, files := range []string{"present", "missing"} {
		name := "thenoise-" + files
		receipt.Markers[name] = capturePreview2TheNoiseRemovalMarker(t, filepath.Join(output, name), files == "present")
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(output, "receipt.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func capturePreview2PyTorchRemovalMarker(t *testing.T, dir string, phase Phase, filesPresent bool) test73Preview2Marker {
	t.Helper()
	ctx := t.Context()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := UseRuntimeState(dir); err != nil {
		t.Fatal(err)
	}
	defer UseUserState()
	const componentID = "pytorch-engine"
	j := Journal{Path: filepath.Join(dir, "plan.json")}
	plan, err := j.Catalog().Plan([]AppID{PyTorch})
	if err != nil {
		t.Fatal(err)
	}
	state, err := j.SavePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	state, err = j.Update(ctx, plan.ID, componentID, state.Effects[componentID], Effect{Phase: Staged})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := j.ComponentArtifact(state, componentID)
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := installPath(artifact)
	if err != nil {
		t.Fatal(err)
	}
	// The .2 component sits beside its inputs. This test creates only its
	// empty root and inert files under the isolated Setup home.
	root := filepath.Join(filepath.Dir(inputs), "c")
	relative, err := filepath.Rel(dir, root)
	if err != nil || !filepath.IsLocal(relative) {
		t.Fatalf("the old component root left its isolated fixture: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
		t.Fatal(err)
	}
	state, allocated, err := j.allocateStagedRoot(ctx, pyTorchComponent, state, root)
	if err != nil || !allocated {
		t.Fatalf("allocate the disposable engine root: %t, %v", allocated, err)
	}
	if filesPresent {
		engine := filepath.Join(root, "engine")
		if err := os.Mkdir(engine, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(engine, "person.txt"), []byte("disposable engine file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "sandbox.json"), []byte("inert sandbox marker"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if phase == Checked {
		state, err = j.Update(ctx, plan.ID, componentID, state.Effects[componentID], Effect{Phase: Checked})
		if err != nil {
			t.Fatal(err)
		}
	}
	before := state.Effects[componentID]
	state, err = j.recordPyTorchRemoval(ctx, state, false)
	after := state.Effects[componentID]
	if err != nil || !after.Removing || after.Phase != phase || after.Revision != before.Revision+1 ||
		after.ComponentRootKey == "" || after.ComponentRootKey != before.ComponentRootKey {
		t.Fatalf("the old journal did not save its interrupted marker: %+v, %v", after, err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	return test73Preview2Marker{SHA256: hex.EncodeToString(digest[:]), ComponentRoot: relative}
}

func capturePreview2TheNoiseRemovalMarker(t *testing.T, dir string, filesPresent bool) test73Preview2Marker {
	t.Helper()
	ctx := t.Context()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := UseRuntimeState(dir); err != nil {
		t.Fatal(err)
	}
	defer UseUserState()
	const componentID = "thenoise-engine"
	j := Journal{Path: filepath.Join(dir, "plan.json")}
	plan, err := j.Catalog().Plan([]AppID{TheNoise})
	if err != nil {
		t.Fatal(err)
	}
	state, err := j.SavePlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []Phase{Staged, Checked, Installed} {
		state, err = j.Update(ctx, plan.ID, componentID, state.Effects[componentID], Effect{Phase: phase})
		if err != nil {
			t.Fatal(err)
		}
	}
	artifact, err := j.ComponentArtifact(state, componentID)
	if err != nil {
		t.Fatal(err)
	}
	root, err := installPath(artifact)
	if err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(dir, root)
	if err != nil || !filepath.IsLocal(relative) {
		t.Fatalf("the old TheNoise root left its isolated fixture: %v", err)
	}
	if filesPresent {
		engine := filepath.Join(root, "e")
		if err := os.MkdirAll(engine, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(engine, "person.txt"), []byte("disposable TheNoise file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before := state.Effects[componentID]
	if err := j.recordTheNoiseRemoval(ctx, state, false); err != nil {
		t.Fatal(err)
	}
	marked, err := j.Load(ctx)
	after := marked.Effects[componentID]
	if err != nil || !after.Removing || after.Phase != Installed || after.Revision != before.Revision+1 ||
		after.Reason != before.Reason {
		t.Fatalf("TheNoise's old journal did not save its interrupted marker: %+v, %v", after, err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	return test73Preview2Marker{SHA256: hex.EncodeToString(digest[:]), ComponentRoot: relative}
}
