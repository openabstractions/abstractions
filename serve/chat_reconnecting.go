package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/readmit"
)

// A chat with no live inbox row is reconnecting while a candidate process
// of its app runs and has not settled. A candidate is a process of this
// account and desktop session running the app's enrolled helper image, or
// the image its enrollment mark names as previous, that started before this
// runtime started or whose inbox row lapsed while it ran. It settles when it
// opens an inbox again, when it exits, or when the helper's re-admission
// bound has passed since it lost its lease; a process from before this
// runtime's start lost it at this runtime's start. While a chat is
// reconnecting nothing is started and nobody is asked; each settling
// publishes the app's presence change, and its waiting messages are
// decided again.
//
// The processes are read once per app and runtime start, at the first
// decision that finds a chat without a live row. A failed read is repeated
// at the message's next pass until the re-admission bound; from then on a
// process that cannot be read is no candidate.

// reconnectCandidate is one process that may still serve an app's chats.
type reconnectCandidate struct {
	process identity.Process
	// since is when the process lost its lease.
	since time.Time
	// program is the app's enrolled program when the candidate was taken.
	program string
	watched bool
	stop    context.CancelFunc
	timer   *time.Timer
}

// reconnectBook holds the candidates per app. The directory lock guards it.
type reconnectBook struct {
	scanned map[string]bool
	// turnedOn is when an app's enrollment was turned on in this runtime;
	// its next scan takes the processes that started before then.
	turnedOn   map[string]time.Time
	candidates map[string]map[movedHelperProcess]*reconnectCandidate
}

// reconnectBound is how long a helper that lost its lease takes at most to
// try its admission again.
const reconnectBound = readmit.MaxDelay

// chatReconnecting reports whether chat of application is reconnecting. An
// error says that the app's running helpers were not all read and none that
// was read may still serve the chat; the caller asks again.
// The directory lock must not be held.
func (d *applicationDirectory) chatReconnecting(ctx context.Context, application, chat string) (bool, error) {
	if d == nil {
		return false, nil
	}
	if !d.lock(ctx) {
		return false, errReconnectLock(ctx)
	}
	scanned := d.reconnect.scanned[application]
	d.unlock()
	var unread error
	if !scanned {
		unread = d.scanReconnectCandidates(ctx, application)
	}
	if !d.lock(ctx) {
		return false, errReconnectLock(ctx)
	}
	defer d.unlock()
	if d.messageContextLiveLocked(application, chat) {
		return false, nil
	}
	d.settleReconnectAtBoundLocked()
	for key, c := range d.reconnect.candidates[application] {
		if !c.watched {
			d.watchReconnectCandidateLocked(application, key, c)
		}
	}
	if len(d.reconnect.candidates[application]) > 0 {
		return true, nil
	}
	return false, unread
}

func errReconnectLock(ctx context.Context) error {
	return fmt.Errorf("messages: the app's chats were not read: %w", cmp.Or(ctx.Err(), context.Canceled))
}

// scanReconnectCandidates reads the running processes of application's
// helper image for this runtime. Its error says that not all were read and
// the next decision reads them again. From the re-admission bound on, and on
// a system that lists no processes, a helper not read counts as gone.
func (d *applicationDirectory) scanReconnectCandidates(ctx context.Context, application string) error {
	found, unread := reconnectHelperProcesses(ctx, d, application)
	if !d.lock(ctx) {
		return errReconnectLock(ctx)
	}
	defer d.unlock()
	if d.reconnect.scanned[application] {
		return nil
	}
	since := d.opened
	if at, ok := d.reconnect.turnedOn[application]; ok {
		since = at
	}
	if unread != nil && (errors.Is(unread, identity.ErrNoBinding) || !d.now().Before(since.Add(reconnectBound))) {
		slog.Info("messages: the running helpers of an app were not all read; a helper not read counts as gone", "app", application, "error", unread)
		unread = nil
	}
	if unread == nil {
		if d.reconnect.scanned == nil {
			d.reconnect.scanned = map[string]bool{}
		}
		d.reconnect.scanned[application] = true
	}
	for _, p := range found {
		if p.StartTime.Before(since) && !d.processHoldsRowLocked(application, p) {
			d.addReconnectCandidateLocked(application, p, since)
		}
	}
	return unread
}

// reconnectHelperProcesses lists the running processes of application's
// enrolled helper image and of its previous image.
var reconnectHelperProcesses = func(ctx context.Context, d *applicationDirectory, application string) ([]identity.Process, error) {
	program, previous, ok, err := d.enrolledHelperImage(ctx, application)
	if err != nil || !ok {
		return nil, err
	}
	return identity.ProcessInstancesOfImage(ctx, program, previous)
}

// watchReconnectEnd watches one candidate's end.
var watchReconnectEnd = identity.WatchProcessInstanceEnd

// enrolledHelperImage is the program application's chats run in and the
// file key of its previous image, when its enrollment mark names one.
func (d *applicationDirectory) enrolledHelperImage(ctx context.Context, application string) (program, previous string, ok bool, err error) {
	if !d.lock(ctx) {
		return "", "", false, errReconnectLock(ctx)
	}
	defer d.unlock()
	err = d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		v, binding, entry := d.agentEntryLocked(legacy, application)
		if !entry || v.Program == "" {
			return nil
		}
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		// An app that is not enrolled has refused its helpers' re-admission.
		m, found := marks[application]
		if !found || !enrolledMark(m) {
			return nil
		}
		program, ok = v.Program, true
		if m.Program == v.Program && m.Agent.Binding == binding {
			previous = m.Agent.MovedKey
		}
		return nil
	})
	if err != nil {
		return "", "", false, fmt.Errorf("messages: the enrollment of %s was not read for its running helpers: %w", application, err)
	}
	return program, previous, ok, nil
}

func (d *applicationDirectory) processHoldsRowLocked(application string, p identity.Process) bool {
	if d.nativeInboxes == nil {
		return false
	}
	now := d.now()
	for _, row := range d.nativeInboxes.rows {
		if row.application == application && sameInboxProcess(row.process, p) && d.nativeInboxLiveLocked(row, now) {
			return true
		}
	}
	return false
}

func (d *applicationDirectory) addReconnectCandidateLocked(application string, p identity.Process, since time.Time) {
	if p.PID <= 0 || p.StartTime.IsZero() {
		return
	}
	if d.reconnect.candidates == nil {
		d.reconnect.candidates = map[string]map[movedHelperProcess]*reconnectCandidate{}
	}
	set := d.reconnect.candidates[application]
	if set == nil {
		set = map[movedHelperProcess]*reconnectCandidate{}
		d.reconnect.candidates[application] = set
	}
	if _, ok := set[movedHelperProcessOf(p)]; !ok {
		set[movedHelperProcessOf(p)] = &reconnectCandidate{process: p, since: since, program: d.unconfirmed[application].Program}
	}
}

// watchReconnectCandidateLocked arms the exit watch and the bound of one
// candidate, which happens only once a message waits for its app. A
// process whose end cannot be watched is no candidate.
func (d *applicationDirectory) watchReconnectCandidateLocked(application string, key movedHelperProcess, c *reconnectCandidate) {
	ctx, stop := context.WithCancel(context.Background())
	ended, err := watchReconnectEnd(ctx, c.process)
	if err != nil {
		stop()
		slog.Info("messages: a helper's end cannot be watched; it counts as gone", "app", application, "pid", c.process.PID, "started", c.process.StartTime, "error", err)
		delete(d.reconnect.candidates[application], key)
		return
	}
	c.watched, c.stop = true, stop
	go func() {
		select {
		case <-ended:
		case <-ctx.Done():
			return
		}
		d.mu.Lock()
		defer d.unlock()
		d.settleReconnectLocked(application, key, "exited")
	}()
	c.timer = time.AfterFunc(max(0, c.since.Add(reconnectBound).Sub(d.now())), func() {
		d.mu.Lock()
		defer d.unlock()
		d.settleReconnectAtBoundLocked()
	})
}

// settleReconnectAtBoundLocked settles every candidate whose bound has
// passed on the directory's clock.
func (d *applicationDirectory) settleReconnectAtBoundLocked() {
	now := d.now()
	for application, set := range d.reconnect.candidates {
		for key, c := range set {
			if !now.Before(c.since.Add(reconnectBound)) {
				d.settleReconnectLocked(application, key, "its re-admission bound passed")
			}
		}
	}
}

// reconnectReadmittedLocked settles process p of application at its inbox
// open.
func (d *applicationDirectory) reconnectReadmittedLocked(application string, p identity.Process) {
	if _, ok := d.reconnect.candidates[application][movedHelperProcessOf(p)]; ok {
		d.settleReconnectLocked(application, movedHelperProcessOf(p), "re-admitted")
	}
}

// launcherRosterLocked settles launcher process p of application when the
// roster it kept is complete: a complete roster is its re-admission.
func (d *applicationDirectory) launcherRosterLocked(application string, p identity.Process, complete bool) {
	if complete {
		d.reconnectReadmittedLocked(application, p)
	}
}

// reconnectLapsedLocked keeps the process of a row whose lease lapsed
// without Withdraw while the process still runs.
func (d *applicationDirectory) reconnectLapsedLocked(row *nativeInbox) {
	if row == nil || row.process.PID <= 0 || d.presenceEnds[row.application+"\x00"+row.context].Kind != applicationPresenceLapsed || !identity.ProcessInstanceRunning(row.process) {
		return
	}
	d.addReconnectCandidateLocked(row.application, row.process, d.now())
}

// reconnectRetiredLocked keeps the process of a row the enrollment pass
// retired while the app stays enrolled: its image was proven when it took
// its lease, and it stays a candidate as that process occurrence whatever
// stands at the app's place meanwhile.
func (d *applicationDirectory) reconnectRetiredLocked(row *nativeInbox) {
	if row == nil || row.process.PID <= 0 || !identity.ProcessInstanceRunning(row.process) {
		return
	}
	d.addReconnectCandidateLocked(row.application, row.process, d.now())
}

// reconnectsFollowMarksLocked ends at once every candidate whose app's mark
// in next is no longer enrolled or names another program: turn off, revoke,
// removal and a change of program end it in the edit that wrote next. An app
// turned on in next has its running helpers read again at the next decision.
func (d *applicationDirectory) reconnectsFollowMarksLocked(previous, next map[string]selfMark) {
	for application, m := range next {
		if before, had := previous[application]; had && enrolledMark(m) && !enrolledMark(before) {
			if d.reconnect.turnedOn == nil {
				d.reconnect.turnedOn = map[string]time.Time{}
			}
			d.reconnect.turnedOn[application] = d.now()
			delete(d.reconnect.scanned, application)
		}
	}
	for application, set := range d.reconnect.candidates {
		m, ok := next[application]
		for key, c := range set {
			if !ok || !enrolledMark(m) || c.program != "" && !samePrograms(m.Program, c.program) {
				d.settleReconnectLocked(application, key, "its app's enrollment ended")
			}
		}
	}
}

func (d *applicationDirectory) settleReconnectLocked(application string, key movedHelperProcess, why string) {
	c, ok := d.reconnect.candidates[application][key]
	if !ok {
		return
	}
	delete(d.reconnect.candidates[application], key)
	if c.stop != nil {
		c.stop()
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	slog.Info("messages: a helper that may serve an app's chats settled", "app", application, "pid", c.process.PID, "why", why, "left", len(d.reconnect.candidates[application]))
	d.recheckMessageReceiverLocked(application)
	d.wakePresenceDeadlineLocked()
}

// settleReconnectAtBound runs the bound check from the progress loop.
func (d *applicationDirectory) settleReconnectAtBound(ctx context.Context) {
	if d == nil || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	d.settleReconnectAtBoundLocked()
}

// nextReconnectBound is the earliest bound of a watched candidate.
func (d *applicationDirectory) nextReconnectBound(ctx context.Context) time.Time {
	if d == nil || !d.lockRead(ctx) {
		return time.Time{}
	}
	defer d.mu.RUnlock()
	var first time.Time
	for _, set := range d.reconnect.candidates {
		for _, c := range set {
			if at := c.since.Add(reconnectBound); c.watched && (first.IsZero() || at.Before(first)) {
				first = at
			}
		}
	}
	return first
}
