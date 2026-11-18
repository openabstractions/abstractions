package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"time"

	clicommand "github.com/openabstractions/abstractions/serve/command"
)

// The user-mode supervisor runs in the person's signed-in session, and it
// keeps the Asks presenter running there beside the runtime it supervises.
// The presenter is the one program that draws native questions and
// notifications; with the Panel closed, an app's first-use request still
// reaches the person through it. The sign-in entry starts the presenter at
// sign-in; this restarts it after it exited. The presenter's session claim
// keeps one instance, so a start that meets a running one exits quietly.

// presenterSupervision holds the presenter's supervision operations; tests
// replace each.
type presenterSupervision struct {
	// alive reports whether a presenter holds this session's claim.
	alive func() bool
	// image is the presenter installed beside this runtime; os.ErrNotExist
	// when the installation has none.
	image func() (string, error)
	// launch starts image in the person's desktop session.
	launch func(image, dir string, args ...string) error
	// guard refuses a launch while an installer replaces this installation.
	guard func() error
	// shellElevated is the one reading of whether this account's desktop
	// shell runs elevated (desktopShellElevated); nil reads it from the
	// launch's refusal.
	shellElevated func() bool
	// every is the check interval; a presenter that keeps exiting is
	// checked at most every most.
	every, most time.Duration
	sleep       func(context.Context, time.Duration) bool
	logf        func(string, ...any)
}

// installedPresenterSupervision supervises the installed presenter.
func installedPresenterSupervision(logf func(string, ...any)) presenterSupervision {
	return presenterSupervision{
		alive: oasetup.PresenterClaims{Logf: logf, Logged: map[string]clicommand.ClaimOwner{}}.Alive,
		image: func() (string, error) {
			self, err := os.Executable()
			if err != nil {
				return "", err
			}
			image := filepath.Join(filepath.Dir(self), oasetup.PresenterImage)
			info, err := os.Stat(image)
			if err != nil {
				return "", err
			}
			if !info.Mode().IsRegular() {
				return "", errors.New("installed presenter is not a regular file")
			}
			return image, nil
		},
		launch:        oasetup.LaunchThroughShell,
		shellElevated: desktopShellElevated,
		guard:         hostUpgradeGuard,
		every:         10 * time.Second,
		most:          10 * time.Minute,
		logf:          logf,
	}
}

func init() { presenterClaimHeld = oasetup.InstalledPresenterAlive }

// run checks the presenter every interval until ctx ends and starts it when
// none runs. A presenter that exits again before the next check doubles the
// interval up to most; one that stays up resets it. A start that was refused, as
// while the desktop shell is gone, is tried again at the next check: a question
// that waits shows as soon as the desktop is back.
func (s presenterSupervision) run(ctx context.Context) {
	sleep := s.sleep
	if sleep == nil {
		sleep = oasetup.SleepContext
	}
	logf := s.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	wait, launched := s.every, false
	// An elevated desktop shell is logged once when found and once when it
	// is unelevated again, never on every check.
	shellElevated := false
	// A refusal is logged once, until its cause changes or a start succeeds.
	refused := ""
	for sleep(ctx, wait) {
		if s.alive() {
			wait, launched, refused = s.every, false, ""
			continue
		}
		if launched {
			wait = min(wait*2, s.most)
		}
		image, err := s.image()
		if errors.Is(err, os.ErrNotExist) {
			// A runtime-only package has no presenter to supervise.
			launched = false
			continue
		}
		if err == nil && s.guard != nil {
			err = s.guard()
		}
		if err == nil {
			err = s.launch(image, filepath.Dir(image), oasetup.PresenterArguments)
		}
		elevated := errors.Is(err, oasetup.ErrShellElevated)
		if err != nil && s.shellElevated != nil {
			elevated = s.shellElevated()
		}
		switch {
		case elevated && !shellElevated:
			logf("presenter not started: %v; elevated callers are decided without a question until the shell is unelevated", err)
		case elevated:
		case err != nil:
			if cause := err.Error(); cause != refused {
				logf("presenter not started: %v", err)
				refused = cause
			}
		default:
			refused = ""
			logf("presenter started")
		}
		if shellElevated && !elevated {
			logf("the desktop shell is unelevated again")
		}
		shellElevated = elevated
		if launched = err == nil; !launched {
			wait = s.every
		}
	}
}
