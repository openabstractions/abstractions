package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// Activity events of the saved permissions (monitor activity_rights_changes.go).
const (
	rightsIntegrityActivity   = "rights.integrity.mismatch"
	rightsUnavailableActivity = "rights.state.unavailable"
)

// integrityRecordFile is the interim check's record of saved permissions,
// relative to the state directory. It sits outside the rights folder, whose
// files the installer's maintenance capture compares, and outside the folder
// the policy watch follows. It also shows that this account has had saved
// permissions: a start that finds it with the policy gone is a lost policy,
// never a new account (runtime_receipt_adoption.go). A factory reset moves it
// with the policy.
const integrityRecordFile = "integrity/rights.json"

func integrityRecordPath(state string) string {
	return filepath.Join(state, filepath.FromSlash(integrityRecordFile))
}

// savedPermissions is what an account without a policy still shows of one.
type savedPermissions struct {
	// none is an account without saved permissions: it has no integrity
	// record, or a completed factory reset moved its policy aside.
	none bool
	// reset is the stamp of that completed reset (policyResetBeforeRecord),
	// empty when nothing proves one.
	reset string
	// staleRecord is whether that reset left the integrity record in place,
	// as 0.9.0's did. The start that begins the new policy then sets it
	// aside (setAsideResetRecord).
	staleRecord bool
}

func readSavedPermissions(ctx context.Context, state string, roaming func() (string, error)) savedPermissions {
	path := integrityRecordPath(state)
	if err := oasetup.ResetSafePath(ctx, path); err != nil {
		return savedPermissions{}
	}
	info, err := os.Lstat(path)
	absent := errors.Is(err, fs.ErrNotExist)
	if !absent && (err != nil || !info.Mode().IsRegular()) {
		return savedPermissions{}
	}
	reset := policyResetBeforeRecord(ctx, state, roaming, path)
	return savedPermissions{none: absent || reset != "", reset: reset, staleRecord: !absent && reset != ""}
}

// setAsideResetRecord moves a record a 0.9.0 factory reset left behind to
// that reset's own backup name, as a later reset would have, so its journal
// never excuses a missing policy again. The new policy then saves a new
// record. A failed move is logged: the record the new policy saves is newer
// than the reset's backup, and the journal then proves nothing.
func setAsideResetRecord(ctx context.Context, state, stamp string) {
	path := integrityRecordPath(state)
	backup := path + resetBackupInfix + stamp
	if err := oasetup.ResetSafePath(ctx, backup); err != nil {
		slog.Warn("rights: the integrity record a factory reset left was not set aside", "error", err)
		return
	}
	if _, err := os.Lstat(backup); !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("rights: the integrity record a factory reset left was not set aside; its backup name is taken", "backup", backup)
		return
	}
	if err := os.Rename(path, backup); err != nil {
		slog.Warn("rights: the integrity record a factory reset left was not set aside", "error", err)
		return
	}
	slog.Info("rights: set aside the integrity record an earlier factory reset left", "backup", backup)
}

// resetRoaming is the roaming folder the startup reset checks read. A private
// runtime reads only its own state tree, and a fixture may name the roaming
// folder it stands in for (runtimeFlags.resetRoaming).
func (r *runtimeRights) resetRoaming() (string, error) {
	if r.adoptionPrivateState {
		return r.fixtureRoaming, nil
	}
	roots, err := settingsAccountRoots()
	return roots.Roaming, err
}

// watchIntegrity starts the interim check
// (decisions/RULING-2026-12-05-interim-check.md) once the runtime's own log
// is in use. It checks now and on each
// change notice of the policy folder. A startup outage instead writes one
// Activity line saying the saved permissions are unavailable; its decisions
// stay refused until a restart reads a restored file. The returned function
// stops the watch.
func (r *runtimeRights) watchIntegrity(ctx context.Context) (stop func()) {
	if r == nil || r.policy == nil {
		return func() {}
	}
	if r.policyOutage {
		r.writeIntegrityActivity(rightsUnavailableActivity, "Saved permissions are unavailable", nil)
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	r.checkIntegrity(ctx)
	events, stopWatch, _, err := watch.Dirs([]string{filepath.Dir(r.path)}, []string{r.path, rights.AuditPathFor(r.path)})
	if err != nil {
		// Start and each edit still check.
		slog.Warn("rights: the permissions folder can't be watched; the integrity check runs at start and at each edit", "error", err)
		return cancel
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer stopWatch()
		for {
			select {
			case <-ctx.Done():
				return
			case _, open := <-events:
				if !open {
					return
				}
				r.checkIntegrity(ctx)
			}
		}
	}()
	return func() { cancel(); <-done }
}

// checkIntegrity compares the policy with its audit and reports each due
// mismatch once. An edit's own check saves its mismatch as due; the next
// change notice, which that edit causes, reports it.
func (r *runtimeRights) checkIntegrity(ctx context.Context) {
	if err := r.policy.CheckIntegrity(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("rights: integrity check incomplete", "error", err)
	}
	due, err := r.policy.DueMismatches(ctx)
	if err != nil {
		slog.Warn("rights: integrity record unreadable", "error", err)
		return
	}
	for _, mismatch := range due {
		// No lock is held while the Activity line is written. A line that
		// fails stays due for the next notice or start.
		if !r.writeIntegrityActivity(rightsIntegrityActivity, "Permissions changed unexpectedly", map[string]string{"mismatch": mismatch.Key[:16]}) {
			return
		}
		if err := r.policy.MismatchReported(ctx, mismatch.Key); err != nil {
			slog.Warn("rights: integrity report not recorded", "error", err)
			return
		}
	}
}

// writeIntegrityActivity writes one Activity line to the runtime's own log
// and one log line. It names no program: OA can't tell who changed the files.
func (r *runtimeRights) writeIntegrityActivity(event, msg string, attrs map[string]string) bool {
	if !r.writeActivityLine(logstore.LevelWarn, event, msg, attrs) {
		return false
	}
	slog.Warn("rights: "+msg, "event", event, "mismatch", attrs["mismatch"])
	return true
}

// writeActivity writes one Activity line at info level to the runtime's own
// log.
func (r *runtimeRights) writeActivity(event, msg string, attrs map[string]string) {
	r.writeActivityLine(logstore.LevelInfo, event, msg, attrs)
}

func (r *runtimeRights) writeActivityLine(level logstore.Level, event, msg string, attrs map[string]string) bool {
	r.elevated.mu.Lock()
	sink := r.elevated.logs
	r.elevated.mu.Unlock()
	if sink == nil {
		return false
	}
	record := map[string]string{"oa_event": event}
	for k, v := range attrs {
		record[k] = v
	}
	if err := sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: level, Msg: msg, Attrs: record}); err != nil {
		slog.Warn("Activity line not written", "event", event, "error", err)
		return false
	}
	return true
}

// noteAllowNotApplied writes the Activity line for an Allow whose image pin
// could not be saved: the person sees that the yes did not apply and why, and
// the answer stays for Retry. Other errors are reported where they arise.
func (r *runtimeRights) noteAllowNotApplied(program, question string, err error) {
	if r == nil || !errors.Is(err, rights.ErrAllowPinUnsaved) {
		return
	}
	name := strings.TrimSuffix(filepath.Base(program), filepath.Ext(program))
	r.writeActivityLine(logstore.LevelWarn, "rights.allow.not_applied",
		"Your Allow for "+name+" was not applied: OpenAbstractions could not record which version of the program you allowed. Retry it from the question.",
		map[string]string{"program": program, "question": question, "error": err.Error()})
}
