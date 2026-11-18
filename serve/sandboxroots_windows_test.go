package main

import (
	"bytes"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// fakeSandboxRoots keeps each root's capabilities in state; revoke fails on
// the root failing names.
func fakeSandboxRoots(state map[string][]string, failing string, recorded *[]string, asked *[]string) oasetup.SandboxRootOps {
	roots := []string{`C:\`, `C:\Users`}
	return oasetup.SandboxRootOps{
		Capability: func(app string) (string, error) { return "S-1-15-3-1024-" + app, nil },
		Apps:       func() ([]string, []string, []string) { return []string{"opencode"}, nil, nil },
		Grant: func(sids, kept []string) ([]sandbox.RootEntry, []string, error) {
			*asked = sids
			var out []sandbox.RootEntry
			for _, root := range roots {
				for _, sid := range sids {
					changed := !slices.Contains(state[root], sid)
					if changed {
						state[root] = append(state[root], sid)
					}
					out = append(out, sandbox.RootEntry{Path: root, SID: sid, Changed: changed, Present: true})
				}
				for _, sid := range kept {
					if slices.Contains(state[root], sid) {
						out = append(out, sandbox.RootEntry{Path: root, SID: sid, Present: true})
					}
				}
			}
			return out, nil, nil
		},
		Revoke: func(sids []string) ([]sandbox.RootEntry, []string, error) {
			*asked = sids
			var out []sandbox.RootEntry
			var err error
			for _, root := range roots {
				for _, sid := range sids {
					if root == failing {
						err = errors.Join(err, errors.New("revoke "+sid+" on "+root+": access is denied"))
						continue
					}
					i := slices.Index(state[root], sid)
					if i >= 0 {
						state[root] = slices.Delete(state[root], i, i+1)
					}
					out = append(out, sandbox.RootEntry{Path: root, SID: sid, Changed: i >= 0})
				}
			}
			return out, nil, err
		},
		Show: func(sids []string) ([]sandbox.RootEntry, error) {
			var out []sandbox.RootEntry
			for _, root := range roots {
				for _, sid := range sids {
					out = append(out, sandbox.RootEntry{Path: root, SID: sid, Present: slices.Contains(state[root], sid)})
				}
			}
			return out, nil
		},
		RecordFailure: func(command string, err error) { *recorded = append(*recorded, command+": "+err.Error()) },
	}
}

// TestSandboxRootsCommand: grant, revoke and show name the capability of
// each app whose declaration carries the ancestor-attributes widening, and
// no other; they report each root and app once and are idempotent; a revoke
// that fails returns and records an error naming the root (KIT-S7, ruling
// 49 item 1).
func TestSandboxRootsCommand(t *testing.T) {
	state := map[string][]string{}
	var recorded, asked []string
	ops := fakeSandboxRoots(state, "", &recorded, &asked)
	for _, c := range []struct{ args, want string }{
		{"show", "C:\\: opencode: no entry\nC:\\Users: opencode: no entry\n"},
		{"grant", "C:\\: opencode: entry added\nC:\\Users: opencode: entry added\n"},
		{"grant", "C:\\: opencode: entry already present\nC:\\Users: opencode: entry already present\n"},
		{"show", "C:\\: opencode: entry present\nC:\\Users: opencode: entry present\n"},
		{"revoke", "C:\\: opencode: entry removed\nC:\\Users: opencode: entry removed\n"},
		{"revoke", "C:\\: opencode: no entry to remove\nC:\\Users: opencode: no entry to remove\n"},
	} {
		var out, diagnostics bytes.Buffer
		if err := oasetup.SandboxRootsCommand([]string{c.args}, &out, &diagnostics, ops); err != nil || out.String() != c.want {
			t.Fatalf("%s: %v %q", c.args, err, out.String())
		}
		if c.args != "show" && !slices.Equal(asked, []string{"S-1-15-3-1024-opencode"}) {
			t.Fatalf("%s asked for %v", c.args, asked)
		}
	}
	if len(recorded) != 0 {
		t.Fatalf("recorded %v", recorded)
	}
	var out, diagnostics bytes.Buffer
	if err := oasetup.SandboxRootsCommand([]string{"grant"}, &out, &diagnostics, ops); err != nil {
		t.Fatal(err)
	}
	ops = fakeSandboxRoots(state, `C:\Users`, &recorded, &asked)
	out.Reset()
	err := oasetup.SandboxRootsCommand([]string{"revoke"}, &out, &diagnostics, ops)
	if err == nil || !strings.Contains(err.Error(), `C:\Users`) || out.String() != "C:\\: opencode: entry removed\n" {
		t.Fatalf("a failed revoke: %v %q", err, out.String())
	}
	if len(recorded) != 1 || !strings.HasPrefix(recorded[0], "host sandbox-roots revoke: ") || !strings.Contains(recorded[0], `C:\Users`) {
		t.Fatalf("recorded %v", recorded)
	}
	for _, args := range [][]string{nil, {"add"}, {"grant", "now"}} {
		var exit *oasetup.ExitError
		if err := oasetup.SandboxRootsCommand(args, &out, &diagnostics, ops); !errors.As(err, &exit) || exit.Code != 2 {
			t.Fatalf("%v accepted: %v", args, err)
		}
	}
	out.Reset()
	if err := oasetup.HostCommand([]string{"sandbox-roots", "--help"}, &out, &diagnostics); err != nil || !strings.Contains(out.String(), "host sandbox-roots grant|revoke|show") {
		t.Fatalf("help: %v %q", err, out.String())
	}
}

// TestSandboxRootsTakesBackOnlyOnProof: a grant gives entries to the apps
// whose declaration proves the widening; an app whose declaration did not
// read keeps the entry it holds, and one without an entry gets none.
func TestSandboxRootsTakesBackOnlyOnProof(t *testing.T) {
	state := map[string][]string{`C:\`: {"S-1-15-3-1024-held"}, `C:\Users`: {"S-1-15-3-1024-held"}}
	var recorded, asked []string
	ops := fakeSandboxRoots(state, "", &recorded, &asked)
	ops.Apps = func() ([]string, []string, []string) { return []string{"opencode"}, []string{"held", "absent"}, nil }
	var out, diagnostics bytes.Buffer
	if err := oasetup.SandboxRootsCommand([]string{"grant"}, &out, &diagnostics, ops); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"S-1-15-3-1024-opencode"}) {
		t.Fatalf("grant asked for %v", asked)
	}
	if strings.Contains(out.String(), "absent") || !strings.Contains(out.String(), "held: entry already present") {
		t.Fatalf("grant printed %q", out.String())
	}
	if len(recorded) != 0 {
		t.Fatalf("recorded %v", recorded)
	}
}

// TestSandboxRootsRoutesKitLinesToInstallerActions: a grant that leaves a
// foreign accounts entry in place returns one note naming it, and that line
// reaches installer-actions.txt through recordNote, because Windows Installer
// discards standard error; the grant still succeeds (ruling 2026-11-26
// item 4).
func TestSandboxRootsRoutesKitLinesToInstallerActions(t *testing.T) {
	state := map[string][]string{}
	var recorded, asked []string
	ops := fakeSandboxRoots(state, "", &recorded, &asked)
	held := `C:\ProgramData\abstraction\sandbox\accounts\S-1-5-18`
	grant := ops.Grant
	ops.Grant = func(sids, kept []string) ([]sandbox.RootEntry, []string, error) {
		entries, _, err := grant(sids, kept)
		return entries, []string{"sandbox: " + held + ", which another account made, could not be moved aside: in use"}, err
	}
	dir := t.TempDir()
	actions := filepath.Join(dir, "user", "upgrade-v1", "installer-actions.txt")
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ops.RecordNote = func(command, line string) {
		oasetup.RecordInstallerNote(func(string) (string, error) { return actions, nil }, "user", command, line, at)
	}
	var out, diagnostics bytes.Buffer
	if err := oasetup.SandboxRootsCommand([]string{"grant"}, &out, &diagnostics, ops); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(actions)
	want := "2026-11-26T12:00:00Z host sandbox-roots grant: sandbox: " + held + ", which another account made, could not be moved aside: in use\n"
	if err != nil || string(data) != want || len(recorded) != 0 {
		t.Fatalf("installer-actions.txt %q (%v), failures %v", data, err, recorded)
	}
}

// TestSandboxRootsFollowMachineDeclarations: grant reads the integration
// folders under the machine root. A helper folder whose declaration does not
// read under this unsigned test runtime keeps the entry its app holds, and
// that app is the catalogue's declaration name, not the folder's: the
// OpenCode helper folder keeps the entry of box app opencode through an
// update from 0.9.0 or .4, and again after going back to .4.
func TestSandboxRootsFollowMachineDeclarations(t *testing.T) {
	root := t.TempDir()
	machine, account := oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot
	oasetup.IntegrationMachineRoot = func() string { return root }
	oasetup.IntegrationAccountRoot = func() string { return "" }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot = machine, account })
	folder := filepath.Join(root, "oa-opencode-integration")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "oa-opencode-integration.exe"), []byte("MZ not a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The entry 0.9.0 and .4 granted from their compiled list.
	state := map[string][]string{`C:\`: {"S-1-15-3-1024-opencode"}, `C:\Users`: {"S-1-15-3-1024-opencode"}}
	var recorded, asked, notes []string
	ops := fakeSandboxRoots(state, "", &recorded, &asked)
	ops.Apps = func() ([]string, []string, []string) { return oasetup.MachineRootWideningApps(t.Context()) }
	ops.RecordNote = func(_, line string) { notes = append(notes, line) }
	for range 2 {
		var out, diagnostics bytes.Buffer
		if err := oasetup.SandboxRootsCommand([]string{"grant"}, &out, &diagnostics, ops); err != nil {
			t.Fatal(err)
		}
		if len(asked) != 0 || !strings.Contains(out.String(), "opencode: entry already present") {
			t.Fatalf("grant asked for %v and printed %q", asked, out.String())
		}
	}
	if len(notes) == 0 || len(recorded) != 0 {
		t.Fatalf("the unread declaration left no note for installer-actions.txt: notes %v, failures %v", notes, recorded)
	}
}

// TestKeptRootEntriesKeepOnlyAnEntryAlreadyHeld: of the apps whose
// declaration did not read, only an app whose capability already holds an
// entry keeps it. An app whose capability does not read and an app with no
// entry yet, such as one no longer registered, gain nothing.
func TestKeptRootEntriesKeepOnlyAnEntryAlreadyHeld(t *testing.T) {
	state := map[string][]string{`C:\`: {"S-1-15-3-1024-held", "S-1-15-3-1024-partial"}, `C:\Users`: {"S-1-15-3-1024-held"}}
	var recorded, asked, notes []string
	ops := fakeSandboxRoots(state, "", &recorded, &asked)
	capability := ops.Capability
	ops.Capability = func(app string) (string, error) {
		if app == "unreadable" {
			return "", errors.New("the capability did not read")
		}
		return capability(app)
	}
	names := map[string]string{}
	kept, err := oasetup.KeptRootEntries(ops, []string{"held", "absent", "unreadable", "held", "partial"}, names, func(line string) { notes = append(notes, line) })
	if err != nil || !slices.Equal(kept, []string{"S-1-15-3-1024-held", "S-1-15-3-1024-partial"}) {
		t.Fatalf("kept %v, %v", kept, err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "unreadable") || len(asked) != 0 {
		t.Fatalf("notes %v, grant asked for %v", notes, asked)
	}
	// A grant run keeps the partial app's one entry and adds it nowhere else.
	ops.Apps = func() ([]string, []string, []string) { return []string{"opencode"}, []string{"partial"}, nil }
	var out, diag bytes.Buffer
	if err := oasetup.SandboxRootsCommand([]string{"grant"}, &out, &diag, ops); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(state[`C:\Users`], "S-1-15-3-1024-partial") || slices.Contains(asked, "S-1-15-3-1024-partial") {
		t.Fatalf("the grant added the partial app's entry on another root: asked %v, state %v", asked, state)
	}
	if !strings.Contains(out.String(), `C:\: partial: entry already present`) {
		t.Fatalf("grant output:\n%s", out.String())
	}
}
