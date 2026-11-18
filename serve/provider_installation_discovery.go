package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (f providerFile) installationEngine() bool {
	d := f.Declaration
	return f.Source == declarationSourceInstallation && d.Transport == transportNative && d.role() == wire.DeclarationRoleProvider &&
		len(d.mediatedInferenceProfiles()) > 0
}

// awaitsApproval reports an installation engine whose first discovery waits
// for the person's Keep: one without product standing. An installation
// declaration of OA's shipped program under a name that program ships has
// product standing (shippedProvider), so it keeps its declaration and
// registers without a question (security review 2026-11-22, F4;
// RULING-2026-12-05-shipped-engine-discovery).
func (p *runtimeProviders) awaitsApproval(f providerFile) bool {
	return f.installationEngine() && !p.shippedProvider(f)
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

// discoverInstallation registers the installation's declarations the Registry
// lacks. It reports whether the pass ran.
func (p *runtimeProviders) discoverInstallation(ctx context.Context) bool {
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
	if err := p.discoverProviderRegistrations(ctx, d, true); err != nil && ctx.Err() == nil {
		p.report(err)
	}
	return true
}

// followInstallationDeclarations requests an installation pass whenever the
// installation's declarations folder changes, so a declaration that an
// upgrade or an added feature places while the runtime runs registers when
// it appears. Until the folder exists it watches the tools folder for the
// folder's arrival, and it returns to that when the folder goes. A folder
// that cannot be watched is reported; its declarations then register at the
// next start.
func (p *runtimeProviders) followInstallationDeclarations(ctx context.Context, worker *watch.Recheck) {
	for ctx.Err() == nil {
		folder := p.installation
		if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
			folder = filepath.Dir(folder)
		}
		source, err := watch.NewDirSource([]string{folder}, nil, 0)
		if err != nil {
			p.report(fmt.Errorf("providers: the installation's declarations folder is not watched; new declarations register at the next start: %w", err))
			return
		}
		// A pass after arming covers a declaration placed before the watch.
		worker.Request()
		rearm := p.awaitInstallationDeclarations(ctx, source, folder, worker)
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
func (p *runtimeProviders) awaitInstallationDeclarations(ctx context.Context, source *watch.DirSource, folder string, worker *watch.Recheck) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case _, open := <-source.Changes():
			if !open {
				return folder == p.installation && errors.Is(source.Err(), watch.ErrRootGone)
			}
			if folder != p.installation {
				if _, err := os.Lstat(p.installation); err == nil {
					return true
				}
				continue
			}
			worker.Request()
		}
	}
}

func (p *runtimeProviders) requestInstallationDiscovery() {
	if worker := p.installationDiscovery.Load(); worker != nil {
		worker.Request()
	}
}
