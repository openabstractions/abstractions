package nativecli

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// hostPackageRegistrations reads a package family's registered packages;
// tests replace it.
var hostPackageRegistrations = packaged.Registrations

// hostLocalAppData is the account's local application data folder, which a
// declared program path is relative to on Windows, as storage's layout
// package names it; tests replace it.
var hostLocalAppData = func() string {
	dir, err := layout.LocalAppData()
	if err != nil {
		return ""
	}
	return dir
}

// hostBundleFound reports whether a bundle Launch Services registers for
// the host's bundle_id holds its program with its signer; tests replace it.
var hostBundleFound = func(ctx context.Context, host *registration.AgentHost) bool {
	_, err := packaged.SignedBundleRoot(ctx, host.BundleID, host.Program, host.Signer)
	return err == nil
}

// AgentHostPresent is a display hint: whether the program an integration's
// agent_host declares is on this computer. It tries each declared way in
// order: package_family through the packaged-app registrations on Windows,
// bundle_id by the bundle Launch Services registers whose program carries the signer on macOS, program as
// a file under the account's local application data on Windows, its
// uninstall_key under the account's uninstall entries on Windows, and each
// name in programs through the PATH. A host that declares no way finds
// nothing and writes one log line. It grants nothing.
func AgentHostPresent(ctx context.Context, app string, host *registration.AgentHost) bool {
	if host == nil || host.PackageFamily == "" && host.BundleID == "" && len(host.Programs) == 0 &&
		(runtime.GOOS != "windows" || host.Program == "" && host.UninstallKey == "") {
		log.Printf("applications: %s declares no way to find its program; it shows as not found", app)
		return false
	}
	if host.PackageFamily != "" && runtime.GOOS == "windows" {
		if rows, err := hostPackageRegistrations(ctx, host.PackageFamily); err == nil && len(rows) > 0 {
			return true
		}
	}
	if host.BundleID != "" && runtime.GOOS == "darwin" && hostBundleFound(ctx, host) {
		return true
	}
	if runtime.GOOS == "windows" && host.Program != "" && localProgramPresent(host.Program) {
		return true
	}
	if runtime.GOOS == "windows" && host.UninstallKey != "" && hostUninstallEntry(host.UninstallKey) {
		return true
	}
	for _, name := range host.Programs {
		if name == "" || filepath.Base(name) != name {
			continue
		}
		if _, err := exec.LookPath(name); err == nil {
			return true
		}
	}
	return false
}

// localProgramPresent reports whether the relative path rel names a regular
// file under the local application data folder. A path that leaves the folder
// finds nothing.
func localProgramPresent(rel string) bool {
	root := hostLocalAppData()
	if !filepath.IsAbs(root) || filepath.IsAbs(rel) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil && info.Mode().IsRegular()
}
