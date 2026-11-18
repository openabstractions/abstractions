package main

import (
	"bytes"
	"errors"
	"io"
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
	closeRightsAtCleanup(t, r)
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

// RIGHTS-MISSING-STATE-FAILS-CLOSED: losing the whole rights folder, its
// marker and audit with the policy, is a lost policy too. The integrity
// record outside that folder shows the account had permissions, so the next
// start keeps the Block by refusing every decision (and writes the Activity
// line above) instead of starting a new, empty policy.
func TestLostRightsFolderKeepsTheBlockAcrossRestart(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	var subject rwire.Subject
	var policyPath string
	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
		subject, policyPath = r.self(), r.path
		if err := r.policy.Set(subject, host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := os.Stat(integrityRecordPath(options.stateDir)); err != nil {
		t.Fatalf("the first start saved no integrity record: %v", err)
	}
	if !slices.Contains(fixedSettingsPaths(options.stateDir, ""), integrityRecordPath(options.stateDir)) {
		t.Fatal("a factory reset keeps the integrity record, so a reset account would read as a lost policy")
	}
	if err := os.RemoveAll(filepath.Dir(policyPath)); err != nil {
		t.Fatal(err)
	}
	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
		if !r.policyOutage {
			t.Fatal("the start read a lost rights folder as a new account")
		}
		if got := r.policy.Decide(subject, host.ConfigEditAction, host.ConfigEditResource); got.Outcome != rwire.DecisionOutcomeUnavailable {
			t.Fatalf("a decision with the rights folder lost: %+v", got)
		}
	})
	requireRightsUnavailableLine(t, options)
	if _, err := os.Stat(policyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the start recreated the policy: %v", err)
	}
}

// A 0.9.0 factory reset moved the policy aside and kept the integrity record.
// The next start reads that reset as a new account, by comparing the record
// with the policy's backup, never by clock: the reset's stamp here is older
// than every file. It sets the stale record aside, so a later loss is still
// refused with its Activity line. A journal whose policy backup is gone
// proves nothing. The journal sits in the roaming folder when the reset moved
// a roaming file first. An account from before the audit (0.8, no edit since)
// is honoured too. When the stale record cannot be set aside, the audit,
// which the reset kept, still ends the proof at the first edit after it.
func TestEarlierFactoryResetStartsFreshAndALaterLossRefuses(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	const stamp = "20200101T000000.000000000Z"
	for _, tc := range []struct {
		name         string
		roaming      bool
		removeBackup bool
		preAudit     bool
		blockedAside bool
	}{
		{name: "journal beside the policy"},
		{name: "journal in the roaming folder", roaming: true},
		{name: "journal without the policy backup", removeBackup: true},
		{name: "account from before the audit", preAudit: true},
		{name: "stale record not set aside", blockedAside: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options, _ := isolatedRuntime(t)
			state := options.stateDir
			record := integrityRecordPath(state)
			roaming := ""
			if tc.roaming {
				roaming = filepath.Join(t.TempDir(), "Roaming")
				options.resetRoaming = roaming
				writeStateFile(t, filepath.Join(roaming, "abstraction", "config.json"), "{}")
			}
			var subject rwire.Subject
			var policyPath string
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				subject, policyPath = r.self(), r.path
				if err := r.policy.Set(subject, host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
					t.Fatal(err)
				}
			})
			if tc.preAudit {
				// A policy saved before the audit, then one start that saves
				// a record without a baseline and makes no audited edit.
				data, err := os.ReadFile(policyPath)
				if err != nil {
					t.Fatal(err)
				}
				data = regexp.MustCompile(`,"audit_head":\{[^}]*\}`).ReplaceAll(data, nil)
				if err := os.WriteFile(policyPath, data, 0o600); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{rights.AuditPathFor(policyPath), record} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				observePermissionAdoptionStartup(t, options, func(*runtimeRights) {})
				if _, err := os.Stat(rights.AuditPathFor(policyPath)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the fixture start made an audited edit: %v", err)
				}
			}
			// 0.9.0's reset inventory, before the integrity record joined it.
			inventory := slices.DeleteFunc(fixedSettingsPaths(state, roaming), func(path string) bool { return path == record })
			if err := moveSettings(t.Context(), inventory, stamp, os.Rename, io.Discard); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(record); err != nil {
				t.Fatalf("the 0.9.0 reset fixture took the integrity record: %v", err)
			}
			journalFolder := filepath.Dir(policyPath)
			if tc.roaming {
				journalFolder = filepath.Join(roaming, "abstraction")
			}
			if journals, _ := filepath.Glob(filepath.Join(journalFolder, "*"+resetBackupInfix+stamp+resetManifestSuffix)); len(journals) != 1 {
				t.Fatalf("the reset journal is not in %s: %v", journalFolder, journals)
			}
			if tc.removeBackup {
				if err := os.Remove(policyPath + resetBackupInfix + stamp); err != nil {
					t.Fatal(err)
				}
				observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
					if !r.policyOutage {
						t.Fatal("a journal without its policy backup started a new account")
					}
				})
				requireRightsUnavailableLine(t, options)
				return
			}
			var staleRecord []byte
			if tc.blockedAside {
				// The record's backup name is taken, so the move fails.
				writeStateFile(t, record+resetBackupInfix+stamp, "taken")
				var err error
				if staleRecord, err = os.ReadFile(record); err != nil {
					t.Fatal(err)
				}
			}
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				if r.policyOutage {
					t.Fatal("a factory-reset account was refused as a lost policy")
				}
				if got := r.policy.Decide(subject, host.ConfigEditAction, host.ConfigEditResource); got.Outcome == rwire.DecisionOutcomeUnavailable {
					t.Fatalf("a decision after the reset: %+v", got)
				}
				if tc.blockedAside {
					// A new Block after the reset: one audited edit.
					if err := r.policy.Set(subject, host.ConfigEditAction, host.ConfigEditResource, false); err != nil {
						t.Fatal(err)
					}
				}
			})
			if tc.blockedAside {
				resetRead(t, record+resetBackupInfix+stamp, "taken")
				// The baseline has not moved yet: the record is as the reset
				// left it, so only the audit can end the proof.
				if err := os.WriteFile(record, staleRecord, 0o600); err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Stat(record + resetBackupInfix + stamp); err != nil {
				t.Fatalf("the start kept the record the reset left: %v", err)
			}
			for _, path := range []string{policyPath, filepath.Join(filepath.Dir(policyPath), defaultsMarkerFile)} {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
				if !r.policyOutage {
					t.Fatal("an old reset's journal let a later loss start a new account")
				}
			})
			requireRightsUnavailableLine(t, options)
		})
	}
}

// requireRightsUnavailableLine reads the stopped runtime's own log: the one
// start in the outage wrote one saved-permissions Activity line.
func requireRightsUnavailableLine(t *testing.T, options runtimeFlags) {
	t.Helper()
	log, err := readStoredLog(options.out)
	if err != nil {
		t.Fatal(err)
	}
	var lines [][]byte
	for _, line := range bytes.Split(log, []byte("\n")) {
		if bytes.Contains(line, []byte(`"oa_event":"`+rightsUnavailableActivity+`"`)) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the runtime log holds %d saved-permissions Activity lines:\n%s", len(lines), bytes.Join(lines, []byte("\n")))
	}
}

// A policy saved before the audit, as 0.8's was, gets its integrity record at
// the first start, before any audited edit: OA repairs its own record.
func TestStartWritesTheIntegrityRecordForAPolicyFromBeforeTheAudit(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	record := integrityRecordPath(options.stateDir)
	var policyPath string
	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) { policyPath = r.path })
	data, err := os.ReadFile(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	stripped := regexp.MustCompile(`,"audit_head":\{[^}]*\}`).ReplaceAll(data, nil)
	if bytes.Equal(stripped, data) {
		t.Fatal("the fixture policy recorded no audit head")
	}
	if err := os.WriteFile(policyPath, stripped, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{rights.AuditPathFor(policyPath), record} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	observePermissionAdoptionStartup(t, options, func(r *runtimeRights) {
		if r.policyOutage {
			t.Fatal("the upgraded policy started an outage")
		}
		if _, err := os.Stat(record); err != nil {
			t.Fatalf("the start left the upgraded account without its integrity record: %v", err)
		}
	})
}
