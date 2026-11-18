package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

type messageAccessTarget struct {
	Account, Program, Application, Context string
}

type messageAccessRequests struct {
	mu      sync.Mutex
	targets map[string]map[messageAccessTarget]struct{}
	notice  func(asks.Record, []messageAccessTarget, string)
}

func messageAccessContextFromKey(requestKey string) (string, bool) {
	rest, ok := strings.CutPrefix(requestKey, "message-access:")
	if !ok {
		return "", false
	}
	encoded, _, ok := strings.Cut(rest, ":")
	if !ok || encoded == "" {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || !applicationContextName.MatchString(string(raw)) {
		return "", false
	}
	return string(raw), true
}

func (a *runtimeAsks) noteMessageAccessTarget(digest string, target messageAccessTarget) {
	if a == nil || digest == "" {
		return
	}
	a.messageAccess.mu.Lock()
	defer a.messageAccess.mu.Unlock()
	if a.messageAccess.targets == nil {
		a.messageAccess.targets = make(map[string]map[messageAccessTarget]struct{})
	}
	if a.messageAccess.targets[digest] == nil {
		a.messageAccess.targets[digest] = make(map[messageAccessTarget]struct{})
	}
	a.messageAccess.targets[digest][target] = struct{}{}
}

func (a *runtimeAsks) settledMessageAccess(r asks.Record, outcome string) {
	if a == nil || r.TypedPermission == nil {
		return
	}
	found := false
	for _, selection := range r.TypedPermission.Effect.Selections {
		if selection.Permission.Action == grants.ApplicationMessageAction {
			found = true
			break
		}
	}
	if !found {
		return
	}
	notice := ""
	switch outcome {
	case asks.SettledAllowed, asks.SettledAllowedOnce:
		notice = "allowed"
	case asks.SettledDeclined, asks.SettledBlocked:
		notice = "not-now"
	case asks.SettledExpired:
		notice = "expired"
	default:
		return
	}
	a.messageAccess.mu.Lock()
	set := a.messageAccess.targets[r.TypedPermission.Digest]
	delete(a.messageAccess.targets, r.TypedPermission.Digest)
	callback := a.messageAccess.notice
	var targets []messageAccessTarget
	for target := range set {
		targets = append(targets, target)
	}
	a.messageAccess.mu.Unlock()
	if callback != nil && len(targets) > 0 {
		callback(r, targets, notice)
	}
}

func configureMessageAccessNotices(ctx context.Context, questions *runtimeAsks, applications *applicationsHost, report func(error)) {
	if questions == nil || applications == nil || applications.messages == nil {
		return
	}
	questions.messageAccess.notice = func(r asks.Record, targets []messageAccessTarget, outcome string) {
		for _, target := range targets {
			actor, ok := applications.directory.messageAccessNoticeActor(ctx, target.Account, target.Application, target.Context)
			if !ok {
				if report != nil {
					report(fmt.Errorf("messages: message access answer for %s: chat %s of %s is gone", target.Program, target.Context, target.Application))
				}
				continue
			}
			if err := applications.messages.publishMessageAccessAnswerNotice(ctx, actor, r.ID, outcome); err != nil && report != nil {
				report(fmt.Errorf("messages: message access answer notice: %w", err))
			}
		}
	}
}

func (d *applicationDirectory) messageAccessNoticeActor(ctx context.Context, account, application, contextName string) (messageActor, bool) {
	if d == nil || !d.lock(ctx) {
		return messageActor{}, false
	}
	defer d.unlock()
	b := d.nativeInboxes
	if b == nil || b.closed {
		return messageActor{}, false
	}
	row := b.rows[application+"\x00"+contextName]
	if row == nil || row.application != application || row.subject.Account != account || row.admission == nil || row.admission.Image.Program == "" {
		return messageActor{}, false
	}
	if !d.nativeInboxLiveLocked(row, d.now()) {
		return messageActor{}, false
	}
	return messageActor{Account: row.subject.Account, Program: row.admission.Image.Program, Application: row.application, Context: contextName, ObservedProgram: row.subject.Program}, true
}

func (s *messageStore) publishMessageAccessAnswerNotice(ctx context.Context, actor messageActor, questionID, outcome string) error {
	prefix := messageMessageAccessNotNowNotice
	switch outcome {
	case "allowed":
		prefix = messageMessageAccessAllowedNotice
	case "expired":
		prefix = messageMessageAccessExpiredNotice
	}
	// This local notice belongs to the chat that requested access. The
	// permission names a receiving app but identifies no chat there.
	app := "app:" + actor.Application
	h := msg.Header{From: app, FromContext: actor.Context, To: app, Context: actor.Context}
	return s.publishPermissionAnswerNotice(ctx, actor, questionID, "message-access-answer", "message-access-notice", prefix, h)
}
