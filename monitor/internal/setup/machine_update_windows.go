package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go-core/installerchange"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

var shellExecuteEx = windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")

// shellExecuteInfo is SHELLEXECUTEINFOW on 64-bit Windows.
type shellExecuteInfo struct {
	size       uint32
	mask       uint32
	window     windows.Handle
	verb       *uint16
	file       *uint16
	parameters *uint16
	directory  *uint16
	show       int32
	instance   windows.Handle
	idList     uintptr
	class      *uint16
	classKey   windows.Handle
	hotKey     uint32
	icon       windows.Handle
	process    windows.Handle
}

// runElevatedPackageInstall starts this program, which must lie in the
// per-machine install folder, with the runas verb and waits until it ends
// or ctx ends.
func runElevatedPackageInstall(ctx context.Context, stage string) error {
	// A program started with runas gets a fresh environment without a
	// test's mark, so the start itself is decided here.
	if real, err := installerchange.Admit(installerchange.Change{Kind: "elevated-install", Package: stage, Arguments: []string{"--install-packages", stage}}); !real {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	install := identity.InstallFolder()
	if install == "" {
		return errors.New("only the installed OpenAbstractions installs packages for every account")
	}
	rel, inside, err := fileid.InsideRel(exe, install)
	if err != nil || !inside {
		return errors.Join(errors.New("only the installed OpenAbstractions installs packages for every account"), err)
	}
	// The start names the program by the install folder's own path: a link in
	// the spelling this process was started with is not followed again.
	exe = filepath.Join(install, rel)
	verb, _ := windows.UTF16PtrFromString("runas")
	file, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return err
	}
	params, err := windows.UTF16PtrFromString(syscall.EscapeArg("--install-packages") + " " + syscall.EscapeArg(stage))
	if err != nil {
		return err
	}
	// SEE_MASK_NOCLOSEPROCESS | SEE_MASK_NOASYNC
	info := shellExecuteInfo{mask: 0x40 | 0x100, verb: verb, file: file, parameters: params}
	info.size = uint32(unsafe.Sizeof(info))
	if ok, _, callErr := shellExecuteEx.Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
		if errors.Is(callErr, windows.ERROR_CANCELLED) {
			return errors.New("the administrator question was declined")
		}
		return callErr
	}
	if info.process == 0 {
		return errors.New("the elevated install started with no process handle")
	}
	// Windows Installer finishes or rolls back each package by itself: the
	// caller stops waiting when its context ends and the elevated process
	// runs to its end.
	done := make(chan error, 1)
	go func(process windows.Handle) {
		defer windows.CloseHandle(process)
		if _, err := windows.WaitForSingleObject(process, windows.INFINITE); err != nil {
			done <- err
			return
		}
		var code uint32
		if err := windows.GetExitCodeProcess(process, &code); err != nil {
			done <- err
			return
		}
		if code != 0 {
			done <- fmt.Errorf("the elevated install ended with status %d", code)
			return
		}
		done <- nil
	}(info.process)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
