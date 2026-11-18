package main

import (
	"context"
	"errors"
	"fmt"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"time"
)

// The host owns the lifetime of one supervised runtime child. It launches the
// child, restarts it after failure with a bounded backoff and exits with
// failure when the backoff is used up, so the operating system's own restart
// policy (SCM recovery, the next activation or sign-in) takes over. A child
// that exits 7 asked to start again: the host launches a new one, with no
// failure counted and no crash report.
//
// Linux and macOS need no host: systemd and launchd run `serve runtime`
// directly with their own restart policy. The Windows command is `serve supervisor`.

// hostRestartDelays is the wait before each successive restart of a failed
// child. A fourth failure ends the host.
var hostRestartDelays = []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second}

// hostClaimWait covers a supervisor that is still exiting, such as one Restart
// Manager ended while its successor starts. Concurrent activations each
// launch a supervisor; every one but the claim holder exits within this wait.
var hostClaimWait = 2 * time.Second

// hostHealthyRun is how long a child must have run for its failure to count as
// the first one again. A host that lives for weeks is not ended by three
// failures spread across them.
const hostHealthyRun = 5 * time.Minute

// hostStartAgainFirst and hostStartAgainMost bound the gap before a launch
// that follows a repeated start-again exit: the first one launches
// at once, a further one before a healthy run waits a gap that doubles from
// the first to the most.
const (
	hostStartAgainFirst = time.Second
	hostStartAgainMost  = time.Minute
)

// childStartsAgain reports a child that ended with exit 7, start again,
// before or after it read ready.
func childStartsAgain(err error) bool {
	var coded interface{ ExitCode() int }
	return errors.As(err, &coded) && coded.ExitCode() == oasetup.ExitStartAgain
}

type runtimeChild interface {
	PID() int
	Wait() error
	Close() error
}

type hostPlan struct {
	// start launches the child and returns once it reported readiness.
	start func(context.Context) (runtimeChild, error)
	// served reports whether a runtime already answers this user's endpoint.
	// The host then has nothing to do: one listener serves each endpoint.
	served func(context.Context) bool
	// guard refuses a launch while an installer replaces this installation.
	guard func() error
	// claim takes the account's supervisor claim before the first launch and
	// holds it while the host runs. errClaimHeld means another supervisor
	// already runs for this account; the host then has nothing to do.
	claim func(context.Context) (func(), error)
	// presenter keeps the session's Asks presenter running while this host
	// holds the account's claim; nil runs none. Only the user-mode host,
	// which runs in the person's desktop session, sets it.
	presenter func(context.Context)
	// crash passes each launch its crash output file and keeps the report of
	// a crashed child for the next launches, until one reads ready (LOG-S18);
	// nil keeps none.
	crash   *runtimeCrashFiles
	delays  []time.Duration
	healthy time.Duration
	logf    func(format string, args ...any)
	now     func() time.Time
	sleep   func(context.Context, time.Duration) bool
}

// supervisorClaimHeld reports whether a supervisor holds the claim at path,
// the one claim every kind of start leads to. An empty path holds none.
func supervisorClaimHeld(path func() (string, error)) func() bool {
	return func() bool {
		claim, err := path()
		if err != nil || claim == "" {
			return false
		}
		held, err := cas.LockHeld(claim)
		return err == nil && held
	}
}

var errRuntimeChildExited = errors.New("runtime child exited unexpectedly")

// run supervises until ctx ends, which is a clean stop and returns nil, or
// until the restart budget is used up.
func (p hostPlan) run(ctx context.Context) error {
	delays := p.delays
	if delays == nil {
		delays = hostRestartDelays
	}
	healthy := p.healthy
	if healthy == 0 {
		healthy = hostHealthyRun
	}
	now := p.now
	if now == nil {
		now = time.Now
	}
	sleep := p.sleep
	if sleep == nil {
		sleep = oasetup.SleepContext
	}
	logf := p.logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	if p.claim != nil {
		release, err := p.claim(ctx)
		if errors.Is(err, errClaimHeld) {
			logf("another supervisor runs for this account; this host has nothing to run")
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("supervisor claim: %w", err)
		}
		defer release()
	}
	if p.presenter != nil {
		presenterCtx, stopPresenter := context.WithCancel(ctx)
		defer stopPresenter()
		go p.presenter(presenterCtx)
	}
	failures := 0
	// again is the gap before the next launch after a child asked to start
	// again: none at first, then hostStartAgainFirst doubling to
	// hostStartAgainMost.
	var again time.Duration
	for {
		if ctx.Err() != nil {
			return nil
		}
		if p.guard != nil {
			if err := p.guard(); err != nil {
				return err
			}
		}
		if p.served != nil && p.served(ctx) {
			logf("a runtime already serves this user's endpoint; this host has nothing to run")
			return nil
		}
		began := now()
		pid := 0
		child, err := p.start(ctx)
		if err == nil {
			pid = child.PID()
			p.crash.started()
			logf("runtime child %d ready", pid)
			err = child.Wait()
			if ctx.Err() != nil {
				p.crash.collect(pid, err)
				if err != nil {
					logf("runtime child %d stopped: %v", pid, err)
				}
				return nil
			}
			if err == nil {
				err = errRuntimeChildExited
			}
		}
		if childStartsAgain(err) {
			p.crash.dismiss()
		} else {
			// A child that ended before readiness may have crashed there.
			p.crash.collect(pid, err)
		}
		if pid != 0 {
			err = fmt.Errorf("runtime child %d: %w", pid, err)
		}
		if ctx.Err() != nil {
			return nil
		}
		if now().Sub(began) >= healthy {
			failures, again = 0, 0
		}
		if childStartsAgain(err) {
			if again > 0 {
				logf("runtime asked to start again: %v; again in %s", err, again)
				if !sleep(ctx, again) {
					return nil
				}
			} else {
				logf("runtime asked to start again: %v", err)
			}
			again = min(max(2*again, hostStartAgainFirst), hostStartAgainMost)
			continue
		}
		if failures >= len(delays) {
			logf("runtime failed %d times in a row; the host exits: %v", failures+1, err)
			return fmt.Errorf("runtime failed %d times in a row: %w", failures+1, err)
		}
		delay := delays[failures]
		failures++
		logf("runtime failed: %v; restart %d of %d in %s", err, failures, len(delays), delay)
		if !sleep(ctx, delay) {
			return nil
		}
	}
}
