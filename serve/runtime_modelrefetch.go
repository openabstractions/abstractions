package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"

	download "github.com/openabstractions/abstraction-download/go"
	identity "github.com/openabstractions/abstraction-identity"
	job "github.com/openabstractions/abstraction-job/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// refetchState is where the new download of a damaged model stands.
type refetchState int

const (
	// refetchNone is no new download: nothing was submitted.
	refetchNone refetchState = iota
	// refetchRunning is a new download accepted, running or delivered.
	refetchRunning
	// refetchCancelled is a new download the person cancelled; it is not
	// started again.
	refetchCancelled
	// refetchFailed is a new download that failed.
	refetchFailed
)

// successorSubmit submits an operation's accepted arguments again in its
// owner's scope and answers the new operation (acceptanceprovider
// SubmitSuccessor).
type successorSubmit func(context.Context, string, map[string]json.RawMessage) (string, api.AcceptanceOutcome, error)

// modelRefetch downloads a damaged model of OA's own again through the
// download service, from the sources its finished download record names.
// The new download is a successor of that record: it shows on the
// Downloads page, the person can cancel it there, and the download archive
// is tried first like for any download.
type modelRefetch struct {
	// jobs is the runtime's job store.
	jobs string
	// submit is set once the job host is listening; nil submits nothing.
	submit atomic.Pointer[successorSubmit]
	// checkSpace refuses a download that does not fit on the volume.
	checkSpace func(dir string, n int64) error
	// program names the program that owns an operation; set with submit.
	program atomic.Pointer[func(string) (string, bool)]
	// operator says a program is one of OA's own.
	operator func(program string) bool
}

var (
	errRefetchNoRecord = errors.New("no download record of OpenAbstractions names this file")
	errRefetchNoSource = errors.New("its download record names no source")
	errRefetchNotReady = errors.New("the download service is not running")
)

// ready gives r the job host's successor submission.
func (r *modelRefetch) ready(submit successorSubmit) {
	if r != nil && submit != nil {
		r.submit.Store(&submit)
	}
}

// programs gives r the job host's reading of an operation's owner.
func (r *modelRefetch) programs(program func(string) (string, bool)) {
	if r != nil && program != nil {
		r.program.Store(&program)
	}
}

// ownOperation reports that op is a download OA itself submitted.
func (r *modelRefetch) ownOperation(op string) bool {
	program := r.program.Load()
	if program == nil || r.operator == nil {
		return false
	}
	name, ok := (*program)(op)
	return ok && r.operator(name)
}

// fetch starts a new download of d once and answers where it stands, its
// operation, and the model's name its download's source gives. bound is
// the new download a pass started for d before; while its record exists,
// its state is answered and nothing is submitted again.
func (r *modelRefetch) fetch(ctx context.Context, d damagedModel, bound string) (refetchState, string, string, error) {
	if r == nil || r.jobs == "" {
		return refetchNone, "", "", errRefetchNotReady
	}
	store, err := job.NewFileStore(r.jobs)
	if err != nil {
		return refetchNone, "", "", err
	}
	all, err := store.List()
	if err != nil {
		return refetchNone, "", "", err
	}
	if bound != "" {
		for _, rec := range all {
			if rec == nil || rec.ID != bound {
				continue
			}
			spec, _ := download.SpecOf(rec)
			state := stateOf(rec)
			if next, found := successorState(all, bound); found {
				state = next
			}
			return state, sourceName(spec), bound, nil
		}
	}
	pred, spec := downloadOf(store, all, d, r.ownOperation)
	if pred == nil {
		return refetchNone, "", "", errRefetchNoRecord
	}
	name := sourceName(spec)
	if op, state, found := successorOf(all, pred.ID); found {
		return state, name, op, nil
	}
	if len(spec.Sources) == 0 {
		return refetchNone, name, "", errRefetchNoSource
	}
	if r.checkSpace != nil {
		if err := r.checkSpace(filepath.Dir(d.path), d.size); err != nil {
			return refetchNone, name, "", fmt.Errorf("not enough disk space: %w", err)
		}
	}
	submit := r.submit.Load()
	if submit == nil {
		return refetchNone, name, "", errRefetchNotReady
	}
	op, outcome, err := (*submit)(ctx, pred.ID, map[string]json.RawMessage{download.RestartExtension: download.RestartedValue(pred.ID)})
	if err != nil {
		return refetchNone, name, "", err
	}
	if outcome != api.AcceptanceOutcomeAccepted || op == "" {
		return refetchNone, name, "", fmt.Errorf("the download service answered %v", outcome)
	}
	return refetchRunning, name, op, nil
}

// downloadOf is OA's own finished download whose delivered file is d's,
// and its spec: the one delivered at d's path before one whose result is
// only another name of the file. Another app's download never counts: it
// is that app's to start again. nil when none delivered it.
func downloadOf(store job.Store, all []*job.Record, d damagedModel, own func(op string) bool) (*job.Record, download.Spec) {
	if _, err := os.Stat(d.path); err != nil {
		return nil, download.Spec{}
	}
	var shared *job.Record
	var sharedSpec download.Spec
	for _, rec := range all {
		if rec == nil || rec.Kind != download.Kind || (rec.State != job.StateComplete && rec.State != job.StateTransferred) {
			continue
		}
		spec, err := download.SpecOf(rec)
		if err != nil || !strings.EqualFold(strings.TrimPrefix(spec.Artifact.Digest, "sha256:"), strings.TrimPrefix(d.object, "sha256:")) {
			continue
		}
		_, final, err := download.LocalSink(store, rec.ID, spec.Sink)
		if err != nil || own == nil || !own(rec.ID) {
			continue
		}
		if filepath.Clean(final) == filepath.Clean(d.path) {
			return rec, spec
		}
		if same, err := identity.SameFile(final, d.path); err == nil && same && shared == nil {
			shared, sharedSpec = rec, spec
		}
	}
	return shared, sharedSpec
}

// successorState follows the downloads that continue op, each a restart of
// the one before, and answers the state of the newest.
func successorState(all []*job.Record, op string) (refetchState, bool) {
	_, state, found := successorOf(all, op)
	return state, found
}

// successorOf is the newest download that continues op and its state.
func successorOf(all []*job.Record, op string) (string, refetchState, bool) {
	state, found, newest := refetchNone, false, ""
	for seen := 0; seen < len(all); seen++ {
		var next *job.Record
		for _, rec := range all {
			if from, ok := download.RestartedFrom(rec); ok && from == op {
				next = rec
				break
			}
		}
		if next == nil {
			break
		}
		found, op, newest = true, next.ID, next.ID
		state = stateOf(next)
	}
	return newest, state, found
}

// stateOf is where the download rec stands.
func stateOf(rec *job.Record) refetchState {
	switch rec.State {
	case job.StateCancelled:
		return refetchCancelled
	case job.StateFailed:
		return refetchFailed
	default:
		return refetchRunning
	}
}

// sourceName is the model's file name its first source names, without its
// extension; "" when none names one.
func sourceName(spec download.Spec) string {
	for _, s := range spec.Sources {
		p := s.Locator
		if u, err := url.Parse(p); err == nil && u.Path != "" {
			p = u.Path
		}
		base := path.Base(strings.ReplaceAll(p, "\\", "/"))
		if base == "" || base == "." || base == "/" {
			continue
		}
		return strings.TrimSuffix(base, path.Ext(base))
	}
	return ""
}
