// Package releases answers whether an installed app integration waits for
// its update. The answer is derived each time from three facts: the release
// the package system records as installed, the release table's core range
// for that release, and this core's version. Nothing is stored, so nothing
// outlives its cause. Setup in the Panel and the runtime read the same
// answer.
package releases

import (
	"log"
	"slices"
	"strconv"
	"strings"
)

// Release is one release table entry of an app integration: a package of
// one upgrade code that works with core versions from MinCore and, when
// CoreBelow is set, below CoreBelow. App names the catalog app; Contracts
// are the contracts the release's own provider declaration serves; Title is
// the app's title from the integration's own manifest.
// Installable is whether the build pins a package Setup can install, and
// ProductCode is that package's Windows Installer product code, "" when the
// row names none.
type Release struct {
	UpgradeCode string
	App         string
	Version     string
	MinCore     string
	CoreBelow   string
	Contracts   []string
	Title       string
	Installable bool
	ProductCode string
}

// WorksWith is whether the release works with core version core.
func (r Release) WorksWith(core string) bool {
	return !VersionBelow(core, r.MinCore) && (r.CoreBelow == "" || VersionBelow(core, r.CoreBelow))
}

// Update is what an installed release of upgradeCode needs once the core is
// at version core: needed reports that the installed release no longer works
// with core, or that another build of the same version replaces it, and
// target is the index in releases of the newest installable release that
// works, or -1. product is the installed package's product code, "" when
// unknown. An installed package of a row's version whose product code
// differs from that installable row's product code is another build, such
// as a preview, and needs that row. A placed copy at PlacedRelease always
// needs it.
func Update(releases []Release, upgradeCode, installed, product, core string) (target int, needed bool) {
	target = -1
	needed = installed == PlacedRelease
	for _, release := range releases {
		if release.UpgradeCode == upgradeCode && release.Version == installed {
			needed = !release.WorksWith(core)
		}
	}
	rebuild := !needed && slices.ContainsFunc(releases, func(r Release) bool { return anotherBuild(r, upgradeCode, installed, product, core) })
	if !needed && !rebuild {
		return -1, false
	}
	for i, release := range releases {
		if release.UpgradeCode != upgradeCode || !release.Installable || !release.WorksWith(core) {
			continue
		}
		if !VersionBelow(installed, release.Version) && !(rebuild && anotherBuild(release, upgradeCode, installed, product, core)) {
			continue
		}
		if target < 0 || VersionBelow(releases[target].Version, release.Version) {
			target = i
		}
	}
	return target, true
}

// anotherBuild is whether the installed package of version installed and
// known product code product is another build of r: an installable row of
// the same version that works with core and names another product code.
func anotherBuild(r Release, upgradeCode, installed, product, core string) bool {
	return r.UpgradeCode == upgradeCode && r.Version == installed && r.Installable && r.WorksWith(core) &&
		product != "" && r.ProductCode != "" && !strings.EqualFold(r.ProductCode, product)
}

// VersionBelow compares two X.Y.Z versions.
func VersionBelow(a, b string) bool {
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

// InstalledFunc reads the installed release and title of one upgrade code;
// ok is false when none is installed.
type InstalledFunc func(upgradeCode string) (version, title string, ok bool, err error)

// ProductFunc reads the product code of the installed package of one
// upgrade code, of the copy InstalledFunc reads; "" when unknown.
type ProductFunc func(upgradeCode string) (string, error)

// Pending is one installed integration whose installed release does not work
// with the core, or that another build of its version replaces. Target is
// the index of the release that replaces it, or -1. Build is whether the
// installed release works with the core and only its build differs. Err is a
// failed read of the installed release; Title is then the upgrade code.
type Pending struct {
	UpgradeCode, App, Title, Installed string
	Target                             int
	Build                              bool
	Err                                error
}

// Pendings is every installed integration of the table whose installed
// release does not work with core, read through installed, and, when product
// is set, every one another build of its version replaces. A failed product
// read writes a log line and reads as unknown. It changes nothing.
func Pendings(releases []Release, core string, installed InstalledFunc, product ProductFunc) []Pending {
	var out []Pending
	seen := map[string]bool{}
	for _, release := range releases {
		if seen[release.UpgradeCode] {
			continue
		}
		seen[release.UpgradeCode] = true
		version, title, ok, err := installed(release.UpgradeCode)
		if err != nil {
			out = append(out, Pending{UpgradeCode: release.UpgradeCode, App: release.App, Title: release.UpgradeCode, Target: -1, Err: err})
			continue
		}
		if !ok {
			continue
		}
		code := ""
		if product != nil {
			if code, err = product(release.UpgradeCode); err != nil {
				log.Printf("integration releases: the product code of %s is unreadable, its build is not compared: %v", title, err)
				code = ""
			}
		}
		if target, needed := Update(releases, release.UpgradeCode, version, code, core); needed {
			build := slices.ContainsFunc(releases, func(r Release) bool {
				return r.UpgradeCode == release.UpgradeCode && r.Version == version && r.WorksWith(core)
			})
			out = append(out, Pending{UpgradeCode: release.UpgradeCode, App: release.App, Title: title, Installed: version, Target: target, Build: build})
		}
	}
	return out
}

// WaitingFor is the app of every pending integration whose table entries
// list a contract serves accepts and that a release Setup can install
// replaces: a call to that contract that finds no ready provider waits for
// that update. Only the upgrade codes whose entries list such a contract are
// read, so a table that lists none reads nothing. A failed read of the
// installed release names no app.
func WaitingFor(releases []Release, core string, serves func(contract string) bool, installed InstalledFunc) []string {
	var listed []Release
	codes := map[string]bool{}
	for _, release := range releases {
		if slices.ContainsFunc(release.Contracts, serves) {
			codes[release.UpgradeCode] = true
		}
	}
	for _, release := range releases {
		if codes[release.UpgradeCode] {
			listed = append(listed, release)
		}
	}
	if len(listed) == 0 {
		return nil
	}
	var apps []string
	for _, pending := range Pendings(listed, core, installed, nil) {
		if pending.Err != nil || pending.Build || pending.App == "" || pending.Target < 0 || slices.Contains(apps, pending.App) {
			continue
		}
		apps = append(apps, pending.App)
	}
	return apps
}
