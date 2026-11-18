package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// fakeSandboxRoots keeps each root's capabilities in state; revoke fails on
// the root failing names.
func fakeSandboxRoots(state map[string][]string, failing string, recorded *[]string, asked *[]string) sandboxRootOps {
	roots := []string{`C:\`, `C:\Users`}
	return sandboxRootOps{
		capability: func(app string) (string, error) { return "S-1-15-3-1024-" + app, nil },
		grant: func(sids []string) ([]sandbox.RootEntry, []string, error) {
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
			}
			return out, nil, nil
		},
		revoke: func(sids []string) ([]sandbox.RootEntry, []string, error) {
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
		show: func(sids []string) ([]sandbox.RootEntry, error) {
			var out []sandbox.RootEntry
			for _, root := range roots {
				for _, sid := range sids {
					out = append(out, sandbox.RootEntry{Path: root, SID: sid, Present: slices.Contains(state[root], sid)})
				}
			}
			return out, nil
		},
		recordFailure: func(command string, err error) { *recorded = append(*recorded, command+": "+err.Error()) },
	}
}

// TestSandboxRootsCommand: grant, revoke and show name the capability of
// each app whose declaration carries the ancestor-attributes widening, and
// no other; they report each root and app once and are idempotent; a revoke
// that fails returns and records an error naming the root (KIT-S7, ruling
// 49 item 1).
func TestSandboxRootsCommand(t *testing.T) {
	if got := rootWideningApps(); !slices.Equal(got, []string{"opencode"}) {
		t.Fatalf("apps whose declaration widens the roots: %v", got)
	}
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
		if err := sandboxRootsCommand([]string{c.args}, &out, &diagnostics, ops); err != nil || out.String() != c.want {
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
	if err := sandboxRootsCommand([]string{"grant"}, &out, &diagnostics, ops); err != nil {
		t.Fatal(err)
	}
	ops = fakeSandboxRoots(state, `C:\Users`, &recorded, &asked)
	out.Reset()
	err := sandboxRootsCommand([]string{"revoke"}, &out, &diagnostics, ops)
	if err == nil || !strings.Contains(err.Error(), `C:\Users`) || out.String() != "C:\\: opencode: entry removed\n" {
		t.Fatalf("a failed revoke: %v %q", err, out.String())
	}
	if len(recorded) != 1 || !strings.HasPrefix(recorded[0], "host sandbox-roots revoke: ") || !strings.Contains(recorded[0], `C:\Users`) {
		t.Fatalf("recorded %v", recorded)
	}
	for _, args := range [][]string{nil, {"add"}, {"grant", "now"}} {
		var exit *exitError
		if err := sandboxRootsCommand(args, &out, &diagnostics, ops); !errors.As(err, &exit) || exit.code != 2 {
			t.Fatalf("%v accepted: %v", args, err)
		}
	}
	out.Reset()
	if err := hostCommand([]string{"sandbox-roots", "--help"}, &out, &diagnostics); err != nil || !strings.Contains(out.String(), "host sandbox-roots grant|revoke|show") {
		t.Fatalf("help: %v %q", err, out.String())
	}
}

// TestOnlyDeclarationsCarryWidenings: each compiled preview widening is one
// the box accepts, with its upstream reason.
func TestOnlyDeclarationsCarryWidenings(t *testing.T) {
	for app, widenings := range previewBoxes {
		for _, w := range widenings {
			if (w.Kind != box.AncestorAttributes && w.Kind != box.WriteAttributes) || !strings.Contains(w.Reason, "https://github.com/") {
				t.Fatalf("%s declares %+v", app, w)
			}
		}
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
	grant := ops.grant
	ops.grant = func(sids []string) ([]sandbox.RootEntry, []string, error) {
		entries, _, err := grant(sids)
		return entries, []string{"sandbox: " + held + ", which another account made, could not be moved aside: in use"}, err
	}
	dir := t.TempDir()
	actions := filepath.Join(dir, "user", "upgrade-v1", "installer-actions.txt")
	at := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	ops.recordNote = func(command, line string) {
		recordInstallerNote(func(string) (string, error) { return actions, nil }, "user", command, line, at)
	}
	var out, diagnostics bytes.Buffer
	if err := sandboxRootsCommand([]string{"grant"}, &out, &diagnostics, ops); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(actions)
	want := "2026-11-26T12:00:00Z host sandbox-roots grant: sandbox: " + held + ", which another account made, could not be moved aside: in use\n"
	if err != nil || string(data) != want || len(recorded) != 0 {
		t.Fatalf("installer-actions.txt %q (%v), failures %v", data, err, recorded)
	}
}
