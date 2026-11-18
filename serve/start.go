package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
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

// exitWatchKey carries the channel a detached launch reports its process's exit on.
type exitWatchKey struct{}

func withExitWatch(ctx context.Context, exited chan<- error) context.Context {
	return context.WithValue(ctx, exitWatchKey{}, exited)
}

func exitWatch(ctx context.Context) chan<- error {
	exited, _ := ctx.Value(exitWatchKey{}).(chan<- error)
	return exited
}

func runtimeStart(args []string, output, diagnostics io.Writer) error {
	if oasetup.ContainsHelp(args) {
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
	ctx = oasetup.WithReadyProbe(ctx, ready)
	hooks := oasetup.StartHooks{Guard: oasetup.StartGuard, Activate: activateInstalled, Exited: exited, Ready: ready,
		Supervised: supervisorClaimHeld(installedSupervisorClaim)}
	if err := oasetup.StartInstalled(ctx, hooks); err != nil {
		return err
	}
	// The runtime is ready now. A supervisor for one person keeps the
	// presenter running in this session; on an installation for everyone
	// start brings it up when none runs here.
	if _, err := fmt.Fprintln(output, "runtime ready"); err != nil {
		return err
	}
	return startedPresenter(ctx, output, diagnostics)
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
	return oasetup.StartReadyWith(ctx, client)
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
