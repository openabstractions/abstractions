package main

import (
	"sync/atomic"
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestExtensionMaintenanceSkipsHeldClaimsAndRunsOnChanges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), testWait(t))
	defer cancel()
	wake := make(chan struct{}, 3)
	for range cap(wake) {
		wake <- struct{}{}
	}
	claims, passes, releases := 0, 0, 0
	claimed := false
	duty := extensionMaintenance{
		title: "Example App",
		claim: func() (func(), bool, error) {
			claims++
			if claims == 1 {
				return nil, false, nil
			}
			if claimed {
				t.Fatal("overlapping maintenance passes")
			}
			claimed = true
			return func() { claimed = false; releases++ }, true, nil
		},
		settled: func() bool { return passes == 3 },
		pass: func(context.Context) {
			if !claimed {
				t.Fatal("maintenance ran without a claim")
			}
			passes++
		},
	}
	duty.watch(ctx, awaitExtensionChange(wake))
	if claims != 4 || passes != 3 || releases != 3 || claimed || len(wake) != 0 {
		t.Fatalf("claims %d, passes %d, releases %d, held %v, wakes left %d", claims, passes, releases, claimed, len(wake))
	}
}

func TestExtensionMaintenanceSinglePassUsesClaimWithoutWatcherProbes(t *testing.T) {
	claimed, released := false, false
	passes := 0
	duty := extensionMaintenance{
		title: "Example App",
		claim: func() (func(), bool, error) {
			claimed = true
			return func() { released = true }, true, nil
		},
		settled: func() bool { t.Fatal("single pass probed settled state"); return false },
		pass: func(context.Context) {
			if !claimed || released {
				t.Fatal("pass ran outside the claim")
			}
			passes++
		},
	}
	if ran := duty.tryPass(t.Context()); !ran || !released || passes != 1 {
		t.Fatalf("single pass ran=%v released=%v passes=%d", ran, released, passes)
	}
}

// The Panel binds legacy and current extension operations through the same
// window key. These requests exercise routing without reaching install effects.

func awaitExtensionChange(wake <-chan struct{}) func(context.Context) bool {
	return func(ctx context.Context) bool {
		select {
		case <-ctx.Done():
			return false
		case _, open := <-wake:
			return open
		}
	}
}

func TestExtensionMaintenanceRetriesOnlyVerifiedPendingWorkWithoutExitCoverage(t *testing.T) {
	for _, mode := range []struct {
		name                string
		pending, incomplete bool
	}{
		{name: "missing_wait", pending: true, incomplete: true},
		{name: "covered", pending: true},
		{name: "no_pending_work", incomplete: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var recovery time.Duration
				var passes atomic.Int32
				done := make(chan struct{})
				duty := extensionMaintenance{
					title:         "maintenance fixture",
					claim:         func() (func(), bool, error) { return func() {}, true, nil },
					settled:       func() bool { return false },
					recoveryDelay: func() time.Duration { return recovery },
				}
				go func() {
					defer close(done)
					maintainExtensionOnChanges(ctx, duty, func() ([]string, []string) { return nil, nil },
						func(context.Context, func(*watch.ExitSource)) {
							passes.Add(1)
							recovery = extensionPendingRecoveryDelay(recovery, mode.pending && mode.incomplete && passes.Load() == 1)
						},
					)
				}()
				synctest.Wait()
				first := extensionPendingRecoveryDelay(0, true)
				const clockStep = time.Nanosecond // synctest virtual-clock step at the deadline.
				time.Sleep(first - clockStep)
				synctest.Wait()
				if passes.Load() != 1 {
					t.Fatalf("passes before the fallback deadline: %d", passes.Load())
				}
				time.Sleep(clockStep)
				synctest.Wait()
				want := int32(1)
				if mode.pending && mode.incomplete {
					want = 2
				}
				if passes.Load() != want {
					t.Fatalf("passes at the fallback deadline: %d, want %d", passes.Load(), want)
				}
				time.Sleep(extensionPendingRecoveryDelay(first, true))
				synctest.Wait()
				if passes.Load() != want {
					t.Fatalf("passes after exit coverage or settlement: %d, want %d", passes.Load(), want)
				}
				cancel()
				<-done
			})
		})
	}
}

func TestExtensionMaintenanceClaimHandoffContinuesOnlyForVerifiedPendingWork(t *testing.T) {
	for _, pending := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var claims, passes atomic.Int32
			done := make(chan struct{})
			duty := extensionMaintenance{
				title: "maintenance fixture",
				claim: func() (func(), bool, error) {
					claims.Add(1)
					return func() {}, claims.Load() >= 3, nil
				},
				settled:      func() bool { return passes.Load() > 0 },
				claimPending: func(context.Context) bool { return pending },
			}
			go func() {
				defer close(done)
				maintainExtensionOnChanges(ctx, duty, func() ([]string, []string) { return nil, nil },
					func(context.Context, func(*watch.ExitSource)) { passes.Add(1) },
				)
			}()
			synctest.Wait()
			if claims.Load() != 1 || passes.Load() != 0 {
				t.Fatalf("after held claim: claims=%d passes=%d", claims.Load(), passes.Load())
			}
			first := extensionPendingRecoveryDelay(0, true)
			second := extensionPendingRecoveryDelay(first, true)
			time.Sleep(first)
			synctest.Wait()
			if pending && claims.Load() != 2 || !pending && claims.Load() != 1 || passes.Load() != 0 {
				t.Fatalf("after first recovery: verified pending=%v claims=%d passes=%d", pending, claims.Load(), passes.Load())
			}
			time.Sleep(second)
			synctest.Wait()
			if pending && (claims.Load() != 3 || passes.Load() != 1) || !pending && (claims.Load() != 1 || passes.Load() != 0) {
				t.Fatalf("verified pending=%v claims=%d passes=%d", pending, claims.Load(), passes.Load())
			}
			cancel()
			<-done
		})
	}
}

func TestExtensionMaintenanceIdleWaitDoesNoWorkUntilWoken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wake := make(chan struct{}, 1)
		done := make(chan struct{})
		claims, reads, passes := 0, 0, 0
		m := extensionMaintenance{
			title: "maintenance fixture",
			claim: func() (func(), bool, error) {
				claims++
				return func() {}, true, nil
			},
			settled: func() bool { reads++; return false },
			pass:    func(context.Context) { passes++ },
		}
		go func() {
			defer close(done)
			m.watch(ctx, awaitExtensionChange(wake))
		}()
		synctest.Wait()
		before := reads
		idle := 2 * extensionPendingRecoveryDelay(0, true)
		time.Sleep(idle)
		synctest.Wait()
		if claims != 1 || passes != 1 || reads != before {
			t.Fatalf("idle claims=%d reads=%d passes=%d", claims, reads, passes)
		}
		wake <- struct{}{}
		synctest.Wait()
		if claims != 2 || passes != 2 || reads <= before {
			t.Fatalf("after wake claims=%d reads=%d passes=%d", claims, reads, passes)
		}
		cancel()
		<-done
	})
	t.Run("native_journal", func(t *testing.T) {
		if watch.DirsPlatformAPI == "" {
			t.Skip("local native directory notifications unavailable")
		}
		ctx, cancel := context.WithTimeout(t.Context(), testWait(t))
		root := t.TempDir()
		journal := filepath.Join(root, "plan.json")
		write := func(name, value string) {
			t.Helper()
			if err := os.WriteFile(name, []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(journal, "initial")
		passes := make(chan string, 2)
		done := make(chan struct{})
		defer joinMaintenanceWatch(t, cancel, done)
		m := extensionMaintenance{
			title:   "maintenance fixture",
			claim:   func() (func(), bool, error) { return func() {}, true, nil },
			settled: func() bool { return false },
		}
		go func() {
			defer close(done)
			maintainExtensionOnChanges(ctx, m, func() ([]string, []string) {
				return []string{journal}, nil
			}, func(ctx context.Context, _ func(*watch.ExitSource)) {
				data, err := os.ReadFile(journal)
				if err != nil {
					t.Error(err)
				}
				select {
				case passes <- string(data):
				case <-ctx.Done():
				}
			})
		}()
		got := func(want string) {
			t.Helper()
			select {
			case observed := <-passes:
				if observed != want {
					t.Fatalf("observed journal %q, want %q", observed, want)
				}
			case <-ctx.Done():
				t.Fatal("maintenance did not observe the journal")
			}
		}
		got("initial")
		write(filepath.Join(root, "noise.json"), "unrelated")
		write(journal, "changed journal")
		got("changed journal")
	})
}

func joinMaintenanceWatch(t *testing.T, cancel context.CancelFunc, done <-chan struct{}) {
	t.Helper()
	cancel()
	select {
	case <-done:
	case <-time.After(testWait(t)):
		t.Error("the maintenance watch did not exit after cancellation")
	}
}
