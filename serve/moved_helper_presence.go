package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A process keeps the app it was started as. When an integration package
// replaced an app's program file while no runtime ran, a process still
// running from the previous image is identified by that image:
//
//  1. its image file key is the MovedKey of the app's enrollment mark;
//  2. it started before the file now at the app's place was written, read
//     as that file's change time through the held handle;
//  3. the held file at the place is the image the mark continues with;
//  4. the mark is enrolled, names a MovedKey, and its Connect stands;
//  5. it runs in the mark's account.
//
// Such a process is served as the app's registered program for its own
// presence: Announce, Hold, Withdraw, InboxOpen of its chats and reading its
// own enrollment. Every other decision is made for the file it now runs. The
// admission lives in memory, keyed by process; it ends per context when a
// process of the current image opens that context's inbox, and in the edit
// where the mark stops naming a MovedKey.

// movedHelperProcess names one process occurrence.
type movedHelperProcess struct {
	pid     int
	started int64
}

func movedHelperProcessOf(p identity.Process) movedHelperProcess {
	return movedHelperProcess{pid: p.PID, started: p.StartTime.UnixNano()}
}

// movedHelper is the kept admission of one moved helper process.
type movedHelper struct {
	application string
	// key is the image file key the process started from.
	key string
	// moved is the path the process's image now has.
	moved string
	// ended is set once a successor took over its last chat or its app's
	// mark stopped carrying it. An ended helper is never admitted again.
	ended bool
	// admitted is when this runtime first served it.
	admitted time.Time
}

// presenceSubject is subject, or the subject of application's registered
// program when the caller is that app's moved helper.
func (d *applicationDirectory) presenceSubject(ctx context.Context, peer *identity.Peer, subject rights.Subject, application string) rights.Subject {
	if moved, ok := d.movedHelperSubject(ctx, peer, subject, application); ok {
		return moved
	}
	return subject
}

// movedHelperSubject is movedHelperSubjectLock for a caller that waits for the
// directory lock.
func (d *applicationDirectory) movedHelperSubject(ctx context.Context, peer *identity.Peer, subject rights.Subject, application string) (rights.Subject, bool) {
	moved, ok, _ := d.movedHelperSubjectLock(ctx, peer, subject, application, d.lockAgentAdmission)
	return moved, ok
}

// movedHelperSubjectLock proves facts 1 to 5 for the caller and application.
// The directory lock must not be held; lock takes it, and its error leaves the
// question open: the caller is then neither a moved helper nor refused as one.
// A caller that left before the lock was taken still gets its log line.
// A background check passes a lock that never waits, because a waiting writer
// holds up every reader while a message is published. A refusal of a caller
// that may be a moved helper logs its cause once per process and cause.
func (d *applicationDirectory) movedHelperSubjectLock(ctx context.Context, peer *identity.Peer, subject rights.Subject, application string, lock func(context.Context) error) (rights.Subject, bool, error) {
	if d == nil || peer == nil || application == "" || subject.Program == "" || subject.Account != d.owner {
		return subject, false, nil
	}
	// The app's own registered program is no moved helper. The comparison
	// reads the directory's held view when no writer holds it, and never
	// waits; otherwise the full check below answers.
	if d.mu.TryRLock() {
		v, registered := d.descriptors[application]
		d.mu.RUnlock()
		if registered && oasetup.SamePrograms(v.Program, subject.Program) {
			return subject, false, nil
		}
	}
	proc, err := peer.Process.AtLeast(identity.ProofKernel)
	if err != nil || proc.PID <= 0 || proc.Recycled {
		d.movedHelperRefused(identity.Process{}, "the caller's process is not proven", "app", application, "program", subject.Program, "error", err)
		return subject, false, nil
	}
	refuse := func(cause string, attrs ...any) (rights.Subject, bool, error) {
		d.movedHelperRefused(proc, cause, append([]any{"app", application, "program", subject.Program, "started", proc.StartTime}, attrs...)...)
		return subject, false, nil
	}
	unlocked := func(err error) (rights.Subject, bool, error) {
		if !errors.Is(err, errNativeInboxEnrollmentDeferred) {
			refuse("the directory lock was not taken before the caller ended")
		}
		return subject, false, err
	}
	if err := lock(ctx); err != nil {
		return unlocked(err)
	}
	var mark selfMark
	var registered string
	found := false
	err = d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m, ok := marks[application]
		v, binding, entry := d.agentEntryLocked(legacy, application)
		if ok && entry && m.Agent != nil && m.Program == v.Program && m.Agent.Binding == binding {
			mark, registered, found = m, v.Program, true
		}
		return nil
	})
	var kept movedHelper
	keptFound := false
	if h := d.movedHelpers[movedHelperProcessOf(proc)]; h != nil {
		kept, keptFound = *h, true
	}
	d.unlock()
	if err != nil {
		return refuse("the app's enrollment was not read", "error", err)
	}
	if !found || oasetup.SamePrograms(registered, subject.Program) {
		// Another program, or the app's own registered program: no moved
		// helper of a known app.
		return subject, false, nil
	}
	switch {
	case !enrolledMark(mark):
		return refuse("the app is not enrolled")
	case mark.Agent.MovedKey == "":
		return refuse("the app names no previous image")
	case mark.Agent.Account != subject.Account:
		return refuse("the app is enrolled for another account")
	}
	if keptFound && (kept.ended || kept.application != application) {
		return refuse("the moved helper's admission ended")
	}
	imageKey, keyed := peer.ImageFileKey()
	var placedCheck func(*os.File) error
	if keyed {
		if imageKey != mark.Agent.MovedKey && !(keptFound && kept.key == imageKey) {
			return refuse("the helper runs another image than the app's previous one", "image", imageKey, "previous", mark.Agent.MovedKey)
		}
		if err := movedHelperImageMachineOwned(ctx, subject.Program, imageKey); err != nil {
			if !movedHelperRunsRecordedImage(peer, mark.Agent.MovedHash) {
				return refuse("the helper's file is not in a folder only administrators can change, and its running image is not the recorded one", "error", err)
			}
			slog.Info("presence: a moved helper runs the image its app recorded", "app", application, "pid", proc.PID)
		}
	} else {
		code, err := peer.Code.AtLeast(identity.ProofBound)
		keptKey := ""
		if keptFound {
			keptKey = kept.key
		}
		key, check, cause, attrs := movedHelperBySigner(ctx, code, err, subject.Program, mark.Agent, keptKey)
		if cause != "" {
			return refuse(cause, attrs...)
		}
		imageKey, placedCheck = key, check
	}
	if evidence, err := d.agentEvidence(mark); err != nil || !evidence {
		return refuse("the app has no standing Connect", "error", err)
	}
	place, changed, err := d.movedHelperPlace(ctx, registered, placedCheck)
	if err != nil || place.Key != mark.ProgramKey || applicationAgentBytesChecked && place.Hash != mark.Agent.ImageHash {
		return refuse("the file at the app's place is not the image its app continues with", "place", registered, "error", err)
	}
	if err := lock(ctx); err != nil {
		return unlocked(err)
	}
	defer d.unlock()
	// The moment of placement is bound once per app and placed file: the
	// first change time read, or this runtime's own carry if that came
	// earlier. A later change of the file's metadata (a rename, an ACL or
	// attribute write, a clock set back) never moves it later. A change
	// made before the first read, while no runtime ran, is counted.
	placed := d.movedPlacementLocked(application, place.Key, changed)
	if !proc.StartTime.Before(placed) {
		// A process started from the moved file after the update is an
		// ordinary program with no rules of its own.
		d.movedHelperRefused(proc, "the process started after the app's new image was placed", "app", application, "program", subject.Program, "started", proc.StartTime, "placed", placed, "changed", changed)
		return subject, false, nil
	}
	key := movedHelperProcessOf(proc)
	h := d.movedHelpers[key]
	if h == nil {
		if d.movedHelpers == nil {
			d.movedHelpers = map[movedHelperProcess]*movedHelper{}
		}
		h = &movedHelper{application: application, key: imageKey, moved: subject.Program, admitted: d.now()}
		d.movedHelpers[key] = h
		slog.Info("presence: a moved helper keeps its presence until its successor takes over", "app", application, "program", registered, "moved", subject.Program, "pid", proc.PID, "started", proc.StartTime, "placed", placed)
	} else if h.ended {
		d.movedHelperRefused(proc, "the moved helper's admission ended", "app", application, "program", subject.Program)
		return subject, false, nil
	}
	return rights.Subject{Account: subject.Account, Program: registered}, true, nil
}

// movedPlacementLocked is the bound moment application's placed file key
// was placed, given the change time read now. The bound only moves earlier.
// When the records are full a new placement gets the zero time, which admits
// no process.
func (d *applicationDirectory) movedPlacementLocked(application, key string, at time.Time) time.Time {
	id := application + "\x00" + key
	bound, ok := d.movedPlacements[id]
	if ok && !at.Before(bound) {
		return bound
	}
	if !ok && len(d.movedPlacements) >= movedHelperRecords {
		return time.Time{}
	}
	if d.movedPlacements == nil {
		d.movedPlacements = map[string]time.Time{}
	}
	d.movedPlacements[id] = at
	return at
}

// movedHelperRecords bounds the in-memory placement and refusal records.
const movedHelperRecords = 1024

// movedHelperRefused logs a refusal once per process and cause.
func (d *applicationDirectory) movedHelperRefused(proc identity.Process, cause string, attrs ...any) {
	d.presenceRefusalOnce(proc, "presence: a moved helper is refused: "+cause, attrs...)
}

// presenceRefusalOnce writes line once per process: a caller that retries
// a refused call logs its cause one time.
func (d *applicationDirectory) presenceRefusalOnce(proc identity.Process, line string, attrs ...any) {
	d.movedHelperLogMu.Lock()
	defer d.movedHelperLogMu.Unlock()
	id := strconv.Itoa(proc.PID) + "\x00" + strconv.FormatInt(proc.StartTime.UnixNano(), 10) + "\x00" + line
	if d.movedHelperRefusals[id] {
		return
	}
	if d.movedHelperRefusals == nil || len(d.movedHelperRefusals) >= movedHelperRecords {
		d.movedHelperRefusals = map[string]bool{}
	}
	d.movedHelperRefusals[id] = true
	slog.Warn(line, append(attrs, "pid", proc.PID)...)
}

// refusedResources bounds the resources whose refusal one program's action
// logs in a run.
const refusedResources = 16

// refusalLogged writes one Warn line for each program, action and resource a
// permission refuses: a program that repeats a refused call, or tries many
// names, cannot fill the runtime log. A caller of another account is named
// without its program path.
func (d *applicationDirectory) refusalLogged(s rights.Subject, action, resource, cause string) {
	program := s.Program
	if s.Account != d.owner {
		program = ""
	}
	d.movedHelperLogMu.Lock()
	defer d.movedHelperLogMu.Unlock()
	id := program + "\x00" + action
	seen := d.refusedCalls[id]
	if seen[resource] || len(seen) >= refusedResources {
		return
	}
	if d.refusedCalls == nil || seen == nil && len(d.refusedCalls) >= movedHelperRecords {
		d.refusedCalls = map[string]map[string]bool{}
	}
	if seen == nil {
		seen = map[string]bool{}
		d.refusedCalls[id] = seen
	}
	seen[resource] = true
	slog.Warn("applications: refused", "action", action, "resource", resource, "program", program, "cause", cause)
}

// movedHelperLocked is the live kept admission of process, or nil.
func (d *applicationDirectory) movedHelperLocked(process identity.Process) *movedHelper {
	if h := d.movedHelpers[movedHelperProcessOf(process)]; h != nil && !h.ended {
		return h
	}
	return nil
}

// endMovedHelperLocked ends h: its presence leases go in this edit.
func (d *applicationDirectory) endMovedHelperLocked(key movedHelperProcess, h *movedHelper) {
	h.ended = true
	for id, l := range d.instances {
		if l.hasProcess && l.application == h.application && movedHelperProcessOf(l.process) == key {
			d.recordPresenceEndLocked(l, applicationPresenceLapsed)
			d.removeInstanceLocked(id)
		}
	}
	d.expireNativeInboxesLocked()
	d.recheckMessageReceiverLocked(h.application)
}

// movedHelperPresenceEndedLocked logs when the last presence of a live moved
// helper ends before any successor took over from it.
func (d *applicationDirectory) movedHelperPresenceEndedLocked(ended applicationLease, kind string) {
	if !ended.hasProcess {
		return
	}
	key := movedHelperProcessOf(ended.process)
	h := d.movedHelpers[key]
	if h == nil || h.ended || h.application != ended.application {
		return
	}
	held := 0
	for _, l := range d.instances {
		if l.hasProcess && l.application == h.application && movedHelperProcessOf(l.process) == key {
			held++
		}
	}
	if held > 1 {
		return
	}
	slog.Info("presence: the moved helper ended without a successor", "app", h.application, "moved", h.moved, "pid", key.pid, "end", kind, "served", d.now().Sub(h.admitted))
}

// movedHelperTakenOverLocked records that a process of the current image
// opened context, which previous held. The moved helper ends when it holds
// no other chat.
func (d *applicationDirectory) movedHelperTakenOverLocked(previous *nativeInbox) {
	if previous == nil {
		return
	}
	key := movedHelperProcessOf(previous.process)
	h := d.movedHelpers[key]
	if h == nil || h.ended {
		return
	}
	slog.Info("presence: the successor took over from the moved helper", "app", h.application, "context", previous.context, "moved", h.moved, "pid", key.pid, "served", d.now().Sub(h.admitted))
	if d.nativeInboxes != nil {
		for _, row := range d.nativeInboxes.rows {
			if row != previous && row.application == h.application && movedHelperProcessOf(row.process) == key {
				if lease, ok := d.instances[row.instance]; ok && movedHelperProcessOf(lease.process) == key {
					return
				}
			}
		}
	}
	d.endMovedHelperLocked(key, h)
}

// movedHelpersFollowMarksLocked ends every moved helper whose app's mark in
// next no longer carries a moved image: turn off, revoke, removal and a
// change of program end the leases in the edit that wrote next.
func (d *applicationDirectory) movedHelpersFollowMarksLocked(next map[string]selfMark) {
	for key, h := range d.movedHelpers {
		if h.ended {
			continue
		}
		if m, ok := next[h.application]; !ok || !enrolledMark(m) || m.Agent.MovedKey == "" {
			slog.Info("presence: a moved helper's app no longer carries it; its presence ends", "app", h.application, "moved", h.moved, "pid", key.pid)
			d.endMovedHelperLocked(key, h)
		}
	}
}

// movedHelperPlace reads the file at program through one held handle: its
// key, its SHA-256 where the platform checks bytes, and its change time.
// movedHelperImageMachineOwned proves that the moved helper's own file is the
// image it runs, has one name, and lies where only machine owners can change
// it or the folders above it.
func movedHelperImageMachineOwned(ctx context.Context, program, imageKey string) (err error) {
	h, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	if h.FileID().IsDir() || h.FileID().Links() != 1 {
		return errors.New("moved helper: a single-named file required")
	}
	if h.FileID().Key() != imageKey {
		return errors.New("moved helper: the file is not the running image")
	}
	return oasetup.HeldImageMachineOwned(h.File(), h.FileID().Path())
}

// movedPlaceProof names one state of a placed file: a write to the file
// moves its change time on, so the same key, change time and size carry the
// same bytes.
type movedPlaceProof struct {
	key     string
	changed int64
	bytes   int64
}

// movedPlaceHash is the kept hash of the placed file in state p.
func (d *applicationDirectory) movedPlaceHash(p movedPlaceProof) (string, bool) {
	d.movedPlaceHashMu.Lock()
	defer d.movedPlaceHashMu.Unlock()
	hash, ok := d.movedPlaceHashes[p]
	return hash, ok
}

// keepMovedPlaceHash keeps hash for state p, one state per file key.
func (d *applicationDirectory) keepMovedPlaceHash(p movedPlaceProof, hash string) {
	d.movedPlaceHashMu.Lock()
	defer d.movedPlaceHashMu.Unlock()
	if d.movedPlaceHashes == nil {
		d.movedPlaceHashes = map[movedPlaceProof]string{}
	}
	for old := range d.movedPlaceHashes {
		if old.key == p.key {
			delete(d.movedPlaceHashes, old)
		}
	}
	if len(d.movedPlaceHashes) >= movedHelperRecords {
		return
	}
	d.movedPlaceHashes[p] = hash
}

// check, when set, is run on the held placed file.
func (d *applicationDirectory) movedHelperPlace(ctx context.Context, program string, check func(*os.File) error) (pin agentUpdateImage, changed time.Time, err error) {
	h, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return pin, changed, err
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	info, err := h.File().Stat()
	if err != nil {
		return pin, changed, err
	}
	if h.FileID().IsDir() || h.FileID().Links() != 1 || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 256<<20 {
		return pin, changed, errors.New("moved helper: bounded regular image required")
	}
	if changed, err = fileChangeTime(h.File()); err != nil {
		return pin, changed, err
	}
	if check != nil {
		if err = check(h.File()); err != nil {
			return pin, changed, err
		}
	}
	pin = agentUpdateImage{Program: h.FileID().Path(), Key: h.FileID().Key(), Bytes: info.Size()}
	proof := movedPlaceProof{key: pin.Key, changed: changed.UnixNano(), bytes: pin.Bytes}
	if hash, ok := d.movedPlaceHash(proof); applicationAgentBytesChecked && ok {
		pin.Hash = hash
	} else if applicationAgentBytesChecked {
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(h.File(), info.Size()+1))
		if err != nil {
			return pin, changed, err
		}
		if n != info.Size() {
			return pin, changed, errors.New("moved helper: image changed")
		}
		pin.Hash = hex.EncodeToString(hash.Sum(nil))
		if after, err := fileChangeTime(h.File()); err == nil && after.Equal(changed) {
			d.keepMovedPlaceHash(proof, pin.Hash)
		}
	}
	named, err := fileid.Resolve(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return pin, changed, err
	}
	if named.Key() != pin.Key {
		return pin, changed, errors.New("moved helper: image replaced")
	}
	return pin, changed, ctx.Err()
}

// movedHelperRunsRecordedImage reports whether the process peer runs the
// image whose hash the enrollment recorded for its previous file. The
// digest is read from the running process's own image while its pid stays
// pinned, so a replaced file with no name left is proven by its content.
// Only Linux reads that digest; elsewhere it reports false.
func movedHelperRunsRecordedImage(peer *identity.Peer, recorded string) bool {
	if runtime.GOOS != "linux" || recorded == "" {
		return false
	}
	digest, _, ok := peer.ImageDigest()
	return ok && digest == recorded
}

// movedHelperPresenceKey marks a context whose call is one of a moved
// helper's own presence calls: InboxOpen and the message calls on an inbox it
// holds. Only such calls let the shared agent admission serve a moved helper
// as its app's registered program.
type movedHelperPresenceKey struct{}

func movedHelperPresence(ctx context.Context) context.Context {
	return context.WithValue(ctx, movedHelperPresenceKey{}, true)
}

// captureChatHolder judges the process that holds a chat of application. A
// moved helper holding that chat counts as its app. Callers compare the result
// with the chat row's own process and admission.
func (d *applicationDirectory) captureChatHolder(ctx context.Context, peer *identity.Peer, application string) (applicationAgentAdmission, bool, error) {
	return d.captureApplicationAgent(movedHelperPresence(ctx), peer, application)
}

func movedHelperPresenceCall(ctx context.Context) bool {
	marked, _ := ctx.Value(movedHelperPresenceKey{}).(bool)
	return marked
}
