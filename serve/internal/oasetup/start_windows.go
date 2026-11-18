package oasetup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"golang.org/x/sys/windows"
)

func StartGuard() error {
	var elevated uint32
	var size uint32
	if err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &size); err != nil {
		return fmt.Errorf("start token inspection: %w", err)
	}
	if elevated != 0 {
		return fmt.Errorf("start refused: run from the user's unelevated session")
	}
	return nil
}

func CurrentSupervisor() (string, error) { return bootstrap.SupervisorName() }

func SupervisorForActivation(lookup func() (string, error)) (string, string, error) {
	name, err := lookup()
	if err == nil || err == os.ErrNotExist {
		return name, "", nil
	}
	// Bootstrap remains strict. Only its native SCM query refusal selects the
	// existing owned host; a denied context registry read still refuses.
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) && strings.HasPrefix(err.Error(), "current supervisor instance query: ") {
		return "", "per-user service lookup denied (Windows error 5)", nil
	}
	return "", "", err
}

// ActivateInstalledPresenter uses the installed selection and the existing
// account-bound desktop shell. The presenter's session singleton handles
// duplicate activation; a runtime-only package has no presenter to dispatch.
func ActivateInstalledPresenter(ctx context.Context, output io.Writer) error {
	selection, err := bootstrap.SelectInstalled(ctx)
	if err != nil {
		return fmt.Errorf("native presenter activation refused: %w", err)
	}
	if selection.EndpointFromEnvironment {
		return errors.New("native presenter activation refuses an endpoint override")
	}
	return ActivateWindowsPresenter(ctx, selection.Server.Program, os.Executable, os.Lstat, LaunchThroughShell, output)
}

func ActivateWindowsPresenter(ctx context.Context, selected string, executable func() (string, error), stat func(string) (os.FileInfo, error), launch func(string, string, ...string) error, output io.Writer) error {
	self, err := executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(self)
	server := filepath.Join(dir, "openabstractions.exe")
	if !SamePrograms(selected, server) {
		return errors.New("native presenter activation refused: this executable differs from the selected installation")
	}
	panel := filepath.Join(dir, PresenterImage)
	info, err := stat(panel)
	if errors.Is(err, os.ErrNotExist) {
		return printPresenterStatus(output, "native presenter absent from this installation")
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("native presenter activation refused: installed presenter is not a regular file")
	}
	// The runtime is ready already; only the shell's own answer or the budget
	// ends this wait.
	if err := ShellWithin(WithReadyProbe(ctx, nil), func() error { return launch(panel, dir, PresenterArguments) }); err != nil {
		return fmt.Errorf("native presenter delivery deferred: %w", err)
	}
	return printPresenterStatus(output, "native presenter dispatched to this account's desktop")
}

func printPresenterStatus(output io.Writer, line string) error {
	err := printLine(output, line)
	// A windowless installer child can have an invalid stdout handle.
	if errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		return nil
	}
	return err
}

const (
	DetachedProcess        = 0x00000008
	CreateNewProcessGroup  = 0x00000200
	CreateBreakawayFromJob = 0x01000000
)

// ErrRuntimeReadyDuringShell is a wait on the desktop shell that ended
// because the runtime answered ready: nothing else is started.
var ErrRuntimeReadyDuringShell = errors.New("the runtime answered ready while the desktop shell was asked")

// ShellWithin runs a desktop-shell launch and waits for it at most half of
// the caller's remaining budget, or until the caller ends when it has no
// deadline. A shell in another logon session can hold the COM activation
// until it refuses; the in-job fallback then still starts inside the budget.
// With the start's readiness check in ctx, the wait also ends with
// errRuntimeReadyDuringShell as soon as the runtime answers ready.
// A shell launch that answers after the wait ends also starts a supervisor;
// that host finds the runtime already served.
func ShellWithin(ctx context.Context, launch func() error) error {
	wait, cancel := context.WithCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		cancel()
		wait, cancel = context.WithDeadline(ctx, time.Now().Add(time.Until(deadline)/2))
	}
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- launch() }()
	ready := make(chan struct{})
	if probe := readyProbe(ctx); probe != nil {
		go awaitReady(wait, probe, ready)
	}
	select {
	case err := <-done:
		return err
	case <-ready:
		return ErrRuntimeReadyDuringShell
	case <-wait.Done():
		return fmt.Errorf("the desktop shell did not answer within half of the start budget: %w", wait.Err())
	}
}

// awaitReady closes ready when probe answers ready, checking at the start's
// own pace until ctx ends.
func awaitReady(ctx context.Context, probe func(context.Context) (bool, error), ready chan<- struct{}) {
	for {
		if ok, err := probe(ctx); err == nil && ok {
			close(ready)
			return
		}
		timer := time.NewTimer(startReadyPace)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
