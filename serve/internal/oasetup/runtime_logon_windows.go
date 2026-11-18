package oasetup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"

	"path/filepath"
	"strings"
	"syscall"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const RuntimeLogonKey = `Software\Microsoft\Windows\CurrentVersion\Run`

const RuntimeLogonName = "OpenAbstractions runtime"

const PresenterLogonName = "OpenAbstractions presenter"

// presenterImage is the Asks presenter installed beside the runtime: the one
// program that draws native questions and notifications. Before it, the
// presenter entry started the Panel's background mode (legacyPresenterImage).
const (
	PresenterImage       = "OpenAbstractions Presenter.exe"
	LegacyPresenterImage = "Abstraction Panel.exe"
	PresenterArguments   = "--background"
)

type LogonValue struct {
	Kind uint32
	Data []byte
}

func (v LogonValue) Equal(other LogonValue) bool {
	return v.Kind == other.Kind && bytes.Equal(v.Data, other.Data)
}

func RuntimeLogonCommand(program, arguments string) (LogonValue, error) {
	command := windows.EscapeArg(program) + " " + arguments
	// Run values have a documented 260-character command limit, including NUL.
	units, err := syscall.UTF16FromString(command)
	if err != nil || len(units) > 260 {
		return LogonValue{}, errors.New("runtime login command exceeds the Windows Run limit")
	}
	raw := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(raw[i*2:], unit)
	}
	return LogonValue{registry.SZ, raw}, nil
}

func ReadRuntimeLogonValue(name string) (LogonValue, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, RuntimeLogonKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return LogonValue{}, false, nil
	}
	if err != nil {
		return LogonValue{}, false, err
	}
	defer k.Close()
	n, kind, err := k.GetValue(name, nil)
	if errors.Is(err, registry.ErrNotExist) {
		return LogonValue{}, false, nil
	}
	if err != nil {
		return LogonValue{}, false, err
	}
	if n > 4096 {
		return LogonValue{}, false, errors.New("runtime login value is oversized")
	}
	raw := make([]byte, n)
	n, kind, err = k.GetValue(name, raw)
	if err != nil {
		return LogonValue{}, false, err
	}
	return LogonValue{kind, raw[:n]}, true, nil
}

func RemoveRuntimeLogonValue(name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, RuntimeLogonKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.DeleteValue(name)
}

// The installer commit runs from its Binary table after installed files may
// have gone. Its prior ToolsFolder is data, not a program to execute or probe.
func removeInstalledRuntimeLogon(ctx context.Context, folder string) error {
	if err := StartGuard(); err != nil {
		return err
	}
	if err := RefuseVirtualizedProfile("remove login", bootstrap.CurrentProfileView); err != nil {
		return err
	}
	return RemoveWindowsLogon(ctx, folder, ReadRuntimeLogonValue, RemoveRuntimeLogonValue)
}

func RemoveWindowsLogon(ctx context.Context, folder string, read func(string) (LogonValue, bool, error), remove func(string) error) error {
	// MSI's quoted-directory idiom ends in a dot so a final slash cannot escape
	// the quote. Accept exactly that suffix plus ordinary canonical drive paths.
	folder = strings.TrimSuffix(folder, `\.`)
	volume := filepath.VolumeName(folder)
	if !filepath.IsAbs(folder) || len(volume) != 2 || volume[1] != ':' || !((volume[0] >= 'A' && volume[0] <= 'Z') || (volume[0] >= 'a' && volume[0] <= 'z')) || filepath.Clean(folder) != folder || strings.Contains(folder, "/") || identity.LocalPath(folder) != nil {
		return errors.New("remove login requires the prior canonical local-drive ToolsFolder")
	}
	var failures []error
	for i, name := range []string{RuntimeLogonName, PresenterLogonName} {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		program, arguments := filepath.Join(folder, WindowlessName), "serve supervisor"
		if i == 1 {
			program, arguments = filepath.Join(folder, PresenterImage), PresenterArguments
		}
		expected, err := RuntimeLogonCommand(program, arguments)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		// A presenter entry not reconciled since its upgrade still starts
		// the Panel's background mode beside this runtime.
		previous := expected
		if i == 1 {
			if previous, err = RuntimeLogonCommand(filepath.Join(folder, LegacyPresenterImage), PresenterArguments); err != nil {
				return errors.Join(append(failures, err)...)
			}
		}
		value, present, err := read(name)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !present {
			continue
		}
		if !value.Equal(expected) && !value.Equal(previous) {
			failures = append(failures, fmt.Errorf("remove login retained foreign value %q", name))
			continue
		}
		current, present, err := read(name)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !present || !current.Equal(value) {
			failures = append(failures, fmt.Errorf("remove login retained changed value %q", name))
			continue
		}
		if err := remove(name); err != nil {
			failures = append(failures, fmt.Errorf("remove login %q: %w", name, err))
		}
	}
	return errors.Join(failures...)
}
