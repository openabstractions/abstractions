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
// remove or close it.
func factoryResetOffline() error {
	products, err := factoryResetProducts()
	if err != nil {
		return err
	}
	service, err := factoryResetService()
	if err != nil {
		return err
	}
	programs, err := factoryResetPrograms()
	if err != nil {
		return err
	}
	left := slices.Concat(products, service, programs)
	if len(left) == 0 {
		return nil
	}
	return errors.New("factory-reset: OpenAbstractions is still installed or running. Nothing was reset. Finish these first:\n  " + strings.Join(left, "\n  "))
}

// factoryResetProducts is one line for each installed OpenAbstractions
// product, the Setup entries Windows hides from Settings included.
func factoryResetProducts() ([]string, error) {
	var lines []string
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		for _, view := range []uint32{registry.WOW64_64KEY, registry.WOW64_32KEY} {
			k, err := registry.OpenKey(root, factoryResetUninstallPath, registry.READ|view)
			if errors.Is(err, registry.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			names, err := k.ReadSubKeyNames(-1)
			if err != nil {
				k.Close()
				return nil, err
			}
			for _, name := range names {
				line, err := factoryResetProduct(k, name, view)
				if err != nil {
					k.Close()
					return nil, err
				}
				// Both views list one per-account entry.
				if line != "" && !slices.Contains(lines, line) {
					lines = append(lines, line)
				}
			}
			k.Close()
		}
	}
	return lines, nil
}

// factoryResetProduct is the line of the uninstall entry name, empty for a
// product that is not OpenAbstractions.
func factoryResetProduct(list registry.Key, name string, view uint32) (string, error) {
	entry, err := registry.OpenKey(list, name, registry.READ|view)
	if err != nil {
		return "", err
	}
	defer entry.Close()
	display, _, err := entry.GetStringValue("DisplayName")
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return "", err
	}
	publisher, _, _ := entry.GetStringValue("Publisher")
	if !strings.Contains(strings.ToLower(display), "openabstractions") && !(display == "Abstraction" && publisher == "Open Abstractions") {
		return "", nil
	}
	if version, _, err := entry.GetStringValue("DisplayVersion"); err == nil && !strings.Contains(display, version) {
		display += " " + version
	}
	if hidden, _, err := entry.GetIntegerValue("SystemComponent"); err != nil || hidden != 1 {
		return display + ": uninstall it in Settings > Apps > Installed apps.", nil
	}
	command, _, err := entry.GetStringValue("QuietUninstallString")
	if err != nil || command == "" {
		return display + ": Windows hides it in Settings. Its uninstall entry is " + name + ".", nil
	}
	return display + ": Windows hides it in Settings. Run in PowerShell: & " + command, nil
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
