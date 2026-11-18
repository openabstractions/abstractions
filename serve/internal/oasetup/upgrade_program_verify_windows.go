package oasetup

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

const UpgradeConsoleProgram = "openabstractions.exe"

func serviceVerifyUpgradePrograms(request ServiceRequest, output io.Writer) (err error) {
	const command = "service verify-programs"
	canRecord := request.Scope != "machine" || windows.GetCurrentProcessToken().IsElevated()
	defer func() {
		if err != nil && canRecord {
			RecordInstallerFailure(InstallerActionsPath, request.Scope, command, err, time.Now())
		}
	}()
	programs, err := ParseUpgradePackagePrograms(request.Programs)
	if err != nil {
		return err
	}
	earlier, err := CurrentUpgradePredecessorPrograms()
	if err != nil {
		return err
	}
	verified, err := VerifyInstalledUpgradePrograms(request.Folder, request.Scope, programs, earlier)
	if err != nil {
		return err
	}
	for _, name := range UpgradeProcessNames {
		if digest, present := verified[name]; present && canRecord {
			RecordInstallerNote(InstallerActionsPath, request.Scope, command, name+" "+digest, time.Now())
		}
	}
	return printPresenterStatus(output, "verified the installed core MSI programs")
}

// Verify only the program names in the incoming core MSI. An optional file
// may be absent, or retain an admitted earlier core digest. The two runtime
// images must both be installed from this package.
func VerifyInstalledUpgradePrograms(folder, scope string, programs map[string]string, earlier UpgradeProgramOrigins) (map[string]string, error) {
	verified, release, err := holdVerifiedInstalledUpgradePrograms(folder, scope, programs, earlier)
	if err != nil {
		return nil, err
	}
	if err := release(); err != nil {
		return nil, err
	}
	return verified, nil
}

func holdVerifiedInstalledUpgradePrograms(folder, scope string, programs map[string]string,
	earlier UpgradeProgramOrigins) (_ map[string]string, _ func() error, err error) {
	if programs[UpgradeConsoleProgram] == "" || programs[WindowlessName] == "" {
		return nil, nil, errors.New("the core MSI does not name both runtime programs")
	}
	root, err := UserInstallFolder(folder)
	if err != nil {
		return nil, nil, errors.New("the installed core folder could not be verified")
	}
	tools, release, err := HoldUpgradeDirectory(filepath.Join(root, "tools"))
	if err != nil {
		return nil, nil, errors.New("the installed tools folder could not be verified")
	}
	heldPrograms := make(map[string]*os.File, len(programs))
	closePrograms := func() error {
		var result error
		for name, held := range heldPrograms {
			if err := held.Close(); err != nil {
				result = errors.Join(result, fmt.Errorf("%s verification did not finish", name))
			}
		}
		release()
		return result
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, closePrograms())
		}
	}()
	verified := make(map[string]string, len(programs))
	for _, name := range UpgradeProcessNames {
		want, listed := programs[name]
		if !listed {
			continue
		}
		required := name == UpgradeConsoleProgram || name == WindowlessName
		held, actual, err := OpenUpgradeProgramImage(tools, name, scope, false)
		if errors.Is(err, fs.ErrNotExist) && !required {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s could not be verified", name)
		}
		heldPrograms[name] = held
		_, predecessor := earlier[name][actual.Digest]
		if actual.Digest != want && (required || !predecessor) {
			return nil, nil, fmt.Errorf("%s did not match its core MSI program proof", name)
		}
		verified[name] = actual.Digest
	}
	return verified, closePrograms, nil
}
