package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

// `openabstractions host sandbox-roots grant|revoke|show` reaches the
// provider kit's one writer of the root entry (KIT-S7, ruling 49 item 1):
// one non-inherited Attributes entry on the system drive's root and the
// profiles folder for the capability of each app whose box declaration
// carries the ancestor-attributes widening. The per-machine installer runs
// grant at install and revoke at removal, as LocalSystem, and a failure
// fails that installer step; show needs no administrator.

const sandboxRootsUsage = `Usage: openabstractions host sandbox-roots grant|revoke|show

  grant   give the box of each app whose declaration carries the
          ancestor-attributes widening one non-inherited entry on the
          system drive's root and the profiles folder, letting it read
          their attributes and nothing they hold. Entries of apps that no
          longer declare it, and the entry every OA sandbox carried before
          0.9.0, are taken back first. An app whose declaration does not
          read keeps the entry it has.
  revoke  remove every such entry from both folders, by SID, rights and
          flags.
  show    print whether each folder holds each entry.

grant and revoke change each folder's own access list without propagating
to what it holds, and need an administrator token. A machine record lists
each granted app's capability; a revoke that fails keeps it listed, and the
next grant takes it back. A failure names the folder and the capability, is
returned as the command's failure, and is also appended to
%ProgramData%\abstraction\upgrade-v1\installer-actions.txt.
`

// sandboxRootOps is the kit's root entry API, replaced by tests. recordNote
// receives each note grant or revoke returns, such as an entry of the
// accounts folder that stays.
type sandboxRootOps struct {
	// grant writes the entries of its first list and keeps those of its
	// second where they are.
	grant         func(sids, kept []string) ([]sandbox.RootEntry, []string, error)
	revoke        func([]string) ([]sandbox.RootEntry, []string, error)
	show          func([]string) ([]sandbox.RootEntry, error)
	capability    func(app string) (string, error)
	recordFailure func(command string, err error)
	recordNote    func(command, line string)
	// apps lists the apps whose declaration proves the widening and the
	// apps whose declaration did not read.
	apps func() (proven, unreadable, notes []string)
}

func systemSandboxRootOps() sandboxRootOps {
	return sandboxRootOps{grant: sandbox.GrantRootAttributesKeeping, revoke: sandbox.RevokeRootAttributes, show: sandbox.RootAttributesPresent,
		capability: supervision.AppCapabilitySID,
		apps:       func() ([]string, []string, []string) { return machineRootWideningApps(context.Background()) },
		recordFailure: func(command string, err error) {
			// An unelevated run would create %ProgramData%\abstraction owned by
			// this account, which the machine log then refuses for good.
			if windows.GetCurrentProcessToken().IsElevated() {
				recordInstallerFailure(installerActionsPath, "machine", command, err, time.Now())
			}
		}, recordNote: func(command, line string) {
			if windows.GetCurrentProcessToken().IsElevated() {
				recordInstallerNote(installerActionsPath, "machine", command, line, time.Now())
			}
		}}
}

// keptRootEntries are the capabilities of unreadable apps that already hold
// an entry on a root folder. The grant keeps each where it is and writes it
// nowhere else.
func keptRootEntries(ops sandboxRootOps, unreadable []string, names map[string]string, note func(string)) ([]string, error) {
	var candidates []string
	for _, app := range unreadable {
		sid, err := ops.capability(app)
		if err != nil {
			note(fmt.Sprintf("host sandbox-roots: the capability of %s did not read, so its entry is not looked for: %v", app, err))
			continue
		}
		names[sid] = app
		candidates = append(candidates, sid)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	entries, err := ops.show(candidates)
	if err != nil {
		return nil, fmt.Errorf("the entries of apps whose declaration did not read: %w", err)
	}
	var kept []string
	for _, e := range entries {
		if e.Present && !slices.Contains(kept, e.SID) {
			kept = append(kept, e.SID)
		}
	}
	return kept, nil
}

func sandboxRootsCommand(args []string, output, diagnostics io.Writer, ops sandboxRootOps) error {
	if containsHelp(args) {
		_, err := io.WriteString(output, sandboxRootsUsage)
		return err
	}
	if len(args) != 1 || args[0] != "grant" && args[0] != "revoke" && args[0] != "show" {
		return commandMistake(diagnostics, "host sandbox-roots: grant, revoke or show is required", "openabstractions host sandbox-roots --help")
	}
	names := map[string]string{}
	var sids []string
	proven, unreadable, readNotes := ops.apps()
	note := func(line string) {
		fmt.Fprintln(diagnostics, line)
		if ops.recordNote != nil && args[0] != "show" {
			ops.recordNote("host sandbox-roots "+args[0], line)
		}
	}
	for _, line := range readNotes {
		note(line)
	}
	for _, app := range proven {
		sid, err := ops.capability(app)
		if err != nil {
			// One app's bad name leaves the other apps' entries as they are.
			note(fmt.Sprintf("host sandbox-roots: the capability of %s did not read, so its entry is taken back: %v", app, err))
			unreadable = append(unreadable, app)
			continue
		}
		names[sid] = app
		sids = append(sids, sid)
	}
	// An entry is taken back only on proof: an app whose declaration did not
	// read keeps the entry it already has.
	var kept []string
	if len(unreadable) > 0 && args[0] == "grant" {
		var err error
		kept, err = keptRootEntries(ops, unreadable, names, note)
		if err != nil {
			ops.recordFailure("host sandbox-roots "+args[0], err)
			return err
		}
	}
	var entries []sandbox.RootEntry
	var notes []string
	var err error
	switch args[0] {
	case "grant":
		entries, notes, err = ops.grant(sids, kept)
	case "revoke":
		entries, notes, err = ops.revoke(sids)
	default:
		entries, err = ops.show(sids)
	}
	// Windows Installer discards standard error: what the kit reports and
	// fails no step reaches installer-actions.txt (ruling 2026-11-26 item 4).
	for _, note := range notes {
		fmt.Fprintln(diagnostics, note)
		if ops.recordNote != nil {
			ops.recordNote("host sandbox-roots "+args[0], note)
		}
	}
	for _, e := range entries {
		who := names[e.SID]
		if who == "" {
			who = "capability " + e.SID
		}
		var line string
		switch {
		case args[0] == "show" && e.Present:
			line = "entry present"
		case args[0] == "show":
			line = "no entry"
		case e.Present && e.Changed:
			line = "entry added"
		case e.Present:
			line = "entry already present"
		case e.Changed:
			line = "entry removed"
		default:
			line = "no entry to remove"
		}
		if _, werr := fmt.Fprintf(output, "%s: %s: %s\n", e.Path, who, line); werr != nil {
			return werr
		}
	}
	if err != nil && args[0] != "show" {
		ops.recordFailure("host sandbox-roots "+args[0], err)
	}
	return err
}
