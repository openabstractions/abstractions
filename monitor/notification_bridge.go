package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

// bridgeNotificationSurface shows notifications through the macOS launcher's
// UserNotifications center over the private launcher channel (ASK-N7). The
// launcher posts what it is given and returns each click's prepared
// arguments; Go records every outcome through the service.
type bridgeNotificationSurface struct{ bridge *nativeAsksBridge }

func (s bridgeNotificationSurface) Show(n shownNotification) error {
	return s.bridge.postNotification(n)
}

func (s bridgeNotificationSurface) Remove(id, _ string) error {
	return s.bridge.write(nativeAsksFrame{Kind: "notification-remove", ID: id})
}

// The bridge lock protects the current attempt and its one reply per phase.
type nativeNotificationPost struct {
	id, attempt string
	confirming  bool
	result      chan error
}

func (p *nativeNotificationPost) receive(err error) {
	if p.result != nil {
		p.result <- err
		p.result = nil
	}
}

func (b *nativeAsksBridge) postNotification(n shownNotification) error {
	deadline := time.Now().Add(trayCallBudget)
	if !n.Expires.IsZero() && n.Expires.Before(deadline) {
		deadline = n.Expires
	}
	ctx, cancel := context.WithDeadline(b.ctx, deadline)
	defer cancel()
	deadline, _ = ctx.Deadline()
	deadlineMS := deadline.UnixMilli()
	current := func() bool { return ctx.Err() == nil && time.Now().UnixMilli() < deadlineMS }
	if !current() {
		return errNotificationSurfaceUnavailable
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return errNotificationSurfaceUnavailable
	}
	attempt := hex.EncodeToString(nonce[:])
	posted := make(chan error, 1)
	post := &nativeNotificationPost{id: n.ID, attempt: attempt, result: posted}
	b.mu.Lock()
	if b.closed != nil || !current() || b.notificationPost != nil {
		b.mu.Unlock()
		return errNotificationSurfaceUnavailable
	}
	b.notificationPost = post
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.notificationPost = nil
		b.mu.Unlock()
	}()
	if err := b.write(nativeAsksFrame{Kind: "notification", ID: n.ID, NotificationAttempt: attempt,
		NotificationDeadlineMS: deadlineMS, Notification: nativeNotificationOf(n)}); err != nil {
		return errNotificationSurfaceUnavailable
	}
	needsCancel := true
	defer func() {
		b.mu.Lock()
		open := b.closed == nil
		b.mu.Unlock()
		if needsCancel && open && b.ctx.Err() == nil {
			// The logical notice can be replaced independently. Cancel only this attempt.
			_ = b.write(nativeAsksFrame{Kind: "notification-cancel", ID: n.ID, NotificationAttempt: attempt})
		}
	}()
	select {
	case err := <-posted:
		if !current() {
			return errNotificationSurfaceUnavailable
		}
		if err != nil {
			needsCancel = false // A refused post leaves no native item.
			return err
		}
	case <-ctx.Done():
		return errNotificationSurfaceUnavailable
	}
	confirmed := make(chan error, 1)
	b.mu.Lock()
	if b.closed != nil || !current() {
		b.mu.Unlock()
		return errNotificationSurfaceUnavailable
	}
	post.confirming, post.result = true, confirmed
	b.mu.Unlock()
	if err := b.write(nativeAsksFrame{Kind: "notification-confirm", ID: n.ID, NotificationAttempt: attempt}); err != nil {
		return errNotificationSurfaceUnavailable
	}
	select {
	case err := <-confirmed:
		b.mu.Lock()
		accepted := err == nil && b.closed == nil && current()
		b.mu.Unlock()
		if accepted {
			needsCancel = false
			return nil
		}
	case <-ctx.Done():
	}
	return errNotificationSurfaceUnavailable
}

func (b *nativeAsksBridge) acceptNotificationResult(reply nativeAsksReply) error {
	if reply.Error != "" || reply.Unlocked != nil || reply.Page != "" || reply.Args != "" {
		return errors.New("invalid native notification outcome")
	}
	confirming := reply.Kind == "notification-confirmed"
	attempt := reply.ID
	if confirming {
		if reply.ID == "" || len(reply.ID) > 128 {
			return errors.New("invalid native notification confirmation")
		}
		attempt = reply.NotificationAttempt
	}
	if _, err := hex.DecodeString(attempt); len(attempt) != 32 || err != nil {
		return errors.New("invalid native notification outcome")
	}
	result := errNotificationSurfaceUnavailable
	if confirming {
		switch reply.Option {
		case "accepted":
			result = nil
		case "refused":
		default:
			return errors.New("invalid native notification confirmation")
		}
	} else {
		switch reply.Option {
		case "posted":
			result = nil
		case "disabled":
			result = errNotificationSurfaceDisabled
		case "unavailable":
		case "failed":
			result = errors.New("native notification post failed")
		default:
			return errors.New("invalid native notification outcome")
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if post := b.notificationPost; post != nil && post.attempt == attempt && post.confirming == confirming &&
		(!confirming || post.id == reply.ID) {
		post.receive(result)
	}
	return nil
}

// nativeNotificationOf prepares one notification: the app's text, the
// service-recorded sender as the subtitle the app cannot write (ASK-N2), each
// action's click arguments, and OA's Turn off as the last action.
func nativeNotificationOf(n shownNotification) *nativeNotification {
	out := &nativeNotification{Title: trayDialogText(n.Title), Body: trayDialogText(n.Body), Sender: trayDialogText(n.Sender),
		Open: notificationClickArgs(n.ID, "", n.Token, false), Actions: []nativeNotificationAction{}, Silently: n.Silently}
	for _, a := range n.Actions {
		out.Actions = append(out.Actions, nativeNotificationAction{Title: trayDialogText(a.Title), Args: notificationClickArgs(n.ID, a.ID, n.Token, false)})
	}
	out.Actions = append(out.Actions, nativeNotificationAction{Title: trayDialogText("Turn off notifications from " + n.Sender), Args: notificationClickArgs(n.ID, "", n.Token, true)})
	return out
}
