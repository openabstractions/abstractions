package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// SetupSourceFolder is the folder the running Setup started from, "" when
// no Setup named one. A package file there is used only when the installed
// package list pins its name, size and SHA-256.
var SetupSourceFolder string

// setupSourcePackage is the file of the package name with the pinned size in
// the Setup folder's subfolder packages, where a test version keeps its
// packages, or else in the Setup folder itself; "" when neither has it.
func setupSourcePackage(name string, bytes int64) string {
	folder := SetupSourceFolder
	if folder == "" || !filepath.IsAbs(folder) || name == "" || filepath.Base(name) != name || !extensionFile.MatchString(name) {
		return ""
	}
	for _, path := range []string{filepath.Join(folder, "packages", name), filepath.Join(folder, name)} {
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() == bytes {
			return path
		}
	}
	return ""
}

// machineUpdateStage is the account's folder of checked machine packages
// that wait for the one elevated install. Tests replace it.
var machineUpdateStage = func() (string, error) {
	home, err := CurrentHome()
	if err != nil {
		return "", err
	}
	if home.Isolated {
		return "", errors.New("an isolated account installs no package for every account")
	}
	return filepath.Join(home.Config, "package-updates"), nil
}

// elevatedPackageInstall starts the installed OpenAbstractions program as
// administrator with --install-packages stage and waits for it: one
// administrator question for every staged package. Tests replace it.
var elevatedPackageInstall = runElevatedPackageInstall

// copyPinned copies src to dst through a new file beside dst and keeps it
// only when its bytes have the pinned size and SHA-256.
func copyPinned(src, dst, sha string, size int64) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	hash := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, size+1))
	if err := errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
		return errors.Join(err, os.Remove(out.Name()))
	}
	if want, werr := hex.DecodeString(sha); n != size || werr != nil || !bytes.Equal(hash.Sum(nil), want) {
		return errors.Join(fmt.Errorf("%s differs from its pin", filepath.Base(dst)), os.Remove(out.Name()))
	}
	if err := os.Rename(out.Name(), dst); err != nil {
		return errors.Join(err, os.Remove(out.Name()))
	}
	return nil
}

// stageMachinePackage is stageMachineUpdate; tests replace it.
var stageMachinePackage = stageMachineUpdate

// stageMachineUpdate checks p's package from its sources against its pin
// and the installed copy's publisher, and copies it into stage.
func stageMachineUpdate(ctx context.Context, p DesktopIntegration, transfer Transfer, stage string) error {
	return p.applySource(ctx, "update", transfer, func(_ context.Context, path, _ string) error {
		if err := updateSignerAdmits(p, path); err != nil {
			return err
		}
		return copyPinned(path, filepath.Join(stage, p.File), p.SHA256, p.Bytes)
	})
}

// InstallStagedMachinePackages is the elevated side of the one
// administrator question: for every installed integration the installed
// package list updates per machine, it copies the staged file of that name
// into the machine packages folder, checking size and SHA-256, and installs
// it from there with the publisher check again. A file the list does not
// name is never read. A package whose app the hosts catalog declares and
// that app is open stays as it is until the next pass.
func InstallStagedMachinePackages(ctx context.Context, stage string, hosts Catalog) error {
	rows, ok := installedIntegrationRows()
	if !ok {
		return errors.New("this installation holds no package list")
	}
	core, err := ReleaseVersion()
	if err != nil {
		return err
	}
	folder := machinePackagesFolder()
	if folder == "" {
		return errors.New("this installation has no folder of packages for every account")
	}
	c := hosts
	c.IntegrationReleases = rows
	var failed error
	for _, m := range c.PendingIntegrationUpdates(ctx, core) {
		if m.Target == nil || !m.Target.Machine || filepath.Base(m.Target.File) != m.Target.File {
			continue
		}
		src := filepath.Join(stage, m.Target.File)
		if _, err := os.Lstat(src); err != nil {
			continue
		}
		p := c.integrationPackage(*m.Target, m.Title)
		if p.Host != nil && !p.KeepsHostFiles {
			if running, err := integrationHostRunning(p); err != nil || running {
				failed = errors.Join(failed, err, fmt.Errorf("%s: %w", m.Title, ErrDesktopIntegrationRunning))
				continue
			}
		}
		if err := copyPinned(src, filepath.Join(folder, m.Target.File), m.Target.SHA256, m.Target.Bytes); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		// This process is the administrator: the package installs for
		// everyone and Windows Installer asks nothing.
		p.Machine, p.Elevated = false, true
		failed = errors.Join(failed, applyIntegrationUpdate(ctx, p, nil))
	}
	return failed
}
