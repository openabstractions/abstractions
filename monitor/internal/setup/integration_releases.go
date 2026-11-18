package setup

import (
	"context"
	"fmt"
	"strconv"
	"strings"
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

// worksWith is whether the release works with core version core.
func (r IntegrationRelease) worksWith(core string) bool {
	return !coreVersionBelow(core, r.MinCore) && (r.CoreBelow == "" || coreVersionBelow(core, r.CoreBelow))
}

// IntegrationUpdate is what Setup does for the installed release of one
// integration after core became version core: the newest installable
// release that works with core, or nil. needed reports whether the installed
// release no longer works with core; with no release to install it then
// needs an update the catalog cannot give yet.
func IntegrationUpdate(releases []IntegrationRelease, upgradeCode, installed, core string) (target *IntegrationRelease, needed bool) {
	for _, release := range releases {
		if release.UpgradeCode == upgradeCode && release.Version == installed {
			needed = !release.worksWith(core)
		}
	}
	if !needed {
		return nil, false
	}
	for i, release := range releases {
		if release.UpgradeCode != upgradeCode || release.File == "" || !release.worksWith(core) || !coreVersionBelow(installed, release.Version) {
			continue
		}
		if target == nil || coreVersionBelow(target.Version, release.Version) {
			target = &releases[i]
		}
	}
	return target, true
}

// coreVersionBelow compares two X.Y.Z versions.
func coreVersionBelow(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3 && i < len(as) && i < len(bs); i++ {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x < y
		}
	}
	return false
}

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
	installedIntegration   = installedIntegrationPackage
	applyIntegrationUpdate = func(ctx context.Context, p DesktopIntegration, transfer Transfer) error {
		return p.ApplyIntegrationUpdate(ctx, transfer)
	}
)

// PendingIntegrationUpdates is every installed integration whose installed
// release does not work with core, with the release Setup would install.
// It changes nothing.
func (c Catalog) PendingIntegrationUpdates(core string) []IntegrationMaintenance {
	var results []IntegrationMaintenance
	seen := map[string]bool{}
	for _, release := range c.IntegrationReleases {
		if seen[release.UpgradeCode] {
			continue
		}
		seen[release.UpgradeCode] = true
		installed, title, ok, err := installedIntegration(release.UpgradeCode)
		if err != nil {
			results = append(results, IntegrationMaintenance{Title: release.UpgradeCode, Err: err})
			continue
		}
		if !ok {
			continue
		}
		target, needed := IntegrationUpdate(c.IntegrationReleases, release.UpgradeCode, installed, core)
		if needed {
			results = append(results, IntegrationMaintenance{Title: title, App: release.App, Installed: installed, Target: target, NeedsUpdate: true})
		}
	}
	return results
}

// MaintainIntegrations updates, after a core upgrade, every installed
// integration whose installed release does not work with core, from the
// release's pinned package, and asks nothing. An integration the person
// removed is no longer installed and stays removed. An update whose app is
// running fails with ErrDesktopIntegrationRunning and changes nothing.
func (c Catalog) MaintainIntegrations(ctx context.Context, core string, transfer Transfer) []IntegrationMaintenance {
	results := c.PendingIntegrationUpdates(core)
	for i, result := range results {
		if result.Target != nil {
			result.Err = applyIntegrationUpdate(ctx, c.integrationPackage(*result.Target, result.Title), transfer)
			result.Updated, result.NeedsUpdate = result.Err == nil, result.Err != nil
			results[i] = result
		}
	}
	return results
}

// WaitIntegrationApps waits until no app of a pending integration update
// runs, or ctx ends. It returns at once when none runs.
func (c Catalog) WaitIntegrationApps(ctx context.Context, core string) error {
	for _, result := range c.PendingIntegrationUpdates(core) {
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
