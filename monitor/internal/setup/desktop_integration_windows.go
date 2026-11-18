//go:build windows

package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go-core/installerchange"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/layout"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (p DesktopIntegration) publishStaged(ctx context.Context, dir, source string) (err error) {
	digest, err := hex.DecodeString(p.SHA256)
	if err != nil || len(digest) != sha256.Size {
		return errors.New("invalid desktop integration package digest")
	}
	target := filepath.Join(dir, p.File)
	leaf, err := fileid.ResolveLeaf(ctx, fileid.Self, target)
	if err != nil {
		return err
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	out, err := os.CreateTemp(dir, leaf.Name()+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	var written int64
	buffer := make([]byte, archiveChunk)
	if err := copyBounded(ctx, out, in, buffer, &written, p.Bytes); err != nil {
		return errors.Join(err, out.Close())
	}
	if written != p.Bytes {
		return errors.Join(fmt.Errorf("staged desktop installer size = %d, expected %d", written, p.Bytes), out.Close())
	}
	if err := out.Sync(); err != nil {
		return errors.Join(err, out.Close())
	}
	stage, err := fileid.FromFile(ctx, out)
	closeErr := out.Close()
	if err != nil {
		return errors.Join(err, closeErr)
	}
	id := stage.FileID()
	if err := errors.Join(closeErr, stage.Close()); err != nil {
		return err
	}
	return cas.ReplaceStagedContext(ctx, target, out.Name(), id, [sha256.Size]byte(digest), p.Bytes)
}

func (p DesktopIntegration) packageState() (string, bool, error) {
	return p.installerSelection(relatedProducts, getProductInfo)
}

func (p DesktopIntegration) installerSelection(related func(string) ([]string, error), info func(string, string) (string, error)) (action string, reinstall bool, err error) {
	products, err := related(p.UpgradeCode)
	if err != nil {
		return "", false, err
	}
	switch len(products) {
	case 0:
		return "install", false, nil
	case 1:
		installed := products[0]
		assignment, err := info(installed, "AssignmentType")
		if err != nil || assignment != "0" {
			return "", false, errors.Join(err, errors.New("The installed integration is not owned by this account."))
		}
		if installed != p.ProductCode {
			return "update", false, nil
		}
		if p.PackageCode != "" {
			code, err := info(installed, "PackageCode")
			if err != nil || !fixupUpgradeCode.MatchString(code) {
				return "", false, errors.Join(err, errors.New("Windows Installer could not identify the installed integration package."))
			}
			if code != p.PackageCode {
				return "update", true, nil
			}
		}
		return "repair", true, nil
	default:
		return "", false, errors.New("Windows Installer found multiple packages for this integration.")
	}
}

func (p DesktopIntegration) hostFolder() (string, error) {
	if p.Host == nil {
		return "", errors.New("The desktop app declares no official program.")
	}
	official := *p.Host
	local, err := layout.LocalAppData()
	if err != nil {
		return "", err
	}
	return filepath.Join(local, filepath.Dir(filepath.FromSlash(official.LocalAppData))), nil
}

func (p DesktopIntegration) Running() (bool, error) {
	folder, err := p.hostFolder()
	if err != nil {
		return false, err
	}
	return folderProgramRunning(folder)
}

// ObserveRunning retains exit events for the exact processes identified by
// the same folder proof used by Running. Its second answer reports
// complete exit coverage for the verified processes.
func (p DesktopIntegration) ObserveRunning(ctx context.Context, retain func(*watch.ExitSource)) (bool, bool, error) {
	folder, err := p.hostFolder()
	if err != nil {
		return false, false, err
	}
	pids, covered, err := observeFolderExits(ctx, []string{folder}, retain)
	return len(pids) != 0, covered, err
}

// ApplyStagedWatchingHost keeps the staged-package checks and uses the
// resident caller's exit observation during the installer admission checks.
func (p DesktopIntegration) ApplyStagedWatchingHost(ctx context.Context, dir string, keep func(context.Context) error, running func() (bool, error)) error {
	return p.applyStaged(ctx, dir, func(ctx context.Context, path, action string) error {
		return p.runPackageWithHost(ctx, path, action, keep, running)
	})
}

func (p DesktopIntegration) runPackage(ctx context.Context, path, action string) error {
	return p.runPackageWithAdmission(ctx, path, action, nil)
}

func (p DesktopIntegration) runPackageWithAdmission(ctx context.Context, path, action string, keep func(context.Context) error) error {
	return p.runPackageWithHost(ctx, path, action, keep, p.Running)
}

func (p DesktopIntegration) runPackageWithHost(ctx context.Context, path, action string, keep func(context.Context) error, hostRunning func() (bool, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A package that declares it replaces no file of its app installs and
	// updates while the app is open: each build of the app's host files goes
	// in its own folder, and open chats reconnect. Any other package waits
	// until the app is closed.
	running := false
	if !p.KeepsHostFiles {
		var err error
		if running, err = hostRunning(); err != nil {
			return err
		}
	}
	if running {
		return &DesktopInstallerFailure{Reason: fmt.Sprintf("Close %s completely, then try again.", p.Title), diagnostic: ErrDesktopIntegrationRunning}
	}
	installerSettingsMu.Lock()
	defer installerSettingsMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	current, reinstall, err := p.packageState()
	if err != nil || current != action {
		return errors.Join(err, errors.New("The desktop integration changed. Check Apps again."))
	}
	properties := integrationInstallProperties(p, reinstall, keep != nil)
	previous, _, _ := setInternalUI.Call(installUILevel(p), 0)
	defer setInternalUI.Call(previous, 0)
	if keep != nil {
		if err := keep(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	code, err := installerchange.InstallProduct(installerchange.Change{Kind: "install", Package: path, Arguments: []string{properties}}, properties)
	if err != nil {
		return err
	}
	if err := msiResult(uintptr(code), "apply the desktop integration"); err != nil {
		if code == 1603 {
			if running, checkErr := hostRunning(); checkErr == nil && running {
				return errors.Join(err, ErrDesktopIntegrationRunning)
			}
		}
		return err
	}
	if after, _, err := p.packageState(); err != nil || after != "repair" {
		return errors.Join(err, errors.New("Windows Installer did not confirm the expected desktop integration."))
	}
	return nil
}

// ApplyIntegrationUpdate installs the pinned package of an integration with
// no official host program over its installed release.
func (p DesktopIntegration) ApplyIntegrationUpdate(ctx context.Context, transfer Transfer) error {
	return p.applySource(ctx, "update", transfer, func(ctx context.Context, path, action string) error {
		if err := updateSignerAdmits(p, path); err != nil {
			return err
		}
		return p.runPackageWithHost(ctx, path, action, nil, func() (bool, error) {
			if p.Host == nil {
				return false, nil
			}
			return p.Running()
		})
	})
}

// waitClosed waits for every running process of the app's official program
// to exit, or for ctx to end.
func (p DesktopIntegration) waitClosed(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var sources []*watch.ExitSource
	defer func() {
		for _, source := range sources {
			source.Close()
		}
	}()
	busy, covered, err := p.ObserveRunning(ctx, func(source *watch.ExitSource) { sources = append(sources, source) })
	if err != nil || !busy {
		return err
	}
	if !covered {
		return errors.New("OpenAbstractions can't watch " + p.Title + " close.")
	}
	for _, source := range sources {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-source.Exited():
		}
	}
	return nil
}

// installUILevel is no window, or for a machine package the progress bar
// that lets Windows Installer ask the administrator question.
func installUILevel(p DesktopIntegration) uintptr {
	if p.Machine && !p.PerUser {
		return installUILevelConsent
	}
	return installUILevelNone
}
