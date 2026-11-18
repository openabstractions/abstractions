package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"golang.org/x/sys/windows"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
)

func startGuard() error {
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

func currentSupervisor() (string, error) { return bootstrap.SupervisorName() }

func supervisorForActivation(lookup func() (string, error)) (string, string, error) {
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

func activateInstalled(ctx context.Context) error {
	name, reason, err := supervisorForActivation(currentSupervisor)
	if err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	return activateWindows(ctx, windowsActivation{
		instance: name, sc: filepath.Join(system, "sc.exe"), fallbackReason: reason,
		run: startCommand, launch: func(image string, args ...string) error { return launchDetached(ctx, image, args...) }, executable: os.Executable, stat: os.Stat, refusal: refuseDuringUpgrade,
		profile: bootstrap.CurrentProfileView, shellLaunch: launchThroughShell,
		report: func(reason string) { fmt.Fprintln(os.Stderr, "start: "+reason+"; activating the owned per-user host") },
	})
}

// activateInstalledPresenter uses the installed selection and the existing
// account-bound desktop shell. The presenter's session singleton handles
// duplicate activation; a runtime-only package has no presenter to dispatch.
func activateInstalledPresenter(ctx context.Context, output io.Writer) error {
	selection, err := bootstrap.SelectInstalled(ctx)
	if err != nil {
		return fmt.Errorf("native presenter activation refused: %w", err)
	}
	if selection.EndpointFromEnvironment {
		return errors.New("native presenter activation refuses an endpoint override")
	}
	return activateWindowsPresenter(ctx, selection.Server.Program, os.Executable, os.Lstat, launchThroughShell, output)
}

func activateWindowsPresenter(ctx context.Context, selected string, executable func() (string, error), stat func(string) (os.FileInfo, error), launch func(string, string, ...string) error, output io.Writer) error {
	self, err := executable()
	if err != nil {
		return err
	}
	dir := filepath.Dir(self)
	server := filepath.Join(dir, "openabstractions.exe")
	if !samePrograms(selected, server) {
		return errors.New("native presenter activation refused: this executable differs from the selected installation")
	}
	panel := filepath.Join(dir, presenterImage)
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
	if err := shellWithin(withReadyProbe(ctx, nil), func() error { return launch(panel, dir, presenterArguments) }); err != nil {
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

type windowsActivation struct {
	instance, sc   string
	fallbackReason string
	run            func(context.Context, string, ...string) error
	launch         func(image string, args ...string) error
	executable     func() (string, error)
	stat           func(string) (os.FileInfo, error)
	refusal        func() error
	// profile probes the caller's profile view before a per-user launch; nil
	// reads real.
	profile func() (bootstrap.ProfileView, error)
	// shellLaunch starts the host through this session's desktop shell for a
	// caller whose profile view is virtualized.
	shellLaunch func(image, dir string, args ...string) error
	report      func(string)
}

// activateWindows starts this session's host. A machine installation's
// per-session service instance is started through the SCM when this sign-in
// has one. Otherwise, per-user or in the session that installed for everyone,
// the windowless image beside this program is launched detached as
// `serve supervisor`. The upgrade exclusion refuses first, with exit status 1.
func activateWindows(ctx context.Context, a windowsActivation) error {
	twin, err := windowlessImage(a.executable, a.stat)
	if err != nil {
		return fmt.Errorf("start absent: %w", err)
	}
	if err := a.refusal(); err != nil {
		return err
	}
	reason := "User Manager context is absent"
	if a.fallbackReason != "" {
		reason = a.fallbackReason
	}
	if a.instance != "" {
		reason = "this session's per-user service is absent"
		err = a.run(ctx, a.sc, "query", a.instance)
		if err == nil {
			err = a.run(ctx, a.sc, "start", a.instance)
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 1056 {
				return nil
			}
			if !serviceAccessDenied(err) {
				return err
			}
			reason = "per-user service start denied (Windows error 5)"
		} else if serviceAccessDenied(err) {
			reason = "per-user service query denied (Windows error 5)"
		} else {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1060 {
				return err
			}
		}
	}
	if a.report != nil {
		a.report(reason)
	}
	if a.profile != nil {
		view, err := a.profile()
		if err != nil {
			return refuseVirtualizedProfile("start", a.profile)
		}
		if view.Virtualized {
			// A host launched from here would inherit the package's private
			// AppData. The desktop shell starts it with the real profile.
			if a.shellLaunch == nil {
				return refuseVirtualizedProfile("start", a.profile)
			}
			err := shellWithin(ctx, func() error { return a.shellLaunch(twin, filepath.Dir(twin), "serve", "supervisor") })
			if errors.Is(err, errRuntimeReadyDuringShell) {
				return nil
			}
			if errors.Is(err, errNoShell) {
				return &exitError{code: exitVirtualizedProfile, err: fmt.Errorf("start: virtualized_caller_no_shell: this process sees package %s's private copy of AppData, and no desktop shell of this account can start the runtime: %w", view.Family, err)}
			}
			return err
		}
	}
	return a.launch(twin, "serve", "supervisor")
}

func serviceAccessDenied(err error) bool {
	var exit *exec.ExitError
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || (errors.As(err, &exit) && exit.ExitCode() == 5)
}

const (
	detachedProcess        = 0x00000008
	createNewProcessGroup  = 0x00000200
	createBreakawayFromJob = 0x01000000
)

// launchDetached starts the host outside the caller's console, process group
// and job objects: an application's kill-on-close job must not take the shared
// host with it. It breaks away from the caller's job when that job allows it.
// When the job forbids breakaway, this account's desktop shell starts the
// host as its own child, outside every job of the caller, and a log line says
// so. With no such shell the host starts in the caller's job and a log line
// says so. It does not
// wait; `start` observes readiness through the resolver.
func launchDetached(ctx context.Context, image string, args ...string) error {
	watch := exitWatch(ctx)
	start := func(image string, args []string, flags uint32) error { return startDetachedWatched(image, args, flags, watch) }
	return launchOutsideCallerJob(ctx, image, args, start, launchThroughShell, os.Stderr)
}

func launchOutsideCallerJob(ctx context.Context, image string, args []string, start func(string, []string, uint32) error, shell func(string, string, ...string) error, log io.Writer) error {
	flags := uint32(detachedProcess | createNewProcessGroup)
	err := start(image, args, flags|createBreakawayFromJob)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		err = shellWithin(ctx, func() error { return shell(image, filepath.Dir(image), args...) })
		if errors.Is(err, errRuntimeReadyDuringShell) {
			fmt.Fprintln(log, "start: the caller's job forbids breakaway; the runtime answered ready while the desktop shell was asked")
			return nil
		}
		if err == nil {
			// The start output records which launch path ran.
			fmt.Fprintln(log, "start: the caller's job forbids breakaway; the desktop shell started the runtime")
		}
		if err != nil {
			fmt.Fprintln(log, "start: the caller's job forbids breakaway and the desktop shell cannot start the runtime ("+err.Error()+"); the runtime shares the caller's job")
			err = start(image, args, flags)
		}
	}
	if err != nil {
		return fmt.Errorf("activation refused: launch %s %v: %w", image, args, err)
	}
	return nil
}

// errRuntimeReadyDuringShell is a wait on the desktop shell that ended
// because the runtime answered ready: nothing else is started.
var errRuntimeReadyDuringShell = errors.New("the runtime answered ready while the desktop shell was asked")

// shellWithin runs a desktop-shell launch and waits for it at most half of
// the caller's remaining budget, or until the caller ends when it has no
// deadline. A shell in another logon session can hold the COM activation
// until it refuses; the in-job fallback then still starts inside the budget.
// With the start's readiness check in ctx, the wait also ends with
// errRuntimeReadyDuringShell as soon as the runtime answers ready.
// A shell launch that answers after the wait ends also starts a supervisor;
// that host finds the runtime already served.
func shellWithin(ctx context.Context, launch func() error) error {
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
		return errRuntimeReadyDuringShell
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

func startDetached(image string, args []string, flags uint32) error {
	return startDetachedWatched(image, args, flags, nil)
}

// startDetachedWatched starts the host and, with watch, reports its exit on
// watch from the process handle, so `start` ends at once when the runtime it
// started dies.
func startDetachedWatched(image string, args []string, flags uint32, watch chan<- error) error {
	cmd := childproc.Hidden(exec.Command(image, args...))
	cmd.Dir = filepath.Dir(image)
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= flags
	if err := cmd.Start(); err != nil {
		return err
	}
	if watch == nil {
		return cmd.Process.Release()
	}
	go func() {
		state, err := cmd.Process.Wait()
		if err == nil && !state.Success() {
			err = fmt.Errorf("exit status %d", state.ExitCode())
		}
		select {
		case watch <- err:
		default:
		}
	}()
	return nil
}
