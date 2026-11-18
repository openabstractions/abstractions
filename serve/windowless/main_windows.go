// Command openabstractionsw is the windowless stub. The Startup shortcut, the
// login Run value and post-install activation name it, so the console runtime
// they start shows no console window. It makes no OA call and holds no OA
// authority: no rights list names it, and the runtime it starts proves itself
// by its own path and signer.
//
// It resolves openabstractions.exe from its own folder, never from PATH or the
// working directory, holds that file against writes, and starts it only when
// it carries the same Authenticode signer as this stub, or when both are
// unsigned development builds. The target runs hidden with this stub's
// arguments, in a job that ends it when the stub ends. A child the
// target starts with CREATE_BREAKAWAY_FROM_JOB, such as the detached runtime,
// leaves that job as it leaves any caller's job.
//
// For the host command, `serve supervisor`, it registers itself with Restart
// Manager and holds a hidden session window, because the runtime it starts
// has no console window to restart into (session_windows.go).
//
// Exit status: the target's own, or 1 when the target cannot start and 3 when
// its signer differs. A windowless image has no console, so the status is its
// only report.
package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	supervision "github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

const (
	targetName  = "openabstractions.exe"
	exitNotNow  = 1
	exitRefused = 3
	// stopWait bounds a forced stop of the target's tree.
	stopWait = 10 * time.Second
)

var errSigner = errors.New("openabstractions.exe beside the stub carries a different signer")

func main() {
	code, _ := run(context.Background(), os.Args[1:])
	os.Exit(code)
}

// run starts the target with args and returns its exit status.
func run(ctx context.Context, args []string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return exitNotNow, err
	}
	stub, err := holdImage(self)
	if err != nil {
		return exitNotNow, err
	}
	target, err := holdImage(filepath.Join(filepath.Dir(self), targetName))
	if err != nil {
		stub.Close()
		return exitNotNow, err
	}
	// The stub's own hold ends with the signer comparison: an update may
	// move the running stub aside while its target runs.
	err = sameSigner(stub, target)
	stub.Close()
	if err != nil {
		target.Close()
		return exitRefused, err
	}
	// The held handle denies writes until the process has mapped the image.
	process, err := start(ctx, target.Name(), args)
	target.Close()
	if err != nil {
		return exitNotNow, err
	}
	done := make(chan struct{})
	if isHost(args) {
		// Restart Manager restarts this stub with the host command, so a
		// restart opens no console. Both steps fail open: without them the
		// host runs and only an update's restart is lost.
		//unchecked: a host without a restart registration still runs; the next sign-in or client call starts it
		registerRestart()
		//unchecked: without the window Restart Manager ends the stub by force, and its job ends the runtime
		holdSessionWindow(done)
	}
	status, err := process.Wait()
	close(done)
	if err != nil {
		return exitNotNow, err
	}
	return status, nil
}

// holdImage opens path for reading and lets others only read it, so the
// verified bytes are the bytes CreateProcess maps.
func holdImage(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// sameSigner compares the two held images' Authenticode signers. Two
// unsigned images, a development build, compare equal.
func sameSigner(stub, target *os.File) error {
	stubCode, _, stubKey, err := identity.VerifyHeldFilePublisher(stub, nil)
	if err != nil {
		return err
	}
	targetCode, _, targetKey, err := identity.VerifyHeldFilePublisher(target, nil)
	if err != nil {
		return err
	}
	if stubCode.Trusted != targetCode.Trusted || stubKey != targetKey || stubCode.Issuer != targetCode.Issuer {
		return errSigner
	}
	return nil
}

// start runs the target hidden in a kill-on-close job through facade
// supervision, which ends the target when the stub ends. A child the target
// starts with CREATE_BREAKAWAY_FROM_JOB leaves that job.
func start(ctx context.Context, image string, args []string) (*supervision.Process, error) {
	return supervision.Start(ctx, supervision.Options{
		Executable:     image,
		Args:           args,
		Stdin:          standard(os.Stdin),
		Stdout:         standard(os.Stdout),
		Stderr:         standard(os.Stderr),
		ForceTimeout:   stopWait,
		AllowBreakaway: true,
	})
}

// standard passes one of the stub's own standard handles when a caller
// redirected it; supervision gives the target the null device otherwise.
func standard(f *os.File) *os.File {
	if f == nil {
		return nil
	}
	if h := windows.Handle(f.Fd()); h == 0 || h == windows.InvalidHandle {
		return nil
	}
	if _, err := f.Stat(); err != nil {
		return nil
	}
	return f
}
