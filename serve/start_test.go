package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/resolverhost"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

func TestStartHelperProcess(t *testing.T) {
	if os.Getenv("OA_START_HELPER") == "" {
		return
	}
	if os.Getenv("OA_START_HELPER") == "sleep" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	n, _ := strconv.Atoi(os.Getenv("OA_START_HELPER"))
	os.Exit(n)
}
func TestStartLifecycle(t *testing.T) {
	for _, mode := range []string{"already", "activate", "refused", "failure", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			probes := 0
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			refusal := errors.New("refused")
			h := oasetup.StartHooks{Guard: func() error {
				if mode == "refused" {
					return refusal
				}
				return nil
			}, Activate: func(ctx context.Context) error {
				calls++
				if mode == "failure" {
					return refusal
				}
				return nil
			}, Ready: func(ctx context.Context) (bool, error) {
				probes++
				return mode == "already" || mode == "activate" && probes > 1, nil
			}}
			err := oasetup.StartInstalled(ctx, h)
			switch mode {
			case "already":
				if err != nil || calls != 0 {
					t.Fatal(err, calls)
				}
			case "activate":
				if err != nil || calls != 1 {
					t.Fatal(err, calls)
				}
			case "refused":
				if !errors.Is(err, refusal) || calls != 0 || probes != 0 {
					t.Fatal(err, calls, probes)
				}
			case "failure":
				if !errors.Is(err, refusal) || probes != 1 {
					t.Fatal(err, probes)
				}
			case "timeout":
				if !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
					t.Fatal(err, calls)
				}
			}
		})
	}
}

// An installed `start` refused by a held upgrade exclusion exits 1 (not now)
// with the exclusion named, the status the SDK activation turns into its
// typed upgrade-in-progress refusal. Its other failures exit 5
// (TestStartOtherFailureExitsFailed).
func TestStartUpgradeRefusalKeepsExitStatus(t *testing.T) {
	refusal := &oasetup.ExitError{Code: oasetup.ExitUpgradeInProgress, Err: errors.New("an upgrade of this installation is in progress")}
	h := oasetup.StartHooks{Guard: func() error { return nil },
		Activate: func(context.Context) error { return refusal },
		Ready:    func(context.Context) (bool, error) { return false, nil }}
	err := oasetup.StartInstalled(context.Background(), h)
	if got := exitStatus(err); got != oasetup.ExitUpgradeInProgress {
		t.Fatalf("start refusal exit status %d, want %d: %v", got, oasetup.ExitUpgradeInProgress, err)
	}
	if got := exitStatus(errors.New("start readiness failed")); got != 1 {
		t.Fatalf("other start failure exit status %d, want 1", got)
	}
}

func TestStartCommandCancellation(t *testing.T) {
	t.Setenv("OA_START_HELPER", "sleep")
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := startCommand(ctx, os.Args[0], "-test.run=^TestStartHelperProcess$")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
func exitForStartTest(t *testing.T, code int) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestStartHelperProcess$")
	cmd.Env = append(os.Environ(), "OA_START_HELPER="+strconv.Itoa(code))
	err := cmd.Run()
	if err == nil {
		t.Fatal("missing fixture error")
	}
	return err
}

// --help asks for help, prints it and returns nil (requested help exits 0,
// per every other command in this program); a bad flag or a stray argument
// is a mistake, and returns a non-nil error instead. Neither activates.
func TestStartFlagsDoNotActivate(t *testing.T) {
	var help strings.Builder
	if err := runtimeStart([]string{"--help"}, &help, io.Discard); err != nil {
		t.Fatalf("--help: %v", err)
	}
	if !strings.Contains(help.String(), "Usage: openabstractions start") {
		t.Fatalf("--help: output %q does not look like startUsage", help.String())
	}
	for _, args := range [][]string{{"--timeout=0"}, {"unexpected"}} {
		if runtimeStart(args, io.Discard, io.Discard) == nil {
			t.Fatal(args)
		}
	}
}

func TestStartReadyRequiresAllRuntimeContracts(t *testing.T) {
	proven := statusTransportProvesProgram(t)
	all := [][2]string{{"abstraction.logging", "abstraction.logging/sink@1"}, {"abstraction.config", "abstraction.config/reader@1"}, {"abstraction.job", "abstraction.job/acceptance@1"}, {"abstraction.job", "abstraction.job/operations@1"}, {"abstraction.config", "abstraction.config/editor@1"}}
	for _, count := range []int{2, 3, 4, 5} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			options, _ := isolatedRuntime(t)
			var candidates []resolverhost.Candidate
			for _, item := range all[:count] {
				candidates = append(candidates, resolverhost.Candidate{Ready: true, Reference: wire.ServiceReference{Provider: "fixture", Capability: item[0], Contract: item[1], Transport: "oa-framed-local@1", Endpoint: options.endpoint, Scope: wire.ScopeLocal}})
			}
			catalog, err := resolverhost.New(candidates)
			if err != nil {
				t.Fatal(err)
			}
			host, err := resolverhost.Listen(options.endpoint, catalog, func(*identity.Peer, wire.ServiceReference) bool { return true })
			if !proven && errors.Is(err, identity.ErrNotProven) {
				assertListenersReleased(t, options)
				t.Skip("contract-readiness fixture requires Program proof; Unix startup refusal is checked separately")
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- host.Serve(ctx) }()
			defer func() {
				cancel()
				host.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Error("fixture cleanup timed out")
				}
			}()
			ready, err := startReady(ctx, options.endpoint)
			if (count == 3 || count == 4) && proven {
				if err == nil || !strings.Contains(err.Error(), "incompatible") {
					t.Fatalf("missing runtime contract refusal: %v", err)
				}
			} else if !proven && err != nil {
				if !errors.Is(err, identity.ErrNotProven) {
					t.Fatalf("unproven Unix transport: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if ready != (count == 5 && proven) {
				t.Fatalf("%d contracts ready=%v Program proof=%v", count, ready, proven)
			}
		})
	}
}

// RULING-2026-12-22-call-budget.md: a call without a limit reaches start
// through the SDK's runtime activation, and start ends on events. A started
// runtime that exits ends start at once; one that lives and never becomes
// ready ends at start's readiness limit (here the test's own cancellation).
func TestStartEndsWhenTheStartedRuntimeExits(t *testing.T) {
	exited := make(chan error, 1)
	probes := 0
	h := oasetup.StartHooks{Guard: func() error { return nil },
		Activate: func(context.Context) error { exited <- errors.New("exit status 5"); return nil },
		Exited:   exited,
		Ready:    func(context.Context) (bool, error) { probes++; return false, nil }}
	err := oasetup.StartInstalled(context.Background(), h)
	if err == nil || !strings.Contains(err.Error(), oasetup.StartFailed) || !strings.Contains(err.Error(), "exited before it was ready: exit status 5") {
		t.Fatalf("start after the runtime exited: %v", err)
	}
	if probes > 3 {
		t.Fatalf("start probed %d times after the runtime exited", probes)
	}
}

func TestStartEndsAtTheReadinessLimitWhenTheRuntimeLivesUnready(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	probes := 0
	h := oasetup.StartHooks{Guard: func() error { return nil },
		Activate: func(context.Context) error { return nil },
		Exited:   make(chan error),
		Ready: func(context.Context) (bool, error) {
			probes++
			if probes == 3 {
				cancel() // the readiness limit ends
			}
			return false, nil
		}}
	err := oasetup.StartInstalled(ctx, h)
	if err == nil || !strings.Contains(err.Error(), oasetup.StartFailed+": the runtime was not ready within the start limit") {
		t.Fatalf("start of a runtime that never gets ready: %v", err)
	}
}

func TestStartedRuntimeThatIsAlreadyServedIsReady(t *testing.T) {
	exited := make(chan error, 1)
	probes := 0
	h := oasetup.StartHooks{Guard: func() error { return nil },
		Activate: func(context.Context) error { exited <- nil; return nil },
		Exited:   exited,
		Ready:    func(context.Context) (bool, error) { probes++; return probes > 2, nil }}
	if err := oasetup.StartInstalled(context.Background(), h); err != nil {
		t.Fatalf("a second supervisor's exit with the runtime served: %v", err)
	}
}

// A supervisor that ends with status 0 while the runtime does not answer
// ends the start after one more look, well within its limit.
func TestStartAfterASupervisorEndsWithStatus0LooksOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Until(testWaitDeadline(t)))
	defer cancel()
	exited := make(chan error, 1)
	probes := 0
	h := oasetup.StartHooks{Guard: func() error { return nil },
		Activate: func(context.Context) error { exited <- nil; return nil },
		Exited:   exited,
		Ready:    func(context.Context) (bool, error) { probes++; return false, nil }}
	err := oasetup.StartInstalled(ctx, h)
	if err == nil || !strings.Contains(err.Error(), oasetup.StartFailed+": the started runtime exited before it was ready: exit status 0") {
		t.Fatalf("start after a supervisor ended with status 0: %v", err)
	}
	if probes > 3 {
		t.Fatalf("start probed %d times after the supervisor ended", probes)
	}
}

// Several apps start OpenAbstractions at one moment: one supervisor runs, and
// every start answers ready when its runtime does.
func TestFourStartsAtOnceAllAnswerReady(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("the Unix fixture cannot prove Program; startup refuses before readiness")
	}
	shortClaimWaits(t)
	o, _ := isolatedRuntime(t)
	claimPath := filepath.Join(t.TempDir(), "supervisor")
	claim := func() (string, error) { return claimPath, nil }
	ctx, cancel := context.WithDeadline(t.Context(), testWaitDeadline(t))
	defer cancel()
	stopHosts, endHosts := context.WithCancel(context.Background())
	defer endHosts()
	const starts = 4
	var launches atomic.Int32
	losersGone := make(chan struct{})
	var losers atomic.Int32
	hosts := make(chan error, starts)
	plan := hostPlan{
		claim: func(ctx context.Context) (func(), error) { return claimExclusive(ctx, claimPath, hostClaimWait) },
		start: func(ctx context.Context) (runtimeChild, error) {
			launches.Add(1)
			// The runtime comes up only after every other supervisor ended.
			select {
			case <-losersGone:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			run := startInProcessRuntime(ctx, o)
			select {
			case <-run.ready:
				return &inProcessChild{run: run}, nil
			case err := <-run.done:
				return nil, err
			}
		},
	}
	results := make(chan error, starts)
	for range starts {
		go func() {
			exited := make(chan error, 1)
			h := oasetup.StartHooks{Guard: func() error { return nil },
				Activate: func(context.Context) error {
					go func() {
						err := plan.run(stopHosts)
						if err == nil && stopHosts.Err() == nil {
							if losers.Add(1) == starts-1 {
								close(losersGone)
							}
						}
						exited <- err
						hosts <- err
					}()
					return nil
				},
				Exited:     exited,
				Ready:      func(ctx context.Context) (bool, error) { return startReady(ctx, o.endpoint) },
				Supervised: supervisorClaimHeld(claim)}
			results <- oasetup.StartInstalled(ctx, h)
		}()
	}
	for range starts {
		if err := <-results; err != nil {
			t.Fatalf("a start at the same moment: %v", err)
		}
	}
	if n := launches.Load(); n != 1 {
		t.Fatalf("%d supervisors started a runtime, want 1", n)
	}
	endHosts()
	for range starts {
		if err := <-hosts; err != nil {
			t.Fatal(err)
		}
	}
}
