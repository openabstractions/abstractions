package main

import (
	"context"
	"encoding/json"
	"errors"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	download "github.com/openabstractions/abstraction-download/go"
	"github.com/openabstractions/abstraction-download/go/archive"
	identity "github.com/openabstractions/abstraction-identity"
	job "github.com/openabstractions/abstraction-job/go"
	resourcewake "github.com/openabstractions/abstraction-resource/go/wake"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

type archiveRestoreAdmission struct {
	Actor                    storageservice.ArchiveActor
	Store, Occurrence, Proof string
}

var errArchiveRestoreSettlement = errors.New("storage: native archive placement is awaiting job settlement")

func archiveAdmission(rec *job.Record) (archiveRestoreAdmission, download.Spec, bool) {
	var a archiveRestoreAdmission
	spec, err := download.SpecOf(rec)
	if err != nil || rec.Kind != download.Kind || !spec.ArchiveOnly ||
		json.Unmarshal(spec.ArchiveAdmission, &a) != nil || rec.ID != a.Occurrence ||
		a.Store != runtimeContentStore || len(a.Proof) != 64 {
		return a, spec, false
	}
	return a, spec, true
}

func (c *runtimeContent) archiveRestoreJobs() (*job.FileStore, error) {
	return job.NewFileStore(filepath.Join(c.store.Root(), "archive-restore-jobs"))
}

func (c *runtimeContent) archiveRestorePanel(subject rwire.Subject) bool {
	return subject.Account == c.rights.owner && c.rights.isPanel(subject.Program)
}

func (c *runtimeContent) archiveRestorePolicy(ctx context.Context, subject rwire.Subject, digest string) error {
	for _, resource := range []string{storageservice.RemovalAccount, ResourceStore(c.store.Name())} {
		if err := c.rights.storageRemovalGateFor(ctx, subject, nil, resource, false); err != nil {
			return err
		}
	}
	// The retained inline click supplies the missing authority only for this
	// private placement. An explicit existing denial still vetoes it.
	outcome := c.decision(ctx, subject, contentWriteAction, digest)
	switch {
	case enforce.PermittedOrNotGranted(outcome):
		return nil
	case outcome == rwire.DecisionOutcomeUnavailable:
		return storageservice.ErrPolicyUnavailable
	default:
		return errContentDenied
	}
}

// archivePanel admits the owner's bound Panel to the Storage page's writes
// to the person's download archive: restoring removed content and keeping a
// model file there (ruling m-2). actor is the caller as the receiving
// boundary captured it.
func (r *runtimeRights) archivePanel(ctx context.Context, peer *identity.Peer, actor storageservice.ArchiveActor) (rwire.Subject, bool) {
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != r.owner || !r.isPanelPeer(ctx, peer) ||
		actor.Account != subject.Account || !identity.SameSubjectProgram(actor.Program, subject.Program) {
		return rwire.Subject{}, false
	}
	return subject, true
}

func (c *runtimeContent) restoreRemovedArchive(ctx context.Context, questions *runtimeAsks, peer *identity.Peer, actor storageservice.ArchiveActor, selection string) storageservice.ArchiveRestoreReply {
	answer := func(out string) storageservice.ArchiveRestoreReply {
		return storageservice.ArchiveRestoreReply{Outcome: out}
	}
	subject, ok := c.rights.archivePanel(ctx, peer, actor)
	if !ok {
		return answer("forbidden")
	}
	// Concurrent Panel requests observe the first request's durable admission
	// before probing the archive again. The archive admits one metadata probe
	// at a time, and each waiting request keeps its caller's deadline.
	unlock, err := cas.LockContext(ctx, filepath.Join(c.store.Root(), "archive-restore-admission"), false)
	if err != nil {
		return answer("unavailable")
	}
	defer unlock()
	jobs, err := c.archiveRestoreJobs()
	if err != nil {
		return answer("unavailable")
	}
	rows, err := questions.book.InlineStorageRemoved(ctx)
	if err != nil {
		return answer("unavailable")
	}
	occurrence, expected, _ := strings.Cut(selection, ".")
	seen := make(map[string]bool)
	result := answer("page")
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, row := range rows {
		if row.Store != c.store.Name() || row.Size <= 0 || seen[row.Digest] || row.Account != subject.Account ||
			!identity.SameSubjectProgram(row.Program, subject.Program) {
			continue
		}
		seen[row.Digest] = true
		if occurrence != "" && occurrence != row.Occurrence {
			continue
		}
		rec, err := jobs.Load(row.Occurrence)
		if err != nil && !errors.Is(err, job.ErrNotFound) {
			return answer("unavailable")
		}
		if rec != nil {
			admission, spec, ok := archiveAdmission(rec)
			if !ok || admission.Actor.Account != subject.Account || !identity.SameSubjectProgram(admission.Actor.Program, subject.Program) ||
				spec.Artifact.Digest != row.Digest || spec.Artifact.Size != row.Size {
				return answer("unavailable")
			}
			if occurrence != "" {
				return answer(archiveSelectionOutcome(rec.State, admission.Proof == expected))
			}
		}
		_, already := c.store.Find(row.Digest)
		canPlace := rec == nil && !already && c.archiveRestorePolicy(ctx, subject, row.Digest) == nil
		if occurrence == "" {
			entry := storageservice.ArchiveRestoreEntry{Digest: row.Digest, Bytes: row.Size, At: row.At.UnixMilli()}
			if rec != nil {
				switch rec.State {
				case job.StateComplete:
					entry.Status = "restored"
				case job.StateFailed, job.StateCancelled:
					entry.Status = "unavailable"
				default:
					entry.Status = "restoring"
				}
			}
			if canPlace {
				if selected, ok := (archive.Service{}).SelectRestore(probe, row.Digest, row.Size); ok {
					entry.Available, entry.Occurrence = true, row.Occurrence+"."+selected.Proof()
				}
			}
			result.Entries = append(result.Entries, entry)
			if len(result.Entries) == 12 {
				break
			}
			continue
		}
		if !canPlace {
			return answer("refused")
		}
		selected, ok := (archive.Service{}).SelectRestore(probe, row.Digest, row.Size)
		if !ok || selected.Proof() != expected {
			return answer("unavailable")
		}
		a := archiveRestoreAdmission{Actor: actor, Store: row.Store, Occurrence: row.Occurrence, Proof: selected.Proof()}
		raw, err := json.Marshal(a)
		if err != nil {
			return answer("unavailable")
		}
		_, err = download.SubmitArchiveRestore(jobs, row.Occurrence, download.Artifact{Digest: row.Digest, Size: row.Size}, raw)
		if errors.Is(err, job.ErrInvalid) {
			existing, loadErr := jobs.Load(row.Occurrence)
			if loadErr == nil {
				retained, kept, ok := archiveAdmission(existing)
				if ok && retained.Actor == actor && kept.Artifact.Digest == row.Digest && kept.Artifact.Size == row.Size {
					return answer(archiveSelectionOutcome(existing.State, retained.Proof == expected))
				}
			}
		}
		if err != nil {
			return answer("unavailable")
		}
		c.wakeArchiveRestore()
		return answer("queued")
	}
	if occurrence != "" {
		return answer("not_found")
	}
	return result
}

func archiveSelectionOutcome(state job.State, matches bool) string {
	switch {
	case !matches:
		return "refused"
	case state == job.StateComplete:
		return "restored"
	case state.Terminal():
		return "unavailable"
	default:
		return "queued"
	}
}

// archiveRestoreSignal is the in-process wake a restore submission sends
// the restore worker. One pending wake is enough: the worker's next pass
// reads every record.
func (c *runtimeContent) archiveRestoreSignal() chan struct{} {
	c.restoreWakeOnce.Do(func() { c.restoreWake = make(chan struct{}, 1) })
	return c.restoreWake
}

// wakeArchiveRestore tells the restore worker a job was submitted.
func (c *runtimeContent) wakeArchiveRestore() {
	select {
	case c.archiveRestoreSignal() <- struct{}{}:
	default:
	}
}

// archiveRestoreWorker runs each claimable restore job and settles each ended
// one. It passes over the store when it starts, when a submission signals it,
// when the store reports a change, and when the earliest lease a record
// holds lapses. A failed settlement is tried again on the next pass.
func (c *runtimeContent) archiveRestoreWorker(ctx context.Context, questions *runtimeAsks, place storageservice.ArchivePlacement, release storageservice.ArchiveRelease) {
	jobs, err := c.archiveRestoreJobs()
	if err != nil {
		slog.Warn("Storage archive restore jobs could not start", "error", err)
		c.reportArchiveRestore(err)
		return
	}
	changes := job.Watch(jobs, download.Kind)
	//unchecked: Close on a job watcher ends its reads and returns nil.
	defer changes.Close()
	wake := c.archiveRestoreSignal()
	settled := make(map[string]bool)
	for ctx.Err() == nil {
		lapse, ok := c.archiveRestorePass(ctx, questions, jobs, settled, place, release)
		if !ok {
			return
		}
		var lapsed <-chan time.Time
		stop := func() bool { return false }
		if !lapse.IsZero() {
			timer := time.NewTimer(time.Until(lapse))
			lapsed, stop = timer.C, timer.Stop
		}
		select {
		case <-wake:
		case <-changes.Changes():
		case <-lapsed:
		case <-ctx.Done():
		}
		stop()
	}
}

// archiveRestorePass is one read of the restore store. It answers the
// earliest time a held lease lapses on unfinished work, zero when none does,
// and false when the worker must stop.
func (c *runtimeContent) archiveRestorePass(ctx context.Context, questions *runtimeAsks, jobs *job.FileStore, settled map[string]bool,
	place storageservice.ArchivePlacement, release storageservice.ArchiveRelease) (time.Time, bool) {
	records, err := jobs.List()
	if err != nil {
		// List answers every record it could read beside the error. A store
		// that cannot be read at all is reported, never taken for no work.
		slog.Warn("Storage archive restore jobs could not be read", "error", err)
		c.reportArchiveRestore(err)
	}
	var lapse time.Time
	for _, rec := range records {
		if ctx.Err() != nil {
			return time.Time{}, false
		}
		a, spec, ok := archiveAdmission(rec)
		if !ok {
			continue
		}
		if rec.State.Terminal() {
			if !settled[rec.ID] {
				err := errors.Join(download.CleanArchiveRestore(jobs, rec), release(a.Actor, rec.ID, spec.Artifact.Digest, spec.Artifact.Size))
				if err != nil {
					slog.Warn("Storage archive restore staging could not be cleaned", "id", rec.ID, "error", err)
				} else {
					settled[rec.ID] = true
				}
			}
			continue
		}
		if !jobs.Claimable(rec) {
			if at := rec.Lease.ExpiresAt.Time; lapse.IsZero() || at.Before(lapse) {
				lapse = at
			}
			continue
		}
		unlock, err := cas.LockContext(ctx, filepath.Join(c.store.Root(), "archive-restore-worker"), false)
		if err != nil {
			return time.Time{}, false
		}
		err = c.runArchiveRestore(ctx, questions, jobs, rec.ID, a, spec.Artifact, place)
		if err != nil && ctx.Err() == nil {
			slog.Warn("Storage archive restore did not complete", "id", rec.ID, "error", err)
			if !errors.Is(err, errArchiveRestoreSettlement) {
				settleArchiveRestoreFailure(jobs, rec.ID)
			}
		}
		unlock()
	}
	return lapse, true
}

func (c *runtimeContent) reportArchiveRestore(err error) {
	if c.report != nil {
		c.report(err)
	}
}

func (c *runtimeContent) runArchiveRestore(ctx context.Context, questions *runtimeAsks, jobs *job.FileStore, id string, a archiveRestoreAdmission, item download.Artifact, place storageservice.ArchivePlacement) error {
	subject := rwire.Subject{Account: a.Actor.Account, Program: a.Actor.Program}
	check := func(ctx context.Context, call storageservice.WriteCall) error {
		if call.Stage == storageservice.WriteAppend || call.Stage == storageservice.WriteCommit {
			return ctx.Err()
		}
		if a.Store != c.store.Name() || !c.currentArchiveRemoval(ctx, questions, subject, a.Occurrence, item) {
			return errContentDenied
		}
		if err := c.archiveRestorePolicy(ctx, subject, item.Digest); err != nil {
			return err
		}
		if call.Stage == storageservice.WritePublish {
			selected, ok := (archive.Service{}).SelectRestore(ctx, item.Digest, item.Size)
			if !ok || selected.Proof() != a.Proof {
				return download.ErrArchiveRestoreUnavailable
			}
		}
		if call.Stage == storageservice.WriteBegin || call.Stage == storageservice.WritePublish {
			if err := c.keepInput(ctx, item.Digest); err != nil {
				return storageservice.ErrPolicyUnavailable
			}
		}
		return nil
	}
	if _, found := c.store.Find(item.Digest); found {
		// A previous native commit can survive a crash while the Download job
		// still says Transferred. Only the exact writer receipt can settle it.
		if !c.archiveRestorePanel(subject) || !c.currentArchiveRemoval(ctx, questions, subject, a.Occurrence, item) {
			return errContentDenied
		}
		if err := place(ctx, a.Actor, id, item.Digest, item.Size, nil, check); err != nil {
			return err
		}
		_, err := download.RunArchiveRestore(ctx, jobs, id, nil, nil)
		if err != nil {
			return errors.Join(errArchiveRestoreSettlement, err)
		}
		return finishArchiveRestore(jobs, id)
	}
	if err := check(ctx, storageservice.WriteCall{}); err != nil {
		return err
	}
	owner := archive.Service{}
	selected, ok := owner.SelectRestore(ctx, item.Digest, item.Size)
	if !ok || selected.Proof() != a.Proof {
		return download.ErrArchiveRestoreUnavailable
	}
	checkSpace := c.checkArchiveRestoreSpace
	if checkSpace == nil {
		checkSpace = checkLocalDownloadSpace
	}
	file, err := download.RunArchiveRestoreWaking(ctx, jobs, id, selected, checkSpace, c.archiveRestoreWake(subject))
	if err != nil {
		return err
	}
	if err := checkSpace(c.store.Root(), item.Size); err != nil {
		return err
	}
	body, err := os.Open(file)
	if err != nil {
		return err
	}
	err = place(ctx, a.Actor, id, item.Digest, item.Size, body, check)
	if closeErr := body.Close(); err != nil {
		return errors.Join(err, closeErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return finishArchiveRestore(jobs, id)
}

func finishArchiveRestore(jobs *job.FileStore, id string) error {
	if err := download.NewRunner(jobs, "archive-restore").TakeDelivery(id); err != nil {
		return errors.Join(errArchiveRestoreSettlement, err)
	}
	finished, err := jobs.Load(id)
	if err != nil || finished.State != job.StateComplete {
		return errors.Join(errArchiveRestoreSettlement, err)
	}
	return nil
}

func (c *runtimeContent) currentArchiveRemoval(ctx context.Context, questions *runtimeAsks, subject rwire.Subject, occurrence string, item download.Artifact) bool {
	rows, err := questions.book.InlineStorageRemoved(ctx)
	if err != nil {
		return false
	}
	for _, row := range rows {
		if row.Store == c.store.Name() && row.Digest == item.Digest {
			return row.Occurrence == occurrence && row.Size == item.Size && row.Account == subject.Account &&
				identity.SameSubjectProgram(row.Program, subject.Program)
		}
	}
	return false
}

func settleArchiveRestoreFailure(jobs *job.FileStore, id string) {
	claim, err := jobs.Claim(id, "archive-restore", time.Minute)
	if err != nil {
		return
	}
	_, err = jobs.Update(id, claim.Lease.Epoch, func(rec *job.Record) error {
		rec.State = job.StateFailed
		return nil
	})
	if err != nil {
		_ = jobs.Release(id, claim.Lease.Epoch)
	}
}

// archiveRestoreWake holds the machine awake for the restoring program
// through this runtime's own resource service; nil leaves the runner's own
// discovery.
func (c *runtimeContent) archiveRestoreWake(subject rwire.Subject) job.Holder {
	if c.wakeLeases == nil {
		return nil
	}
	return archiveRestoreWake{leases: c.wakeLeases, subject: subject}
}

type archiveRestoreWake struct {
	leases  *resclient.LeasesClient
	subject rwire.Subject
}

func (w archiveRestoreWake) Hold(who, why string) (job.Held, error) {
	return (resourcewake.Holder{Client: w.leases, Subject: &w.subject}).Hold(who, why)
}
