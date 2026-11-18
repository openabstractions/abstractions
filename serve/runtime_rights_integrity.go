package main

import (
	"context"
	"log/slog"
	"path/filepath"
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

// integrityRecordPath is the interim check's record (rights RIGHTS-R29). It
// sits outside the rights folder, whose files the installer's maintenance
// capture compares, and outside the folder the policy watch follows.
func integrityRecordPath(state string) string {
	return filepath.Join(state, "integrity", "rights.json")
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
	if err := sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: msg, Attrs: record}); err != nil {
		slog.Warn("rights: Activity line not written", "event", event, "error", err)
		return false
	}
	slog.Warn("rights: "+msg, "event", event, "mismatch", attrs["mismatch"])
	return true
}
