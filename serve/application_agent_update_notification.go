package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"slices"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
)

const agentUpdateNotificationPrefix = "oa-agent-update-"

func agentUpdateNotificationReference(u *applicationAgentUpdate) (askwire.RequestRef, error) {
	if u == nil || !u.Committed || u.ReadyAt <= 0 || u.ReadyAt > int64(^uint64(0)>>1)-asks.MaxChoiceReplayMilliseconds {
		return askwire.RequestRef{}, errors.New("agent update has no Ready evidence")
	}
	return askwire.RequestRef{Key: agentUpdateNotificationPrefix + u.ID, ReplayUntilMs: u.ReadyAt + asks.MaxChoiceReplayMilliseconds}, nil
}

func (d *applicationDirectory) agentUpdateUndoAvailable(ctx context.Context, u *applicationAgentUpdate) bool {
	available, _ := d.agentUpdateUndoOffer(ctx, u)
	return available
}

// agentUpdateUndoOffer answers that no Undo is offered: a helper changes
// only through its package's installer, which keeps no way back. readable is
// true, so every Undo still posted is withdrawn.
func (d *applicationDirectory) agentUpdateUndoOffer(context.Context, *applicationAgentUpdate) (available, readable bool) {
	return false, true
}

func (d *applicationDirectory) postAgentUpdateReady(ctx context.Context, u *applicationAgentUpdate) {
	if d.agentQuestions == nil {
		return
	}
	a := d.agentQuestions.a
	ref, err := agentUpdateNotificationReference(u)
	if err != nil {
		if a.report != nil {
			a.report(err)
		}
		return
	}
	titles := make([]string, 0, len(u.Members))
	for _, c := range u.Members {
		titles = append(titles, c.Title)
	}
	q := askwire.NotificationRequest{RequestRef: ref, Title: "Connections updated", Body: "Restart " + strings.Join(titles, " and ") + " to finish.", Tag: ref.Key, Delivery: askwire.NotificationDeliveryNow, ExpiresMs: ref.ReplayUntilMs, Actions: []askwire.NotificationAction{}}
	if d.agentUpdateUndoAvailable(ctx, u) {
		q.Actions = append(q.Actions, askwire.NotificationAction{ID: "undo", Title: "Undo", Activation: askwire.NotificationActivationApp})
	}
	if !asks.ValidNotificationRequest(q) {
		if a.report != nil {
			a.report(errors.New("agent update completion is invalid"))
		}
		return
	}
	_, _, err = a.book.PostNotificationFrom(a.scope, a.rights.self().Program, q, listen.Seen{Why: "native connection update Ready readback"}, asks.Publisher{}, func() error { return a.notificationBlocked(ctx, a.rights.self().Program) })
	if err != nil && a.report != nil {
		a.report(err)
	}
}

func (d *applicationDirectory) agentUpdateUndoAction(u *applicationAgentUpdate) (askwire.NotificationResult, error) {
	ref, err := agentUpdateNotificationReference(u)
	if err != nil {
		return askwire.NotificationResult{}, err
	}
	if ref.ReplayUntilMs <= d.now().UnixMilli() {
		return askwire.NotificationResult{}, errors.New("agent undo native action expired")
	}
	if d.agentQuestions == nil {
		return askwire.NotificationResult{}, errors.New("agent undo notification owner unavailable")
	}
	a := d.agentQuestions.a
	seen, err := a.book.ObserveNotification(a.scope, ref)
	if err != nil || seen.Outcome != askwire.NotificationOutcomeActed || seen.Result == nil || seen.Result.Action != "undo" || seen.Result.DecidedMs <= 0 || seen.Result.DecidedBy == "" {
		return askwire.NotificationResult{}, errors.New("agent undo has no authenticated native action")
	}
	return *seen.Result, nil
}

// withdrawUnservedAgentUndos withdraws the runtime's own "Connections
// updated" notification of each Ready update that still offers an Undo. It runs at every
// start; a withdrawn notification reads as withdrawn again, and a failure
// logs its cause and is tried again at the next start.
func (d *applicationDirectory) withdrawUnservedAgentUndos(ctx context.Context, a *runtimeAsks) {
	if !d.lock(ctx) {
		return
	}
	var updates []*applicationAgentUpdate
	err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		for _, u := range agentUpdateIndex(marks) {
			if u.Committed && u.ReadyAt > 0 && u.Request.UndoOf == "" && u.UndoAction == nil {
				copy := *u
				updates = append(updates, &copy)
			}
		}
		return err
	})
	d.unlock()
	if err != nil {
		log.Printf("applications: connection updates unread, their Undo offers are checked at the next start (%v)", err)
		return
	}
	offered := map[string]bool{}
	if len(updates) > 0 {
		records, _, err := a.book.NotificationHistory()
		if err != nil {
			log.Printf("applications: notifications unread, their Undo offers are checked at the next start (%v)", err)
			return
		}
		for _, r := range records {
			if r.State == askwire.NotificationStatePosted && slices.ContainsFunc(r.Request.Actions, func(x askwire.NotificationAction) bool { return x.ID == "undo" }) {
				offered[r.Request.RequestRef.Key] = true
			}
		}
	}
	for _, u := range updates {
		ref, err := agentUpdateNotificationReference(u)
		if err != nil || !offered[ref.Key] || ref.ReplayUntilMs <= d.now().UnixMilli() {
			continue
		}
		if available, readable := d.agentUpdateUndoOffer(ctx, u); available || !readable {
			continue
		}
		program := a.rights.self().Program
		result, err := a.book.WithdrawOwnNotification(a.scope, ref, program, func(poster string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !agentUndoPosterIsRuntime(poster, program) {
				return errors.New("the notification was posted by another program")
			}
			return nil
		})
		if err != nil {
			log.Printf("applications: the Undo of connection update %s stays offered until the next start (%v)", u.ID, err)
			continue
		}
		if result.Outcome == askwire.NotificationDecisionOutcomeWithdrawn {
			log.Printf("applications: connection update %s can no longer be undone; its notification is withdrawn", u.ID)
		}
	}
}

// agentUndoPosterIsRuntime reports whether poster, the program that posted a
// "Connections updated" notification in the runtime's own book, is this
// runtime or the runtime program at another path, such as an earlier install
// in another folder. The book's scope belongs to the runtime and the key is
// one the runtime's own update record names; withdrawing only removes the
// notice.
// Only the withdrawal of a notice may use this test; it admits the poster
// to no other action.
func agentUndoPosterIsRuntime(poster, program string) bool {
	if oasetup.SamePrograms(poster, program) {
		return true
	}
	p, r := programBase(poster), programBase(program)
	return p != "" && fileid.SamePathName(p, r)
}

func programBase(path string) string {
	path = strings.ReplaceAll(path, "\\", "/")
	if i := strings.LastIndex(path, "/"); i >= 0 {
		path = path[i+1:]
	}
	return path
}
