package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"time"
)

// Architect review 21, decision 2: a sender whose message right to a receiver
// is granted learns why no inbox of that receiver is live. Words follow the
// vocabulary: an announcement ends by withdraw (D46), and a lease nobody
// renewed has lapsed (N8-01).
const (
	applicationPresenceWithdrawn = "withdrawn"
	applicationPresenceLapsed    = "lapsed"
	applicationPresenceEndLimit  = 512
)

// One receiver context's most recent presence end. A host may run one helper
// per chat, so ends are kept per context rather than per application.
type applicationPresenceEnd struct {
	Kind, Application, Context string
	At                         time.Time
}

func (d *applicationDirectory) recordPresenceEndLocked(l applicationLease, kind string) {
	if d.presenceEnds == nil {
		d.presenceEnds = map[string]applicationPresenceEnd{}
	}
	d.movedHelperPresenceEndedLocked(l, kind)
	if kind == applicationPresenceWithdrawn {
		// A helper that withdraws ends normally: a chat handed to it is
		// no longer its predecessor's. Its process is the lease's own, or
		// that of the chat inboxes it opened on the lease.
		if l.hasProcess {
			d.reconnectHandedEndLocked(l.application, "", l.process, "the chat's new helper withdrew")
		}
		if d.nativeInboxes != nil {
			for _, row := range d.nativeInboxes.rows {
				if row.instance == l.value.Instance && row.application == l.application && row.process.PID > 0 {
					d.reconnectHandedEndLocked(l.application, "", row.process, "the chat's new helper withdrew")
				}
			}
		}
	}
	at := d.now()
	for _, c := range l.value.Contexts {
		d.presenceEnds[l.application+"\x00"+c.Name] = applicationPresenceEnd{Kind: kind, Application: l.application, Context: c.Name, At: at}
		if kind == applicationPresenceLapsed && d.presenceLapsed != nil {
			// Logging I/O never runs under the directory lock.
			go d.presenceLapsed(l.owner.Program, l.application, c.Name, at)
		}
	}
	for len(d.presenceEnds) > applicationPresenceEndLimit {
		oldest := ""
		for key, end := range d.presenceEnds {
			if oldest == "" || end.At.Before(d.presenceEnds[oldest].At) {
				oldest = key
			}
		}
		delete(d.presenceEnds, oldest)
	}
}

// receiverAbsence reports the most recent end among the receiver's contexts,
// or only the named one. No recorded end since this runtime started reads
// receiver_unavailable. A lease past its deadline lapses here first, so the
// answer follows the clock rather than the last background progress pass.
func (d *applicationDirectory) receiverAbsence(ctx context.Context, application, contextName string) string {
	if !d.lock(ctx) {
		return "receiver_unavailable"
	}
	defer d.unlock()
	d.expireLocked()
	var latest *applicationPresenceEnd
	for _, end := range d.presenceEnds {
		if end.Application != application || contextName != "" && end.Context != contextName {
			continue
		}
		if latest == nil || end.At.After(latest.At) {
			copied := end
			latest = &copied
		}
	}
	if len(d.reconnect.candidates[application]) > 0 {
		return "receiver_lapsed"
	}
	if latest == nil {
		return "receiver_unavailable"
	}
	return "receiver_" + latest.Kind
}

func (d *applicationDirectory) setPresenceLapsed(record func(program, application, contextName string, at time.Time)) {
	d.mu.Lock()
	defer d.unlock()
	d.presenceLapsed = record
}

// messageReceiverLive reports whether a live inbox holds this receiver
// context and, when none does, the reason a sender reads:
// receiver_lapsed, receiver_withdrawn or receiver_not_connected.
func (d *applicationDirectory) messageReceiverLive(ctx context.Context, application, contextName string) (bool, string) {
	if !d.lockRead(ctx) {
		return false, "receiver_not_connected"
	}
	defer d.mu.RUnlock()
	if d.messageContextLiveLocked(application, contextName) {
		return true, ""
	}
	switch d.presenceEnds[application+"\x00"+contextName].Kind {
	case applicationPresenceLapsed:
		return false, "receiver_lapsed"
	case applicationPresenceWithdrawn:
		return false, "receiver_withdrawn"
	}
	if len(d.reconnect.candidates[application]) > 0 {
		return false, "receiver_lapsed"
	}
	return false, "receiver_not_connected"
}

// agentImageFollowing reports whether a message to program waits for its
// app's enrollment to follow a replaced helper file: the app's mark still
// enrolls program, and no follow was declined for the file there now, key.
// A file placed by a package update fails the image check until the
// enrollment follows it; the follow, or its decline, publishes the app's
// change.
func (d *applicationDirectory) agentImageFollowing(ctx context.Context, application, program, key string) bool {
	if d == nil || !d.lockRead(ctx) {
		return false
	}
	defer d.mu.RUnlock()
	return d.agentImageFollowingLocked(application, program, key)
}

// agentImageFollowingLocked is agentImageFollowing under the directory lock.
func (d *applicationDirectory) agentImageFollowingLocked(application, program, key string) bool {
	m, ok := d.unconfirmed[application]
	if !ok || !enrolledMark(m) || !oasetup.SamePrograms(m.Program, program) {
		return false
	}
	declined, ok := d.followDeclined[application]
	return !ok || key == "" || declined != key
}

// declineFollowLocked records that name's enrollment does not follow the
// file with key for the reason why, and decides its waiting messages and
// chats again.
func (d *applicationDirectory) declineFollowLocked(name, key, why string) {
	if d.followDeclined == nil {
		d.followDeclined = map[string]string{}
	}
	d.followDeclined[name] = key
	delete(d.followAsked, name)
	d.reconnectsDeclinedLocked(name, why)
	d.recheckMessageReceiverLocked(name)
}
