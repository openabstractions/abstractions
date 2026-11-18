package oasetup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// RemoveLeftoverSandboxes takes back every application sandbox and box a
// session left in this account's runtime state, <state>/apps/<app>/
// sandbox.json and <state>/boxes/<app>/<workspace id>/sandbox.json, and every
// engine sandbox a provider made in its default state folder,
// <providers>/<provider>/engine-sandbox/<label>.json (provider kit KIT-P7),
// with the kit's Remove: it revokes each recorded grant, the ancestors' attribute
// entries included (provider kit KIT-S7), compares each access list with the
// snapshot the manifest recorded, deletes the profile and the manifest. A
// session normally does this itself at exit; a session that crashed and was
// never opened again leaves its manifest, and the installer's removal runs
// `service remove-sandboxes` as the removing account before the program goes.
// A sandbox a session still runs in (ErrInUse) is left to that session.
//
// An elevated token is refused before any manifest is read. A manifest is
// data in the account's own folder: a forged folder ("tree") entry would make
// Remove's revoke re-propagate inheritance through a tree the forger chose,
// with an administrator's rights. The account's own unelevated token can
// remove every sandbox its sessions made.
//
// A manifest whose snapshots cannot be restored (Remove fails other than
// ErrInUse) falls back to narrow, the kit's SweepManifest: every entry naming
// that sandbox's container is removed and nothing else changes. What the
// narrowing cannot use, such as a manifest a crash left unreadable, whose
// grants nothing records, is printed and stops nothing. Only an access list
// that names the container and could not be narrowed is a failure.
func RemoveLeftoverSandboxes(state, providers string, output io.Writer, elevated func() bool, remove func(string, bool) (*sandbox.Removal, error),
	narrow func(string) (*sandbox.Removal, []string, error)) error {
	if elevated() {
		return printLine(output, "remove-sandboxes: refused with an elevated token; run it unelevated as the account whose sessions left them")
	}
	manifests, err := filepath.Glob(filepath.Join(state, "apps", "*", "sandbox.json"))
	if err != nil {
		return err
	}
	boxes, err := filepath.Glob(filepath.Join(state, "boxes", "*", "*", "sandbox.json"))
	if err != nil {
		return err
	}
	manifests = append(manifests, boxes...)
	// A provider's engine sandboxes, one per launch set, live in its state
	// folder under the account's provider state root (provider kit KIT-P7;
	// modelhost's engine-sandbox folder).
	engines, err := filepath.Glob(filepath.Join(providers, "*", "engine-sandbox", "*.json"))
	if err != nil {
		return err
	}
	manifests = append(manifests, engines...)
	sort.Strings(manifests)
	var problems []error
	for _, manifest := range manifests {
		if info, err := os.Lstat(manifest); err != nil || !info.Mode().IsRegular() {
			problems = append(problems, fmt.Errorf("%s: not a regular manifest file: %v", manifest, err))
			continue
		}
		removal, err := remove(manifest, false)
		switch {
		case errors.Is(err, sandbox.ErrInUse):
			if err := printLine(output, manifest+": a session still runs in this sandbox; it removes the sandbox at exit"); err != nil {
				return err
			}
			continue
		case err != nil:
			narrowed, skipped, nerr := narrow(manifest)
			for _, note := range skipped {
				if err := printLine(output, manifest+": skipped: "+note); err != nil {
					return err
				}
			}
			if nerr != nil {
				problems = append(problems, fmt.Errorf("%s: %w; narrowing it: %w", manifest, err, nerr))
				continue
			}
			count := 0
			if narrowed != nil {
				count = len(narrowed.Revoked)
			}
			if err := printLine(output, fmt.Sprintf("%s: its recorded access lists could not be restored (%v); %d access lists no longer name its container",
				manifest, err, count)); err != nil {
				return err
			}
			continue
		}
		line := fmt.Sprintf("%s: %d grants revoked, profile %s deleted", manifest, len(removal.Revoked), removal.Profile)
		if len(removal.Changed) > 0 {
			line += fmt.Sprintf("; changed by someone else since: %v", removal.Changed)
		}
		if err := printLine(output, line); err != nil {
			return err
		}
	}
	if len(manifests) == 0 {
		if err := printLine(output, "no sandbox left in "+filepath.Join(state, "apps")+" or "+filepath.Join(state, "boxes")); err != nil {
			return err
		}
	}
	return errors.Join(problems...)
}

// RemoveAccountSandboxes is the elevated removal's sweep of every account's
// recorded sandboxes (provider kit KIT-S9): it removes each entry naming a
// recorded sandbox's container and nothing else, and needs an administrator
// to reach other accounts' folders. An unelevated token is refused with an
// error. Each sandbox narrowed and each record it skipped is printed; every
// object it could not narrow is returned with its path.
func RemoveAccountSandboxes(output io.Writer, elevated func() bool, sweep func() ([]sandbox.Removal, []string, error)) error {
	if !elevated() {
		return errors.New("remove-sandboxes --all-accounts: an administrator token is required")
	}
	removals, skipped, err := sweep()
	for _, r := range removals {
		if perr := printLine(output, fmt.Sprintf("%s: %d access lists narrowed", r.Profile, len(r.Revoked))); perr != nil {
			return errors.Join(err, perr)
		}
	}
	// What an account recorded and the sweep could not use stops nothing.
	for _, line := range skipped {
		if perr := printLine(output, "skipped: "+line); perr != nil {
			return errors.Join(err, perr)
		}
	}
	if len(removals) == 0 && err == nil {
		return printLine(output, "no recorded sandbox")
	}
	return err
}

// RemoveSandboxRecords is the committed machine removal's deletion of the
// machine sandbox folder, %ProgramData%\abstraction\sandbox (provider kit
// KIT-S9, ruling 2026-11-26 item 3). It needs an administrator; an
// unelevated token is refused with an error. Each object the kit could not
// delete is printed and passed to note, one line each, and fails nothing:
// the removal has already committed. When the kit deleted everything, prune
// removes %ProgramData%\abstraction while it is empty: the removal's commit
// pruned its upgrade scratch earlier and stopped at this sandbox folder. A
// prune failure is noted the same way.
func RemoveSandboxRecords(output io.Writer, elevated func() bool, remove func() ([]string, error), prune func() error, note func(line string)) error {
	if !elevated() {
		return errors.New("remove-sandboxes --records: an administrator token is required")
	}
	left, err := remove()
	if err != nil {
		return err
	}
	for _, line := range left {
		note(line)
		if err := printLine(output, "not deleted: "+line); err != nil {
			return err
		}
	}
	if len(left) == 0 {
		if err := prune(); err != nil {
			line := "the machine folder: " + err.Error()
			note(line)
			if err := printLine(output, "not deleted: "+line); err != nil {
				return err
			}
		}
		return printLine(output, "the machine sandbox records are deleted")
	}
	return nil
}
