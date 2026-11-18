package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"unicode/utf16"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type windowsLogonOps struct {
	selection  func(context.Context) (bootstrap.Selection, error)
	account    func() (string, error)
	guard      func() error
	executable func() (string, error)
	plain      func(string) error
	stat       func(string) (os.FileInfo, error)
	read       func(string) (oasetup.LogonValue, bool, error)
	write      func(string, oasetup.LogonValue) error
	remove     func(string) error
}

func reconcileRuntimeLogon(ctx context.Context, enabled bool) error {
	return reconcileWindowsLogon(ctx, enabled, installedWindowsLogonOps())
}

// installedWindowsLogonOps binds this account's installed runtime and its
// HKCU Run values.
func installedWindowsLogonOps() windowsLogonOps {
	return windowsLogonOps{
		selection: bootstrap.SelectInstalled,
		account: func() (string, error) {
			u, err := windows.GetCurrentProcessToken().GetTokenUser()
			if err != nil {
				return "", err
			}
			return u.User.Sid.String(), nil
		},
		guard: func() error {
			if err := oasetup.StartGuard(); err != nil {
				return err
			}
			return oasetup.RefuseVirtualizedProfile("runtime login", bootstrap.CurrentProfileView)
		},
		executable: os.Executable, plain: programfiles.CheckPlainPath, stat: os.Lstat,
		read: oasetup.ReadRuntimeLogonValue, write: writeRuntimeLogonValue, remove: oasetup.RemoveRuntimeLogonValue,
	}
}

// readRuntimeLogon reads this account's two owned Run entries with the
// operations reconcileRuntimeLogon uses.
func readRuntimeLogon(ctx context.Context) (runtime, presenter bool, err error) {
	return readWindowsLogon(ctx, installedWindowsLogonOps())
}

// windowsLogonEntries validates this account's installation and returns the
// two owned Run entries' names and exact values. presenter is false when the
// installation has no presenter. It reads and writes no Run value.
func windowsLogonEntries(ctx context.Context, ops windowsLogonOps) (names []string, values []oasetup.LogonValue, presenter bool, err error) {
	names, values, _, presenter, err = windowsLogonEntriesWithLegacy(ctx, ops)
	return names, values, presenter, err
}

// windowsLogonEntriesWithLegacy also returns, per entry, the value an earlier
// version wrote that this installation replaces: the presenter entry once
// started the Panel's background mode beside this runtime.
func windowsLogonEntriesWithLegacy(ctx context.Context, ops windowsLogonOps) (names []string, values []oasetup.LogonValue, legacy []*oasetup.LogonValue, presenter bool, err error) {
	names, values, presenter, dir, err := windowsLogonCurrentEntries(ctx, ops)
	if err != nil {
		return nil, nil, nil, false, err
	}
	previous, err := oasetup.RuntimeLogonCommand(filepath.Join(dir, oasetup.LegacyPresenterImage), oasetup.PresenterArguments)
	if err != nil {
		return nil, nil, nil, false, err
	}
	return names, values, []*oasetup.LogonValue{nil, &previous}, presenter, nil
}

func windowsLogonCurrentEntries(ctx context.Context, ops windowsLogonOps) (names []string, values []oasetup.LogonValue, presenter bool, dir string, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, false, "", err
	}
	if err := ops.guard(); err != nil {
		return nil, nil, false, "", err
	}
	selected, err := ops.selection(ctx)
	if err != nil {
		return nil, nil, false, "", err
	}
	account, err := ops.account()
	if err != nil {
		return nil, nil, false, "", err
	}
	if selected.EndpointFromEnvironment || selected.Server.Principal.Kind != "windows" || account == "" || selected.Server.Principal.SID != account {
		return nil, nil, false, "", errors.New("runtime login refuses endpoint override or another account's installation")
	}
	self, err := ops.executable()
	if err != nil {
		return nil, nil, false, "", err
	}
	server := filepath.Join(filepath.Dir(self), "openabstractions.exe")
	if !oasetup.SamePrograms(selected.Server.Program, server) {
		return nil, nil, false, "", errors.New("runtime login executable differs from selected installation")
	}
	// Selection retains the MSI InstallLocation spelling used by uninstall.
	// Native file identity admits this process's alias, not its sibling folder.
	dir = filepath.Dir(selected.Server.Program)
	programs := []string{filepath.Join(dir, oasetup.WindowlessName), filepath.Join(dir, oasetup.PresenterImage)}
	arguments := []string{"serve supervisor", oasetup.PresenterArguments}
	names = []string{oasetup.RuntimeLogonName, oasetup.PresenterLogonName}
	values = make([]oasetup.LogonValue, 2)
	presenter = true
	for i, program := range programs {
		if !filepath.IsAbs(program) || identity.LocalPath(program) != nil {
			return nil, nil, false, "", errors.New("runtime login requires an absolute local program")
		}
		info, statErr := ops.stat(program)
		if i == 1 && errors.Is(statErr, os.ErrNotExist) {
			presenter = false
		} else {
			if statErr != nil {
				return nil, nil, false, "", statErr
			}
			if !info.Mode().IsRegular() {
				return nil, nil, false, "", errors.New("runtime login program is not a plain file")
			}
			if err := ops.plain(program); err != nil {
				return nil, nil, false, "", err
			}
		}
		values[i], err = oasetup.RuntimeLogonCommand(program, arguments[i])
		if err != nil {
			return nil, nil, false, "", err
		}
	}
	return names, values, presenter, dir, nil
}

// readWindowsLogon reports whether each owned Run entry holds exactly this
// installation's value. It changes nothing.
func readWindowsLogon(ctx context.Context, ops windowsLogonOps) (runtime, presenter bool, err error) {
	names, values, _, err := windowsLogonEntries(ctx, ops)
	if err != nil {
		return false, false, err
	}
	in := make([]bool, 2)
	for i, name := range names {
		current, present, err := ops.read(name)
		if err != nil {
			return false, false, err
		}
		in[i] = present && current.Equal(values[i])
	}
	return in[0], in[1], nil
}

// logonImages are the programs each owned Run entry has started, runtime
// first, presenter second.
var logonImages = [2][]string{{oasetup.WindowlessName}, {oasetup.PresenterImage, oasetup.LegacyPresenterImage}}

// logonLeftover reports whether value is an owned entry an earlier OA
// installation left behind: a plain string command whose program is one of
// that entry's images at an absolute local path that no longer exists.
func logonLeftover(value oasetup.LogonValue, images []string, stat func(string) (os.FileInfo, error)) bool {
	if value.Kind != registry.SZ || len(value.Data)%2 != 0 {
		return false
	}
	units := make([]uint16, len(value.Data)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(value.Data[i*2:])
	}
	for len(units) > 0 && units[len(units)-1] == 0 {
		units = units[:len(units)-1]
	}
	command := string(utf16.Decode(units))
	program, _, _ := strings.Cut(command, " ")
	if rest, quoted := strings.CutPrefix(command, `"`); quoted {
		var closed bool
		if program, _, closed = strings.Cut(rest, `"`); !closed {
			return false
		}
	}
	if !filepath.IsAbs(program) || identity.LocalPath(program) != nil {
		return false
	}
	own := false
	for _, image := range images {
		own = own || identity.SamePathName(filepath.Base(program), image)
	}
	if !own {
		return false
	}
	_, err := stat(program)
	return errors.Is(err, os.ErrNotExist)
}

// reconcileWindowsLogon writes or removes both owned Run entries. A presenter
// entry an earlier version wrote for the Panel's background mode beside this
// runtime is this installation's own: it is replaced by the presenter's
// value, or removed, as the presenter's own would be. An owned entry whose
// program no longer exists is an earlier installation's leftover and is
// replaced or removed the same way. An entry naming an existing program of
// another installation or product is refused.
func reconcileWindowsLogon(ctx context.Context, enabled bool, ops windowsLogonOps) error {
	names, values, legacy, panel, err := windowsLogonEntriesWithLegacy(ctx, ops)
	if err != nil {
		return err
	}
	// Validate both existing values before any mutation.
	previous := make([]oasetup.LogonValue, 2)
	exists := make([]bool, 2)
	wanted := []bool{enabled, enabled && panel}
	for i := range names {
		previous[i], exists[i], err = ops.read(names[i])
		if err != nil {
			return err
		}
		if exists[i] && !previous[i].Equal(values[i]) && (legacy[i] == nil || !previous[i].Equal(*legacy[i])) && !logonLeftover(previous[i], logonImages[i], ops.stat) {
			return fmt.Errorf("runtime login refuses foreign value %q", names[i])
		}
	}
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, present, err := ops.read(name)
		if err != nil {
			return err
		}
		if present != exists[i] || (present && !current.Equal(previous[i])) {
			return fmt.Errorf("runtime login value %q changed before update", name)
		}
		if wanted[i] && (!present || !current.Equal(values[i])) {
			err = ops.write(name, values[i])
		} else if !wanted[i] && present {
			err = ops.remove(name)
		}
		if err != nil {
			return fmt.Errorf("runtime login update %q: %w", name, err)
		}
	}
	return nil
}

func writeRuntimeLogonValue(name string, value oasetup.LogonValue) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, oasetup.RuntimeLogonKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	units := make([]uint16, len(value.Data)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(value.Data[i*2:])
	}
	return k.SetStringValue(name, string(utf16.Decode(units[:len(units)-1])))
}
