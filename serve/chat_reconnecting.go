package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/readmit"
)

// A chat with no live inbox row is reconnecting while a candidate process
// of its app that holds it runs and has not settled. A candidate is a
// process of this account and desktop session running the app's enrolled
// helper image, or the image its enrollment mark names as previous, that
// started before this runtime started or whose inbox row ended while it ran.
//
// A process whose chat inbox ended while it ran holds exactly that chat: the
// chat is moving, to the same process or to the next release's, and stays
// held until an inbox for that chat opens again, the process exits, or the
// app's enrollment ends. No clock ends that hold: a slow machine or a host
// that calls late keeps the chat waiting, and nobody is asked meanwhile.
//
// A process found running at this runtime's start holds every chat of its
// app until it opens an inbox again, it exits, or the helper's re-admission
// bound has passed since this runtime's start.
//
// While a chat is reconnecting nothing is started and nobody is asked; each
// settling publishes the app's presence change, and its waiting messages
// are decided again.
//
// The processes are read once per app and runtime start, at the first
// decision that finds a chat without a live row. A failed read is repeated
// at the message's next pass until the message ends; then a process that
// cannot be read is no candidate.

// reconnectCandidate is one process that may still serve an app's chats.
type reconnectCandidate struct {
	process identity.Process
	// since is when the process lost its lease.
	since time.Time
	// program is the app's enrolled program when the candidate was taken.
	program string
	// following is set while the process's app has a new file at its place
	// that the enrollment has neither followed nor declined. A decline ends
	// the candidate.
	following bool
	// asked is set while the app's new file waits for the person's answer:
	// Rights did not accept it as the same app. No bound runs meanwhile;
	// the person's Allow follows the file and starts the bound, and a
	// decline ends the wait.
	asked bool
	// chats are the chat contexts whose inbox ended while this process ran.
	// Each stays held until an inbox for it opens again.
	chats map[string]bool
	// handed are the chats this process held until another process of its
	// app opened them, with that opener, while the opener has not settled.
	// The opener settles when it reads the chat it opened: its first Wait on
	// that chat's inbox. From then on, or at the opener's withdraw, this
	// process is released from the chat for good. An opener that ends
	// before it settles leaves the chat with this process while it runs.
	handed map[string]identity.Process
	// cause is why the process holds its chats: lapsed, moving, retired, refused,
	// unreadable, or running for a process found at this runtime's start.
	cause string
	// anyChat is set for a process whose chats are not known, one found
	// running at this runtime's start. It holds every chat of its app until
	// it opens an inbox again or its bound passes.
	anyChat bool
	watched bool
	// endUnknown is set when the process's end could not be watched: each
	// decision past its bound reads whether it still runs. While a message
	// waits for a chat it holds (wanted), it is also read at look, one
	// re-admission bound after that message's decision; an idle runtime
	// reads nothing.
	endUnknown bool
	wanted     bool
	look       time.Time
	stop       context.CancelFunc
	timer      *time.Timer
}

// reconnectBook holds the candidates per app. The directory lock guards it.
type reconnectBook struct {
	scanned map[string]bool
	// startScanned marks the apps whose own program's processes were read
	// for a start in this runtime.
	startScanned map[string]bool
	// turnedOn is when an app's enrollment was turned on in this runtime;
	// its next scan takes the processes that started before then.
	turnedOn   map[string]time.Time
	candidates map[string]map[movedHelperProcess]*reconnectCandidate
	// startCandidates are the processes a start of an app waits for. Chats
	// and messages never read them.
	startCandidates map[string]map[movedHelperProcess]*reconnectCandidate
}

// reconnectBound is how long a helper that lost its lease takes at most to
// try its admission again: its longest backoff, and half of it again for the
// attempt itself on a loaded machine.
const reconnectBound = readmit.MaxDelay + readmit.MaxDelay/2

// chatReconnecting reports whether chat of application is reconnecting. An
// error says that the app's running helpers were not all read and none that
// was read may still serve the chat; the caller asks again.
// until is the latest end of the caller's wait, zero for none. The directory
// lock must not be held.
func (d *applicationDirectory) chatReconnecting(ctx context.Context, application, chat string, until time.Time) (bool, error) {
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
		unread = d.scanReconnectCandidates(ctx, application, until)
	}
	if !d.lock(ctx) {
		return false, errReconnectLock(ctx)
	}
	defer d.unlock()
	if d.messageContextLiveLocked(application, chat) {
		return false, nil
	}
	// A chat row whose lease is ending while its process runs, as a helper
	// that hands its chat over holds it, still holds the chat: its expiry
	// makes the process the chat's candidate.
	if d.nativeInboxes != nil {
		if row := d.nativeInboxes.rows[application+"\x00"+chat]; row != nil && row.process.PID > 0 && identity.ProcessInstanceRunning(row.process) {
			return true, nil
		}
	}
	d.settleReconnectAtBoundLocked()
	for key, c := range d.reconnect.candidates[application] {
		if !c.watched {
			d.watchReconnectCandidateLocked(application, key, c)
		}
	}
	for _, c := range d.reconnect.candidates[application] {
		if c.holds(chat) {
			if c.endUnknown && !c.wanted {
				c.wanted, c.look = true, d.now().Add(reconnectBound)
			}
			return true, nil
		}
	}
	return false, unread
}

// holds reports whether c may still serve chat: a chat it holds, or a chat
// it handed to a process that ended before it settled.
func (c *reconnectCandidate) holds(chat string) bool {
	if c.anyChat || c.chats[chat] {
		return true
	}
	opener, handed := c.handed[chat]
	return handed && !identity.ProcessInstanceRunning(opener)
}

// startReconnecting reports whether a start of application waits under the
// same rule as a chat: a process of the app's program that started before
// this runtime started runs and has not settled. The processes are read once
// per app and runtime start. A read that fails is logged and counts as no
// process, and the start goes on. The directory lock must not be held.
func (d *applicationDirectory) startReconnecting(ctx context.Context, application, program string) (bool, error) {
	if !d.lock(ctx) {
		return false, errReconnectLock(ctx)
	}
	scanned := d.reconnect.startScanned[application]
	d.unlock()
	if !scanned {
		found, unread := reconnectStartProcesses(ctx, program)
		if unread != nil {
			slog.Info("applications: the running processes of an app were not all read before its start; a process not read counts as gone", "app", application, "error", unread)
		}
		if !d.lock(ctx) {
			return false, errReconnectLock(ctx)
		}
		if !d.reconnect.startScanned[application] {
			if d.reconnect.startScanned == nil {
				d.reconnect.startScanned = map[string]bool{}
			}
			d.reconnect.startScanned[application] = true
			for _, p := range found {
				if p.StartTime.Before(d.opened) {
					d.addCandidateLocked(&d.reconnect.startCandidates, application, p, d.opened)
				}
			}
		}
		d.unlock()
	}
	if !d.lock(ctx) {
		return false, errReconnectLock(ctx)
	}
	defer d.unlock()
	d.settleStartsAtBoundLocked()
	for key, c := range d.reconnect.startCandidates[application] {
		if !c.watched {
			d.watchCandidateLocked(d.reconnect.startCandidates, application, key, c, d.settleStartLocked, d.settleStartsAtBoundLocked)
		}
	}
	return len(d.reconnect.startCandidates[application]) > 0, nil
}

// copyFromBeforeWait is the longest a start waits for a copy of the app
// from before this runtime's start. A copy with a current plugin announces
// itself at once on the runtime's generation signal. A copy that has not
// announced itself by then runs without the plugin, and the start opens a
// new copy as 0.9.0 did.
const copyFromBeforeWait = 3 * time.Second

// awaitCopyFromBefore waits while startReconnecting finds a copy of
// application's program from before this runtime's start that has not
// settled. answered runs without the directory lock after each change and
// reports whether what runs now answers the start; awaitCopyFromBefore
// returns its last answer. The wait takes at most copyFromBeforeWait, or half
// the time ctx has left when that is shorter, so the start keeps time for a
// copy that never announces itself. A read that fails ends the wait.
func (d *applicationDirectory) awaitCopyFromBefore(ctx context.Context, application, program string, answered func(context.Context) bool) bool {
	limit := copyFromBeforeWait
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)/2)
	}
	wait, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		waiting, err := d.startReconnecting(wait, application, program)
		if answered(ctx) {
			return true
		}
		if err != nil || !waiting || !d.lock(wait) {
			return false
		}
		changed := d.changed
		d.unlock()
		select {
		case <-changed:
		case <-wait.Done():
			slog.Info("applications: a copy from before the restart did not announce itself in time; the app starts", "app", application)
			return answered(ctx)
		}
	}
}

// reconnectStartProcesses lists the running processes of an app's program.
var reconnectStartProcesses = func(ctx context.Context, program string) ([]identity.Process, error) {
	return identity.ProcessInstancesOfImage(ctx, program, "")
}

func errReconnectLock(ctx context.Context) error {
	return fmt.Errorf("messages: the app's chats were not read: %w", cmp.Or(ctx.Err(), context.Canceled))
}

// scanReconnectCandidates reads the running processes of application's
// helper image for this runtime. Its error says that not all were read and
// the next decision reads them again. From until on, or from the
// re-admission bound for a caller without an end of its own, and on a system
// that lists no processes, a helper not read counts as gone.
func (d *applicationDirectory) scanReconnectCandidates(ctx context.Context, application string, until time.Time) error {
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
	if until.IsZero() {
		until = since.Add(reconnectBound)
	}
	if unread != nil && (errors.Is(unread, identity.ErrNoBinding) || !d.now().Before(until)) {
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
			d.addReconnectCandidateLocked(application, p, since, "", "running")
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

// watchReconnectEnd watches one candidate's end, and reports a watch that
// fails after it started.
var watchReconnectEnd = identity.WatchProcessInstanceOutcome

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

// addReconnectCandidateLocked adds process p of application as a candidate
// that holds chat, or every chat of the app for chat "", for cause. A
// candidate p already is keeps its wait and holds chat too. Each chat newly
// held writes one log line.
func (d *applicationDirectory) addReconnectCandidateLocked(application string, p identity.Process, since time.Time, chat, cause string) {
	d.addCandidateLocked(&d.reconnect.candidates, application, p, since)
	c := d.reconnect.candidates[application][movedHelperProcessOf(p)]
	if c == nil {
		return
	}
	c.cause = cause
	if chat == "" {
		c.anyChat = true
		return
	}
	if c.chats[chat] {
		return
	}
	if c.chats == nil {
		c.chats = map[string]bool{}
	}
	c.chats[chat] = true
	slog.Info("messages: a chat is held for its running helper; its waiting messages wait and nothing is started", "app", application, "chat", chat, "pid", p.PID, "cause", cause)
}

// addCandidateLocked adds process p of application to book.
func (d *applicationDirectory) addCandidateLocked(book *map[string]map[movedHelperProcess]*reconnectCandidate, application string, p identity.Process, since time.Time) {
	if p.PID <= 0 || p.StartTime.IsZero() {
		return
	}
	if *book == nil {
		*book = map[string]map[movedHelperProcess]*reconnectCandidate{}
	}
	set := (*book)[application]
	if set == nil {
		set = map[movedHelperProcess]*reconnectCandidate{}
		(*book)[application] = set
	}
	if _, ok := set[movedHelperProcessOf(p)]; !ok {
		c := &reconnectCandidate{process: p, since: since, program: d.unconfirmed[application].Program}
		if book == &d.reconnect.candidates {
			// A helper that loses its chat while the app's new file waits
			// for the person waits for that answer too.
			_, c.asked = d.followAsked[application]
		}
		set[movedHelperProcessOf(p)] = c
	}
}

// watchReconnectCandidateLocked arms the exit watch and the bound of one
// candidate, which happens only once a message waits for its app.
func (d *applicationDirectory) watchReconnectCandidateLocked(application string, key movedHelperProcess, c *reconnectCandidate) {
	d.watchCandidateLocked(d.reconnect.candidates, application, key, c, d.settleReconnectLocked, d.settleReconnectAtBoundLocked)
}

// candidateWatch is the context of one candidate's watch; the candidate's
// stop ends it.
func candidateWatch() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

// watchCandidateLocked arms c's exit watch, which runs settle, and its bound,
// which runs atBound. A process known to have ended, or on a system that
// watches no process, leaves book. A process whose end is not known yet
// is read again at each bound.
func (d *applicationDirectory) watchCandidateLocked(book map[string]map[movedHelperProcess]*reconnectCandidate, application string, key movedHelperProcess, c *reconnectCandidate, settle func(application string, key movedHelperProcess, why string), atBound func()) {
	ctx, stop := candidateWatch()
	ended, failed, err := watchReconnectEnd(ctx, c.process)
	if err != nil && errors.Is(err, identity.ErrPeerGone) {
		stop()
		slog.Info("applications: a process has ended; it counts as gone", "app", application, "pid", c.process.PID, "started", c.process.StartTime, "error", err)
		delete(book[application], key)
		return
	}
	c.watched, c.stop = true, stop
	if err != nil {
		// A system that cannot watch the process, or a watch that failed,
		// decides nothing: the process keeps its chats, and each later
		// decision looks whether it still runs.
		slog.Info("applications: a process's end cannot be watched; each later decision looks whether it runs", "app", application, "pid", c.process.PID, "started", c.process.StartTime, "error", err)
		ended, c.endUnknown = nil, true
	}
	go func() {
		select {
		case <-ended:
		case cause := <-failed:
			// The watch can no longer tell the end: the process is read
			// as one whose end could not be watched.
			d.mu.Lock()
			defer d.unlock()
			if current := book[application][key]; current == c {
				slog.Info("applications: a process's end can no longer be watched; it is read while a message waits for its chat", "app", application, "pid", c.process.PID, "started", c.process.StartTime, "error", cause)
				c.endUnknown = true
				d.wakePresenceDeadlineLocked()
			}
			return
		case <-ctx.Done():
			return
		}
		d.mu.Lock()
		defer d.unlock()
		settle(application, key, "exited")
	}()
	c.timer = time.AfterFunc(max(0, c.since.Add(reconnectBound).Sub(d.now())), func() {
		d.mu.Lock()
		defer d.unlock()
		atBound()
	})
}

// settleStartsAtBoundLocked settles every start candidate whose bound has
// passed on the directory's clock.
func (d *applicationDirectory) settleStartsAtBoundLocked() {
	now := d.now()
	for application, set := range d.reconnect.startCandidates {
		for key, c := range set {
			if !now.Before(c.since.Add(reconnectBound)) {
				d.settleStartLocked(application, key, "its re-admission bound passed")
			}
		}
	}
}

// settleStartLocked ends one start candidate and wakes the directory once
// for the start that waits for it.
func (d *applicationDirectory) settleStartLocked(application string, key movedHelperProcess, why string) {
	c, ok := d.reconnect.startCandidates[application][key]
	if !ok {
		return
	}
	delete(d.reconnect.startCandidates[application], key)
	if c.stop != nil {
		c.stop()
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	slog.Info("applications: a copy of an app from before the restart settled", "app", application, "pid", c.process.PID, "why", why, "left", len(d.reconnect.startCandidates[application]))
	d.notifyDirectoryLocked()
}

// settleReconnectAtBoundLocked settles every candidate that waits for
// every chat of its app and whose bound has passed on the directory's
// clock, and every candidate past its bound whose end could not be watched
// and that runs no more.
func (d *applicationDirectory) settleReconnectAtBoundLocked() {
	now := d.now()
	for application, set := range d.reconnect.candidates {
		for key, c := range set {
			if c.endUnknown && c.wanted && !now.Before(c.look) {
				if !identity.ProcessInstanceRunning(c.process) {
					d.settleReconnectLocked(application, key, "exited")
					continue
				}
				// The decision of each waiting message reads the chat
				// again and asks for the next look.
				c.wanted, c.look = false, time.Time{}
				d.recheckMessageReceiverLocked(application)
			}
			if now.Before(c.boundAt()) {
				continue
			}
			if c.endUnknown && !identity.ProcessInstanceRunning(c.process) {
				d.settleReconnectLocked(application, key, "exited")
				continue
			}
			if c.asked || !c.anyChat {
				continue
			}
			if len(c.chats) > 0 {
				// The chats it held stay held; only its wait for every
				// other chat of the app ends.
				c.anyChat = false
				continue
			}
			d.settleReconnectLocked(application, key, "its re-admission bound passed")
		}
	}
}

// reconnectOpenedLocked records that process p of application opened the
// inbox of contextName: no candidate holds that chat any more, and p no
// longer holds the app's other chats it was not known to hold. A candidate
// left holding nothing settles.
func (d *applicationDirectory) reconnectOpenedLocked(application, contextName string, p identity.Process) {
	for key, c := range d.reconnect.candidates[application] {
		own := key == movedHelperProcessOf(p)
		if c.chats[contextName] {
			why := "another helper of the app opened the chat"
			if own {
				why = "its helper opened the chat again"
			}
			slog.Info("messages: a held chat is released", "app", application, "chat", contextName, "pid", c.process.PID, "cause", c.cause, "why", why, "opener", p.PID)
			delete(c.chats, contextName)
			if !own {
				// The opener may be a successor that ends before it keeps
				// the chat, as a handover the host's helper tries again:
				// while this process runs it takes the chat back then.
				if c.handed == nil {
					c.handed = map[string]identity.Process{}
				}
				c.handed[contextName] = p
			}
		} else if _, handed := c.handed[contextName]; handed && !own {
			c.handed[contextName] = p
		}
		if own {
			c.anyChat = false
			delete(c.handed, contextName)
		}
		if !c.anyChat && len(c.chats) == 0 && len(c.handed) == 0 {
			d.settleReconnectLocked(application, key, "re-admitted")
		}
	}
}

// reconnectHandedEndLocked releases every candidate of application from the
// chats it handed to process p: p settled with chat (chat != ""), or p
// withdrew (chat == "", every chat it opened). A candidate left holding
// nothing settles.
func (d *applicationDirectory) reconnectHandedEndLocked(application, chat string, p identity.Process, why string) {
	for key, c := range d.reconnect.candidates[application] {
		for handedChat, opener := range c.handed {
			if chat != "" && handedChat != chat || movedHelperProcessOf(opener) != movedHelperProcessOf(p) {
				continue
			}
			delete(c.handed, handedChat)
			slog.Info("messages: a handed chat is released", "app", application, "chat", handedChat, "pid", c.process.PID, "cause", c.cause, "why", why, "opener", p.PID)
		}
		if !c.anyChat && len(c.chats) == 0 && len(c.handed) == 0 {
			d.settleReconnectLocked(application, key, why)
		}
	}
}

// reconnectServed records that the process owning instance read the chat
// contextName through its inbox: a chat handed to it is its own from now on.
func (d *applicationDirectory) reconnectServed(ctx context.Context, instance, contextName string) {
	if d == nil || !d.lockRead(ctx) {
		return
	}
	l, ok := d.instances[instance]
	handed := false
	if ok {
		for _, c := range d.reconnect.candidates[l.application] {
			if _, found := c.handed[contextName]; found {
				handed = true
				break
			}
		}
	}
	d.mu.RUnlock()
	if !handed || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	if l, ok = d.instances[instance]; !ok || d.nativeInboxes == nil {
		return
	}
	if row := d.nativeInboxes.rows[l.application+"\x00"+contextName]; row != nil && row.instance == instance && row.process.PID > 0 {
		d.reconnectHandedEndLocked(l.application, contextName, row.process, "the chat's new helper read it")
	}
}

// launcherRosterLocked settles launcher process p of application when the
// roster it kept is complete: the roster names every chat the launcher
// still serves.
func (d *applicationDirectory) launcherRosterLocked(application string, p identity.Process, complete bool) {
	if complete {
		d.settleReconnectLocked(application, movedHelperProcessOf(p), "re-admitted")
	}
}

// reconnectLapsedLocked keeps the process of a chat row whose lease ended
// while the process still runs, as the holder of that chat: a lease that
// lapsed without Withdraw, or one the process withdrew while it runs a file
// that no longer stands at its app's place. Such a process hands its
// connection to the helper started from the file at the place and withdraws
// as it does: the chat is moving to that helper, which takes it by opening
// it.
func (d *applicationDirectory) reconnectLapsedLocked(row *nativeInbox) {
	if row == nil || row.process.PID <= 0 || !messageCanonicalChatContext(row.context) || !identity.ProcessInstanceRunning(row.process) {
		return
	}
	cause := "lapsed"
	switch d.presenceEnds[row.application+"\x00"+row.context].Kind {
	case applicationPresenceLapsed:
	case applicationPresenceWithdrawn:
		if !d.runsReplacedFileLocked(row) {
			return
		}
		cause = "moving"
	default:
		return
	}
	d.addReconnectCandidateLocked(row.application, row.process, d.now(), row.context, cause)
}

// runsReplacedFileLocked reports whether row's process runs an image file
// other than the one at its app's place: a kept moved helper, or a process
// whose captured image file is not the file its app's mark enrolls. An app
// that is neither enrolled nor in a Connect has no file at its place.
func (d *applicationDirectory) runsReplacedFileLocked(row *nativeInbox) bool {
	if !d.agentAppHeldLocked(row.application) {
		return false
	}
	if d.movedHelperLocked(row.process) != nil {
		return true
	}
	m, ok := d.unconfirmed[row.application]
	if !ok || m.ProgramKey == "" || row.pin == nil {
		return false
	}
	key, ok := row.pin.Captured().ImageFileKey()
	return ok && key != "" && key != m.ProgramKey
}

// reconnectRetiredLocked keeps the process of a chat row the enrollment pass
// retired while the app stays enrolled, as the holder of that chat: its
// image was proven when it took its lease, and it stays a candidate as that
// process occurrence whatever stands at the app's place meanwhile. cause is
// retired, refused or unreadable. A refused process holds its chat with no
// bound too: the app's next admitted helper takes the chat over by opening
// it, and the process's exit or the end of the app's enrollment ends it.
//
// A refused process never reads again, and the hold still leaves no message
// waiting for nothing. The process is refused for one of two reasons. It
// runs an earlier file than the one at the app's place: its own helper
// relay watches the published file, the enrollment mark and the runtime,
// and starts the file at the app's place for the chat at each change; that
// start's arrival takes the chat however late. Or the file at the app's
// place is refused itself: no helper of the app can be admitted, a start for
// the chat would be refused the same way, and the person's answer about the
// app, which changes the enrollment, decides the chat.
func (d *applicationDirectory) reconnectRetiredLocked(row *nativeInbox, following bool, cause string) {
	if row == nil || row.process.PID <= 0 || !messageCanonicalChatContext(row.context) || !identity.ProcessInstanceRunning(row.process) {
		return
	}
	d.addReconnectCandidateLocked(row.application, row.process, d.now(), row.context, cause)
	if following {
		d.reconnectFollowingLocked(row.application, row.process)
	}
}

// reconnectFollowingLocked marks application's candidate p as waiting for
// the enrollment to follow a new file at the app's place, or for the
// person's answer about that file while one is asked.
func (d *applicationDirectory) reconnectFollowingLocked(application string, p identity.Process) {
	c := d.reconnect.candidates[application][movedHelperProcessOf(p)]
	if c == nil || c.following {
		return
	}
	c.following, c.since = true, d.now()
	if _, asked := d.followAsked[application]; asked {
		c.asked = true
	}
}

// armCandidateBoundLocked sets c's bound timer to its bound from since.
func (d *applicationDirectory) armCandidateBoundLocked(c *reconnectCandidate) {
	if c.timer == nil {
		return
	}
	c.timer.Reset(max(0, c.boundAt().Sub(d.now())))
}

// boundAt is when c's wait for every chat of its app ends.
func (c *reconnectCandidate) boundAt() time.Time {
	return c.since.Add(reconnectBound)
}

// reconnectsFollowedLocked starts the bound of application's following
// candidates: its enrollment followed the new file, and its helpers come back
// within the bound from now.
func (d *applicationDirectory) reconnectsFollowedLocked(application string) {
	for _, c := range d.reconnect.candidates[application] {
		if !c.following && !c.asked {
			continue
		}
		c.following, c.asked, c.since = false, false, d.now()
		d.armCandidateBoundLocked(c)
	}
}

// reconnectsAskedProgram holds the candidates of the enrolled app whose
// program is program while the person is asked about its new image. An app
// already held for that image is left as it is, and so is a directory that
// cannot be locked within ctx.
func (d *applicationDirectory) reconnectsAskedProgram(ctx context.Context, program, image string) {
	if d == nil || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	for name, m := range d.unconfirmed {
		if held, ok := d.followAsked[name]; enrolledMark(m) && oasetup.SamePrograms(m.Program, program) && (!ok || !sameImageDigest(held, image)) {
			d.reconnectsAskedLocked(name, image)
		}
	}
}

// reconnectsAnsweredProgram ends the hold of the app whose program is
// program when its question about image ended without the person's Allow:
// Not now, a closed window, an expired or withdrawn question. A hold for
// another image stays. Each held candidate gets the re-admission bound from
// now, after which it counts as gone.
func (d *applicationDirectory) reconnectsAnsweredProgram(ctx context.Context, program, image string) {
	if d == nil || !d.lock(ctx) {
		return
	}
	defer d.unlock()
	for name, m := range d.unconfirmed {
		held, ok := d.followAsked[name]
		if !ok || !oasetup.SamePrograms(m.Program, program) || changedProgramDigest(held) && !sameImageDigest(held, image) {
			continue
		}
		delete(d.followAsked, name)
		for _, c := range d.reconnect.candidates[name] {
			if c.asked {
				c.asked, c.since = false, d.now()
				d.armCandidateBoundLocked(c)
			}
		}
		go slog.Info("messages: the question about an app's new file ended without an Allow; its running helpers keep their chats for one re-admission bound", "app", name)
		d.wakePresenceDeadlineLocked()
	}
}

// reconnectsAskedLocked holds application's candidates until the person
// answers about the new file at the app's place, named by key: Rights did not
// accept it as the same app, and the person is asked. Their chats stay with
// the running helpers meanwhile; nothing is started and nobody else is
// asked. The Allow's follow starts their bound (reconnectsFollowedLocked).
func (d *applicationDirectory) reconnectsAskedLocked(application, key string) {
	if d.followAsked == nil {
		d.followAsked = map[string]string{}
	}
	d.followAsked[application] = key
	for _, c := range d.reconnect.candidates[application] {
		c.asked = true
	}
	go slog.Info("messages: the person is asked about an app's new file; its running helpers keep their chats until the answer", "app", application, "file", key, "helpers", len(d.reconnect.candidates[application]))
	d.recheckMessageReceiverLocked(application)
}

// reconnectsEndedLocked ends every candidate of application for the reason
// why.
func (d *applicationDirectory) reconnectsEndedLocked(application, why string) {
	for key := range d.reconnect.candidates[application] {
		d.settleReconnectLocked(application, key, why)
	}
}

// reconnectsDeclinedLocked ends application's following and asked
// candidates: its enrollment declined the new file, and their chats end.
func (d *applicationDirectory) reconnectsDeclinedLocked(application, why string) {
	for key, c := range d.reconnect.candidates[application] {
		if c.following || c.asked {
			d.settleReconnectLocked(application, key, why)
		}
	}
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
			// The person's Connect of the new file ends the wait for the
			// answer: the running helpers hand their chats to the new
			// file's process.
			if _, held := d.followAsked[application]; held {
				delete(d.followAsked, application)
				for _, c := range d.reconnect.candidates[application] {
					if c.asked {
						c.asked, c.since = false, d.now()
						d.armCandidateBoundLocked(c)
					}
				}
			}
		}
	}
	for application, set := range d.reconnect.candidates {
		m, ok := next[application]
		for key, c := range set {
			if connectingMark(m, ok) {
				// A Connect of the app is under way: its chats move with it.
				continue
			}
			if !ok || !enrolledMark(m) || c.program != "" && !oasetup.SamePrograms(m.Program, c.program) {
				d.settleReconnectLocked(application, key, "its app's enrollment ended")
			}
		}
	}
}

// heldReinstalledApps names the apps enrolled by their install whose chats
// running helpers hold and whose connect.json no longer names that install.
func (d *applicationDirectory) heldReinstalledApps(ctx context.Context) []string {
	if !d.lockRead(ctx) {
		return nil
	}
	held := map[string]selfMark{}
	for name, set := range d.reconnect.candidates {
		if m, ok := d.unconfirmed[name]; ok && len(set) > 0 && enrolledMark(m) && m.Agent.basis() == agentBasisInstall {
			held[name] = m
		}
	}
	d.mu.RUnlock()
	var names []string
	for name, m := range held {
		if !installEvidence(m.Program, m.Agent.Install, d.owner) {
			names = append(names, name)
		}
	}
	return names
}

// agentAppHeldLocked reports whether application's mark enrolls it or a
// Connect of it is under way: its chats move with it.
func (d *applicationDirectory) agentAppHeldLocked(application string) bool {
	m, ok := d.unconfirmed[application]
	return ok && (enrolledMark(m) || connectingMark(m, ok))
}

// connectingMark reports whether m, present when ok, is an agent app's
// enrollment in the middle of a Connect: pending the person's answer, or
// with an activation or update that has not committed yet.
func connectingMark(m selfMark, ok bool) bool {
	return ok && !m.Removing && m.Kind == "agent" && m.Agent != nil &&
		(m.Agent.State == "pending" || m.Agent.Activation != nil || m.Agent.Update != nil && !m.Agent.Update.Committed)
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
	slog.Info("messages: a helper that may serve an app's chats settled", "app", application, "pid", c.process.PID, "cause", c.cause, "why", why, "left", len(d.reconnect.candidates[application]))
	for chat := range c.chats {
		slog.Info("messages: a held chat is released", "app", application, "chat", chat, "pid", c.process.PID, "cause", c.cause, "why", why)
	}
	d.recheckMessageReceiverLocked(application)
	d.wakePresenceDeadlineLocked()
	// Readers that wait on the directory read it again.
	d.notifyDirectoryLocked()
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
			if at := c.boundAt(); c.watched && !c.asked && c.anyChat && (first.IsZero() || at.Before(first)) {
				first = at
			}
			if c.endUnknown && c.wanted && (first.IsZero() || c.look.Before(first)) {
				first = c.look
			}
		}
	}
	return first
}
