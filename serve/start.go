package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
)

const startUsage = `Usage: openabstractions start [options]

Activates this installation's own runtime and waits until it answers ready,
never a different runtime. ABSTRACTION_RUNTIME_ENDPOINT is a client concern:
start ignores it and waits on this installation's own registered endpoint.

Options:
  --timeout D   deadline for activation and readiness (default 20s, the
                readiness limit while a started runtime lives and is not ready)

Exit codes: 0 done (ready), 1 not now (an installer holds the upgrade
exclusion), 2 misuse (a flag mistake), 3 refused (this caller sees a
packaged app's private copy of AppData), 5 failed (any other failure, the
end of --timeout included).
`

// startReadinessLimit is start's declared wait for a runtime that lives and
// does not become ready: no event reports that state. A started runtime that
// exits, or a service manager that reports failure, ends start at once.
const startReadinessLimit = 20 * time.Second

type startHooks struct {
	guard    func() error
	activate func(context.Context) error
	ready    func(context.Context) (bool, error)
	// exited receives the started runtime's exit, when activation started a
	// process it can watch. Nil when there is none.
	exited <-chan error
}

// startFailed begins every readiness failure of start.
const startFailed = "OpenAbstractions could not start"

// exitWatchKey carries the channel a detached launch reports its process's exit on.
type exitWatchKey struct{}

func withExitWatch(ctx context.Context, exited chan<- error) context.Context {
	return context.WithValue(ctx, exitWatchKey{}, exited)
}

// readyProbeKey carries the start's readiness check to a launch that waits
// on something else, such as the desktop shell.
type readyProbeKey struct{}

func withReadyProbe(ctx context.Context, ready func(context.Context) (bool, error)) context.Context {
	return context.WithValue(ctx, readyProbeKey{}, ready)
}

func readyProbe(ctx context.Context) func(context.Context) (bool, error) {
	ready, _ := ctx.Value(readyProbeKey{}).(func(context.Context) (bool, error))
	return ready
}

// startReadyPace is how long a start lets pass between two readiness checks.
const startReadyPace = 100 * time.Millisecond

func exitWatch(ctx context.Context) chan<- error {
	exited, _ := ctx.Value(exitWatchKey{}).(chan<- error)
	return exited
}

func runtimeStart(args []string, output, diagnostics io.Writer) error {
	if containsHelp(args) {
		_, err := io.WriteString(output, startUsage)
		return err
	}
	flags := flag.NewFlagSet("start", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	//unchecked: usage text on a help/error path; a failed write to diagnostics has nothing further to report
	// badFlag below prints this program's own three-line mistake shape;
	flags.Usage = func() {} // the flag package's own per-error usage call must print nothing
	budget := flags.Duration("timeout", startReadinessLimit, "deadline for activation and readiness")
	// Start always refuses an elevated or root token; the installer names the
	// requirement on its activation command line.
	flags.Bool("require-unelevated", false, "refuse an elevated token (always enforced; accepted for the installer's command line)")
	if err := flags.Parse(args); err != nil {
		return badFlag(flags, diagnostics, "start", startUsage, args, err)
	}
	if flags.NArg() != 0 {
		return flagMistake(diagnostics, "start", startUsage, fmt.Sprintf("unexpected argument %q", flags.Arg(0)))
	}
	if *budget <= 0 {
		value := budget.String()
		if typed, ok := flagValueAsTyped(args, "timeout"); ok {
			value = typed
		}
		return flagMistake(diagnostics, "start", startUsage, fmt.Sprintf("--timeout %q is not a positive duration (examples: 5s, 1m30s, 500ms)", value))
	}
	releaseSettings, err := runtimeSettingsGuard(context.Background(), runtimeFlags{})
	if err != nil {
		return err
	}
	defer releaseSettings()
	priorOut, priorErr := os.Stdout, os.Stderr
	speakSomewhere()
	if output == priorOut {
		output = os.Stdout
	}
	if diagnostics == priorErr {
		diagnostics = os.Stderr
	}
	// This installation's own registered endpoint, never
	// ABSTRACTION_RUNTIME_ENDPOINT: that variable is a client concern, and
	// waiting on a name it chose can wait out the whole budget on an
	// installation this process never started (see startUsage).
	endpoint, err := bootstrap.InstalledEndpoint("runtime-v1")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), *budget)
	defer cancel()
	exited := make(chan error, 1)
	ctx = withExitWatch(ctx, exited)
	ready := func(ctx context.Context) (bool, error) { return startReady(ctx, endpoint) }
	ctx = withReadyProbe(ctx, ready)
	hooks := startHooks{guard: startGuard, activate: activateInstalled, exited: exited, ready: ready}
	if err := startInstalled(ctx, hooks); err != nil {
		return err
	}
	// The runtime is ready now; the optional desktop delivery below waits on
	// the desktop shell after the person's tools can already see that.
	if _, err := fmt.Fprintln(output, "runtime ready"); err != nil {
		return err
	}
	if err := activateInstalledPresenter(ctx, output); err != nil {
		if _, writeErr := fmt.Fprintln(diagnostics, err); writeErr != nil {
			return writeErr
		}
	}
	return nil
}
func startInstalled(ctx context.Context, h startHooks) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.guard(); err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	ready, err := h.ready(probe)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if ready {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.activate(ctx); err != nil {
		return err
	}
	exited := h.exited
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: the runtime was not ready within the start limit: %w", startFailed, err)
		}
		ready, err := h.ready(ctx)
		if ctx.Err() != nil {
			return fmt.Errorf("%s: the runtime was not ready within the start limit: %w", startFailed, ctx.Err())
		}
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		timer := time.NewTimer(startReadyPace)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%s: the runtime was not ready within the start limit: %w", startFailed, ctx.Err())
		case cause := <-exited:
			timer.Stop()
			// A second supervisor exits when the runtime is already served:
			// one more probe tells that from a failed start.
			if ready, err := h.ready(ctx); err == nil && ready {
				return nil
			}
			if cause == nil {
				cause = errors.New("exit status 0")
			}
			return fmt.Errorf("%s: the started runtime exited before it was ready: %w", startFailed, cause)
		case <-timer.C:
		}
	}
}
func startReady(ctx context.Context, endpoint string) (bool, error) {
	client := resolution.NewClient(endpoint, time.Second)
	if strings.HasPrefix(endpoint, "xpc:") {
		selection, err := bootstrap.SelectInstalled(ctx)
		if err != nil {
			return false, err
		}
		if selection.Endpoint != endpoint {
			return false, errors.New("start: selected runtime endpoint differs from readiness endpoint")
		}
		client = resolution.NewVerifiedClient(endpoint, time.Second, selection.Server)
	}
	return startReadyWith(ctx, client)
}

func startReadyWith(ctx context.Context, client *resolution.Client) (bool, error) {
	for _, item := range runtimeContracts() {
		result, err := client.Resolve(ctx, wire.ResolveRequest{Capability: item[0], Contracts: []string{item[1]}, Scope: wire.ScopeLocal})
		if err != nil {
			var service *wire.ServiceError
			if errors.As(err, &service) {
				return false, err
			}
			return false, nil
		} // An unavailable transport is retried only inside the caller's budget.
		switch result.Status {
		case wire.ResolutionStatusResolved:
		case wire.ResolutionStatusNotReady, wire.ResolutionStatusUnavailable:
			return false, nil
		default:
			return false, fmt.Errorf("start readiness refused: %s: %s", item[0], result.Status)
		}
	}
	return true, nil
}
func startCommand(ctx context.Context, path string, args ...string) error {
	cmd := childproc.Hidden(exec.CommandContext(ctx, path, args...))
	// No inherited pipe output can keep Wait alive after the command is killed.
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("activation refused: %s %v: %w", path, args, err)
	}
	return nil
}
