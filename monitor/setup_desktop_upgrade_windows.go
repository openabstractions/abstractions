//go:build windows

package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

const (
	desktopUpgradeSettled = 0
	desktopUpgradeRunning = 20
	desktopUpgradeLater   = 21
	desktopUpgradeRefused = 22
)

type desktopUpgradeMode uint8

const (
	desktopUpgradeApply desktopUpgradeMode = iota
	desktopUpgradeDefer
	desktopUpgradeResume
)

const desktopUpgradeClaim = "Local\\OpenAbstractions.SetupDesktopIntegration"

func claimDesktopUpgrade() (func(), bool, error) { return claimNamed(desktopUpgradeClaim) }

var desktopUpgradeKept = func(ctx context.Context, p *servicePanel, pin setup.DesktopIntegration) (bool, error) {
	if pin.Host == nil {
		return false, errors.New("the desktop app declares no official program")
	}
	app, host := pin.App, *pin.Host
	local, err := layout.LocalAppData()
	if err != nil {
		return false, err
	}
	expected := filepath.Join(local, filepath.FromSlash(host.LocalAppData))
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		return false, err
	}
	page, err := apps.Observe(ctx, "", 0)
	if err != nil {
		return false, err
	}
	if page.Outcome != fwire.ApplicationOutcomePage {
		return false, errors.New("the installed integration could not be checked")
	}
	for _, entry := range page.Applications {
		if entry.Descriptor.Name != string(app) || entry.Scope != fwire.ScopeLocal {
			continue
		}
		same, err := identity.SameFile(expected, entry.Descriptor.Program)
		if err != nil || !same {
			return false, err
		}
		state, present, known := readApplicationRegistrationState(ctx, string(app))
		if !known {
			return false, errors.New("the integration's registration state could not be checked")
		}
		return !present || state == registration.StateEnabled, nil
	}
	return false, nil
}

// readApplicationRegistrationState reads an application's local
// applications@3 registration state even when its image is missing. An
// unknown reply leaves the update undecided. Tests replace it.
var readApplicationRegistrationState = func(ctx context.Context, name string) (registration.State, bool, bool) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return 0, false, false
	}
	rows, err := selectionRegistrationRows(applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Observe)
	if err != nil {
		return 0, false, false
	}
	for i := range rows {
		if _, _, ok := nativeApplicationFacet(&rows[i], name); ok {
			return rows[i].State, true, true
		}
	}
	return 0, false, true
}

// installerFinishChain is the bundle's Finish nonce on
// --maintain-desktop-integration (installer/apps/bundle-actions).
var installerFinishChain = regexp.MustCompile(`^[a-f0-9]{32}$`)

var desktopUpgradeBusy = setup.DesktopIntegration.Running
var stageDesktopUpgrade = setup.DesktopIntegration.Stage
var applyKeptDesktopUpgrade = setup.DesktopIntegration.ApplyKeptUpdate
var applyStagedDesktopUpgrade = setup.DesktopIntegration.ApplyStaged

func runInstallerDesktopUpgrade(later bool, chain string) int {
	if elevated, err := processElevated(); err != nil || elevated {
		return desktopUpgradeRefused
	}
	if chain != "" && !installerFinishChain.MatchString(chain) {
		return desktopUpgradeRefused
	}
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated {
		return desktopUpgradeRefused
	}
	ctx, cancel := context.WithTimeout(context.Background(), desktopIntegrationTimeout)
	defer cancel()
	release, acquired, err := claimDesktopUpgrade()
	if err != nil || !acquired {
		return desktopUpgradeRefused
	}
	defer release()
	p := new(servicePanel)
	journal, err := p.setupJournalForPanel()
	if err != nil {
		log.Printf("setup: maintain desktop integrations: %v", err)
		return desktopUpgradeRefused
	}
	mode := desktopUpgradeApply
	if later {
		mode = desktopUpgradeDefer
	}
	catalog := setupDeclaredCatalog(ctx, journal.Catalog())
	code := p.upgradeDesktopIntegration(ctx, catalog.DesktopIntegration, home.Config, mode)
	p.maintainIntegrations(ctx, catalog)
	if code == desktopUpgradeRunning {
		return code
	}
	if chain != "" {
		// Earlier bundles also asked Finish to observe an app integration
		// for this chain. That integration is now its own installer's work.
		log.Printf("setup: Finish chain %s: no app integration is maintained by the core", chain)
	}
	return code
}

// The staged MSI itself preserves the exact approved digest across Setup and
// the presenter. A later build derives a different directory from its pin.
func (p *servicePanel) upgradeDesktopIntegration(ctx context.Context, pin *setup.DesktopIntegration, config string, mode desktopUpgradeMode) int {
	return p.upgradeDesktopIntegrationWithHost(ctx, pin, config, mode, desktopUpgradeBusy, applyStagedDesktopUpgrade)
}

func (p *servicePanel) upgradeDesktopIntegrationWithHost(ctx context.Context, pin *setup.DesktopIntegration, config string, mode desktopUpgradeMode,
	hostRunning func(setup.DesktopIntegration) (bool, error),
	applyStaged func(setup.DesktopIntegration, context.Context, string, func(context.Context) error) error,
) int {
	if pin == nil {
		return desktopUpgradeSettled
	}
	dir := filepath.Join(config, "deferred-desktop-integration-"+pin.SHA256)
	staged := filepath.Join(dir, pin.File)
	attempted := false
	clear := func() { _ = pin.ClearStaged(dir) }
	fail := func(err error) int {
		log.Printf("setup: %s integration maintenance: %v", pin.Title, err)
		if attempted {
			clear()
		}
		if mode != desktopUpgradeResume {
			p.appActivity.add(applicationActivity{App: pin.Title, What: "The OpenAbstractions integration update did not finish.", Outcome: "Refused"})
		}
		return desktopUpgradeRefused
	}
	if mode == desktopUpgradeResume {
		if _, err := os.Lstat(staged); errors.Is(err, os.ErrNotExist) {
			return desktopUpgradeSettled
		} else if err != nil {
			return fail(err)
		}
	}
	action, err := readCatalogDesktopPackage(*pin)
	if err != nil {
		return fail(err)
	}
	if action != "update" {
		clear()
		return desktopUpgradeSettled
	}
	if err := verifyDeclaredDesktopHost(*pin); err != nil {
		return fail(err)
	}
	kept, err := desktopUpgradeKept(ctx, p, *pin)
	if err != nil {
		return fail(err)
	}
	if !kept {
		clear()
		return desktopUpgradeSettled
	}
	transfer := setup.PublicTransfer{Machine: panelMachine(), LocalOnly: true}
	stage := func() int {
		if err := stageDesktopUpgrade(*pin, ctx, dir, transfer); err != nil {
			return fail(err)
		}
		p.appActivity.add(applicationActivity{App: pin.Title, What: "The integration will update after you close the app.", Outcome: "Deferred"})
		return desktopUpgradeLater
	}
	running, err := hostRunning(*pin)
	if err != nil {
		return fail(err)
	}
	if running && mode == desktopUpgradeDefer {
		return stage()
	}
	if running {
		return desktopUpgradeRunning
	}
	keep := func(ctx context.Context) error {
		if err := verifyDeclaredDesktopHost(*pin); err != nil {
			return err
		}
		kept, err := desktopUpgradeKept(ctx, p, *pin)
		if err != nil {
			return err
		}
		if !kept {
			return errors.New("the owner disconnected this integration before the update")
		}
		return nil
	}
	if mode == desktopUpgradeResume {
		attempted = true
		err = applyStaged(*pin, ctx, dir, keep)
	} else {
		err = applyKeptDesktopUpgrade(*pin, ctx, transfer, keep)
	}
	if errors.Is(err, setup.ErrDesktopIntegrationRunning) && mode == desktopUpgradeDefer {
		return stage()
	}
	if errors.Is(err, setup.ErrDesktopIntegrationRunning) {
		return desktopUpgradeRunning
	}
	if err != nil {
		return fail(err)
	}
	clear()
	p.appActivity.add(applicationActivity{App: pin.Title, What: "Updated the OpenAbstractions integration.", Outcome: "Updated"})
	return desktopUpgradeSettled
}

// Recover from a refused update or incomplete host-exit coverage
// while the staged work still has a receipt.
func desktopUpgradeRecoveryDelay(previous time.Duration, retry bool, stagedErr error) time.Duration {
	return extensionPendingRecoveryDelay(previous, retry && stagedErr == nil)
}

// startupDesktopUpgradePass runs the non-blocking update once at start while
// the catalog lists an update and nothing is staged yet. It applies the
// update when the host is closed and stages it when the host is running.
func startupDesktopUpgradePass(ctx context.Context, p *servicePanel, pin *setup.DesktopIntegration, config string) int {
	staged := filepath.Join(config, "deferred-desktop-integration-"+pin.SHA256, pin.File)
	if _, err := os.Lstat(staged); err == nil {
		return desktopUpgradeLater
	}
	release, acquired, err := claimDesktopUpgradeStart()
	if err != nil || !acquired {
		return desktopUpgradeRefused
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, desktopIntegrationTimeout)
	defer cancel()
	return p.upgradeDesktopIntegration(ctx, pin, config, desktopUpgradeDefer)
}

var claimDesktopUpgradeStart = claimDesktopUpgrade

func startDesktopIntegrationDuty(lifetime context.Context) {
	go func() {
		home, err := setup.CurrentHome()
		if err != nil || home.Isolated {
			return
		}
		journal, err := setup.DefaultJournal()
		if err != nil {
			return
		}
		pin := setupDeclaredCatalog(lifetime, journal.Catalog()).DesktopIntegration
		if pin == nil {
			return
		}
		p := new(servicePanel)
		startupDesktopUpgradePass(lifetime, p, pin, home.Config)
		stageDir := filepath.Join(home.Config, "deferred-desktop-integration-"+pin.SHA256)
		staged := filepath.Join(stageDir, pin.File)
		refused := false
		var recovery time.Duration
		duty := extensionMaintenance{
			title: pin.Title, claim: claimDesktopUpgrade,
			settled:       func() bool { return lifetime.Err() != nil },
			recoveryDelay: func() time.Duration { return recovery },
			claimPending: func(ctx context.Context) bool {
				ctx, cancel := context.WithTimeout(ctx, desktopIntegrationTimeout)
				defer cancel()
				if pin.VerifyStaged(ctx, stageDir) != nil || verifyDeclaredDesktopHost(*pin) != nil {
					return false
				}
				kept, err := desktopUpgradeKept(ctx, p, *pin)
				return err == nil && kept
			},
		}
		paths := func() (inputs, written []string) {
			inputs = []string{journal.Path, staged}
			if record, err := journal.InstallRecordPath(); err == nil {
				inputs = append(inputs, record)
			}
			if pin.Host != nil {
				if local, err := layout.LocalAppData(); err == nil {
					inputs = append(inputs, filepath.Join(local, filepath.FromSlash(pin.Host.LocalAppData)))
				}
			}
			// A staged file is published by a separate installer. Keep its
			// event visible even if this pass sees its receipt disappear.
			return inputs, nil
		}
		maintainExtensionOnChanges(lifetime, duty, paths, func(exitCtx context.Context, retain func(*watch.ExitSource)) {
			ctx, cancel := context.WithTimeout(exitCtx, desktopIntegrationTimeout)
			defer cancel()
			missingExit := false
			running := func() (bool, error) {
				busy, covered, err := pin.ObserveRunning(exitCtx, retain)
				missingExit = err == nil && busy && !covered
				return busy, err
			}
			result := p.upgradeDesktopIntegrationWithHost(ctx, pin, home.Config, desktopUpgradeResume,
				func(setup.DesktopIntegration) (bool, error) { return running() },
				func(candidate setup.DesktopIntegration, ctx context.Context, dir string, keep func(context.Context) error) error {
					return candidate.ApplyStagedWatchingHost(ctx, dir, keep, running)
				},
			)
			if result == desktopUpgradeRefused && !refused {
				p.appActivity.add(applicationActivity{App: pin.Title, What: "The deferred integration update could not be completed.", Outcome: "Refused"})
			}
			refused = result == desktopUpgradeRefused
			_, stagedErr := os.Lstat(staged)
			retry := refused
			if result == desktopUpgradeRunning && missingExit && stagedErr == nil {
				retry = pin.VerifyStaged(ctx, stageDir) == nil
			}
			recovery = desktopUpgradeRecoveryDelay(recovery, retry, stagedErr)
		})
	}()
}
