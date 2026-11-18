package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"time"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"golang.org/x/sys/windows"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	clicommand "github.com/openabstractions/abstractions/serve/command"
)

func activateInstalled(ctx context.Context) error {
	name, reason, err := oasetup.SupervisorForActivation(oasetup.CurrentSupervisor)
	if err != nil {
		return err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	return activateWindows(ctx, windowsActivation{
		instance: name, sc: filepath.Join(system, "sc.exe"), fallbackReason: reason,
		run: startCommand, launch: func(image string, args ...string) error { return launchDetached(ctx, image, args...) }, executable: os.Executable, stat: os.Stat, refusal: oasetup.RefuseDuringUpgrade,
		profile: bootstrap.CurrentProfileView, shellLaunch: oasetup.LaunchThroughShell,
		report: func(reason string) { fmt.Fprintln(os.Stderr, "start: "+reason+"; activating the owned per-user host") },
	})
}

// startedPresenter brings up this session's presenter after a start, which
// presenterAfterStart decides.
func startedPresenter(ctx context.Context, output, diagnostics io.Writer) error {
	claims := oasetup.PresenterClaims{Logf: func(string, ...any) {}, Logged: map[string]clicommand.ClaimOwner{}}
	activate := func(ctx context.Context, _ io.Writer) error {
		return handOffPresenter(ctx, os.Executable, startDetachedWith)
	}
	if presenterDispatched {
		activate = oasetup.ActivateInstalledPresenter
	}
	return presenterAfterStart(ctx, output, diagnostics, oasetup.CurrentSupervisor, claims.Alive, activate)
}

// presenterDispatchVariable marks a start that another start handed the
// presenter launch to. That start asks the desktop shell itself.
const presenterDispatchVariable = "OA_START_PRESENTER_DISPATCH"

// presenterDispatched holds the mark this process started with. The mark
// leaves the environment at package start, so no program this process starts
// inherits it.
var presenterDispatched = takePresenterDispatch()

func takePresenterDispatch() bool {
	value, ok := os.LookupEnv(presenterDispatchVariable)
	if ok {
		_ = os.Unsetenv(presenterDispatchVariable)
	}
	return value == "1"
}

// handOffPresenter starts a detached `start` with the caller's remaining
// time and returns without waiting. That start finds the runtime ready and
// asks the desktop shell for the presenter, so a shell that answers late
// never holds this start after "runtime ready".
func handOffPresenter(ctx context.Context, executable func() (string, error), launch func(string, []string, []string) error) error {
	self, err := executable()
	if err != nil {
		return err
	}
	budget := startReadinessLimit
	if deadline, ok := ctx.Deadline(); ok {
		budget = time.Until(deadline)
	}
	if budget <= 0 {
		return context.DeadlineExceeded
	}
	if err := launch(self, []string{"start", "--timeout", budget.String()}, []string{presenterDispatchVariable + "=1"}); err != nil {
		return fmt.Errorf("native presenter delivery deferred: %w", err)
	}
	return nil
}

// startDetachedWith starts image outside the caller's console and, when the
// caller's job allows it, outside that job, with extra environment entries.
func startDetachedWith(image string, args, env []string) error {
	run := func(flags uint32) error {
		cmd := childproc.Hidden(exec.Command(image, args...))
		cmd.Dir = filepath.Dir(image)
		cmd.Env = append(os.Environ(), env...)
		cmd.SysProcAttr.HideWindow = true
		cmd.SysProcAttr.CreationFlags |= flags
		if err := cmd.Start(); err != nil {
			return err
		}
		return cmd.Process.Release()
	}
	flags := uint32(oasetup.DetachedProcess | oasetup.CreateNewProcessGroup)
	err := run(flags | oasetup.CreateBreakawayFromJob)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		err = run(flags)
	}
	return err
}

// presenterAfterStart starts the installed presenter in this session when
// the installation is for everyone and no presenter of this account runs
// here. The per-session service host of such an installation supervises no
// presenter. A supervisor of an installation for one person keeps its own.
// A presenter that fails to come up is reported on diagnostics.
func presenterAfterStart(ctx context.Context, output, diagnostics io.Writer, supervisor func() (string, error), alive func() bool, activate func(context.Context, io.Writer) error) error {
	instance, _, err := oasetup.SupervisorForActivation(supervisor)
	if err != nil || instance == "" || alive() {
		return nil
	}
	if err := activate(ctx, output); err != nil {
		_, err = fmt.Fprintln(diagnostics, err)
		return err
	}
	return nil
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
			return oasetup.RefuseVirtualizedProfile("start", a.profile)
		}
		if view.Virtualized {
			// A host launched from here would inherit the package's private
			// AppData. The desktop shell starts it with the real profile.
			if a.shellLaunch == nil {
				return oasetup.RefuseVirtualizedProfile("start", a.profile)
			}
			err := oasetup.ShellWithin(ctx, func() error { return a.shellLaunch(twin, filepath.Dir(twin), "serve", "supervisor") })
			if errors.Is(err, oasetup.ErrRuntimeReadyDuringShell) {
				return nil
			}
			if errors.Is(err, oasetup.ErrNoShell) {
				return &oasetup.ExitError{Code: oasetup.ExitVirtualizedProfile, Err: fmt.Errorf("start: virtualized_caller_no_shell: this process sees package %s's private copy of AppData, and no desktop shell of this account can start the runtime: %w", view.Family, err)}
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
	start := func(image string, args []string, flags uint32) error {
		return startDetachedWatched(image, args, flags, watch)
	}
	return launchOutsideCallerJob(ctx, image, args, start, oasetup.LaunchThroughShell, os.Stderr)
}

func launchOutsideCallerJob(ctx context.Context, image string, args []string, start func(string, []string, uint32) error, shell func(string, string, ...string) error, log io.Writer) error {
	flags := uint32(oasetup.DetachedProcess | oasetup.CreateNewProcessGroup)
	err := start(image, args, flags|oasetup.CreateBreakawayFromJob)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		err = oasetup.ShellWithin(ctx, func() error { return shell(image, filepath.Dir(image), args...) })
		if errors.Is(err, oasetup.ErrRuntimeReadyDuringShell) {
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
