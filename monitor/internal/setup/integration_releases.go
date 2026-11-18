package setup

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// IntegrationRelease is one catalog entry for a released app integration:
// a per-user package of one upgrade code that works with core versions from
// MinCore and, when CoreBelow is set, below CoreBelow. The upgrade code
// names the integration; Windows Installer holds its title. App, when set,
// is the catalog app whose running program an update waits for. An entry Setup
// may install also pins its package file, digest, size and product code.
type IntegrationRelease struct {
	UpgradeCode string `json:"upgrade_code"`
	App         AppID  `json:"app,omitempty"`
	Version     string `json:"version"`
	MinCore     string `json:"min_core"`
	CoreBelow   string `json:"core_below,omitempty"`
	// Contracts are the contracts the release's own provider declaration
	// serves, copied by the build from the package it pins.
	Contracts []string `json:"contracts,omitempty"`
	// Title is the app's title from the integration's application manifest.
	Title       string `json:"title,omitempty"`
	File        string `json:"file,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	Bytes       int64  `json:"bytes,omitempty"`
	ProductCode string `json:"product_code,omitempty"`
}

func (r IntegrationRelease) validate() error {
	if !fixupVersion.MatchString(r.Version) || !fixupUpgradeCode.MatchString(r.UpgradeCode) || !fixupVersion.MatchString(r.MinCore) ||
		(r.CoreBelow != "" && (!fixupVersion.MatchString(r.CoreBelow) || !coreVersionBelow(r.MinCore, r.CoreBelow))) {
		return fmt.Errorf("invalid integration release %s %s", r.UpgradeCode, r.Version)
	}
	if r.File == "" && r.SHA256 == "" && r.Bytes == 0 && r.ProductCode == "" {
		return nil
	}
	if !extensionFile.MatchString(r.File) || !strings.HasSuffix(r.File, "-"+r.Version+".msi") || !assetSHA.MatchString(r.SHA256) ||
		r.Bytes <= 0 || r.Bytes >= 128<<20 || !fixupUpgradeCode.MatchString(r.ProductCode) {
		return fmt.Errorf("invalid integration package %s %s", r.UpgradeCode, r.Version)
	}
	return nil
}

// shared is the release table in the shared reader's form.
func sharedReleases(rs []IntegrationRelease) []releases.Release {
	out := make([]releases.Release, len(rs))
	for i, r := range rs {
		out[i] = releases.Release{UpgradeCode: r.UpgradeCode, App: string(r.App), Version: r.Version, MinCore: r.MinCore,
			CoreBelow: r.CoreBelow, Contracts: r.Contracts, Title: r.Title, Installable: r.File != ""}
	}
	return out
}

// IntegrationUpdate is what Setup does for the installed release of one
// integration after core became version core: the newest installable
// release that works with core, or nil. needed reports whether the installed
// release no longer works with core; with no release to install it then
// needs an update the catalog cannot give yet.
func IntegrationUpdate(rs []IntegrationRelease, upgradeCode, installed, core string) (target *IntegrationRelease, needed bool) {
	i, needed := releases.Update(sharedReleases(rs), upgradeCode, installed, core)
	if i >= 0 {
		target = &rs[i]
	}
	return target, needed
}

// coreVersionBelow compares two X.Y.Z versions.
func coreVersionBelow(a, b string) bool { return releases.VersionBelow(a, b) }

// integrationPackage is the release's package as Setup installs it, with
// the official program of its app when the app declares one.
func (c Catalog) integrationPackage(r IntegrationRelease, title string) DesktopIntegration {
	p := DesktopIntegration{App: r.App, Title: title, File: r.File, URL: releaseAssetURL("v"+r.Version, r.File),
		SHA256: r.SHA256, ProductCode: r.ProductCode, UpgradeCode: r.UpgradeCode, Bytes: r.Bytes}
	if host, ok := c.OfficialProgram(r.App); ok && r.App != "" {
		p.Host = &host
	}
	return p
}

// IntegrationMaintenance is one installed integration Setup checked after a
// core upgrade: Updated when it installed Target, NeedsUpdate when the
// installed release no longer works with core and no release replaced it.
type IntegrationMaintenance struct {
	Title, Installed string
	// App is the catalog app the integration belongs to, "" when the
	// catalog names none.
	App                  AppID
	Target               *IntegrationRelease
	Updated, NeedsUpdate bool
	Err                  error
}

// Ready is whether Setup can run the update now: the catalog holds the
// release that replaces the installed one.
func (m IntegrationMaintenance) Ready() bool { return m.NeedsUpdate && m.Target != nil }

// The installed release and the update of one integration package; tests
// replace them.
var (
	installedIntegration releases.InstalledFunc = releases.Installed
	placedIntegration    releases.PlacedFunc    = func(ctx context.Context, app string) (string, bool, error) {
		return releases.PlacedEnrolled(AgentEnrollment)(ctx, app)
	}
	markPlacedPackaged     = releases.MarkPlacedPackaged
	applyIntegrationUpdate = func(ctx context.Context, p DesktopIntegration, transfer Transfer) error {
		return p.ApplyIntegrationUpdate(ctx, transfer)
	}
)

// PendingIntegrationUpdates is every installed integration whose installed
// release does not work with core, with the release Setup would install.
// A helper an earlier core placed in this account counts as its integration
// installed while its agent enrollment names it. It changes nothing.
func (c Catalog) PendingIntegrationUpdates(ctx context.Context, core string) []IntegrationMaintenance {
	var results []IntegrationMaintenance
	table := sharedReleases(c.IntegrationReleases)
	installed := releases.InstalledOrPlaced(ctx, table, installedIntegration, placedIntegration)
	for _, p := range releases.Pendings(table, core, installed) {
		if p.Err != nil {
			results = append(results, IntegrationMaintenance{Title: p.Title, Err: p.Err})
			continue
		}
		m := IntegrationMaintenance{Title: p.Title, App: AppID(p.App), Installed: p.Installed, NeedsUpdate: true}
		if p.Target >= 0 {
			m.Target = &c.IntegrationReleases[p.Target]
		}
		results = append(results, m)
	}
	return results
}

// MaintainIntegrations updates, after a core upgrade, every installed
// integration whose installed release does not work with core, from the
// release's pinned package, and asks nothing. An integration the person
// removed is no longer installed and stays removed. An update whose app is
// running fails with ErrDesktopIntegrationRunning and changes nothing. After
// the package of a helper copy an earlier core placed is installed, the copy
// no longer counts as installed; the runtime connects the app to the
// installed helper and moves the copy aside.
func (c Catalog) MaintainIntegrations(ctx context.Context, core string, transfer Transfer) []IntegrationMaintenance {
	notePlacedPackages(ctx, sharedReleases(c.IntegrationReleases))
	results := c.PendingIntegrationUpdates(ctx, core)
	for i, result := range results {
		if result.Target != nil {
			result.Err = applyIntegrationUpdate(ctx, c.integrationPackage(*result.Target, result.Title), transfer)
			result.Updated, result.NeedsUpdate = result.Err == nil, result.Err != nil
			if result.Updated && result.Installed == releases.PlacedRelease {
				notePlacedPackage(ctx, string(result.App))
			}
			results[i] = result
		}
	}
	return results
}

// notePlacedPackages notes, beside the helper copy an earlier core placed
// for each app whose integration package is installed, that the package is
// installed. A pass that stopped between an install and its note ends here.
func notePlacedPackages(ctx context.Context, table []releases.Release) {
	seen := map[string]bool{}
	for _, release := range table {
		if release.App == "" || seen[release.UpgradeCode] {
			continue
		}
		seen[release.UpgradeCode] = true
		if _, _, ok, err := installedIntegration(release.UpgradeCode); ok && err == nil {
			notePlacedPackage(ctx, release.App)
		}
	}
}

// notePlacedPackage writes the package note of app's placed copy, once its
// package is installed.
func notePlacedPackage(ctx context.Context, app string) {
	if err := markPlacedPackaged(ctx, app); err != nil {
		log.Printf("setup: integration %s: the package note beside the earlier helper copy was not written: %v", app, err)
	}
}

// WaitIntegrationApps waits until no app of a pending integration update
// runs, or ctx ends. It returns at once when none runs.
func (c Catalog) WaitIntegrationApps(ctx context.Context, core string) error {
	for _, result := range c.PendingIntegrationUpdates(ctx, core) {
		if result.Target == nil {
			continue
		}
		if p := c.integrationPackage(*result.Target, result.Title); p.Host != nil {
			if err := p.waitClosed(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}
