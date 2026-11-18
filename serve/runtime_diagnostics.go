package main

import (
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// The runtime's own diagnostics are records of the runtime's program in its
// logging store while the store is open (designs/0.9.0/logging.md 3.1,
// stage L3): the reporter's errors and refusals at WARN, the standard
// logger's lines at INFO and slog's at their own level. The store redacts
// each record before its ring (LOG-S19) and applies the runtime's tiers.
// host.log keeps the supervisor's lines and the runtime's lines from before
// the store opens and after it closes: those are host log lines on standard
// error, which the supervisor writes to host.log.
//
// This file and host_log_line.go are the runtime's bootstrap for
// diagnostics: scripts/runtime_stderr_lint.py refuses unstructured standard
// error writes in the runtime's service code elsewhere.

// runtimeDiagnostics admits diagnostic records under the runtime's emitter.
type runtimeDiagnostics struct {
	admit   func(logstore.Record, logstore.Emitter) error
	emitter logstore.Emitter
}

// questionIDAttr names the question a record is about.
const questionIDAttr = "question.id"

// runtimeDiag is the open store's diagnostics, or nil before it opens and
// after it closes.
var runtimeDiag atomic.Pointer[runtimeDiagnostics]

// useRuntimeDiagnostics routes the runtime's diagnostics into sink, a store
// that takes attributed writes. stop restores host log lines; the runtime
// calls it before the store closes.
func useRuntimeDiagnostics(sink logstore.Sink) (stop func(), err error) {
	store, ok := sink.(interface {
		AdmitAttributed(logstore.Record, logstore.Emitter) error
	})
	if !ok {
		return func() {}, nil
	}
	emitter, err := runtimeLogEmitter()
	if err != nil {
		return func() {}, err
	}
	admit := store.AdmitAttributed
	if kept, ok := sink.(interface {
		AdmitInfoMilestone(logstore.Record, logstore.Emitter) error
	}); ok {
		// A record about a question (a popup shown or answered) reaches the
		// disk at every keep level.
		admit = func(r logstore.Record, e logstore.Emitter) error {
			if r.Attrs[questionIDAttr] != "" {
				return kept.AdmitInfoMilestone(r, e)
			}
			return store.AdmitAttributed(r, e)
		}
	}
	d := &runtimeDiagnostics{admit: admit, emitter: emitter}
	runtimeDiag.Store(d)
	return func() { runtimeDiag.CompareAndSwap(d, nil) }, nil
}

// runtimeDiagnostic writes one diagnostic line of the runtime at level.
func runtimeDiagnostic(level logstore.Level, message string) {
	runtimeDiagnosticTo(os.Stderr, level, message)
}

// runtimeDiagnosticTo admits message as a record while the store is open,
// and otherwise, or when the store refuses it, writes it as a host log line
// to host. A record's message drops the "runtime: " prefix a host line
// carries, since its emitter names the runtime.
func runtimeDiagnosticTo(host io.Writer, level logstore.Level, message string) {
	record := logstore.Record{Schema: 1, Time: logstore.At(time.Now()), Level: level, Msg: strings.TrimPrefix(message, "runtime: ")}
	runtimeRecordTo(host, record, message)
}

// runtimeRecordTo admits record while the store is open, and otherwise
// writes hostText as a host log line to host.
func runtimeRecordTo(host io.Writer, record logstore.Record, hostText string) {
	if d := runtimeDiag.Load(); d != nil && d.admit(record, d.emitter) == nil {
		return
	}
	// A host log line takes the same redaction a record does (LOG-S19).
	writeHostLogLine(host, logstore.Redact(logstore.Record{Msg: hostText}).Msg)
}

// runtimeWarning writes one WARN diagnostic of the runtime.
func runtimeWarning(message string) {
	runtimeDiagnostic(logstore.LevelWarn, message)
}

// runtimeHostLine writes a host log line to standard error: the logging
// store's own failures, which the store cannot hold.
func runtimeHostLine(message string) {
	writeHostLogLine(os.Stderr, message)
}
