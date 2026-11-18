package main

import (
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

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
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
	integrationAccountRoot = func() string {
		if runtime.GOOS != "windows" {
			return ""
		}
		local, _, err := layout.WindowsAccountFolders(layout.Current())
		if err != nil {
			return ""
		}
		return filepath.Join(local, "Programs", "OpenAbstractions", "integrations")
	}
)

// integrationFound is one integration folder and the program images in it,
// one of which may name the folder's app. signed is set for a folder under
// the user-writable account root.
type integrationFound struct {
	folder   string
	programs []string
	signed   bool
	machine  bool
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
			found = append(found, integrationFound{folder: dir, programs: programs, signed: signed, machine: machine})
		}
	}
	read(integrationMachineRoot(), false, true)
	read(integrationAccountRoot(), true, false)
	return found
}

// integrationPrograms are the regular program files directly in dir.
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
	}
	for _, found := range installedIntegrations() {
		d.registerIntegration(ctx, registered, found)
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
func (d *applicationDirectory) holdDuringInstallerTransaction(ctx context.Context, name, folder string, wait <-chan error) {
	d.integrationUpdateWaitsMu.Lock()
	if d.integrationUpdateWaits == nil {
		d.integrationUpdateWaits = map[string]<-chan error{}
	}
	if _, waiting := d.integrationUpdateWaits[name]; waiting {
		d.integrationUpdateWaitsMu.Unlock()
		return
	}
	d.integrationUpdateWaits[name] = wait
	d.integrationUpdateWaitsMu.Unlock()
	slog.Info("applications: integration folder missing during a Windows Installer transaction; the registration stays until the transaction ends", "app", name, "folder", folder)
	go func() {
		cause, ended := <-wait
		d.integrationUpdateWaitsMu.Lock()
		if d.integrationUpdateWaits[name] == wait {
			delete(d.integrationUpdateWaits, name)
		}
		d.integrationUpdateWaitsMu.Unlock()
		if !ended || ctx.Err() != nil {
			return
		}
		if cause != nil {
			slog.Warn("applications: the end of a Windows Installer transaction is not known; the registration stays until the integration folders change or OpenAbstractions starts again", "app", name, "folder", folder, "error", cause)
			return
		}
		if d.integrationRecheck != nil {
			d.integrationRecheck()
		}
	}()
}

// registerIntegration registers the image in found whose manifest names the
// folder's app, unless that image is already registered.
func (d *applicationDirectory) registerIntegration(ctx context.Context, registered map[string]string, found integrationFound) {
	for _, program := range found.programs {
		if programRegistered(registered, program) {
			return
		}
	}
	for _, program := range found.programs {
		held, ok := d.admitIntegrationImage(ctx, found, program)
		if !ok {
			continue
		}
		subject := rights.Subject{Account: d.owner, Program: identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))}
		regCtx := ctx
		if found.machine && d.takeOverName != nil {
			name := filepath.Base(found.folder)
			if reason := d.integrationNameDenied(ctx, name, subject); reason != "" {
				slog.Info("applications: installed integration not registered; the person turned its name down", "app", name,
					"program", program, "reason", reason)
				_ = held.Close()
				return
			}
			// The administrator's folder answers its name: an image elsewhere
			// that holds it gives the installed image its rules and its
			// registration.
			// The registration moves from the program it names, which can
			// differ from the rules' holder: a publisher subject, or a pass
			// that moved the rules and stopped before the registration.
			from, err := d.takeOverName(ctx, name, subject)
			if err != nil {
				slog.Warn("applications: installed integration could not take over its name", "app", name, "program", program, "error", err)
			} else {
				if from != "" {
					d.pending.withdraw(from, name)
				}
				if prior, ok := registered[name]; ok && !samePrograms(prior, program) {
					regCtx = withIntegrationTakeover(ctx, name, prior, subject.Program)
					d.pending.withdraw(prior, name)
				}
				// A legacy descriptor of an older per-user copy holds the
				// name too; the installed image replaces it.
				if prior, err := d.takeOverLegacyName(ctx, name, program); err != nil {
					slog.Warn("applications: installed integration could not replace the legacy entry of its name", "app", name, "error", err)
				} else if prior != "" {
					d.pending.withdraw(prior, name)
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
		return
	}
	slog.Warn("applications: no program in the integration folder names its app", "folder", found.folder)
}

// integrationNameDenied is why the person turned name down, or "": they
// removed the name, or answered Never allow to its receive.
func (d *applicationDirectory) integrationNameDenied(ctx context.Context, name string, to rights.Subject) string {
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
	if _, removed := removalMatch(all, name, applicationV3ManifestFile{Source: applicationV3Source{Program: to.Program}}); removed {
		return "removed"
	}
	return ""
}

// takeOverLegacyName removes the legacy descriptor of name when it names a
// program other than the installed image program, and returns that
// program, or "" when no other legacy entry holds name. The holder's rules
// already moved to the installed image through takeOverName.
func (d *applicationDirectory) takeOverLegacyName(ctx context.Context, name, program string) (string, error) {
	if !d.lock(ctx) {
		return "", ctx.Err()
	}
	defer d.unlock()
	held, ok := d.descriptors[name]
	if !ok || samePrograms(held.Program, program) {
		return "", nil
	}
	// Only an older per-account copy of this helper gives way.
	config, err := layout.SetupConfig()
	if err != nil {
		return "", err
	}
	if !identity.SameSubjectProgram(held.Program, filepath.Join(config, "agent-integrations", name+".exe")) {
		slog.Info("applications: the legacy entry of an installed integration's name is not its per-account copy; it stays",
			"app", name, "program", held.Program)
		return "", nil
	}
	if outcome, err := d.removeLocked(ctx, name); outcome != facade.ApplicationOutcomeApplied {
		return "", fmt.Errorf("removing the legacy entry: %s: %w", outcome, err)
	} else if err != nil {
		slog.Warn("applications: the legacy entry's records stayed", "app", name, "error", err)
	}
	slog.Info("applications: installed integration replaced the legacy entry of its name", "app", name, "from", held.Program, "to", program)
	return held.Program, nil
}

// admitIntegrationImage holds program's image and reports whether it may
// register as found's app: its embedded application manifest names the
// folder, and an image in the account folder carries a signature. The
// caller closes the hold after registering, so the image registration reads
// is the one admitted here.
func (d *applicationDirectory) admitIntegrationImage(ctx context.Context, found integrationFound, program string) (*heldApplicationManifest, bool) {
	held, err := openSignedApplicationManifest(ctx, fileid.Self, program)
	if err != nil {
		slog.Warn("applications: integration program's manifest unreadable", "program", program, "error", err)
		return nil, false
	}
	v, _, err := d.v3.decode(held.Bytes, identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)), held)
	if err != nil || v.Name != filepath.Base(found.folder) {
		slog.Warn("applications: integration program's manifest names another app", "program", program,
			"app", v.Name, "folder", filepath.Base(found.folder), "error", err)
		_ = held.Close()
		return nil, false
	}
	if found.machine {
		if err := integrationMachineCheck(program); err != nil {
			slog.Warn("applications: integration in a machine folder an administrator does not own alone not registered", "program", program, "error", err)
			_ = held.Close()
			return nil, false
		}
	}
	if found.signed && !heldSigned(held) {
		slog.Warn("applications: unsigned integration in the account folder not registered", "program", program)
		_ = held.Close()
		return nil, false
	}
	return held, true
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
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	changed := false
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
	for _, root := range []string{integrationMachineRoot(), integrationAccountRoot()} {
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
