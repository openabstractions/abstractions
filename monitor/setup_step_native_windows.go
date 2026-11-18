//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/probe"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
	"golang.org/x/sys/windows"
)

// setupStepClaimName is the session's setup-step name; a test claims its own
// name so a running Panel's claim never meets it. A Panel takes the mutex
// <name>.Owned by ownership and then holds a handle of <name> itself, which
// Panels of 0.9.0 and earlier 0.9.1 previews read as held while it exists.
var setupStepClaimName = `Local\OpenAbstractions.SetupStep`

// claimSetupStep holds this session's one setup step, so a finish-page
// launch, a presenter resume and a Settings Change never ask twice. A run
// that finds it held, by this version or an older Panel, does not wait.
func claimSetupStep() (release func(), acquired bool, err error) {
	owned, acquired, err := holdOwnedClaim(setupStepClaimName+".Owned", nil, nil)
	if err != nil || !acquired {
		return nil, false, err
	}
	return withEarlierClaim(owned)
}

// withEarlierClaim adds the handle older Panels look for to an owned claim;
// while one of them holds that name, the claim is given back.
func withEarlierClaim(owned func()) (release func(), acquired bool, err error) {
	earlier, acquired, err := claimNamed(setupStepClaimName)
	if err != nil || !acquired {
		owned()
		return nil, false, err
	}
	return func() {
		earlier()
		owned()
	}, true, nil
}

// setupStepEarlierWait is how long a run waits for an older Panel that holds
// the step before it looks again, one second longer each time up to ten;
// tests replace it.
var setupStepEarlierWait = func(ctx context.Context, attempt int) error {
	timer := time.NewTimer(time.Duration(min(attempt+1, 10)) * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// waitSetupStepClaim takes the session's setup step, waiting within ctx
// while another run holds it. An older Panel's hold gives no signal when it
// ends, so that wait looks again after setupStepEarlierWait.
func waitSetupStepClaim(ctx context.Context) (release func(), err error) {
	for attempt := 0; ; attempt++ {
		owned, _, err := holdOwnedClaim(setupStepClaimName+".Owned", ctx.Done(), ctx.Err)
		if err != nil {
			return nil, err
		}
		release, acquired, err := withEarlierClaim(owned)
		if err != nil || acquired {
			return release, err
		}
		if err := setupStepEarlierWait(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

// holdOwnedClaim owns the named mutex claim on one locked thread until
// release. With a stop channel it waits until the mutex is free or stop
// closes, and answers stopped's error then; without, it answers at once. A holder that exits without releasing leaves the mutex
// abandoned, which the next taker owns.
func holdOwnedClaim(claim string, stop <-chan struct{}, stopped func() error) (release func(), acquired bool, err error) {
	name, err := windows.UTF16PtrFromString(claim)
	if err != nil {
		return nil, false, err
	}
	type answer struct {
		owned bool
		err   error
	}
	answered, letGo, released := make(chan answer, 1), make(chan struct{}), make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		mutex, err := windows.CreateMutex(nil, false, name)
		if mutex == 0 {
			answered <- answer{err: fmt.Errorf("hold the setup step: %w", err)}
			return
		}
		defer windows.CloseHandle(mutex)
		handles, timeout := []windows.Handle{mutex}, uint32(0)
		if stop != nil {
			cancel, err := windows.CreateEvent(nil, 1, 0, nil)
			if err != nil {
				answered <- answer{err: err}
				return
			}
			defer windows.CloseHandle(cancel)
			done := make(chan struct{})
			defer close(done)
			go func() {
				select {
				case <-stop:
					//unchecked: the event is ours and open until done closes
					_ = windows.SetEvent(cancel)
				case <-done:
				}
			}()
			handles, timeout = append(handles, cancel), windows.INFINITE
		}
		event, err := windows.WaitForMultipleObjects(handles, false, timeout)
		switch event {
		case windows.WAIT_OBJECT_0, windows.WAIT_ABANDONED:
		case uint32(windows.WAIT_TIMEOUT):
			answered <- answer{}
			return
		case windows.WAIT_OBJECT_0 + 1:
			answered <- answer{err: stopped()}
			return
		default:
			answered <- answer{err: fmt.Errorf("hold the setup step: %w", err)}
			return
		}
		answered <- answer{owned: true}
		<-letGo
		//unchecked: closing the handle below frees a mutex whose release failed
		_ = windows.ReleaseMutex(mutex)
		close(released)
	}()
	got := <-answered
	if !got.owned {
		return nil, false, got.err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			close(letGo)
			<-released
		})
	}, true, nil
}

func claimNamed(claim string) (release func(), acquired bool, err error) {
	name, err := windows.UTF16PtrFromString(claim)
	if err != nil {
		return nil, false, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		windows.CloseHandle(handle)
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("hold the setup step: %w", err)
	}
	return func() { windows.CloseHandle(handle) }, true, nil
}

// processElevated reports an elevated token. The step runs in the person's
// own unelevated session; a bundle started with Run as administrator would
// otherwise launch it elevated.
func processElevated() (bool, error) {
	var elevated uint32
	var size uint32
	if err := windows.GetTokenInformation(windows.GetCurrentProcessToken(), windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &size); err != nil {
		return false, err
	}
	return elevated != 0, nil
}

// runSetupStepNative is the --setup mode on Windows. The runtime raises the
// step's one question in the Book and the presenter draws it; this Panel
// process waits for the presenter's outcome and reads the answer from the
// Book.
func runSetupStepNative(ctx context.Context, requester *setup.StepRequester, finish bool, update ...bool) (open bool, err error) {
	session := &setupQuestionSession{report: exchangeSetupStep}
	if requester != nil {
		session.after = requester.Request
	}
	elevated, err := processElevated()
	if err != nil {
		return false, err
	}
	if elevated {
		return false, stepNotify(context.Background(), setup.StepNotice{Title: "Set up from Models",
			Body: "Setup runs with your own rights. Open Models and choose Set up.", Tag: "setup"})
	}
	account := probe.Self().Account
	session.present = func(ctx context.Context, id string, facts map[string]string) (bool, error) {
		return handSetupQuestion(ctx, defaultPresenterOperator, account, id, facts, showSetupThroughPresenter)
	}
	open, err = runSetupStep(ctx, session, requester, finish, update...)
	if err == nil {
		err = session.completed(context.Background())
	}
	return open, err
}

// showSetupThroughPresenter hands Setup's question to the presenter and
// returns the option the person chose there, read back from the Book.
func showSetupThroughPresenter(ctx context.Context, operator presenterOperator, id string) (string, error) {
	outcome, err := presentThroughPresenter(ctx, id)
	if err != nil || outcome != occurrenceAnswered {
		return "", err
	}
	records, err := operator.ListAllQuestionsContext(ctx)
	if err != nil {
		return "", err
	}
	for _, record := range records {
		if record.ID == id {
			return record.Option, nil
		}
	}
	return "", nil
}

// providerSetupNativeSupported reports whether Finish setup can hand its form
// to the presenter installed beside this Panel.
func providerSetupNativeSupported() bool {
	program, err := presenterExecutable()
	if err != nil {
		return false
	}
	_, err = os.Stat(program)
	return err == nil
}

// runProviderSetupNative is Finish setup: the presenter draws the provider's
// credential form for the Book occurrence id. The Questions page that started
// it shows the outcome on its status line.
func runProviderSetupNative(ctx context.Context, id string) (string, error) {
	return presentThroughPresenter(ctx, id)
}

// runBackground is the Panel's -background and -tray alias, kept for the
// sign-in entry and notification registration an earlier version wrote: it
// starts the presenter beside this Panel and exits.
func runBackground() error {
	if err := launchPresenter(); err != nil {
		var missing *exec.Error
		if errors.As(err, &missing) || errors.Is(err, os.ErrNotExist) {
			slog.Warn("the presenter is not installed beside this Panel failed", "component", "the presenter is not installed beside this Panel", "cause", err)
			return nil
		}
		return err
	}
	return nil
}
