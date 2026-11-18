package main

import (
	"fmt"
	"io"
	"slices"
	"sort"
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
          0.9.0, are taken back first.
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
	grant, revoke func([]string) ([]sandbox.RootEntry, []string, error)
	show          func([]string) ([]sandbox.RootEntry, error)
	capability    func(app string) (string, error)
	recordFailure func(command string, err error)
	recordNote    func(command, line string)
}

func systemSandboxRootOps() sandboxRootOps {
	return sandboxRootOps{grant: sandbox.GrantRootAttributes, revoke: sandbox.RevokeRootAttributes, show: sandbox.RootAttributesPresent,
		capability: supervision.AppCapabilitySID, recordFailure: func(command string, err error) {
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

// machineRootWideningApps are the apps whose box carries the
// ancestor-attributes widening and whose capability gets an entry on the two
// root folders. The machine side keeps the signed core's compiled list: it
// never reads a per-account declaration (ruling 2026-11-30
// proofs-and-sources 4.4), until the ruling on who writes the entry once the
// app's installer owns it. An adopter launcher's own file adds its app.
var machineRootWideningApps []string

// rootWideningApps is machineRootWideningApps, sorted.
func rootWideningApps() []string {
	apps := slices.Clone(machineRootWideningApps)
	sort.Strings(apps)
	return apps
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
	for _, app := range rootWideningApps() {
		sid, err := ops.capability(app)
		if err != nil {
			if args[0] != "show" {
				ops.recordFailure("host sandbox-roots "+args[0], err)
			}
			return fmt.Errorf("the capability of %s: %w", app, err)
		}
		names[sid] = app
		sids = append(sids, sid)
	}
	var entries []sandbox.RootEntry
	var notes []string
	var err error
	switch args[0] {
	case "grant":
		entries, notes, err = ops.grant(sids)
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
