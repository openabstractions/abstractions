package setup

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Owner, 2026-12-05 (question 73): native-archive folders get no Remove and
// their files stay. A removal mark an earlier release saved settles without
// deleting anything: intact files are installed, changed files stay
// installed, a folder the removal moved aside stays where it is and the
// package is Failed for Try again, and an uncertain one stays uncertain.
func TestSettleRemovalDropsASavedMarkAndKeepsFiles(t *testing.T) {
	ctx := context.Background()
	r, _, root := installedFixture(t)
	const component = "lemonade-engine"
	effect := func() Effect {
		t.Helper()
		state, err := r.Journal.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return state.Effects[component]
	}
	setEffect := func(e Effect) {
		t.Helper()
		state, err := r.Journal.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		state.Effects[component] = e
		raw, _ := json.Marshal(state)
		if err := os.WriteFile(r.Journal.Path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	settle := func(want Phase) {
		t.Helper()
		if _, err := r.SettleRemoval(ctx, component); err != nil {
			t.Fatal(err)
		}
		if e := effect(); e.Removing || e.Phase != want {
			t.Fatalf("settled effect %+v, want %s", e, want)
		}
	}
	var member string
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && member == "" {
			member = path
		}
		return err
	}); err != nil || member == "" {
		t.Fatalf("no installed file: %v", err)
	}

	setEffect(Effect{Phase: Installed, Removing: true, Revision: 2})
	settle(Installed)
	if _, err := os.Stat(member); err != nil {
		t.Fatal("settling deleted the installation")
	}
	again := effect()
	settle(Installed)
	if effect().Revision != again.Revision {
		t.Fatal("settling a settled component changed it")
	}
	setEffect(Effect{Phase: Uncertain, Removing: true, Revision: 8, ResourceIndex: 1})
	settle(Installed)

	personal := filepath.Join(root, "personal.txt")
	if err := os.WriteFile(personal, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(member, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	setEffect(Effect{Phase: Installed, Removing: true, Revision: 10})
	settle(Installed)
	setEffect(Effect{Phase: Uncertain, Removing: true, Revision: 12})
	settle(Uncertain)

	aside := filepath.Join(filepath.Dir(root), "."+filepath.Base(root)+".removing")
	if err := os.Rename(root, aside); err != nil {
		t.Fatal(err)
	}
	setEffect(Effect{Phase: Installed, Removing: true, Revision: 14})
	settle(Failed)
	if raw, err := os.ReadFile(filepath.Join(aside, "personal.txt")); err != nil || string(raw) != "kept" {
		t.Fatalf("the moved folder did not stay: %q, %v", raw, err)
	}
}
