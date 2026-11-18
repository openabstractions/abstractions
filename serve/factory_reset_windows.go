package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-credentials/go"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func factoryResetRoots() (resetRoots, error) {
	if err := refuseVirtualizedProfile("factory-reset", bootstrap.CurrentProfileView); err != nil {
		return resetRoots{}, err
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return resetRoots{}, errors.New("factory-reset: run as your ordinary account")
	}
	return factoryResetAccountRoots()
}

func factoryResetAccountRoots() (resetRoots, error) {
	local, roaming, err := layout.WindowsAccountFolders(layout.Current())
	if err != nil {
		return resetRoots{}, err
	}
	return resetRoots{local, roaming}, nil
}

// factoryResetUninstallPath is where Windows lists installed products; tests
// replace it.
var factoryResetUninstallPath = `Software\Microsoft\Windows\CurrentVersion\Uninstall`

// Conservative admission for old installed versions, which have no reset
// guard. The user follows the existing uninstall flow; reset never kills or
// unregisters a foreign process. Ambiguous inspection fails closed. The
// refusal names every product, service and program that is left and how to
// remove or close it. A Setup entry holds no program of its own: each
// product its chain installed has its own entry, which still refuses. The
// reset writes each Setup entry to out with the command that removes it.
func factoryResetOffline(out io.Writer) error {
	products, setups, err := factoryResetProducts()
	if err != nil {
		return err
	}
	running, err := factoryResetRunning()
	if err != nil {
		return err
	}
	left := slices.Concat(products, running)
	if len(left) == 0 {
		for _, line := range setups {
			if _, err := io.WriteString(out, line+"\n"); err != nil {
				return err
			}
		}
		return nil
	}
	return errors.New("factory-reset: OpenAbstractions is still installed or running. Nothing was reset. Finish these first:\n  " + strings.Join(slices.Concat(left, setups), "\n  "))
}

// factoryResetRunning is one line for the OA service and for each OA program
// that runs; tests replace it.
var factoryResetRunning = func() ([]string, error) {
	service, err := factoryResetService()
	if err != nil {
		return nil, err
	}
	programs, err := factoryResetPrograms()
	return slices.Concat(service, programs), err
}

// setupBundleUpgradeCode is the family of every "OpenAbstractions Setup"
// bundle (installer/apps/bundle.wxs).
const setupBundleUpgradeCode = "{5C2E44B1-6F0B-4D7E-9B1F-2E7A0C3D9A41}"

// factoryResetProducts is one line for each installed OpenAbstractions
// product, and apart from them one line for each Setup entry Windows hides
// from Settings.
func factoryResetProducts() (products, setups []string, err error) {
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
			k, err := registry.OpenKey(root, factoryResetUninstallPath, registry.READ|view)
			if errors.Is(err, registry.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, nil, err
			}
			names, err := k.ReadSubKeyNames(-1)
			if err != nil {
				k.Close()
				return nil, nil, err
			}
			for _, name := range names {
				line, setup, err := factoryResetProduct(k, name, view)
				if err != nil {
					k.Close()
					return nil, nil, err
				}
				// Both views list one per-account entry.
				if line == "" || slices.Contains(products, line) || slices.Contains(setups, line) {
					continue
				}
				if setup {
					setups = append(setups, line)
				} else {
					products = append(products, line)
				}
			}
			k.Close()
		}
	}
	return products, setups, nil
}

// factoryResetProduct is the line of the uninstall entry name, empty for a
// product that is not OpenAbstractions. setup reports a hidden Setup bundle
// entry.
func factoryResetProduct(list registry.Key, name string, view uint32) (line string, setup bool, err error) {
	entry, err := registry.OpenKey(list, name, registry.READ|view)
	if err != nil {
		return "", false, err
	}
	defer entry.Close()
	display, _, err := entry.GetStringValue("DisplayName")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return "", false, err
	}
	publisher, _, _ := entry.GetStringValue("Publisher")
	if !strings.Contains(strings.ToLower(display), "openabstractions") && !(display == "Abstraction" && publisher == "Open Abstractions") {
		return "", false, nil
	}
	if version, _, err := entry.GetStringValue("DisplayVersion"); err == nil && !strings.Contains(display, version) {
		display += " " + version
	}
	if hidden, _, err := entry.GetIntegerValue("SystemComponent"); err != nil || hidden != 1 {
		return display + ": uninstall it in Settings > Apps > Installed apps.", false, nil
	}
	families, _, _ := entry.GetStringsValue("BundleUpgradeCode")
	setup = slices.ContainsFunc(families, func(code string) bool { return strings.EqualFold(code, setupBundleUpgradeCode) })
	command, _, err := entry.GetStringValue("QuietUninstallString")
	if setup {
		if err != nil || command == "" {
			return display + " is left in Windows' list of installed programs and holds no program. Its entry is " + name + ".", true, nil
		}
		return display + " is left in Windows' list of installed programs and holds no program. To remove it, run in PowerShell: & " + command, true, nil
	}
	if err != nil || command == "" {
		return display + ": Windows hides it in Settings. Its uninstall entry is " + name + ".", false, nil
	}
	return display + ": Windows hides it in Settings. Run in PowerShell: & " + command, false, nil
}

func factoryResetService() ([]string, error) {
	scm, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return nil, err
	}
	defer windows.CloseServiceHandle(scm)
	name, _ := windows.UTF16PtrFromString(hostServiceName)
	service, err := windows.OpenService(scm, name, windows.SERVICE_QUERY_STATUS)
	if err == nil {
		windows.CloseServiceHandle(service)
		return []string{"Windows service " + hostServiceName + ": uninstall OpenAbstractions to remove it."}, nil
	}
	if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil, err
	}
	return nil, nil
}

func factoryResetPrograms() ([]string, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snap)
	var lines []string
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		if entry.ProcessID == uint32(os.Getpid()) {
			continue
		}
		image := windows.UTF16ToString(entry.ExeFile[:])
		if resetProcessName(image) {
			lines = append(lines, fmt.Sprintf("%s (process %d) is running: close it.", image, entry.ProcessID))
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return lines, nil
}

func resetProcessName(image string) bool {
	for _, name := range oaProgramFiles(append(oaProgramStems, oaWindowlessStem)) {
		if identity.SamePathName(image, name) {
			return true
		}
	}
	return false
}

func runtimeSettingsGuard(ctx context.Context, options runtimeFlags) (func(), error) {
	return runtimeStateGuard(ctx, options, factoryResetAccountRoots, resetGuard)
}

func settingsAccountRoots() (resetRoots, error) { return factoryResetAccountRoots() }

// Hold exact OA-profile files without read/write sharing while the directory
// entry moves. This neither inspects nor blocks any unrelated WebView profile.
// New Panel instances are also excluded by the shared account lifecycle guard.
func factoryResetProfileGuard(ctx context.Context, r resetRoots) (func(), error) {
	profile := filepath.Join(r.Roaming, "Abstraction Panel")
	if err := resetSafePath(ctx, profile); err != nil {
		return nil, err
	}
	var held []windows.Handle
	var paths []string
	release := func() {
		for _, h := range held {
			windows.CloseHandle(h)
		}
	}
	err := filepath.WalkDir(profile, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && path == profile {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := resetSafePath(ctx, path); err != nil {
			return err
		}
		paths = append(paths, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			release()
			return nil, err
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			release()
			return nil, fmt.Errorf("factory-reset: OA Panel profile is busy at %s; close the OA Panel and its profile processes before retrying: %w", path, err)
		}
		held = append(held, h)
	}
	return release, nil
}

func factoryResetSecretPlan() ([]string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return credentials.WindowsAccountSecretTargets(u.User.Sid.String())
}
func factoryResetSecrets(targets []string, out io.Writer) error {
	report, err := credentials.DeleteWindowsAccountSecretTargets(targets)
	if _, writeErr := fmt.Fprintf(out, "OS credentials irreversibly deleted: %d; remaining: %d. File restore does not recover deleted OS secrets.\n", len(report.Deleted), len(report.Remaining)); writeErr != nil {
		return errors.Join(err, writeErr)
	}
	return err
}
