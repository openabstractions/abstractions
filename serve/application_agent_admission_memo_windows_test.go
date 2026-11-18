//go:build windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// agentAdmissionMemoRun is a real runtime directory with native-agent
// enrolled for this test image, one child of it presenting as native-agent
// with its inbox open, and both backstops set as asked.
type agentAdmissionMemoRun struct {
	run      *selfRegisteredRun
	revision string
	call     *listen.FramedCall
}

func agentAdmissionMemoFixture(t *testing.T, program string, backstop time.Duration) *agentAdmissionMemoRun {
	t.Helper()
	var run *selfRegisteredRun
	var revision string
	var call *listen.FramedCall
	if program == "" {
		run, revision = messages1608Fixture(t)
		call, _ = messages1608Call(t)
	} else {
		run, revision = messages1608FixtureImage(t, program)
		call, _ = messages1608CallImage(t, program)
	}
	run.d.admissions.mu.Lock()
	run.d.admissions.backstop, run.d.admissions.inboxBackstop = backstop, backstop
	run.d.admissions.mu.Unlock()
	instance := messages1608Presence(t, run, call, "", "ctx")
	if got := run.d.openNativeInbox(run.ctx, call, instance, "ctx", "ready"); got.outcome != "opened" {
		t.Fatal(got)
	}
	return &agentAdmissionMemoRun{run: run, revision: revision, call: call}
}

// admit runs one Messages-call admission of call's process and reports
// whether it was allowed and how many full admissions it ran.
func (r *agentAdmissionMemoRun) admit(t *testing.T, call *listen.FramedCall) (bool, int64) {
	t.Helper()
	p, err := call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	before := r.run.d.admissions.full.Load()
	_, ok, err := r.run.d.captureApplicationAgent(r.run.ctx, p, "native-agent")
	if err != nil {
		t.Fatal(err)
	}
	return ok, r.run.d.admissions.full.Load() - before
}

// warm admits call's process until its verdict is retained and reused.
// A freshly copied image's folder can report one change after the first
// admission arms its watch, and the next admission is full again. That full
// admission arms a new watch, and the one after it reuses the verdict.
func (r *agentAdmissionMemoRun) warm(t *testing.T) {
	t.Helper()
	r.admit(t, r.call)
	const fullAdmissions = 2
	ok, full := false, int64(0)
	for range fullAdmissions + 1 {
		if ok, full = r.admit(t, r.call); !ok || full == 0 {
			break
		}
	}
	if !ok || full != 0 {
		t.Fatal("warm admission was not reused", ok, full)
	}
}

func waitInboxRetired(t *testing.T, d *applicationDirectory, within time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	for messages1608Row(t, d) != nil && time.Since(start) < within {
		time.Sleep(5 * time.Millisecond)
	}
	if messages1608Row(t, d) != nil {
		t.Fatal("open inbox survived", within)
	}
	return time.Since(start)
}

// With the memo warm and both backstops at one hour, a revoke between two
// admissions of one process refuses the second. A revoke through the runtime
// retires the process's open inbox before it returns; a person answer the
// asks operator withdraws refuses the next admission at once and retires the
// inbox through the Book follower within 1 second.
func TestAgentAdmissionReuseEndsOnRevoke(t *testing.T) {
	for _, variant := range []string{"enrollment", "registration", "answer"} {
		t.Run(variant, func(t *testing.T) {
			r := agentAdmissionMemoFixture(t, "", time.Hour)
			r.warm(t)
			d := r.run.d
			switch variant {
			case "enrollment":
				agent1478Set(t, r.run, "native-agent", r.revision, false)
			case "registration":
				if got := d.remove(r.run.ctx, r.run.f.panel, "native-agent"); got.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatal(got)
				}
			case "answer":
				d.mu.Lock()
				question := d.unconfirmed["native-agent"].Question
				d.mu.Unlock()
				if _, outcome, err := r.run.f.a.book.RetireApplicationAuthorized(question, nil); err != nil || outcome != "retired" {
					t.Fatal(outcome, err)
				}
			}
			if variant != "answer" && messages1608Row(t, d) != nil {
				t.Fatal("revoke returned before the open inbox retired")
			}
			if ok, full := r.admit(t, r.call); ok || full != 1 {
				t.Fatal("revoked admission was reused", ok, full)
			}
			within := 10 * time.Second // product wait: a runtime revoke already retired it
			if variant == "answer" {
				// The contract's bound for an answer the Asks operator
				// withdraws (ruling 2026-11-28, agent-admission-reuse, 4).
				within = agentAdmissionOperatorRetireBound
			}
			t.Logf("inbox retired %v after the revoke returned", waitInboxRetired(t, d, within))
		})
	}
}

// agentAdmissionOperatorRetireBound is the facade contract's bound for an
// answer withdrawn through the Asks operator: its open inboxes retire within
// 1 second.
const agentAdmissionOperatorRetireBound = time.Second

// An update commit ends every retained verdict and waits for the inbox
// enrollment pass before it returns.
func TestAgentAdmissionReuseEndsOnUpdateCommit(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	ready := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if ready.Reason != "update_ready" {
		t.Fatal(ready)
	}
	publishAgentUpdateFixture(t, request)
	key := agentAdmissionKey{application: request.Members[0].Application, account: run.d.owner, program: "fixture", pid: 1, start: 1}
	run.d.storeAgentAdmission(key, agentAdmissionMemo{at: run.d.now()}, run.d.agentAdmissionGeneration())
	if _, ok := run.d.lookupAgentAdmission(key, run.d.now()); !ok {
		t.Fatal("fixture verdict not retained")
	}
	var passes atomic.Int64
	recheck := watch.NewCheckedRecheck(run.ctx, 0, func(context.Context) error {
		passes.Add(1)
		return nil
	})
	t.Cleanup(recheck.Stop)
	run.d.inboxEnrollment.Store(recheck)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, ready.Intent)
	if got.Reason != "updated" {
		t.Fatal(got)
	}
	if _, ok := run.d.lookupAgentAdmission(key, run.d.now()); ok {
		t.Fatal("update commit kept a retained verdict")
	}
	if passes.Load() == 0 {
		t.Fatal("update commit returned before the inbox enrollment pass")
	}
}

// An outside registration edit retires the inbox through its file source
// before another caller asks for admission.
func TestAgentAdmissionOutsideChangeUsesNativeStoreEvent(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	r.warm(t)
	d := r.run.d
	d.mu.RLock()
	book := d.nativeInboxes
	d.mu.RUnlock()
	for until := time.Now().Add(presenceWatchFixtureBudget); book.passes.Load() == 0; {
		if !time.Now().Before(until) {
			t.Fatal("the armed enrollment sources did not complete their first read")
		}
		time.Sleep(5 * time.Millisecond)
	}
	path := filepath.Join(d.dir, registrationEnrollmentFile)
	err := cas.ChangeLimitContext(r.run.ctx, path, registrationEnrollmentLimit, func(current []byte) ([]byte, error) {
		marks := map[string]json.RawMessage{}
		if err := json.Unmarshal(current, &marks); err != nil {
			return nil, err
		}
		delete(marks, "native-agent")
		return json.Marshal(marks)
	})
	if err != nil {
		t.Fatal(err)
	}
	waitInboxRetired(t, d, presenceWatchFixtureBudget)
	if ok, _ := r.admit(t, r.call); ok {
		t.Fatal("outside registration edit left the old occurrence admitted")
	}
}

// A verdict belongs to one process occurrence: another process of the same
// program runs the full admission, and a key needs the whole occurrence.
func TestAgentAdmissionReuseIsPerOccurrence(t *testing.T) {
	r := agentAdmissionMemoFixture(t, "", time.Hour)
	r.warm(t)
	other, _ := messages1608Call(t)
	if ok, full := r.admit(t, other); !ok || full != 1 {
		t.Fatal("another process reused a verdict", ok, full)
	}
	if ok, full := r.admit(t, other); !ok || full != 0 {
		t.Fatal("second process's verdict not reused", ok, full)
	}
	if ok, full := r.admit(t, r.call); !ok || full != 0 {
		t.Fatal("first process's verdict lost", ok, full)
	}

	started := time.Now()
	proc := identity.Process{PID: 4242, StartTime: started, Generation: 3}
	base, ok := agentAdmissionOccurrenceKey(proc, identity.ProofKernel, "native-agent", "account", "program-key")
	if !ok {
		t.Fatal("complete occurrence has no key")
	}
	for name, p := range map[string]identity.Process{
		"start time": {PID: 4242, StartTime: started.Add(time.Millisecond), Generation: 3},
		"generation": {PID: 4242, StartTime: started, Generation: 4},
		"pid":        {PID: 4243, StartTime: started, Generation: 3},
	} {
		if key, ok := agentAdmissionOccurrenceKey(p, identity.ProofKernel, "native-agent", "account", "program-key"); !ok || key == base {
			t.Fatal("another occurrence shares the key:", name)
		}
	}
	for name, p := range map[string]identity.Process{
		"no start time": {PID: 4242, Generation: 3},
		"recycled":      {PID: 4242, StartTime: started, Recycled: true},
		"no pid":        {StartTime: started},
	} {
		if _, ok := agentAdmissionOccurrenceKey(p, identity.ProofKernel, "native-agent", "account", "program-key"); ok {
			t.Fatal("reusable without a whole occurrence:", name)
		}
	}
	if _, ok := agentAdmissionOccurrenceKey(proc, identity.ProofClaimed, "native-agent", "account", "program-key"); ok {
		t.Fatal("claimed process reusable")
	}
}

// A Book change committed between a full admission's answer read and its
// final lock leaves no retained verdict: the next admission runs in full and
// refuses.
func TestAgentAdmissionBookChangeDuringFullAdmissionLeavesNoMemo(t *testing.T) {
	run, _ := messages1608Fixture(t)
	call, _ := messages1608Call(t)
	r := &agentAdmissionMemoRun{run: run, call: call}
	d := run.d
	d.mu.Lock()
	question := d.unconfirmed["native-agent"].Question
	d.mu.Unlock()
	var once sync.Once
	d.admissions.mu.Lock()
	d.admissions.answerRead = func() {
		once.Do(func() {
			before := d.agentAdmissionGeneration()
			if _, outcome, err := run.f.a.book.RetireApplicationAuthorized(question, nil); err != nil || outcome != "retired" {
				t.Error(outcome, err)
			}
			// The Book follower has bumped before the final lock.
			// The follower normally bumps on the next fixture turn.
			const admissionFollowerBudget = 5 * time.Second
			for until := time.Now().Add(admissionFollowerBudget); d.agentAdmissionGeneration() == before && time.Now().Before(until); {
				time.Sleep(time.Millisecond)
			}
			if d.agentAdmissionGeneration() == before {
				t.Error("Book follower did not bump")
			}
		})
	}
	d.admissions.mu.Unlock()
	if ok, full := r.admit(t, call); !ok || full != 1 {
		t.Fatal("admission that read the answer first", ok, full)
	}
	d.admissions.mu.Lock()
	retained := len(d.admissions.entries)
	d.admissions.mu.Unlock()
	if retained != 0 {
		t.Fatal("a verdict outlived a Book change during its admission")
	}
	if ok, full := r.admit(t, call); ok || full != 1 {
		t.Fatal("withdrawn answer admitted", ok, full)
	}
}

// A helper with a warm verdict whose image Setup moves aside is refused on
// its next call, and its open inbox retires without waiting for a backstop.
func TestAgentAdmissionReuseRefusesMovedImage(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "native-agent.exe")
	copyAgentImage(t, exe, program)
	r := agentAdmissionMemoFixture(t, program, time.Hour)
	c := countAgentImage(r.run)
	r.warm(t)
	c.waitIdle()
	if err := os.Rename(program, program+".old"); err != nil {
		t.Fatal(err)
	}
	moved := time.Now()
	p, err := r.call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	// The proven path names no image now: the call is refused, by an
	// error from the identity owner or by the admission.
	if _, ok, err := r.run.d.captureApplicationAgent(r.run.ctx, p, "native-agent"); ok {
		t.Fatal("moved image admitted from a retained verdict", err)
	}
	waitInboxRetired(t, r.run.d, 10*time.Second)
	t.Logf("inbox retired %v after the move", time.Since(moved).Round(time.Millisecond))
}
