package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// integrityLines collects the runtime's saved-permission Activity lines. A
// failing sink refuses them, as a full log would.
type integrityLines struct {
	mu      sync.Mutex
	rows    []logstore.Record
	failing bool
	wrote   chan struct{}
}

func newIntegrityLines() *integrityLines { return &integrityLines{wrote: make(chan struct{}, 16)} }

func (l *integrityLines) sink() logstore.Sink {
	return remoteTestSink(func(row logstore.Record) error {
		if row.Attrs["oa_event"] != rightsIntegrityActivity && row.Attrs["oa_event"] != rightsUnavailableActivity {
			return nil
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.failing {
			return errors.New("the runtime log is full")
		}
		l.rows = append(l.rows, row)
		l.wrote <- struct{}{}
		return nil
	})
}

func (l *integrityLines) count(event string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, row := range l.rows {
		if row.Attrs["oa_event"] == event {
			n++
		}
	}
	return n
}

func (l *integrityLines) fail(on bool) {
	l.mu.Lock()
	l.failing = on
	l.mu.Unlock()
}

// configuredRights is a runtime's rights after its first start's edits.
func configuredRights(t *testing.T, state string) *runtimeRights {
	t.Helper()
	r := testRights(t, state)
	t.Cleanup(r.close)
	if err := r.configure(&host.Options{OnError: func(err error) { t.Error(err) }}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.install(nil, []installationRule{{host.ConfigEditAction, host.ConfigEditResource}}); err != nil {
		t.Fatal(err)
	}
	return r
}

// editPolicyOutsideOA flips the first saved rule's permit in place, as a
// text editor would, keeping the file's canonical form.
func editPolicyOutsideOA(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	allow, block := []byte(`"permit":true`), []byte(`"permit":false`)
	i, j := bytes.Index(data, allow), bytes.Index(data, block)
	switch {
	case i >= 0 && (j < 0 || i < j):
		data = slices.Concat(data[:i], block, data[i+len(allow):])
	case j >= 0:
		data = slices.Concat(data[:j], allow, data[j+len(block):])
	default:
		t.Fatal("the fixture policy has no rule to edit")
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The interim check (rights RIGHTS-R29): a text edit of the saved policy
// makes one Activity line on its change notice. OA's next edit, a restart and
// a second check add none for the same change. A line the log refuses stays
// due and is written at the next start.
func TestRightsIntegrityReportsAnOutsideEditOnce(t *testing.T) {
	state := t.TempDir()
	r := configuredRights(t, state)
	lines := newIntegrityLines()
	r.useLogs(lines.sink())
	stop := r.watchIntegrity(t.Context())
	if n := lines.count(rightsIntegrityActivity); n != 0 {
		stop()
		t.Fatalf("OA's own saved policy was reported %d times", n)
	}
	editPolicyOutsideOA(t, r.path)
	select {
	case <-lines.wrote:
	case <-time.After(runtimeWait):
		stop()
		t.Fatal("the outside edit made no Activity line")
	}
	if err := r.policy.Set(r.self(), host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
		stop()
		t.Fatal(err)
	}
	r.checkIntegrity(t.Context())
	stop()
	if n := lines.count(rightsIntegrityActivity); n != 1 {
		t.Fatalf("one outside edit made %d Activity lines", n)
	}
	if err := rights.AuditMatchesState(rights.AuditPathFor(r.path), r.path); err != nil {
		t.Fatalf("OA's edit after the mismatch did not record it: %v", err)
	}

	lines.fail(true)
	editPolicyOutsideOA(t, r.path)
	r.checkIntegrity(t.Context())
	lines.fail(false)
	if n := lines.count(rightsIntegrityActivity); n != 1 {
		t.Fatalf("a refused line was counted: %d", n)
	}
	restarted := testRights(t, state)
	t.Cleanup(restarted.close)
	restarted.useLogs(lines.sink())
	restarted.watchIntegrity(t.Context())()
	restarted.watchIntegrity(t.Context())()
	if n := lines.count(rightsIntegrityActivity); n != 2 {
		t.Fatalf("after a restart the due line was written %d times in all, want 2", n)
	}
	if got := restarted.policy.Decide(restarted.self(), host.ConfigEditAction, host.ConfigEditResource); got.Outcome == rwire.DecisionOutcomeUnavailable {
		t.Fatalf("a valid policy stopped deciding after a mismatch: %+v", got)
	}
}

// An audit the check can't read, here a folder put in its place after an
// outside edit, makes one Activity line instead of a log line only.
func TestRightsIntegrityReportsAnUnreadableAudit(t *testing.T) {
	state := t.TempDir()
	r := configuredRights(t, state)
	editPolicyOutsideOA(t, r.path)
	audit := rights.AuditPathFor(r.path)
	if err := os.Remove(audit); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(audit, 0o700); err != nil {
		t.Fatal(err)
	}
	lines := newIntegrityLines()
	r.useLogs(lines.sink())
	r.watchIntegrity(t.Context())()
	r.checkIntegrity(t.Context())
	if n := lines.count(rightsIntegrityActivity); n != 1 {
		t.Fatalf("an unreadable audit made %d Activity lines, want 1", n)
	}
}

// A policy saved before the audit, such as 0.8's, is the first baseline and
// gives no alert, before or after OA's first audited edit.
func TestRightsIntegrityAcceptsAPolicyFromBeforeTheAudit(t *testing.T) {
	state := t.TempDir()
	r := configuredRights(t, state)
	data, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	stripped := regexp.MustCompile(`,"audit_head":\{[^}]*\}`).ReplaceAll(data, nil)
	if bytes.Equal(stripped, data) {
		t.Fatal("the fixture policy recorded no audit head")
	}
	data = stripped
	if err := os.WriteFile(r.path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(rights.AuditPathFor(r.path)); err != nil {
		t.Fatal(err)
	}
	upgraded := testRights(t, state)
	t.Cleanup(upgraded.close)
	lines := newIntegrityLines()
	upgraded.useLogs(lines.sink())
	upgraded.watchIntegrity(t.Context())()
	if err := upgraded.policy.Set(upgraded.self(), host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
		t.Fatal(err)
	}
	upgraded.watchIntegrity(t.Context())()
	if n := lines.count(rightsIntegrityActivity); n != 0 {
		t.Fatalf("the upgrade from a policy without an audit made %d Activity lines", n)
	}
}

// RIGHTS-MISSING-STATE-FAILS-CLOSED: a start that finds the saved policy
// missing after an earlier start keeps the Block, by refusing every decision,
// and writes one Activity line.
func TestMissingRightsStateRefusesAndWritesOneActivityLine(t *testing.T) {
	options, _ := isolatedRuntime(t)
	state := options.stateDir
	writeStateFile(t, filepath.Join(state, "credentials", credentialsBackendFile), "file-0600\n")
	fixture := configuredRights(t, state)
	subject := fixture.self()
	if err := fixture.policy.Set(subject, host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
		t.Fatal(err)
	}
	fixture.close()
	if err := os.Remove(fixture.path); err != nil {
		t.Fatal(err)
	}
	r, err := composeRightsBeforeLoad(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	if !r.policyOutage {
		t.Fatal("the start read a missing policy as a new account")
	}
	lines := newIntegrityLines()
	r.useLogs(lines.sink())
	r.watchIntegrity(t.Context())()
	if n := lines.count(rightsUnavailableActivity); n != 1 {
		t.Fatalf("the missing policy made %d Activity lines", n)
	}
	if got := r.policy.Decide(subject, host.ConfigEditAction, host.ConfigEditResource); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("a decision with the policy missing: %+v", got)
	}
	if _, err := os.Stat(fixture.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the start recreated the policy: %v", err)
	}
}
