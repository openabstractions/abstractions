package main

import (
	"bytes"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

func writeLeftover(t *testing.T, state, app string) string {
	t.Helper()
	dir := filepath.Join(state, "apps", app)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "sandbox.json")
	if err := os.WriteFile(manifest, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return manifest
}

// TestRemoveLeftoverSandboxesReadsEveryAppManifest: each app's manifest goes
// to the kit's Remove once; one a session still runs in is left and named;
// another failure is returned after the rest are removed.
func TestRemoveLeftoverSandboxesReadsEveryAppManifest(t *testing.T) {
	state := t.TempDir()
	a := writeLeftover(t, state, "a")
	b := writeLeftover(t, state, "b")
	c := writeLeftover(t, state, "c")
	var called []string
	remove := func(manifest string, keepProfile bool) (*sandbox.Removal, error) {
		if keepProfile {
			t.Fatal("the profile is kept")
		}
		called = append(called, manifest)
		switch manifest {
		case b:
			return nil, sandbox.ErrInUse
		case c:
			return nil, errors.New("access list changed identity")
		}
		return &sandbox.Removal{Profile: "oa.app.a", Revoked: []string{"x", "y"}, ProfileDeleted: true}, nil
	}
	var out bytes.Buffer
	err := oasetup.RemoveLeftoverSandboxes(state, t.TempDir(), &out, unelevated, remove, noNarrow)
	if err == nil || !strings.Contains(err.Error(), "access list changed identity") {
		t.Fatalf("error %v", err)
	}
	if strings.Join(called, "|") != strings.Join([]string{a, b, c}, "|") {
		t.Fatalf("removed %v", called)
	}
	if !strings.Contains(out.String(), a+": 2 grants revoked, profile oa.app.a deleted") || !strings.Contains(out.String(), b+": a session still runs") {
		t.Fatalf("output %q", out.String())
	}
	out.Reset()
	if err := oasetup.RemoveLeftoverSandboxes(t.TempDir(), t.TempDir(), &out, unelevated, remove, noNarrow); err != nil || !strings.Contains(out.String(), "no sandbox left") {
		t.Fatalf("empty state: %v %q", err, out.String())
	}
}

func unelevated() bool { return false }

// noNarrow is a narrowing that fails as the removal did.
func noNarrow(string) (*sandbox.Removal, []string, error) {
	return nil, nil, errors.New("narrowing refused")
}

// TestRemoveLeftoverSandboxesRefusesAnElevatedToken: under an elevated token
// the command prints one line and reads no manifest, so a forged tree entry
// can never be revoked with an administrator's rights.
func TestRemoveLeftoverSandboxesRefusesAnElevatedToken(t *testing.T) {
	state := t.TempDir()
	writeLeftover(t, state, "forged")
	remove := func(string, bool) (*sandbox.Removal, error) {
		t.Fatal("an elevated run read a manifest")
		return nil, nil
	}
	var out bytes.Buffer
	if err := oasetup.RemoveLeftoverSandboxes(state, t.TempDir(), &out, func() bool { return true }, remove, noNarrow); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "refused with an elevated token") {
		t.Fatalf("output %q", got)
	}
}

// TestRemoveLeftoverSandboxesRestoresACrashedSession: a sandbox a session
// recorded and never committed, as a crash leaves it, is taken back whole.
func TestRemoveLeftoverSandboxesRestoresACrashedSession(t *testing.T) {
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "apps", "leftover")
	project := filepath.Join(state, "project")
	for _, d := range []string{dir, project} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	profile, err := sandbox.ApplicationProfileName("leftover-test", strconv.Itoa(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sandbox.DeleteProfile(profile) })
	setup, err := sandbox.Begin(filepath.Join(dir, "sandbox.json"), profile)
	if err != nil {
		t.Fatal(err)
	}
	sid := setup.SID()
	err = setup.Grant(sandbox.Grant{Path: project, Access: sandbox.Modify})
	setup.Close()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := oasetup.RemoveLeftoverSandboxes(state, t.TempDir(), &out, unelevated, sandbox.Remove, sandbox.SweepManifest); err != nil {
		t.Fatalf("%v: %s", err, out.String())
	}
	if _, err := os.Lstat(filepath.Join(dir, "sandbox.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the manifest is left: %v", err)
	}
	if holders, err := sandbox.Holders(project, sid); err != nil || len(holders) > 0 {
		t.Fatalf("the project still names the container: %v %v", holders, err)
	}
	if sandbox.ProfileExists(sid) {
		t.Fatal("the profile is left")
	}
}

// TestRemoveLeftoverSandboxesReadsBoxManifests: a box's manifest under
// boxes/<app>/<workspace id> goes to the kit's Remove beside the apps'.
func TestRemoveLeftoverSandboxesReadsBoxManifests(t *testing.T) {
	state := t.TempDir()
	app := writeLeftover(t, state, "a")
	dir := filepath.Join(state, "boxes", "opencode", "0123456789abcdef")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	boxed := filepath.Join(dir, "sandbox.json")
	if err := os.WriteFile(boxed, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var called []string
	remove := func(manifest string, keepProfile bool) (*sandbox.Removal, error) {
		called = append(called, manifest)
		return &sandbox.Removal{Profile: "oa.app.x"}, nil
	}
	var out bytes.Buffer
	if err := oasetup.RemoveLeftoverSandboxes(state, t.TempDir(), &out, unelevated, remove, noNarrow); err != nil {
		t.Fatal(err)
	}
	if strings.Join(called, "|") != app+"|"+boxed {
		t.Fatalf("removed %v", called)
	}
}

// TestRemoveAccountSandboxesNeedsAnAdministratorAndReportsFailures: the
// all-account sweep refuses an unelevated token before it reads anything,
// prints each sandbox it narrowed and returns the sweep's failure, which
// names its path.
func TestRemoveAccountSandboxesNeedsAnAdministratorAndReportsFailures(t *testing.T) {
	swept := false
	sweep := func() ([]sandbox.Removal, []string, error) {
		swept = true
		return []sandbox.Removal{{Profile: "oa.app.opencode.0123456789abcdef", Revoked: []string{"a", "b"}}}, []string{`C:\forged.json: not a sandbox manifest`},
			errors.New(`D:\work: access is denied`)
	}
	var out bytes.Buffer
	if err := oasetup.RemoveAccountSandboxes(&out, unelevated, sweep); err == nil || swept {
		t.Fatalf("an unelevated sweep: %v swept=%v", err, swept)
	}
	err := oasetup.RemoveAccountSandboxes(&out, func() bool { return true }, sweep)
	if err == nil || !strings.Contains(err.Error(), `D:\work`) || !strings.Contains(out.String(), "oa.app.opencode.0123456789abcdef: 2 access lists narrowed") ||
		!strings.Contains(out.String(), "skipped: C:\\forged.json") {
		t.Fatalf("the sweep: %v %q", err, out.String())
	}
}

// TestRemoveLeftoverSandboxesNarrowsAStuckManifest: a manifest whose
// snapshots cannot be restored is narrowed instead, and the removal goes on;
// an unreadable one is printed and skipped; only a manifest whose narrowing
// fails too is a failure.
func TestRemoveLeftoverSandboxesNarrowsAStuckManifest(t *testing.T) {
	state := t.TempDir()
	stuck := writeLeftover(t, state, "stuck")
	failing := writeLeftover(t, state, "zfailing")
	remove := func(string, bool) (*sandbox.Removal, error) { return nil, errors.New("snapshot changed identity") }
	unreadable := writeLeftover(t, state, "unreadable")
	narrow := func(manifest string) (*sandbox.Removal, []string, error) {
		switch manifest {
		case failing:
			return nil, nil, errors.New("access is denied")
		case unreadable:
			return nil, []string{"not a sandbox manifest"}, nil
		}
		return &sandbox.Removal{Revoked: []string{"a"}}, nil, nil
	}
	var out bytes.Buffer
	err := oasetup.RemoveLeftoverSandboxes(state, t.TempDir(), &out, unelevated, remove, narrow)
	if err == nil || !strings.Contains(err.Error(), failing) || strings.Contains(err.Error(), stuck) || strings.Contains(err.Error(), unreadable) {
		t.Fatalf("error %v", err)
	}
	if !strings.Contains(out.String(), unreadable+": skipped: not a sandbox manifest") {
		t.Fatalf("output %q", out.String())
	}
	if !strings.Contains(out.String(), stuck+": its recorded access lists could not be restored") {
		t.Fatalf("output %q", out.String())
	}
}

// TestRemoveSandboxRecordsNamesWhatStays: the committed removal's deletion
// of the machine sandbox records refuses an unelevated token before it
// deletes anything, passes each object the kit could not delete to the
// installer actions log, one line each, and fails nothing for it; the
// kit's refusal is returned (ruling 2026-11-26 item 3).
func TestRemoveSandboxRecordsNamesWhatStays(t *testing.T) {
	removed := false
	var noted []string
	note := func(line string) { noted = append(noted, line) }
	left := []string{`C:\ProgramData\abstraction\sandbox\accounts\S-1-5-21-1\manifests.json: in use`, `C:\ProgramData\abstraction\sandbox: it still holds what could not be deleted`}
	remove := func() ([]string, error) { removed = true; return left, nil }
	pruned := false
	prune := func() error { pruned = true; return nil }
	var out bytes.Buffer
	if err := oasetup.RemoveSandboxRecords(&out, unelevated, remove, prune, note); err == nil || removed {
		t.Fatalf("an unelevated removal: %v removed=%v", err, removed)
	}
	if err := oasetup.RemoveSandboxRecords(&out, func() bool { return true }, remove, prune, note); err != nil {
		t.Fatal(err)
	}
	if pruned || strings.Join(noted, "\n") != strings.Join(left, "\n") || strings.Count(out.String(), "not deleted: ") != 2 {
		t.Fatalf("pruned %v, noted %q, printed %q", pruned, noted, out.String())
	}
	refused := errors.New(`sandbox: C:\ProgramData\abstraction is owned by S-1-5-21-1, not SYSTEM or Administrators`)
	if err := oasetup.RemoveSandboxRecords(&out, func() bool { return true }, func() ([]string, error) { return nil, refused }, prune, note); !errors.Is(err, refused) || pruned {
		t.Fatalf("the kit's refusal: %v pruned %v", err, pruned)
	}
	out.Reset()
	if err := oasetup.RemoveSandboxRecords(&out, func() bool { return true }, func() ([]string, error) { return nil, nil }, prune, note); err != nil || !strings.Contains(out.String(), "deleted") || !pruned {
		t.Fatalf("a clean removal: %v %q pruned %v", err, out.String(), pruned)
	}
}

// TestRemoveSandboxRecordsPrunesTheEmptyMachineFolder: a machine install
// creates %ProgramData%\abstraction\sandbox\accounts, so the removal's commit
// prunes upgrade-v1 and stops at the sandbox folder. Once the records are
// deleted the empty machine folder goes too. A machine folder that still
// holds a file stays, and that fails nothing.
func TestRemoveSandboxRecordsPrunesTheEmptyMachineFolder(t *testing.T) {
	for _, keep := range []bool{false, true} {
		machine := filepath.Join(t.TempDir(), "abstraction")
		records := filepath.Join(machine, "sandbox")
		for _, dir := range []string{filepath.Join(records, "accounts"), filepath.Join(machine, "upgrade-v1")} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if keep {
			if err := os.WriteFile(filepath.Join(machine, "config.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// The removal's commit, as end-upgrade runs it, stops at sandbox.
		if err := oasetup.PruneUpgradeScratch(filepath.Join(machine, "upgrade-v1")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(records); err != nil {
			t.Fatalf("the upgrade scratch prune reached the sandbox records: %v", err)
		}
		var noted []string
		var out bytes.Buffer
		remove := func() ([]string, error) { return nil, os.RemoveAll(records) }
		prune := func() error { return oasetup.RemoveEmptyFolders(machine) }
		if err := oasetup.RemoveSandboxRecords(&out, func() bool { return true }, remove, prune, func(line string) { noted = append(noted, line) }); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(machine)
		if keep && err != nil {
			t.Fatalf("a machine folder holding config.json was removed: %v", err)
		}
		if !keep && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the empty machine folder stayed: %v", err)
		}
		if len(noted) != 0 || !strings.Contains(out.String(), "deleted") {
			t.Fatalf("keep=%v noted %q, printed %q", keep, noted, out.String())
		}
	}
}

// TestRemoveLeftoverSandboxesTakesProviderEngineSandboxes: the engine
// sandboxes a provider made in its state folder, one per launch set
// (KIT-P7), go to the kit's Remove with the applications' sandboxes.
func TestRemoveLeftoverSandboxesTakesProviderEngineSandboxes(t *testing.T) {
	base := t.TempDir()
	state := filepath.Join(base, "runtime-v1")
	app := writeLeftover(t, state, "a")
	folder := filepath.Join(base, "providers", "modelhost", "engine-sandbox")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(folder, "0123456789ab.json")
	if err := os.WriteFile(engine, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	var called []string
	remove := func(manifest string, keepProfile bool) (*sandbox.Removal, error) {
		if keepProfile {
			t.Fatal("the profile is kept")
		}
		called = append(called, manifest)
		return &sandbox.Removal{Profile: "oa.engine.modelhost.llamacpp.0123456789ab", ProfileDeleted: true}, nil
	}
	var out bytes.Buffer
	if err := oasetup.RemoveLeftoverSandboxes(state, filepath.Join(base, "providers"), &out, unelevated, remove, noNarrow); err != nil {
		t.Fatal(err)
	}
	if len(called) != 2 || !slices.Contains(called, app) || !slices.Contains(called, engine) {
		t.Fatalf("removed %v", called)
	}
}
