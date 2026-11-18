package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The integration roots discovery reads; tests replace them. Each folder
// <root>\<name> holds one vendor's integration: the image whose embedded
// application manifest names <name> registers as that app. The account root
// is user-writable, so an image there registers only when it is signed.
var (
	integrationMachineRoot = product.IntegrationsFolder
	integrationAccountRoot = product.UserIntegrationsFolder
)

// integrationAppsRoot is the account's folder of OpenAbstractions app
// packages. A package there can carry a piece an integration's connection
// reads, so a change in it runs a discovery pass, and that pass checks again
// each app whose last check did not connect it. Tests replace it.
var integrationAppsRoot = func() string {
	if root := integrationAccountRoot(); root != "" {
		return filepath.Join(filepath.Dir(root), "apps")
	}
	return ""
}

// isolateIntegrations makes an isolated runtime read its installed
// integrations from root alone, as the folder an administrator installs
// into. The person who started the isolated runtime named that folder, and
// what it holds counts in that runtime alone. The computer's integrations
// stay with the installed runtime.
func isolateIntegrations(root string) {
	integrationMachineRoot = func() string { return root }
	integrationAccountRoot = func() string { return "" }
	integrationAppsRoot = func() string { return "" }
	integrationMachineCheck = func(program string) error {
		if _, ok := underIntegrationRoot(program); !ok {
			return fmt.Errorf("%s is outside the isolated integrations folder %s", program, root)
		}
		return nil
	}
}

// integrationsFolderFlag admits --integrations-folder only beside
// --isolated and --state-dir, with an absolute local folder.
func integrationsFolderFlag(options runtimeFlags) error {
	folder := options.integrationsFolder
	if folder == "" {
		return nil
	}
	if options.isolated == "" || options.stateDir == "" || options.supervised {
		return fmt.Errorf("runtime: --integrations-folder is accepted only by an isolated runtime (%s); the installed runtime reads the computer's integrations folders", isolatedRuntimeUsage)
	}
	if !filepath.IsAbs(folder) {
		return fmt.Errorf("runtime: --integrations-folder %q must be an absolute folder", folder)
	}
	if err := localPath(folder); err != nil {
		return fmt.Errorf("runtime: --integrations-folder %q must be on a local drive: %w", folder, err)
	}
	return nil
}

// installedIntegration reports whether an integrations folder holds name.
func (d *applicationDirectory) installedIntegration(name string) bool {
	_, ok := d.installedIntegrationFound(name)
	return ok
}

// installedIntegrationFound is the installed integration folder of name.
func (d *applicationDirectory) installedIntegrationFound(name string) (integrationFound, bool) {
	want, valid := applicationNameKey(name)
	if !valid {
		return integrationFound{}, false
	}
	for _, found := range installedIntegrations() {
		if held, ok := folderApplicationName(found.folder); ok && held == want {
			return found, true
		}
	}
	return integrationFound{}, false
}

// integrationFound is one integration folder and the program images in it,
// one of which may name the folder's app. signed is set for a folder under
// the user-writable account root.
type integrationFound struct {
	folder   string
	programs []string
	signed   bool
	machine  bool
	// replaces is set on an account copy the version rule chose over a
	// machine copy of the same app: it takes over the app's name as an
	// installed machine copy does. above is the machine copy's version,
	// which the image that registers must still exceed.
	replaces bool
	above    identity.FileVersion
	// chosen marks the copy chooseIntegrationCopies chose for its app: the
	// machine copy, an account copy that replaces it, or an account copy
	// whose app has no machine copy. Its image takes over the app's name.
	chosen  bool
	install integrationInstall
}

// installedIntegrations lists the integration folders under both roots and
// the program images each holds.
func installedIntegrations() []integrationFound {
	var found []integrationFound
	read := func(root string, signed, machine bool) {
		if root == "" {
			return
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				slog.Warn("applications: integrations folder unreadable", "folder", root, "error", err)
			}
			return
		}
		for _, e := range entries {
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				continue
			}
			dir := filepath.Join(root, e.Name())
			programs := integrationPrograms(dir)
			if len(programs) == 0 {
				slog.Warn("applications: integration folder holds no program", "folder", dir)
				continue
			}
			install, _ := readIntegrationInstall(dir, machine)
			found = append(found, integrationFound{folder: dir, programs: programs, signed: signed, machine: machine, install: install})
		}
	}
	read(integrationMachineRoot(), false, true)
	read(integrationAccountRoot(), true, false)
	return found
}

// integrationPrograms are the regular program files directly in dir: on
// Windows its .exe files, elsewhere the files with an execute bit.
func integrationPrograms(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("applications: integration folder unreadable", "folder", dir, "error", err)
		return nil
	}
	var programs []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(e.Name()), ".exe") {
			continue
		}
		if runtime.GOOS != "windows" {
			// A program carries an execute bit; its documents, signatures
			// and connect.json do not.
			if info, err := e.Info(); err != nil || info.Mode().Perm()&0o111 == 0 {
				continue
			}
		}
		programs = append(programs, filepath.Join(dir, e.Name()))
	}
	return programs
}

// underIntegrationRoot reports the integration folder that holds program, when
// program lies one level below an integration root.
func underIntegrationRoot(program string) (string, bool) {
	for _, root := range []string{integrationMachineRoot(), integrationAccountRoot()} {
		if root == "" {
			continue
		}
		folder := filepath.Dir(program)
		if same, err := identity.SameFile(filepath.Dir(folder), root); err == nil && same {
			return folder, true
		}
	}
	return "", false
}

// errNeedsNewerCore is the cause a person sees when an app package outside
// the install folder is newer than this runtime and no pair or catalog of
// this runtime vouches for it: it was built for a later OpenAbstractions,
// whose release pair this runtime does not carry yet.
var errNeedsNewerCore = errors.New("needs a newer OpenAbstractions")

// discoverIntegrations registers each installed integration's helper that has
// no registration yet, and removes the registration of an integration whose
// folder is gone. A folder that still exists keeps its registration while its
// image is missing, as during an MSI upgrade. Removal keeps the app's rights
// rows and image pins.
func (d *applicationDirectory) discoverIntegrations(ctx context.Context) {
	if d == nil || d.v3 == nil || ctx.Err() != nil {
		if ctx.Err() == nil {
			slog.Warn("applications: integration discovery skipped: applications@3 is not attached")
		}
		return
	}
	// Uninstalled integrations lose their registrations first; then each
	// installed folder registers.
	registered := d.registeredPrograms(ctx)
	revisions := d.registeredRevisions(ctx)
	for name, program := range registered {
		folder, ok := underIntegrationRoot(program)
		if !ok {
			continue
		}
		if _, err := os.Lstat(folder); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if !d.integrationFolderRemoved(ctx, name, folder) {
			continue
		}
		if err := d.removeUninstalledIntegration(ctx, name, program, revisions[name]); err != nil {
			slog.Warn("applications: uninstalled integration still registered", "app", name, "error", err)
		}
		d.dropUninstalledRemovals(ctx, name)
	}
	// A turned-off app has no registration; its Turn off record names the
	// install's program, and it goes when that install's folder goes.
	if all, err := d.v3.readRemovals(ctx); err == nil {
		for _, r := range all.Removals {
			if r.Install == "" {
				continue
			}
			if _, kept := registered[r.Application]; kept {
				continue
			}
			folder, ok := underIntegrationRoot(r.Program)
			if !ok {
				continue
			}
			if _, err := os.Lstat(folder); !errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if d.integrationFolderRemoved(ctx, r.Application, folder) {
				d.dropUninstalledRemovals(ctx, r.Application)
			}
		}
	} else {
		slog.Warn("applications: Turn off records unreadable during discovery", "error", err)
	}
	chosen, unread := d.chooseIntegrationCopies(ctx, installedIntegrations())
	for _, found := range chosen {
		if d.registerIntegration(ctx, registered, found) {
			unread = true
		}
		d.enrollByInstall(ctx, filepath.Base(found.folder), found)
	}
	d.recheckAfterUnread(ctx, unread)
	if d.afterDiscovery != nil {
		d.afterDiscovery(ctx)
	}
}

// chooseIntegrationCopies keeps one folder per app when both the machine root
// and the account root hold one: the copy whose program has the higher version
// of its own, and the machine copy at equal versions or when either has none.
// An account copy counts only when its image has this runtime's authority
// (integrationCopyTrusted). The other copy does not register, so its program
// connects without the app's name, and one log line says so. unread reports
// versions that could not be read now.
func (d *applicationDirectory) chooseIntegrationCopies(ctx context.Context, found []integrationFound) (chosen []integrationFound, unread bool) {
	machine := map[string]int{}
	for i, f := range found {
		if f.machine {
			machine[filepath.Base(f.folder)] = i
		}
	}
	dropped := map[int]bool{}
	for i, f := range found {
		if f.machine {
			continue
		}
		name := filepath.Base(f.folder)
		m, ok := machine[name]
		if !ok {
			continue
		}
		machineVersion, machineVersioned, machineErr := d.integrationFolderVersion(ctx, found[m], false)
		accountVersion, accountVersioned, accountErr := d.integrationFolderVersion(ctx, f, true)
		if err := errors.Join(machineErr, accountErr); err != nil {
			// Neither copy is chosen this pass; registrations stay as they
			// are, and the next discovery reads the versions again.
			dropped[m], dropped[i], unread = true, true, true
			slog.Warn("applications: the versions of an integration's two copies could not be read now; neither copy changes this pass", "app", name,
				"error", err)
			continue
		}
		if accountVersioned && machineVersioned && accountVersion.Compare(machineVersion) > 0 {
			dropped[m] = true
			found[i].replaces, found[i].above = true, machineVersion
			slog.Info("applications: the account copy of an integration is newer; the machine copy connects without the app's name", "app", name,
				"used", f.folder, "unused", found[m].folder, "used_version", accountVersion.String(), "unused_version", versionText(machineVersion, machineVersioned))
			continue
		}
		dropped[i] = true
		slog.Info("applications: the machine copy of an integration is used; the account copy connects without the app's name", "app", name,
			"used", found[m].folder, "unused", f.folder, "used_version", versionText(machineVersion, machineVersioned), "unused_version", versionText(accountVersion, accountVersioned))
	}
	for i, f := range found {
		if !dropped[i] {
			f.chosen = true
			chosen = append(chosen, f)
		}
	}
	return chosen, unread
}

// recheckAfterUnread asks for one more discovery pass after a pass whose
// copy versions were not read or whose registration answered unavailable,
// after a pause that doubles from trustRetryFirst. Once the pause passes
// trustRetryMost no pass is asked for: the next folder change or start reads
// again. A pass that read everything resets the pause, and nothing is asked
// for.
func (d *applicationDirectory) recheckAfterUnread(ctx context.Context, unread bool) {
	d.integrationUnreadMu.Lock()
	defer d.integrationUnreadMu.Unlock()
	if !unread {
		d.integrationUnreadPause = 0
		return
	}
	if d.integrationUnreadPause == 0 {
		d.integrationUnreadPause = trustRetryFirst
	} else {
		d.integrationUnreadPause *= 2
	}
	if d.integrationUnreadPause > trustRetryMost || d.integrationRecheck == nil {
		return
	}
	recheck := d.integrationRecheck
	timer := time.AfterFunc(d.integrationUnreadPause, func() {
		if ctx.Err() == nil {
			recheck()
		}
	})
	context.AfterFunc(ctx, func() { timer.Stop() })
}

// integrationFolderVersion is the version of the program in found that its
// folder's app admits, if it has one. With authority, a program counts only
// when its image has this runtime's authority. A version not read now
// answers its cause.
func (d *applicationDirectory) integrationFolderVersion(ctx context.Context, found integrationFound, authority bool) (identity.FileVersion, bool, error) {
	for _, program := range found.programs {
		held, ok := d.admitIntegrationImage(ctx, found, program)
		if !ok {
			continue
		}
		if authority {
			if err := integrationCopyTrusted(ctx, held); err != nil {
				slog.Info("applications: an account copy without this runtime's authority does not count against the machine copy",
					"program", program, "error", err)
				_ = held.Close()
				continue
			}
		}
		version, versioned, err := integrationCopyVersion(ctx, held)
		_ = held.Close()
		return version, versioned, err
	}
	return identity.FileVersion{}, false, nil
}

func versionText(v identity.FileVersion, ok bool) string {
	if !ok {
		return "none"
	}
	return v.String()
}

// dropUninstalledRemovals removes name's Turn off records that belong to an
// install, once that install is gone.
func (d *applicationDirectory) dropUninstalledRemovals(ctx context.Context, name string) {
	if err := d.v3.editRemovals(ctx, func(all *applicationRemovals) error {
		all.Removals = slices.DeleteFunc(all.Removals, func(r applicationRemoval) bool { return r.Application == name && r.Install != "" })
		return nil
	}); err != nil {
		slog.Warn("applications: an uninstalled integration's Turn off records stay", "app", name, "error", err)
		return
	}
	if !d.lock(ctx) {
		slog.Warn("applications: an uninstalled integration's held enrollment places stay until the next discovery", "app", name)
		return
	}
	defer d.unlock()
	if err := d.dropHeldEnrollmentPlacesLocked(ctx, name); err != nil {
		slog.Warn("applications: an uninstalled integration's held enrollment places stay", "app", name, "error", err)
	}
}

// integrationRemovalDecision is what the platform says about a missing
// integration folder: remove the registration, keep it until a transaction
// ends, or keep it because the state is unknown.
type integrationRemovalDecision struct {
	remove bool
	// wait delivers one value when the transaction ends: nil for a clean end,
	// else why the end is not known. It closes without a value on cancel.
	wait  <-chan error
	cause error
}

// integrationFolderRemoved reports whether a missing integration folder means
// the integration was uninstalled. While a Windows Installer transaction runs,
// the folder is between the old product's removal and the new product's files:
// the registration stays and the next pass runs when the transaction ends.
func (d *applicationDirectory) integrationFolderRemoved(ctx context.Context, name, folder string) bool {
	if d.integrationUpdateWaiting(name) {
		return false
	}
	decision := integrationRemovalCheck(ctx)
	if decision.wait != nil {
		d.holdDuringInstallerTransaction(ctx, name, folder, decision.wait)
		return false
	}
	if decision.cause != nil {
		slog.Warn("applications: integration folder missing; its state is unknown and the registration stays", "app", name, "folder", folder, "error", decision.cause)
		return false
	}
	return decision.remove
}

func (d *applicationDirectory) integrationUpdateWaiting(name string) bool {
	d.integrationUpdateWaitsMu.Lock()
	defer d.integrationUpdateWaitsMu.Unlock()
	_, waiting := d.integrationUpdateWaits[name]
	return waiting
}

// holdDuringInstallerTransaction keeps the registration while wait is open,
// logs one line, and asks for another discovery pass when the transaction ends.
// A folder that went missing keeps its registration when the installer broke off,
// since nobody knows what it left. Without a folder, a start check waits: it reads
// the app again before it changes anything, so it runs after any end.
func (d *applicationDirectory) holdDuringInstallerTransaction(ctx context.Context, name, folder string, wait <-chan error) {
	d.integrationUpdateWaitsMu.Lock()
	if d.integrationUpdateWaits == nil {
		d.integrationUpdateWaits = map[string]*installerWait{}
	}
	if held, waiting := d.integrationUpdateWaits[name]; waiting {
		held.folderMissing = held.folderMissing || folder != ""
		d.integrationUpdateWaitsMu.Unlock()
		return
	}
	entry := &installerWait{end: wait, folderMissing: folder != ""}
	d.integrationUpdateWaits[name] = entry
	d.integrationUpdateWaitsMu.Unlock()
	slog.Info("applications: integration folder missing during a Windows Installer transaction; the registration stays until the transaction ends", "app", name, "folder", folder)
	go func() {
		cause, ended := <-wait
		d.integrationUpdateWaitsMu.Lock()
		if d.integrationUpdateWaits[name] == entry {
			delete(d.integrationUpdateWaits, name)
		}
		folderMissing := entry.folderMissing
		d.integrationUpdateWaitsMu.Unlock()
		if !ended || ctx.Err() != nil {
			return
		}
		if cause != nil && folderMissing {
			slog.Warn("applications: the end of a Windows Installer transaction is not known; the registration stays until the integration folders change or OpenAbstractions starts again", "app", name, "folder", folder, "error", cause)
			return
		}
		if d.integrationEvent != nil {
			d.integrationEvent()
		}
		if d.integrationRecheck != nil {
			d.integrationRecheck()
		}
	}()
}

// installerWait is one app's wait for a running installer. folderMissing
// records that discovery saw the app's integration folder missing.
type installerWait struct {
	end           <-chan error
	folderMissing bool
}

// followReplacedIntegration registers name's program again when an update put
// a new file at its place in an integrations folder, or changed the application
// manifest or Panel manifest the program declares. The registration carries the
// app's standing only when Rights accepts the new image as the same app
// (acceptedUpdate); otherwise the existing ways decide. A proof that cannot be
// read now leaves the registration as it is for the next pass.
func (d *applicationDirectory) followReplacedIntegration(ctx context.Context, found integrationFound, program string) {
	name := filepath.Base(found.folder)
	if !d.lock(ctx) {
		return
	}
	f, known := d.v3.files[name]
	d.unlock()
	if !known || !samePrograms(f.Source.Program, program) {
		return
	}
	held, ok := d.admitIntegrationImage(ctx, found, program)
	if !ok {
		return
	}
	defer held.Close()
	sameImage := applicationV3HeldKey(held) == f.Source.FileKey
	if sameImage && bytes.Equal(held.Bytes, f.Raw) && bytes.Equal(held.Panel, f.Panel) {
		return
	}
	change := d.registerApplicationV3(ctx, rights.Subject{Account: d.owner, Program: program}, fileid.Self, program, "")
	what := "program"
	if sameImage {
		what = "documents"
	}
	slog.Info("applications: an update replaced an installed integration's "+what, "app", name, "program", program, "outcome", change.Outcome.String(), "reason", change.Reason)
}

// followIntegrationBeforeStart registers name's installed integration again
// when an update replaced its program or documents since discovery last
// looked, within the caller's deadline, so a start that follows begins the
// new version.
func (d *applicationDirectory) followIntegrationBeforeStart(ctx context.Context, name string) {
	if _, ok := d.installedIntegrationFound(name); !ok {
		return
	}
	chosen, unread := d.chooseIntegrationCopies(ctx, installedIntegrations())
	d.recheckAfterUnread(ctx, unread)
	for _, found := range chosen {
		if filepath.Base(found.folder) != name {
			continue
		}
		for _, program := range found.programs {
			d.followReplacedIntegration(ctx, found, program)
		}
	}
}

// registerIntegration registers the image in found whose manifest names the
// folder's app, unless that image is already registered.
func (d *applicationDirectory) registerIntegration(ctx context.Context, registered map[string]string, found integrationFound) (unread bool) {
	for _, program := range found.programs {
		if programRegistered(registered, program) && !d.takeoverUnfinished(ctx, filepath.Base(found.folder), program) {
			d.followReplacedIntegration(ctx, found, program)
			return false
		}
	}
	for _, program := range found.programs {
		held, next := d.admitInstalledIntegration(ctx, found, program)
		if held == nil {
			if next {
				continue
			}
			return false
		}
		subject := rights.Subject{Account: d.owner, Program: identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))}
		regCtx := ctx
		if found.chosen && d.takeOverName != nil {
			name := filepath.Base(found.folder)
			if reason := d.integrationNameDenied(ctx, name, subject, found.install); reason != "" {
				slog.Info("applications: installed integration not registered; the person turned its name down", "app", name,
					"program", program, "reason", reason)
				_ = held.Close()
				return false
			}
			// The administrator's folder answers its name: an image elsewhere
			// that holds it gives the installed image its rules and its
			// registration.
			// The registration moves from the program it names, which can
			// differ from the rules' holder: a publisher subject, or a pass
			// that moved the rules and stopped before the registration.
			if d.chatCarry == nil {
				slog.Warn("applications: installed integration waits to take over its name", "app", name, "error", errChatCarryUnlinked)
				_ = held.Close()
				return false
			}
			if err := heldIntegrationChain(held); err != nil {
				slog.Warn("applications: installed integration does not take over its name; another account may change it", "app", name, "program", program, "error", err)
				_ = held.Close()
				return false
			}
			from, err := d.takeOverName(ctx, name, subject)
			if err == nil && from == "" {
				if err := d.takeUnheldName(ctx, name, subject, found); err != nil {
					slog.Warn("applications: installed integration waits for its name", "app", name, "program", program, "error", err)
					_ = held.Close()
					return false
				}
			}
			if err != nil {
				slog.Warn("applications: installed integration could not take over its name", "app", name, "program", program, "error", err)
			} else {
				if from != "" {
					d.pending.withdraw(from, name)
				}
				if err := takeoverStep("moved"); err != nil {
					slog.Warn("applications: installed integration's takeover stopped", "app", name, "error", err)
					_ = held.Close()
					return false
				}
				if from == "" && !programRegistered(registered, program) && d.nameHeldBy != nil {
					// The image already holds the name's receive with no
					// registration: an earlier pass moved the name and
					// stopped. Its registration continues the name.
					if own, err := d.nameHeldBy(ctx, name, subject); err != nil {
						slog.Warn("applications: the holder of an installed integration's name could not be read", "app", name, "error", err)
					} else if own {
						regCtx = withIntegrationNameCarried(regCtx, name)
					}
				}
				if prior, ok := registered[name]; ok && !samePrograms(prior, program) {
					regCtx = withIntegrationTakeover(regCtx, name, prior, subject.Program)
					d.pending.withdraw(prior, name)
				}
				// A legacy descriptor of an older per-user copy holds the
				// name too; the installed image replaces it.
				if prior, enrolled, err := d.takeOverLegacyName(ctx, name, program); err != nil {
					// The next pass finishes the takeover.
					slog.Warn("applications: installed integration could not replace the legacy entry of its name", "app", name, "error", err)
					_ = held.Close()
					return false
				} else if prior != "" {
					d.pending.withdraw(prior, name)
					if enrolled != nil {
						regCtx = withLegacyEnrollment(withIntegrationTakeover(regCtx, name, prior, subject.Program), enrolled)
					}
				}
				d.pending.withdraw(subject.Program, name)
			}
		}
		change := d.registerApplicationV3(regCtx, rights.Subject{Account: d.owner, Program: program}, fileid.Self, program, "")
		_ = held.Close()
		slog.Info("applications: installed integration found", "program", program, "outcome", change.Outcome.String())
		if change.Outcome != facade.ApplicationOutcomeApplied {
			slog.Warn("applications: installed integration not registered", "program", program,
				"outcome", change.Outcome.String(), "reason", change.Reason)
		}
		return change.Outcome == facade.ApplicationOutcomeUnavailable
	}
	slog.Warn("applications: no program in the integration folder names its app", "folder", found.folder)
	return false
}

// admitInstalledIntegration holds program of found when the runtime trusts
// it with the folder's app name, as registration and Turn off's removal
// both require: its manifest names the app, the folder's own trust holds,
// an account copy chosen over a machine copy still exceeds its version, and
// the image holds the app's protected name. held is nil when it does not;
// next then reports whether another program of the folder may be tried.
func (d *applicationDirectory) admitInstalledIntegration(ctx context.Context, found integrationFound, program string) (held *heldApplicationManifest, next bool) {
	held, next, _ = d.admitInstalledIntegrationRead(ctx, found, program)
	return held, next
}

// admitInstalledIntegrationRead is admitInstalledIntegration that also
// reports unread, a step that could not be read, when held is nil: the
// image was then neither admitted nor refused.
func (d *applicationDirectory) admitInstalledIntegrationRead(ctx context.Context, found integrationFound, program string) (held *heldApplicationManifest, next bool, unread error) {
	held, ok, unread := d.admitIntegrationImageRead(ctx, found, program)
	if !ok {
		return nil, true, unread
	}
	if found.replaces {
		// The image that registers is the one compared: held from here
		// to the registration, with the authority and version read again.
		version, versioned, unread := integrationCopyVersion(ctx, held)
		if err := errors.Join(unread, integrationCopyTrusted(ctx, held)); err != nil || !versioned || version.Compare(found.above) <= 0 {
			slog.Warn("applications: the account copy changed after the version rule chose it; it does not take the app's name",
				"program", program, "version", versionText(version, versioned), "machine_version", found.above.String(), "error", err)
			_ = held.Close()
			return nil, false, unread
		}
	}
	// An integration's name is protected: it takes over the name and its
	// rules only from an image this runtime trusts (condition 4).
	if err := d.protectedNameAdmits(ctx, held, program, filepath.Base(found.folder)); err != nil {
		slog.Warn("applications: installed integration not admitted; its image does not hold the app's name", "program", program, "error", err)
		_ = held.Close()
		return nil, false, nil
	}
	return held, false, nil
}

// integrationNameDenied is why the person turned name down, or "": they
// removed the name, or answered Never allow to its receive.
func (d *applicationDirectory) integrationNameDenied(ctx context.Context, name string, to rights.Subject, install integrationInstall) string {
	if d.nameRefused != nil {
		if refused, err := d.nameRefused(ctx, name, to.Account); err != nil {
			return "rights unreadable: " + err.Error()
		} else if refused {
			return "never_allow"
		}
	}
	if !d.lock(ctx) {
		return "unavailable"
	}
	defer d.unlock()
	if d.v3 == nil {
		return ""
	}
	all, err := d.v3.readRemovals(ctx)
	if err != nil {
		return "removal records unreadable"
	}
	record, removed := removalMatch(all, name, applicationV3ManifestFile{Source: applicationV3Source{Program: to.Program}})
	if !removed {
		return ""
	}
	// A new install turns the app on again in the account that ran its
	// installer. Every other account, and every repair or upgrade, which
	// keep the install, keeps the person's Turn off. A Turn off recorded
	// before installs carried an id stays off against any install.
	if install.Install == "" || record.Install == "" || record.Install == install.Install || !install.installedBy(d.owner) {
		return "removed"
	}
	if err := d.v3.editRemovals(ctx, func(all *applicationRemovals) error {
		all.Removals = slices.DeleteFunc(all.Removals, func(r applicationRemoval) bool { return r.Application == name })
		return nil
	}); err != nil {
		return "removal records unwritable"
	}
	if err := d.dropHeldEnrollmentPlacesLocked(ctx, name); err != nil {
		slog.Warn("applications: a reinstalled app's held enrollment places stay", "app", name, "error", err)
	}

	slog.Info("applications: a new install turned the app on again for the account that installed it", "app", name, "install", install.Install)
	return ""
}

// integrationInstallOf is the install record of name's folder under the
// machine root, else under the account root, or none.
func (d *applicationDirectory) integrationInstallOf(name string) integrationInstall {
	if name == "" || filepath.Base(name) != name {
		return integrationInstall{}
	}
	if root := integrationMachineRoot(); root != "" {
		if r, ok := readIntegrationInstall(filepath.Join(root, name), true); ok {
			return r
		}
	}
	if root := integrationAccountRoot(); root != "" {
		r, _ := readIntegrationInstall(filepath.Join(root, name), false)
		return r
	}
	return integrationInstall{}
}

// takeOverLegacyName removes the legacy descriptor of name when it names a
// program other than the installed image program, and returns that
// program, or "" when no other legacy entry holds name. The holder's rules
// already moved to the installed image through takeOverName.
func (d *applicationDirectory) takeOverLegacyName(ctx context.Context, name, program string) (string, *legacyEnrollment, error) {
	if !d.lock(ctx) {
		return "", nil, ctx.Err()
	}
	defer d.unlock()
	held, ok := d.descriptors[name]
	if !ok || samePrograms(held.Program, program) {
		// A takeover that stopped before the installed image's registration
		// carried the enrollment left its note.
		e, err := d.takeoverNoteLocked(ctx, name, program)
		if err != nil {
			return "", nil, err
		}
		if e != nil {
			slog.Info("applications: an unfinished takeover of the legacy entry resumes", "app", name, "from", e.mark.Program, "to", program)
			return e.mark.Program, e, nil
		}
		return "", nil, nil
	}
	if samePrograms(held.Program, program) {
		return "", nil, nil
	}
	// Only an older per-account copy of this helper gives way.
	config, err := layout.SetupConfig()
	if err != nil {
		return "", nil, err
	}
	legacy := name
	if runtime.GOOS == "windows" {
		legacy += ".exe"
	}
	if !identity.SameSubjectProgram(held.Program, filepath.Join(config, "agent-integrations", legacy)) {
		slog.Info("applications: the legacy entry of an installed integration's name is not its per-account copy; it stays",
			"app", name, "program", held.Program)
		return "", nil, nil
	}
	// While a process runs from the copy, the legacy entry and its grants
	// stay for it, and the takeover waits.
	if d.legacyCopyRuns(ctx, name, held.Program) {
		return "", nil, nil
	}
	// The legacy entry's enrollment is read before the entry goes; the
	// installed image's registration carries it.
	enrolled := d.readLegacyEnrollmentLocked(ctx, name)
	if enrolled == nil {
		slog.Info("applications: the legacy entry carries no enrollment", "app", name)
	} else if err := d.writeTakeoverNoteLocked(ctx, enrolled, program); err != nil {
		return "", nil, fmt.Errorf("noting the legacy enrollment for the takeover: %w", err)
	}
	if err := takeoverStep("noted"); err != nil {
		return "", nil, err
	}
	if outcome, err := d.removeLocked(withIntegrationNameCarried(ctx, name), name); outcome != facade.ApplicationOutcomeApplied {
		return "", nil, fmt.Errorf("removing the legacy entry: %s: %w", outcome, err)
	} else if err != nil {
		slog.Warn("applications: the legacy entry's records stayed", "app", name, "error", err)
	}
	if err := takeoverStep("removed"); err != nil {
		return "", nil, err
	}
	slog.Info("applications: installed integration replaced the legacy entry of its name", "app", name, "from", held.Program, "to", program)
	return held.Program, enrolled, nil
}

// admitIntegrationImage holds program's image and reports whether it may
// register as found's app: its embedded application manifest names the
// folder, no other account may change the image or a folder above it, and an
// image in the account folder carries a signature. The
// caller closes the hold after registering, so the image registration reads
// is the one admitted here.
func (d *applicationDirectory) admitIntegrationImage(ctx context.Context, found integrationFound, program string) (*heldApplicationManifest, bool) {
	held, ok, _ := d.admitIntegrationImageRead(ctx, found, program)
	return held, ok
}

// admitIntegrationImageRead is admitIntegrationImage that also reports
// unread when the folder chain could not be read: the image was then
// neither admitted nor refused.
func (d *applicationDirectory) admitIntegrationImageRead(ctx context.Context, found integrationFound, program string) (*heldApplicationManifest, bool, error) {
	held, err := openSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		slog.Warn("applications: integration program's manifest unreadable", "program", program, "error", err)
		if errors.Is(err, errFolderChainUnread) {
			return nil, false, err
		}
		return nil, false, nil
	}
	v, _, err := d.v3.decode(held.Bytes, identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)), held)
	if err != nil || v.Name != filepath.Base(found.folder) {
		slog.Warn("applications: integration program's manifest names another app", "program", program,
			"app", v.Name, "folder", filepath.Base(found.folder), "error", err)
		_ = held.Close()
		return nil, false, nil
	}
	if err := heldIntegrationChain(held); err != nil {
		slog.Warn("applications: integration another account may change not registered", "program", program, "error", err)
		_ = held.Close()
		return nil, false, chainUnread(err)
	}
	if found.machine {
		if err := integrationMachineCheck(program); err != nil {
			slog.Warn("applications: integration in a machine folder an administrator does not own alone not registered", "program", program, "error", err)
			_ = held.Close()
			return nil, false, nil
		}
	}
	if found.signed && !heldSigned(held) {
		if err := accountPackageAdmitted(ctx, held); err != nil {
			cause := "it is unsigned, and no OpenAbstractions release signature or package catalog vouches for it"
			if errors.Is(err, errNeedsNewerCore) {
				cause = errNeedsNewerCore.Error()
			}
			slog.Warn("applications: unsigned integration in the account folder not registered", "program", program, "cause", cause, "error", err)
			_ = held.Close()
			return nil, false, nil
		}
	}
	return held, true, nil
}

// registeredPrograms is each applications@3 entry's registered program by name.
func (d *applicationDirectory) registeredPrograms(ctx context.Context) map[string]string {
	if !d.lock(ctx) {
		return nil
	}
	defer d.unlock()
	out := map[string]string{}
	for name, f := range d.v3.files {
		out[name] = f.Source.Program
	}
	return out
}

// registeredRevisions names each entry's current revision.
func (d *applicationDirectory) registeredRevisions(ctx context.Context) map[string]string {
	if !d.lock(ctx) {
		return nil
	}
	defer d.unlock()
	out := map[string]string{}
	for name, e := range d.v3.entries {
		out[name] = e.Revision
	}
	return out
}

func programRegistered(registered map[string]string, program string) bool {
	for _, p := range registered {
		if samePrograms(p, program) {
			return true
		}
	}
	return false
}

// removeUninstalledIntegration removes the entry name while it is still the
// entry of revision, names program, and its folder is still missing: an update
// can put the folder back after discovery saw it gone. The app's rights rows
// and image pins stay; a reinstall that stands again gets them back.
func (d *applicationDirectory) removeUninstalledIntegration(ctx context.Context, name, program, revision string) error {
	defer d.settleAgentAdmissionChange(ctx)()
	changed := false
	defer func() {
		if changed {
			d.registrationChanged(ctx)
		}
	}()
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]facade.ApplicationDescriptor) error {
		e, ok := d.v3.entries[name]
		if !ok || e.Revision != revision || !samePrograms(d.v3.files[name].Source.Program, program) || e.LegacyJoin.Commit != "" {
			return nil
		}
		if _, err := os.Lstat(filepath.Dir(program)); !errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if e.servesApplication(name) {
			if err := d.retireAgentUpdateMemberLocked(ctx, name, legacy); err != nil {
				return err
			}
		}
		next := maps.Clone(d.v3.entries)
		delete(next, name)
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		delete(d.v3.files, name)
		_ = os.Remove(d.v3.filePath(e.FileRevision))
		changed = true
		return d.projectApplicationV3Locked(legacy)
	})
	if changed {
		d.generations[name]++
		d.notifyLocked()
		if d.v3Changed != nil {
			d.v3Changed(name, "")
		}
	}
	return err
}

// followIntegrationDiscovery runs a discovery pass at start and on each change
// signal of the integration roots. Discovery registers only; an integration's
// holds come from the person's Connect. Until a root exists its parent is
// watched for the root's arrival. Nothing polls.
func (d *applicationDirectory) followIntegrationDiscovery(ctx context.Context) {
	worker := watch.NewRecheck(ctx, 0, d.discoverIntegrations)
	d.integrationRecheck = worker.Request
	slog.Info("applications: integration discovery follows", "machine", integrationMachineRoot(), "account", integrationAccountRoot())
	worker.Request()
	for _, root := range []string{integrationMachineRoot(), integrationAccountRoot(), integrationAppsRoot()} {
		if root != "" {
			go followIntegrationRoot(ctx, root, worker)
		}
	}
}

// integrationWatchArmed hears each folder list once its watch is armed;
// tests replace it.
var integrationWatchArmed = func([]string) {}

// integrationWatch arms the watch of folders; tests replace it.
var integrationWatch = func(folders []string) (*watch.DirSource, error) { return watch.NewDirSource(folders, nil, 0) }

func followIntegrationRoot(ctx context.Context, root string, worker *watch.Recheck) {
	for ctx.Err() == nil {
		folders := integrationWatchFolders(root)
		source, err := integrationWatch(folders)
		if err != nil {
			slog.Warn("applications: integrations folder not watched; integrations register at the next start", "folders", folders, "error", err)
			return
		}
		// A folder that arrived between the listing and the watch raises no
		// signal, so the listing is read again under the watch.
		if rearm, _ := integrationChange(root, folders); rearm {
			_ = source.Close()
			continue
		}
		integrationWatchArmed(folders)
		worker.Request()
		rearm := awaitIntegrationChanges(ctx, source, folders, root, worker)
		ended := source.Err()
		_ = source.Close()
		if !rearm {
			if ended != nil && ctx.Err() == nil {
				slog.Warn("applications: integrations folder no longer watched", "folders", folders, "error", fmt.Sprint(ended))
			}
			return
		}
	}
}

// integrationWatchFolders is what to watch for root: the root and each
// integration folder in it, since an installer writes the helper inside its
// folder after creating it. Until the root exists, its nearest existing
// ancestor is watched for its arrival.
func integrationWatchFolders(root string) []string {
	folder := root
	for {
		if _, err := os.Lstat(folder); !errors.Is(err, fs.ErrNotExist) {
			break
		}
		parent := filepath.Dir(folder)
		if parent == folder {
			break
		}
		folder = parent
	}
	folders := []string{folder}
	if folder != root {
		return folders
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if e.IsDir() && e.Type()&os.ModeSymlink == 0 {
			folders = append(folders, filepath.Join(root, e.Name()))
		}
	}
	return folders
}

// awaitIntegrationChanges requests a pass at each change of the watched
// folders. It reports true when the folders to watch changed: the root or an
// integration folder appeared or went. The caller's re-arm requests that pass.
func awaitIntegrationChanges(ctx context.Context, source *watch.DirSource, folders []string, root string, worker *watch.Recheck) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case _, open := <-source.Changes():
			if !open {
				return ctx.Err() == nil && errors.Is(source.Err(), watch.ErrRootGone)
			}
			rearm, pass := integrationChange(root, folders)
			if rearm {
				return true
			}
			if pass {
				worker.Request()
			}
		}
	}
}

// integrationChange decides what a change signal of folders means for root.
// rearm reports that the folders to watch changed. pass reports a change
// inside the existing root. A change of an ancestor watched until the root
// appears asks for no pass: the root is still missing and holds nothing.
func integrationChange(root string, folders []string) (rearm, pass bool) {
	if !slices.Equal(integrationWatchFolders(root), folders) {
		return true, false
	}
	return false, len(folders) > 0 && folders[0] == root
}

type integrationNameCarriedKey struct{}

// withIntegrationNameCarried marks ctx as the takeover of name's legacy
// entry by its installed integration: the entry goes and the name stays.
func withIntegrationNameCarried(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, integrationNameCarriedKey{}, name)
}

// integrationNameCarried reports whether ctx removes name's entry for its
// installed integration.
func integrationNameCarried(ctx context.Context, name string) bool {
	carried, _ := ctx.Value(integrationNameCarriedKey{}).(string)
	return carried != "" && carried == name
}

// takeoverUnfinished reports whether a takeover of name's legacy entry by
// program stopped before the installed image's registration carried the
// person's enrollment.
func (d *applicationDirectory) takeoverUnfinished(ctx context.Context, name, program string) bool {
	if !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	e, err := d.takeoverNoteLocked(ctx, name, program)
	return e != nil || err != nil
}

// takeUnheldName gives the admitted, chosen image to the name nobody holds,
// when connect.json names this account as the one that installed it and the
// app is not turned off. The caller has already found no Never allow or
// removal of the name (integrationNameDenied) and checked the held image's
// folder chain. A machine copy's name is answered by its folder in Rights.
func (d *applicationDirectory) takeUnheldName(ctx context.Context, name string, subject rights.Subject, found integrationFound) error {
	if found.machine || d.grantUnheldName == nil {
		return nil
	}
	if found.install.Install == "" || !found.install.installedBy(d.owner) || d.turnedOff(ctx, name) {
		return nil
	}
	if _, err := d.grantUnheldName(ctx, name, subject); err != nil {
		return err
	}
	return nil
}

// installedNameForSelf runs discovery's admission of name's chosen installed
// copy for program, when program registers itself before a discovery pass
// has: the same held image, folder chain and name checks, then
// takeUnheldName. It reports an error when a step could not be read; the
// registration then waits for the next pass and opens no question.
func (d *applicationDirectory) installedNameForSelf(ctx context.Context, name, program string) error {
	if d.grantUnheldName == nil {
		return nil
	}
	chosen, unread := d.chooseIntegrationCopies(ctx, installedIntegrations())
	d.recheckAfterUnread(ctx, unread)
	for _, found := range chosen {
		if found.machine || filepath.Base(found.folder) != name || !slices.ContainsFunc(found.programs, func(p string) bool { return samePrograms(p, program) }) {
			continue
		}
		held, _, unread := d.admitInstalledIntegrationRead(ctx, found, program)
		if held == nil {
			return unread
		}
		defer held.Close()
		subject := rights.Subject{Account: d.owner, Program: identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))}
		if err := heldIntegrationChain(held); err != nil {
			return chainUnread(err)
		}
		switch reason := d.integrationNameDenied(ctx, name, subject, found.install); {
		case reason == "":
		case reason == "never_allow" || reason == "removed":
			return nil
		default:
			return errors.New("applications: " + reason)
		}
		return d.takeUnheldName(ctx, name, subject, found)
	}
	return nil
}

// errFolderChainUnread marks a folder chain check that could not be read:
// the file was neither admitted nor refused.
var errFolderChainUnread = errors.New("the folder chain could not be read")

// chainUnread is err from a folder chain check, marked errFolderChainUnread,
// when the chain could not be read, or nil when the chain was read and
// another account may change it.
func chainUnread(err error) error {
	if err == nil || errors.Is(err, privatedir.ErrNotPrivate) {
		return nil
	}
	return fmt.Errorf("%w: %w", errFolderChainUnread, err)
}
