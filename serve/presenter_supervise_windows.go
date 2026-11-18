package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	clicommand "github.com/openabstractions/abstractions/serve/command"
	"golang.org/x/sys/windows"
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
		alive: presenterClaims{logf: logf, logged: map[string]clicommand.ClaimOwner{}}.alive,
		image: func() (string, error) {
			self, err := os.Executable()
			if err != nil {
				return "", err
			}
			image := filepath.Join(filepath.Dir(self), presenterImage)
			info, err := os.Stat(image)
			if err != nil {
				return "", err
			}
			if !info.Mode().IsRegular() {
				return "", errors.New("installed presenter is not a regular file")
			}
			return image, nil
		},
		launch:        launchThroughShell,
		shellElevated: desktopShellElevated,
		guard:         hostUpgradeGuard,
		every:         10 * time.Second,
		most:          10 * time.Minute,
		logf:          logf,
	}
}

func init() { presenterClaimHeld = installedPresenterAlive }

// installedPresenterAlive reports whether this account's installed
// presenter runs in this session.
func installedPresenterAlive() bool { return presenterClaims{}.alive() }

// presenterClaims reads the claims a presenter of this account holds for
// endpoint ("" is the installed runtime) without holding them.
type presenterClaims struct {
	endpoint string
	// owner reads whose an existing claim is; nil reads the object's owner.
	owner func(string) clicommand.ClaimOwner
	// running reports whether a presenter of this account runs in this
	// session without its claim; nil scans the session's processes.
	running func() bool
	logf    func(string, ...any)
	// logged keeps the last case logged for each claim, so each is logged
	// once until it changes.
	logged map[string]clicommand.ClaimOwner
}

// alive reports whether a presenter of this account holds its claim, or
// the earlier claim that names no account, as an older presenter of this
// account does during an update. A claim of another account, or one whose
// owner cannot be read, counts as no presenter: the supervisor then starts
// this account's own, and the case is logged once. While such a claim
// stands, a presenter process of this account in this session counts as
// running: the one started beside the claim runs without holding it.
func (c presenterClaims) alive() bool {
	owner := c.owner
	if owner == nil {
		owner = clicommand.ReadClaimOwner
	}
	account, err := clicommand.CurrentAccount()
	if err != nil {
		c.note("this account", clicommand.ClaimUnreadable)
		return false
	}
	taken := false
	for _, name := range []string{clicommand.QuestionPresenterClaim(account, c.endpoint), clicommand.EarlierQuestionPresenterClaim(c.endpoint)} {
		got := owner(name)
		c.note(name, got)
		if got == clicommand.ClaimOwn {
			return true
		}
		taken = taken || got == clicommand.ClaimForeign || got == clicommand.ClaimUnreadable
	}
	if !taken {
		return false
	}
	if c.running != nil {
		return c.running()
	}
	self, err := os.Executable()
	if err != nil {
		return false
	}
	handles := clicommand.AccountProcesses(filepath.Join(filepath.Dir(self), presenterImage))
	for _, h := range handles {
		windows.CloseHandle(h)
	}
	return len(handles) > 0
}

func (c presenterClaims) note(name string, owner clicommand.ClaimOwner) {
	if c.logf == nil || c.logged == nil || c.logged[name] == owner {
		return
	}
	previous, seen := c.logged[name]
	c.logged[name] = owner
	if owner == clicommand.ClaimForeign || owner == clicommand.ClaimUnreadable {
		c.logf("presenter claim %s is %s; it does not count as this account's presenter", name, owner)
	} else if seen && (previous == clicommand.ClaimForeign || previous == clicommand.ClaimUnreadable) {
		c.logf("presenter claim %s is %s now", name, owner)
	}
}

// run checks the presenter every interval until ctx ends and starts it when
// none runs. A presenter that exits again before the next check doubles the
// interval up to most; one that stays up resets it. A start that was refused, as
// while the desktop shell is gone, is tried again at the next check: a question
// that waits shows as soon as the desktop is back.
func (s presenterSupervision) run(ctx context.Context) {
	sleep := s.sleep
	if sleep == nil {
		sleep = sleepContext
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
			err = s.launch(image, filepath.Dir(image), presenterArguments)
		}
		elevated := errors.Is(err, errShellElevated)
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
