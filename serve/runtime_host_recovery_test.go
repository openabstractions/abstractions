package main

import (
	"bytes"
	"context"
	"errors"
	inference "github.com/openabstractions/abstraction-inference/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// failedRegistryReadBudget is short on purpose; the lock is held throughout.
// Controlled contention measured 105.8 ms for a 100 ms budget.
const failedRegistryReadBudget = 100 * time.Millisecond

func (f *realWithdrawFixture) failRegistry(t *testing.T) {
	t.Helper()
	d := f.p.registrationDirectory()
	if !d.lock(f.ctx) {
		t.Fatal("directory lock")
	}
	defer d.releaseDirectoryLock()
	ctx, cancel := context.WithTimeout(f.ctx, failedRegistryReadBudget)
	defer cancel()
	start := time.Now()
	if err := f.o.refreshHostsContext(ctx, false); err == nil {
		t.Fatal("refresh succeeded under lock")
	}
	t.Log("controlled directory contention", time.Since(start))
}

func TestFailedRegistryRights(t *testing.T) {
	for _, mode := range []string{"block", "revoke", "edit", "loss", "add", "change", "delete"} {
		t.Run(mode, func(t *testing.T) {
			f := newRealWithdrawFixture(t)
			b := f.p.hostBindings
			f.failRegistry(t)
			if !b.current.Load().held {
				t.Fatal("lost proven view")
			}
			f.reachesA(t)
			if _, known := b.currentHostBinding("missing"); known {
				t.Fatal("absence not proven")
			}
			action, resource := inference.ActionComplete, inference.ResourceHost(f.hostName)
			switch mode {
			case "block":
				if err := f.r.policy.Set(f.subjectRule, action, resource, false); err != nil {
					t.Fatal(err)
				}
			case "revoke":
				read := f.r.policy.ReadRule(f.subjectRule, action, resource)
				out, err := f.r.policy.ChangeRuleContext(f.ctx, read.Revision, f.subjectRule, action, resource, rights.RuleEdit{By: f.r.self(), Exact: true}, f.ctx.Err)
				if err != nil || out.Outcome != wire.PolicyEditOutcomeApplied {
					t.Fatal(out, err)
				}
			case "edit":
				_, finish := f.p.beginHostAuthorityEdit(f.ctx, f.hostName)
				if finish == nil {
					t.Fatal("edit refused")
				}
				defer finish()
			case "loss":
				f.p.recordApplicationHostLoss()
			default:
				files, err := filepath.Glob(filepath.Join(f.p.installation, "*.json"))
				if err != nil || len(files) == 0 {
					t.Fatal(files, err)
				}
				path := files[0]
				if mode == "add" {
					path = filepath.Join(f.p.installation, "extra.json")
				}
				if mode == "delete" {
					err = os.Remove(path)
				} else {
					err = os.WriteFile(path, []byte("{}"), 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				f.failRegistry(t)
			}
			if mode == "block" || mode == "revoke" {
				if got := f.r.policy.Decide(f.subjectRule, action, resource); got.Outcome == wire.DecisionOutcomePermitted {
					t.Fatal(got)
				}
			} else if _, known := b.currentHostBinding(f.hostName); known {
				t.Fatal("stale host")
			}
		})
	}
}

func TestFailedRegistryAutomaticRecovery(t *testing.T) {
	f := newRealWithdrawFixture(t)
	b := f.p.hostBindings
	f.failRegistry(t)
	f.gate = make(chan struct{})
	close(f.gate)
	changed := b.hostBindingChanged()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.recover(ctx, func(ctx context.Context) {
			if err := f.o.refreshHostsContext(ctx, false); err != nil {
				t.Error(err)
			}
		})
	}()
	defer func() { cancel(); <-done }()
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if b.retrying.Load() || b.current.Load().held {
		t.Fatal("retry still active")
	}
	f.reachesA(t)
}

func TestFailedRegistryRetryNotStoppedByLateSuccess(t *testing.T) {
	f := newRealWithdrawFixture(t)
	b := f.p.hostBindings
	b.setReadRetry(true, errors.New("first failure"))
	f.p.failedHostRead(errors.New("second failure"))
	if current := b.current.Load(); current == nil || !current.held || current.view == nil {
		t.Fatal("failed read did not hold the published view")
	}
	b.setReadRetry(false, nil)
	if !b.retrying.Load() {
		t.Fatal("late success switched off the retry of a held view")
	}
}

func TestFailedRegistryAuthorityEditFailureKeepsViewWithdrawn(t *testing.T) {
	f := newRealWithdrawFixture(t)
	b := f.p.hostBindings
	_, finish := f.p.beginHostAuthorityEdit(f.ctx, f.hostName)
	defer finish()
	f.p.failedHostRead(errors.New("failed read during authority edit"))
	current := b.current.Load()
	if current != nil && (current.view != nil || current.held) {
		t.Fatalf("failed read during authority edit restored or held a view: %+v", current)
	}
}

func TestFailedRegistryLogLinesOnce(t *testing.T) {
	f := newRealWithdrawFixture(t)
	b := f.p.hostBindings
	// The lines are runtime diagnostics: read them where the runtime admits them.
	var buf bytes.Buffer
	var mu sync.Mutex
	sink := &runtimeDiagnostics{admit: func(r logstore.Record, _ logstore.Emitter) error {
		mu.Lock()
		defer mu.Unlock()
		buf.WriteString(r.Msg + "\n")
		return nil
	}}
	old := runtimeDiag.Swap(sink)
	defer runtimeDiag.Store(old)
	b.setReadRetry(true, errRegistryLock)
	b.setReadRetry(true, errRegistryLock)
	lines := strings.Count(buf.String(), "registry read incomplete")
	if lines != 1 || !strings.Contains(buf.String(), "step=directory lock") {
		t.Fatalf("start lines = %d: %s", lines, buf.String())
	}
	buf.Reset()
	b.setReadRetry(false, nil)
	if strings.Count(buf.String(), "registry recovered") != 1 || !strings.Contains(buf.String(), "attempts=") {
		t.Fatalf("recovery lines: %s", buf.String())
	}
	buf.Reset()
	files, err := filepath.Glob(filepath.Join(f.p.installation, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	if err := os.WriteFile(files[0], []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.p.failedHostRead(nil)
	f.p.failedHostRead(nil)
	if got := strings.Count(buf.String(), "registry source changed"); got != 1 {
		t.Fatalf("changed lines = %d: %s", got, buf.String())
	}
}
