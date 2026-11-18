package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
	watch "github.com/openabstractions/abstraction-watch/go"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// integrationAppsRoot is the account's folder of OpenAbstractions app
// packages. A package there can carry a piece an integration's connection
// reads, so a change in it runs a discovery pass, and that pass checks again
// each app whose last check did not connect it. Tests replace it.
var integrationAppsRoot = func() string {
	if root := oasetup.IntegrationAccountRoot(); root != "" {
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
	oasetup.IntegrationMachineRoot = func() string { return root }
	oasetup.IntegrationAccountRoot = func() string { return "" }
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
func (d *applicationDirectory) installedIntegrationFound(name string) (oasetup.IntegrationFound, bool) {
	want, valid := applicationNameKey(name)
	if !valid {
		return oasetup.IntegrationFound{}, false
	}
	for _, found := range oasetup.InstalledIntegrations() {
		if held, ok := folderApplicationName(found.Folder); ok && held == want {
			return found, true
		}
	}
	return oasetup.IntegrationFound{}, false
}

// underIntegrationRoot reports the integration folder that holds program, when
// program lies one level below an integration root.
func underIntegrationRoot(program string) (string, bool) {
	for _, root := range []string{oasetup.IntegrationMachineRoot(), oasetup.IntegrationAccountRoot()} {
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
	discoveryStep(ctx, "read the registered integrations")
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
		discoveryStep(ctx, "remove the uninstalled "+name)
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
	discoveryStep(ctx, "read the Turn off records")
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
	discoveryStep(ctx, "read the installed integrations")
	chosen, unread := d.chooseIntegrationCopies(ctx, oasetup.InstalledIntegrations())
	for _, found := range chosen {
		discoveryStep(ctx, "register "+filepath.Base(found.Folder))
		if d.registerIntegration(ctx, registered, found) {
			unread = true
		}
		discoveryStep(ctx, "enroll "+filepath.Base(found.Folder))
		d.enrollByInstall(ctx, filepath.Base(found.Folder), found)
	}
	discoveryStep(ctx, "ask again after an unread registration")
	d.recheckAfterUnread(ctx, unread)
	if d.afterDiscovery != nil {
		// Each connection check keeps its own budget (checkWithin).
		discoveryChecks(ctx)
		d.afterDiscovery(ctx)
	}
}

// discoveryPass is one pass of the discovery worker. It waits for
// discoverIntegrations while each step of it ends within startCheckBudget;
// the connection checks keep their own budgets. A step still running past
// that budget is left to finish alone, with one log line naming it: the
// worker takes the next request at once, and while that step runs each
// later pass makes only the connection checks.
func (d *applicationDirectory) discoveryPass(ctx context.Context) {
	if d.discoveryHeld.Load() {
		if d.afterDiscovery != nil {
			d.afterDiscovery(ctx)
		}
		return
	}
	steps := &discoverySteps{moved: make(chan struct{})}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		d.discoverIntegrations(context.WithValue(ctx, discoveryStepsKey{}, steps))
	}()
	for {
		step, moved, timed := steps.current()
		var due <-chan time.Time
		var timer *time.Timer
		if timed {
			timer = time.NewTimer(startCheckBudget)
			due = timer.C
		}
		select {
		case <-ended:
			stopTimer(timer)
			return
		case <-moved:
			stopTimer(timer)
			continue
		case <-due:
		}
		slog.Warn("applications: a discovery step did not end within its budget; later passes make the connection checks without waiting for it",
			"step", step, "budget", startCheckBudget)
		d.discoveryHeld.Store(true)
		go func() {
			<-ended
			d.discoveryHeld.Store(false)
		}()
		return
	}
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

// discoverySteps is the step a discovery pass stands in. Each new step
// closes moved and gives it a new channel; a step without a time of its own
// is untimed.
type discoverySteps struct {
	mu    sync.Mutex
	step  string
	timed bool
	moved chan struct{}
}

type discoveryStepsKey struct{}

func (s *discoverySteps) enter(step string, timed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.step, s.timed = step, timed
	close(s.moved)
	s.moved = make(chan struct{})
}

func (s *discoverySteps) current() (string, <-chan struct{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.step, s.moved, s.timed && s.step != ""
}

// discoveryStep records that the pass of ctx begins step.
func discoveryStep(ctx context.Context, step string) {
	if s, ok := ctx.Value(discoveryStepsKey{}).(*discoverySteps); ok {
		s.enter(step, true)
	}
}

// discoveryChecks records that the pass of ctx begins its connection
// checks, which keep their own budgets.
func discoveryChecks(ctx context.Context) {
	if s, ok := ctx.Value(discoveryStepsKey{}).(*discoverySteps); ok {
		s.enter("the connection checks", false)
	}
}

// chooseIntegrationCopies keeps one folder per app when both the machine root
// and the account root hold one: the copy whose program has the higher version
// of its own, and the machine copy at equal versions or when either has none.
// An account copy counts only by accountCopyCounts: this runtime's authority
// for one of our names, the machine copy's publisher for another maker's. The
// other copy does not register, so its program connects without the app's
// name, and one log line says so. unread reports versions that could not be
// read now.
func (d *applicationDirectory) chooseIntegrationCopies(ctx context.Context, found []oasetup.IntegrationFound) (chosen []oasetup.IntegrationFound, unread bool) {
	machine := map[string]int{}
	for i, f := range found {
		if f.Machine {
			machine[filepath.Base(f.Folder)] = i
		}
	}
	dropped := map[int]bool{}
	for i, f := range found {
		if f.Machine {
			continue
		}
		name := filepath.Base(f.Folder)
		m, ok := machine[name]
		if !ok {
			continue
		}
		var holder oasetup.PublisherHolder
		machineVersion, machineVersioned, machineErr := d.integrationFolderVersion(ctx, found[m], func(held *oasetup.HeldApplicationManifest) error {
			holder.Maker, holder.Signed = codePublisher(held.Code, held.Proof)
			holder.Program, holder.Machine = applicationV3HeldProgram(held), true
			return nil
		})
		accountVersion, accountVersioned, accountErr := d.integrationFolderVersion(ctx, f, func(held *oasetup.HeldApplicationManifest) error {
			return accountCopyCounts(ctx, name, held, holder)
		})
		if err := errors.Join(machineErr, accountErr); err != nil {
			// Neither copy is chosen this pass; registrations stay as they
			// are, and the next discovery reads the versions again.
			dropped[m], dropped[i], unread = true, true, true
			slog.Warn("applications: the versions of an integration's two copies could not be read now; neither copy changes this pass", "app", name,
				"error", err)
			continue
		}
		if product.AccountCopyHoldsName(machineVersion, machineVersioned, accountVersion, accountVersioned) {
			dropped[m] = true
			found[i].Replaces, found[i].Above, found[i].Holder = true, machineVersion, holder
			slog.Info("applications: the account copy of an integration is newer; the machine copy connects without the app's name", "app", name,
				"used", f.Folder, "unused", found[m].Folder, "used_version", accountVersion.String(), "unused_version", versionText(machineVersion, machineVersioned))
			continue
		}
		dropped[i] = true
		slog.Info("applications: the machine copy of an integration is used; the account copy connects without the app's name", "app", name,
			"used", found[m].Folder, "unused", f.Folder, "used_version", versionText(machineVersion, machineVersioned), "unused_version", versionText(accountVersion, accountVersioned))
	}
	for i, f := range found {
		if !dropped[i] {
			f.Chosen = true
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
// folder's app admits, if it has one, and that counts answers nil for. A
// version, an admission or a counts answer not read now answers its cause:
// such a copy neither wins nor loses this pass.
func (d *applicationDirectory) integrationFolderVersion(ctx context.Context, found oasetup.IntegrationFound, counts func(*oasetup.HeldApplicationManifest) error) (identity.FileVersion, bool, error) {
	for _, program := range found.Programs {
		held, ok, unread := d.admitIntegrationImageRead(ctx, found, program)
		if unread != nil {
			return identity.FileVersion{}, false, unread
		}
		if !ok {
			continue
		}
		if err := counts(held); err != nil {
			if copyCountNotRead(err) {
				_ = held.Close()
				return identity.FileVersion{}, false, err
			}

			slog.Info("applications: an account copy that does not hold the app's name does not count against the machine copy",
				"program", program, "error", err)
			_ = held.Close()
			continue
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
func (d *applicationDirectory) followReplacedIntegration(ctx context.Context, found oasetup.IntegrationFound, program string) {
	name := filepath.Base(found.Folder)
	if !d.lock(ctx) {
		return
	}
	f, known := d.v3.files[name]
	d.unlock()
	if !known || !oasetup.SamePrograms(f.Source.Program, program) {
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
	chosen, unread := d.chooseIntegrationCopies(ctx, oasetup.InstalledIntegrations())
	d.recheckAfterUnread(ctx, unread)
	for _, found := range chosen {
		if filepath.Base(found.Folder) != name {
			continue
		}
		for _, program := range found.Programs {
			d.followReplacedIntegration(ctx, found, program)
		}
	}
}

// registerIntegration registers the image in found whose manifest names the
// folder's app, unless that image is already registered.
func (d *applicationDirectory) registerIntegration(ctx context.Context, registered map[string]string, found oasetup.IntegrationFound) (unread bool) {
	for _, program := range found.Programs {
		if programRegistered(registered, program) && !d.takeoverUnfinished(ctx, filepath.Base(found.Folder), program) {
			d.followReplacedIntegration(ctx, found, program)
			return false
		}
	}
	for _, program := range found.Programs {
		held, next := d.admitInstalledIntegration(ctx, found, program)
		if held == nil {
			if next {
				continue
			}
			return false
		}
		subject := rights.Subject{Account: d.owner, Program: identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))}
		regCtx := ctx
		// An unsigned account image of another maker's name is one exact
		// file: it takes no holder's rules and no unheld permit. While a
		// publisher or a machine copy holds the name it is not admitted;
		// otherwise it registers through the person's question.
		ownFile := !found.Machine && !oasetup.HeldSigned(held) && !ourName(filepath.Base(found.Folder))
		if found.Chosen && d.takeOverName != nil && !ownFile && !found.Machine && !ourName(filepath.Base(found.Folder)) {
			// The name's rules move only from a holder of this image's
			// publisher; any other holder leaves them, and the image asks.
			same, err := d.holderOfSamePublisher(ctx, filepath.Base(found.Folder), subject, held)
			if err != nil {
				slog.Warn("applications: the holder of an installed integration's name could not be read now; it waits for the next pass", "app", filepath.Base(found.Folder), "program", program, "error", err)
				_ = held.Close()
				return
			}
			if !same {
				slog.Info("applications: the name's holder is of another publisher or unsigned; the account copy registers through the person's question", "app", filepath.Base(found.Folder), "program", program)
				ownFile = true
			}
		}
		if found.Chosen && d.takeOverName != nil && !ownFile {
			name := filepath.Base(found.Folder)
			if reason := d.integrationNameDenied(ctx, name, subject, found.Install); reason != "" {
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
			from, err := d.takeOverName(takeoverImageContext(ctx, held), name, subject)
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
				if prior, ok := registered[name]; ok && !oasetup.SamePrograms(prior, program) {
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
	slog.Warn("applications: no program in the integration folder names its app", "folder", found.Folder)
	return false
}

// admitInstalledIntegration holds program of found when the runtime trusts
// it with the folder's app name, as registration and Turn off's removal
// both require: its manifest names the app, the folder's own trust holds,
// an account copy chosen over a machine copy still exceeds its version, and
// the image holds the app's protected name. held is nil when it does not;
// next then reports whether another program of the folder may be tried.
func (d *applicationDirectory) admitInstalledIntegration(ctx context.Context, found oasetup.IntegrationFound, program string) (held *oasetup.HeldApplicationManifest, next bool) {
	held, next, _ = d.admitInstalledIntegrationRead(ctx, found, program)
	return held, next
}

// admitInstalledIntegrationRead is admitInstalledIntegration that also
// reports unread, a step that could not be read, when held is nil: the
// image was then neither admitted nor refused.
func (d *applicationDirectory) admitInstalledIntegrationRead(ctx context.Context, found oasetup.IntegrationFound, program string) (held *oasetup.HeldApplicationManifest, next bool, unread error) {
	held, ok, unread := d.admitIntegrationImageRead(ctx, found, program)
	if !ok {
		return nil, true, unread
	}
	if found.Replaces {
		// The image that registers is the one compared: held from here
		// to the registration, with the authority and version read again.
		version, versioned, unread := integrationCopyVersion(ctx, held)
		if err := errors.Join(unread, accountCopyCounts(ctx, filepath.Base(found.Folder), held, found.Holder)); err != nil || !versioned || version.Compare(found.Above) <= 0 {
			slog.Warn("applications: the account copy changed after the version rule chose it; it does not take the app's name",
				"program", program, "version", versionText(version, versioned), "machine_version", found.Above.String(), "error", err)
			_ = held.Close()
			return nil, false, unread
		}
	}
	// An integration's name is protected: it takes over the name and its
	// rules only from an image this runtime trusts (condition 4).
	if err := d.protectedNameAdmits(ctx, held, program, filepath.Base(found.Folder)); err != nil {
		slog.Warn("applications: installed integration not admitted; its image does not hold the app's name", "program", program, "error", err)
		_ = held.Close()
		return nil, false, nil
	}
	return held, false, nil
}

// integrationNameDenied is why the person turned name down, or "": they
// removed the name, or answered Never allow to its receive.
func (d *applicationDirectory) integrationNameDenied(ctx context.Context, name string, to rights.Subject, install oasetup.IntegrationInstall) string {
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
	// A record in the person's own folder keeps the Turn off whatever
	// program it places; the person turns the app on on the Apps page.
	if install.Own {
		return "removed"
	}
	// A new machine install turns the app on again in the account that ran
	// its installer. Every other account, and every repair or upgrade, which
	// keep the install, keeps the person's Turn off. A Turn off recorded
	// before installs carried an id stays off against any install.
	if install.Install == "" || record.Install == "" || record.Install == install.Install || !install.InstalledByAccount(d.owner) {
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
func (d *applicationDirectory) integrationInstallOf(name string) oasetup.IntegrationInstall {
	if name == "" || filepath.Base(name) != name {
		return oasetup.IntegrationInstall{}
	}
	if root := oasetup.IntegrationMachineRoot(); root != "" {
		if r, ok := oasetup.ReadIntegrationInstall(filepath.Join(root, name), true); ok {
			return r
		}
	}
	if root := oasetup.IntegrationAccountRoot(); root != "" {
		r, _ := oasetup.ReadIntegrationInstall(filepath.Join(root, name), false)
		return r
	}
	return oasetup.IntegrationInstall{}
}

// takeOverLegacyName removes the legacy descriptor of name when it names a
// program other than the installed image program, and returns that
// program, or "" when no other legacy entry holds name. The holder's rules
// already moved to the installed image through takeOverName. It goes with
// the first release that no longer updates from 0.9.0.
func (d *applicationDirectory) takeOverLegacyName(ctx context.Context, name, program string) (string, *legacyEnrollment, error) {
	if !d.lock(ctx) {
		return "", nil, ctx.Err()
	}
	defer d.unlock()
	held, ok := d.descriptors[name]
	if !ok || oasetup.SamePrograms(held.Program, program) {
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
	if oasetup.SamePrograms(held.Program, program) {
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
func (d *applicationDirectory) admitIntegrationImage(ctx context.Context, found oasetup.IntegrationFound, program string) (*oasetup.HeldApplicationManifest, bool) {
	held, ok, _ := d.admitIntegrationImageRead(ctx, found, program)
	return held, ok
}

// admitIntegrationImageRead is admitIntegrationImage that also reports
// unread when the folder chain could not be read: the image was then
// neither admitted nor refused.
func (d *applicationDirectory) admitIntegrationImageRead(ctx context.Context, found oasetup.IntegrationFound, program string) (*oasetup.HeldApplicationManifest, bool, error) {
	held, err := oasetup.OpenSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		slog.Warn("applications: integration program's manifest unreadable", "program", program, "error", err)
		if errors.Is(err, oasetup.ErrFolderChainUnread) || errors.Is(err, oasetup.ErrTrustNotRead) {
			return nil, false, err
		}
		return nil, false, nil

	}
	v, _, err := d.v3.decode(held.Bytes, identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)), held)
	if err != nil || v.Name != filepath.Base(found.Folder) {
		slog.Warn("applications: integration program's manifest names another app", "program", program,
			"app", v.Name, "folder", filepath.Base(found.Folder), "error", err)
		_ = held.Close()
		return nil, false, nil
	}
	if err := heldIntegrationChain(held); err != nil {
		slog.Warn("applications: integration another account may change not registered", "program", program, "error", err)
		_ = held.Close()
		return nil, false, oasetup.ChainUnread(err)
	}
	if found.Machine {
		if err := integrationMachineCheck(program); err != nil {
			slog.Warn("applications: integration in a machine folder an administrator does not own alone not registered", "program", program, "error", err)
			_ = held.Close()
			return nil, false, nil
		}
	}
	if found.Signed && !oasetup.HeldSigned(held) {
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
		if oasetup.SamePrograms(p, program) {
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
	// A release that fails keeps the entry; the next discovery pass tries
	// again.
	if _, err := d.releaseAllowsBeforeRemoval(ctx, name, func() string {
		if d.v3 == nil {
			return ""
		}
		e, ok := d.v3.entries[name]
		if !ok || e.Revision != revision || !oasetup.SamePrograms(d.v3.files[name].Source.Program, program) || e.LegacyJoin.Commit != "" {
			return ""
		}
		if _, err := os.Lstat(filepath.Dir(program)); !errors.Is(err, fs.ErrNotExist) {
			// A folder that reads, or reads with an error, is no removal.
			return ""
		}
		return program
	}); err != nil {
		return err
	}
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
		if !ok || e.Revision != revision || !oasetup.SamePrograms(d.v3.files[name].Source.Program, program) || e.LegacyJoin.Commit != "" {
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
	worker := watch.NewRecheck(ctx, 0, d.discoveryPass)
	d.integrationRecheck = worker.Request
	slog.Info("applications: integration discovery follows", "machine", oasetup.IntegrationMachineRoot(), "account", oasetup.IntegrationAccountRoot())
	worker.Request()
	for _, root := range []string{oasetup.IntegrationMachineRoot(), oasetup.IntegrationAccountRoot(), integrationAppsRoot()} {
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
func (d *applicationDirectory) takeUnheldName(ctx context.Context, name string, subject rights.Subject, found oasetup.IntegrationFound) error {
	if found.Machine || d.grantUnheldName == nil {
		return nil
	}
	if found.Install.Install == "" || !found.Install.InstalledByAccount(d.owner) || d.turnedOff(ctx, name) {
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
	chosen, unread := d.chooseIntegrationCopies(ctx, oasetup.InstalledIntegrations())
	d.recheckAfterUnread(ctx, unread)
	for _, found := range chosen {
		if found.Machine || filepath.Base(found.Folder) != name || !slices.ContainsFunc(found.Programs, func(p string) bool { return oasetup.SamePrograms(p, program) }) {
			continue
		}
		held, _, unread := d.admitInstalledIntegrationRead(ctx, found, program)
		if held == nil {
			return unread
		}
		defer held.Close()
		if !oasetup.HeldSigned(held) && !ourName(name) {
			// One exact file: the person's question decides its name.
			return nil
		}
		subject := rights.Subject{Account: d.owner, Program: identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))}
		if err := heldIntegrationChain(held); err != nil {
			return oasetup.ChainUnread(err)
		}
		switch reason := d.integrationNameDenied(ctx, name, subject, found.Install); {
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

// copyCountNotRead reports a counts answer for an account copy that could not
// be read now: a holder, publisher or signer not read, or this runtime's own
// authority not held now. A definite refusal answers false.
func copyCountNotRead(err error) bool {
	return errors.Is(err, oasetup.ErrTrustNotRead) || errors.Is(err, errRuntimeAuthorityNotRead) || transientTrustCause(err)
}

// errRuntimeAuthorityNotRead marks a trust check that could not hold this
// runtime's own image now.
var errRuntimeAuthorityNotRead = errors.New("this runtime's authority could not be read now")
