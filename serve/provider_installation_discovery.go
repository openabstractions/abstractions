package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (f providerFile) installationEngine() bool {
	d := f.Declaration
	return f.Source == declarationSourceInstallation && d.Transport == transportNative && d.role() == wire.DeclarationRoleProvider &&
		len(d.mediatedInferenceProfiles()) > 0
}

// awaitsApproval reports an installation engine, or any provider of a
// package root, whose first discovery waits for the person's Keep: one
// without product standing. An installation
// declaration of OA's shipped program under a name that program ships has
// product standing (shippedProvider), so it keeps its declaration and
// registers without a question (security review 2026-11-22, F4;
// RULING-2026-12-05-shipped-engine-discovery).
func (p *runtimeProviders) awaitsApproval(f providerFile) bool {
	return (f.installationEngine() || f.PackageRoot != "") && (!p.shippedProvider(f) || p.awaitsMakerKeep(f))
}

// awaitsMakerKeep reports a package declaration of another maker whose name
// a removed program's registration holds: it waits for the person's Keep
// whatever its standing.
func (p *runtimeProviders) awaitsMakerKeep(f providerFile) bool {
	if f.PackageRoot == "" {
		return false
	}
	awaiting := p.awaitingMaker.Load()
	if awaiting == nil {
		return false
	}
	program, ok := (*awaiting)[f.Declaration.Name]
	return ok && identity.SameSubjectProgram(program, f.Declaration.Program)
}

func pendingInstallationProvider(f providerFile) providerFile {
	return providerFile{
		Declaration: providerDeclaration{Name: f.Declaration.Name, Role: "provider", Transport: transportNative, Activation: "on_demand"},
		DeclaredBy:  f.DeclaredBy, Source: f.Source, DeclaredAt: f.DeclaredAt,
		Disabled: true, disabledWhy: registrationPreparingReason, pendingInstallation: true,
	}
}

func (p *runtimeProviders) followInstallationDiscovery(ctx context.Context) {
	worker := watch.NewRecheck(ctx, 0, func(ctx context.Context) {
		if !p.discoverInstallation(ctx) {
			return
		}
		// A component installer places its program beside its declaration.
		// When the declaration names an already registered provider, as
		// after an upgrade from a core that shipped the program, the
		// program's return is read here, and a changed image goes to review.
		p.recheckProgramsContext(ctx)
	})
	p.installationDiscovery.Store(worker)
	if p.installation == "" {
		return
	}
	watchCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	stop := func() {
		cancel()
		<-done
	}
	p.installationWatch.Store(&stop)
	go func() {
		defer close(done)
		p.followInstallationDeclarations(watchCtx, worker)
	}()
}

// adoptLock serializes installation passes with a person's removals. Its
// zero value is ready, and a waiter leaves when its context ends.
type adoptLock struct {
	once sync.Once
	slot chan struct{}
}

func (l *adoptLock) lock(ctx context.Context) bool {
	l.once.Do(func() { l.slot = make(chan struct{}, 1) })
	select {
	case l.slot <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

// Unlock releases a held lock; called without a holder it waits for one.
func (l *adoptLock) Unlock() { <-l.slot }

// packagePassEnded records that an installation pass begun after due
// requests has ended, and wakes the calls waiting for it.
func (p *runtimeProviders) packagePassEnded(due uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if due <= p.packagePassDone {
		return
	}
	p.packagePassDone = due
	if p.projected != nil {
		close(p.projected)
	}
	p.projected = make(chan struct{})
}

// discoverInstallation registers the installation's declarations the Registry
// lacks. It reports whether the pass ran.
func (p *runtimeProviders) discoverInstallation(ctx context.Context) bool {
	// Every pass, also one that cannot run, answers the requests made
	// before it began.
	p.mu.Lock()
	due := p.packagePassDue
	p.mu.Unlock()
	defer p.packagePassEnded(due)
	// Startup's first host read and adoption go first: a registry edit of
	// this pass during that read would hand the adoption to the background
	// owner after readiness.
	if b := p.hostBindings; b != nil && b.startupRead != nil {
		select {
		case <-b.startupRead:
		case <-ctx.Done():
			return false
		}
	}
	if !p.adoptMu.lock(ctx) {
		return false
	}
	defer p.adoptMu.Unlock()
	if ctx.Err() != nil || p.registrationDirectory == nil {
		return false
	}
	d := p.registrationDirectory()
	if d == nil {
		return false
	}
	p.takePackageNamesOver(ctx)
	settled := p.hostAdoptionIdle(ctx)
	err := p.discoverProviderRegistrations(ctx, d, true)
	// A writer the host adoption refused gets the pass again once the
	// adoption ends, so a caller's requested pass registers what it saw. A
	// refusal while the host state stood still is an outage the next request
	// or start reads again.
	for refusedByAdoption(err) && ctx.Err() == nil && settled != nil {
		select {
		case <-settled:
		default:
			settled = nil
			continue
		}
		settled = p.hostAdoptionIdle(ctx)
		err = p.discoverProviderRegistrations(ctx, d, true)
	}
	if err != nil && ctx.Err() == nil {
		p.report(err)
	}
	p.movePackageWords(ctx)
	if p.settlePackageImages != nil {
		p.settlePackageImages(ctx)
	}
	return true
}

// hostAdoptionWaiting, when set, runs as an installation pass starts waiting
// for a host adoption; tests hold the adoption until then.
var hostAdoptionWaiting func()

func refusedByAdoption(err error) bool {
	var unavailable *registrationUnavailable
	return errors.Is(err, errHostAdoptionActive) || errors.As(err, &unavailable)
}

// hostAdoptionIdle waits while a startup host adoption holds the registry
// writers, or until ctx ends. It returns the signal of the next change of the
// host state it saw idle, or nil when the runtime keeps no host state.
func (p *runtimeProviders) hostAdoptionIdle(ctx context.Context) <-chan struct{} {
	if p.hostBindings == nil {
		return nil
	}
	b := p.hostBindings
	for {
		changed := b.stateChanged()
		if current := b.current.Load(); current == nil || !current.adopting {
			return changed
		}
		if hostAdoptionWaiting != nil {
			hostAdoptionWaiting()
		}
		select {
		case <-ctx.Done():
			return changed
		case <-changed:
		}
	}
}

// followInstallationDeclarations requests an installation pass whenever the
// installation's declarations folder or an engine package root changes, so a
// declaration that an upgrade or an added feature places while the runtime
// runs registers when it appears, and a replaced package program takes the
// next call. Until the folder exists it watches the tools folder for the
// folder's arrival, and it returns to that when the folder goes. A folder
// that cannot be watched is reported; its declarations then register at the
// next start.
func (p *runtimeProviders) followInstallationDeclarations(ctx context.Context, worker *watch.Recheck) {
	for ctx.Err() == nil {
		folder := p.installation
		if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
			folder = filepath.Dir(folder)
		}
		packages := p.packageWatchDirs()
		source, err := watch.NewDirSource(append([]string{folder}, packages...), nil, 0)
		if err != nil {
			p.report(fmt.Errorf("providers: the installation's declarations folder is not watched; new declarations register at the next start: %w", err))
			return
		}
		// A pass after arming covers a declaration placed before the watch.
		worker.Request()
		rearm := p.awaitInstallationDeclarations(ctx, source, folder, packages, worker)
		ended := source.Err()
		_ = source.Close()
		if !rearm {
			if ended != nil && ctx.Err() == nil {
				p.report(fmt.Errorf("providers: the installation's declarations folder is no longer watched; new declarations register at the next start: %w", ended))
			}
			return
		}
	}
}

// awaitInstallationDeclarations requests a pass at each settled change of
// folder. It reports true when the folder to watch changed: the declarations
// folder appeared beside a watched tools folder, or the watched declarations
// folder went.
func (p *runtimeProviders) awaitInstallationDeclarations(ctx context.Context, source *watch.DirSource, folder string, packages []string, worker *watch.Recheck) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case _, open := <-source.Changes():
			if !open {
				return errors.Is(source.Err(), watch.ErrRootGone) && (folder == p.installation || !slices.Equal(packages, p.packageWatchDirs()))
			}
			if !slices.Equal(packages, p.packageWatchDirs()) {
				return true
			}
			if folder != p.installation {
				if _, err := os.Lstat(p.installation); err == nil {
					return true
				}
			}
			worker.Request()
		}
	}
}

// packageWatchDirs are the folders whose changes replace an installed
// engine package: the engines folder and each package root in it.
func (p *runtimeProviders) packageWatchDirs() []string {
	root := p.enginePackagesRoot()
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	dirs := []string{root}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			dirs = append(dirs, filepath.Join(root, e.Name()))
		}
	}
	return dirs
}

func (p *runtimeProviders) requestInstallationDiscovery() {
	if worker := p.installationDiscovery.Load(); worker != nil {
		worker.Request()
	}
}
