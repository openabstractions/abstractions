package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstraction-identity/remote"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// This immutable request belongs to the original canonical acceptance. Book
// owns replay, notification retention and the OA program's notification budget.
type messageNotice struct {
	Request                         awire.NotificationRequest
	ReceiverProgram, NotificationID string
	Settled                         bool
	Closed                          bool
	// Profile is senderNoticeProfile for a notice posted in the sender's
	// name; empty for one posted in the runtime's name.
	Profile string `json:",omitempty"`
	// SenderAccount and SenderProgram are the subject the notice is posted
	// as and decided for.
	SenderAccount string `json:",omitempty"`
	SenderProgram string `json:",omitempty"`
}

// waitingNoticeTag names one waiting chat: a later question in the same
// chat to the same receiver replaces the earlier notice.
func waitingNoticeTag(actor messageActor, to string) string {
	chat := actor.Context
	if chat == "" {
		chat = actor.Application
	}
	sum := sha256.Sum256([]byte(noticePoster(actor) + "\x00" + chat + "\x00" + to))
	return "message-wait-" + hex.EncodeToString(sum[:16])
}

// noticePoster names the sender in a waiting notice's tag: the local
// sender's program, or the paired PC's remote subject.
func noticePoster(actor messageActor) string {
	if actor.Remote != nil {
		return remote.SubjectPrefix + actor.Remote.PeerKey
	}
	return actor.Program
}

// pairedNoticeName is a name a paired PC reports, as a notice shows
// it: no quotes or invisible characters, at most 40 characters.
func pairedNoticeName(name string) string {
	clean := []rune(asks.CleanChatTitle(nativeMessageHeader(name)))
	if len(clean) > 40 {
		return string(clean[:39]) + "…"
	}
	return string(clean)
}

// newWaitingNoticeProfile is the form a new waiting notice is written in;
// tests of the runtime-named path set it empty.
var newWaitingNoticeProfile = senderNoticeProfile

// waitingNoticeScope is the Asks scope waiting notices are posted in. Asks
// keeps its live-notice limit per scope, so waiting notices replace only
// each other and never the runtime's own warnings in a.scope.
func waitingNoticeScope(a *runtimeAsks) string {
	sum := sha256.Sum256([]byte("message-waiting\x00" + a.scope))
	return "message-waiting-" + hex.EncodeToString(sum[:16])
}

// senderNoticeProfile marks a waiting notice posted as the sending app.
const senderNoticeProfile = "sender@1"

func (n *messageNotice) fromSender() bool { return n != nil && n.Profile == senderNoticeProfile }

// postSenderNotice posts q as the sender's own notification, decided by the
// sender's notification right. Asks keeps the sender's notification budget
// and replays a lost answer.
func (h *applicationsHost) postSenderNotice(ctx context.Context, n messageNotice, guard func() error) (awire.NotificationObservation, error) {
	a := h.messageNotices
	if a == nil || a.book == nil || a.rights == nil {
		return awire.NotificationObservation{}, errMessageNotificationsUnavailable
	}
	sender := rights.Subject{Account: n.SenderAccount, Program: n.SenderProgram}
	result, _, err := a.book.PostNotificationFrom(waitingNoticeScope(a), n.SenderProgram, n.Request, listen.Seen{Why: "message waiting notice"}, asks.Publisher{}, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		if a.rights.decide(ctx, sender, notificationPostAction, notificationPostResource).Outcome == rights.DecisionOutcomePermitted {
			return nil
		}
		return asks.ErrNotificationSuppressed
	})
	if errors.Is(err, asks.ErrNotificationSuppressed) {
		return awire.NotificationObservation{Outcome: awire.NotificationOutcomeSuppressed}, nil
	}
	return result, err
}

// progressSenderNotice posts a sender-named notice once. A failed post is
// logged and dropped.
func (h *applicationsHost) progressSenderNotice(ctx context.Context, key string, r *messageRecord, request *msg.SendRequest, n messageNotice) error {
	settle := func(id string, live bool) error {
		return h.messages.updateMessageNotice(ctx, key, r.Token, func(record *messageRecord) {
			if record.WaitingNotice != nil {
				record.WaitingNotice.Settled = true
				record.WaitingNotice.NotificationID = id
				record.WaitingNotice.Closed = id == "" || !live
			}
		})
	}
	if err := h.messages.at("notice_before_post"); err != nil {
		return err
	}
	// A paired sender has no program here: the runtime posts the notice
	// under its own right, naming the app and the computer, at most one per
	// receiving app an hour, so paired PCs cannot spend the runtime's
	// notification budget.
	post := h.postSenderNotice
	if n.SenderProgram == "" {
		_, owned, err := h.messages.reserveReceiverNotice(ctx, h.messageNotices.rights.owner, r.Receiver, key, r.Token, n)
		if err != nil {
			return err
		}
		if !owned {
			return settle("", false)
		}
		post = func(ctx context.Context, n messageNotice, guard func() error) (awire.NotificationObservation, error) {
			return h.postMessageNotice(ctx, waitingNoticeScope(h.messageNotices), n.Request, guard)
		}
	}
	result, err := post(ctx, n, func() error {
		current, e := h.messages.readRecord(ctx, key)
		if e != nil {
			return e
		}
		if current == nil || current.Token != r.Token || current.ExpiresUnixMs <= h.messages.now().UnixMilli() {
			return asks.ErrNotificationSuppressed
		}
		state, e := h.messages.currentState(ctx, key, current)
		if e != nil {
			return e
		}
		if state.Refused || messageTerminal(state.TaskState) || request.AnswerByUnixMs <= h.messages.now().UnixMilli() {
			return asks.ErrNotificationSuppressed
		}
		return h.messages.at("notification_post_authorized")
	})
	if err != nil && ctx.Err() != nil {
		return err
	}
	if err == nil {
		// A lost answer leaves the notice unsettled; the next pass posts the
		// same request again and Asks replays the first answer.
		if err := h.messages.at("notification_posted"); err != nil {
			return err
		}
	}
	if err != nil || !messageNoticeSettled(result.Outcome) {
		slog.Warn("messages: the waiting notice could not be posted; dropped", "sender", n.SenderProgram, "outcome", result.Outcome.String(), "error", err)
		return settle("", false)
	}
	return settle(result.ID, messageNoticeLive(result.Outcome))
}

type receiverNoticeReservation struct {
	Profile, Account, Key, Token string
	At, Until                    int64
	Notice                       messageNotice
}

// Retain the immutable Book request before posting. The rolling reservation
// belongs to the canonical local receiver, independent of sender/claim labels.
func (s *messageStore) reserveReceiverNotice(ctx context.Context, account, program, key, token string, notice messageNotice) (messageNotice, bool, error) {
	selected := notice
	owned := false
	now := s.now().UnixMilli()
	err := cas.ChangeLimitContext(ctx, filepath.Join(s.dir, "notices", messageDigest(account+"\x00"+program)+".json"), 8192, func(raw []byte) ([]byte, error) {
		if raw != nil {
			var old receiverNoticeReservation
			if err := messageStoredJSON(raw, &old); err != nil || old.Profile != "messages-receiver-notice@1" || old.Account != account || old.Notice.ReceiverProgram != program || !oasetup.AgentHex(old.Key, 32) || !oasetup.AgentHex(old.Token, 24) || old.At <= 0 || old.Until-old.At != int64(time.Hour/time.Millisecond) || !asks.ValidNotificationRequest(old.Notice.Request) {
				return nil, errors.New("messages: invalid receiver notice reservation")
			}
			if old.Key == key && old.Token == token {
				selected, owned = old.Notice, true
				return raw, nil
			}
			if now < old.Until {
				return raw, nil
			}
		}
		owned = true
		return json.Marshal(receiverNoticeReservation{Profile: "messages-receiver-notice@1", Account: account, Key: key, Token: token, At: now, Until: now + int64(time.Hour/time.Millisecond), Notice: notice})
	})
	return selected, owned, err
}

func (h *applicationsHost) postMessageNotice(ctx context.Context, scope string, q awire.NotificationRequest, guard func() error) (awire.NotificationObservation, error) {
	a := h.messageNotices
	if a == nil || a.book == nil || a.rights == nil {
		return awire.NotificationObservation{}, errMessageNotificationsUnavailable
	}
	program := a.rights.self().Program
	result, _, err := a.book.PostNotificationFrom(scope, program, q, listen.Seen{Why: "runtime message notification"}, asks.Publisher{}, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		decision := a.rights.decideOwn(ctx, notificationPostAction, notificationPostResource)
		if decision.Outcome == rights.DecisionOutcomePermitted {
			return nil
		}
		return asks.ErrNotificationSuppressed
	})
	if errors.Is(err, asks.ErrNotificationSuppressed) {
		return awire.NotificationObservation{Outcome: awire.NotificationOutcomeSuppressed}, nil
	}
	return result, err
}

func messageNoticeSettled(outcome awire.NotificationOutcome) bool {
	switch outcome {
	case awire.NotificationOutcomePosted, awire.NotificationOutcomeScheduled, awire.NotificationOutcomeConflict,
		awire.NotificationOutcomeSuppressed, awire.NotificationOutcomeExpired, awire.NotificationOutcomeActed,
		awire.NotificationOutcomeDismissed, awire.NotificationOutcomeWithdrawn, awire.NotificationOutcomeGone:
		return true
	default:
		return false
	}
}

func (h *applicationsHost) receiverRunning(ctx context.Context, program string) (bool, error) {
	d := h.directory
	if d == nil || !d.lock(ctx) {
		return false, errors.New("messages: presence unavailable")
	}
	defer d.unlock()
	// An unexpired native presence conservatively suppresses the notice. The
	// established presence owner expires/revokes it; this check creates none.
	for _, lease := range d.instances {
		if !lease.expiredAt(d.now()) && oasetup.SamePrograms(lease.owner.Program, program) {
			return true, nil
		}
	}
	return false, nil
}

// receiverNoticeRunning is receiverRunning for the waiting notice. A canonical
// chat is reached only while its addressed native inbox is open; another live
// chat does not suppress its notice. For other contexts an application's
// presence counts, except that an earlier release's helper whose catalogue row
// lacks receives_before_chat_named counts only while it watches the context.
func (h *applicationsHost) receiverNoticeRunning(ctx context.Context, program, contextName string) (bool, error) {
	d := h.directory
	if d == nil || !d.lock(ctx) {
		return false, errors.New("messages: presence unavailable")
	}
	present, watchOnly := false, true
	if messageCanonicalChatContext(contextName) {
		for _, lease := range d.instances {
			if !lease.expiredAt(d.now()) && oasetup.SamePrograms(lease.owner.Program, program) && d.messageContextOpenLocked(lease.application, contextName) {
				d.unlock()
				return true, nil
			}
		}
		d.unlock()
		return false, nil
	}
	for _, lease := range d.instances {
		if !lease.expiredAt(d.now()) && oasetup.SamePrograms(lease.owner.Program, program) {
			present = true
			watchOnly = watchOnly && messageReceivesOnlyWhileWatching(lease.application)
		}
	}
	d.unlock()
	if !present || !watchOnly {
		return present, nil
	}
	return h.messageWatchHeld(program, contextName), nil
}

// messageApplicationTitle is the person-facing name of a registered
// application: its registered title, or its name when it has none.
func (d *applicationDirectory) messageApplicationTitle(ctx context.Context, name string) string {
	d.refreshMarkedPublishers(ctx, func(registered, _ string) bool { return registered == name })
	if d != nil && d.lock(ctx) {
		descriptor, ok := d.descriptors[name]
		title := d.titledDisplayLocked(descriptor)
		d.unlock()
		if ok && title != "" {
			return truncateTitle(title)
		}
	}
	return name
}

// messageNoticeSender names the sender in a notice: a local sender by its
// registered title, a paired one by its existing unverified label.
func (h *applicationsHost) messageNoticeSender(ctx context.Context, actor messageActor) string {
	if actor.Remote != nil {
		program, peer := pairedNoticeName(actor.Application), pairedNoticeName(actor.Remote.PeerLabel)
		if program == "" {
			program = "An app"
		}
		if peer == "" {
			peer = "a paired PC"
		}
		return program + " on " + peer
	}
	return h.directory.messageApplicationTitle(ctx, actor.Application)
}

// messageNoticeName is one sanitized name of at most 80 characters, so two of
// them fit the notice body's 240.
func messageNoticeName(name string) string {
	clean := []rune(nativeMessageHeader(name))
	if len(clean) > 80 {
		return string(clean[:79]) + "…"
	}
	return string(clean)
}

func (s *messageStore) updateMessageNotice(ctx context.Context, key, token string, update func(*messageRecord)) error {
	written, changedStart := false, false
	err := cas.ChangeLimitContext(ctx, s.recordPath(key), messageRecordLimit, func(raw []byte) ([]byte, error) {
		written = false
		var current messageRecord
		if raw == nil {
			return nil, errors.New("messages: notice acceptance missing")
		}
		if err := messageStoredJSON(raw, &current); err != nil {
			return nil, err
		}
		if current.Profile != "messages-record@1" || current.Token != token || current.ExpiresUnixMs <= s.now().UnixMilli() {
			return raw, nil
		}
		var before messageStartAttempt
		if current.Start != nil {
			before = *current.Start
		}
		update(&current)
		changedStart = current.Start != nil && (current.Start.State != before.State || current.Start.Delivery != before.Delivery || current.Start.Again != before.Again)
		written = true
		return json.Marshal(current)
	})
	if err == nil && written {
		s.advance()
		if changedStart {
			s.progressRecordChanged(ctx, key, token)
		}
	}
	return err
}

func (h *applicationsHost) progressMessageNotifications(ctx context.Context, key string, r *messageRecord) (resultErr error) {
	if h.messageNotices == nil || r.Alias || r.Control || r.ExpiresUnixMs <= h.messages.now().UnixMilli() {
		return nil
	}
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		return err
	}
	if request.Kind != msg.KindQuestion {
		return nil
	}
	flushFailure := h.messages.waitingNoticeNeedsReport(key, r)
	defer func() {
		if flushFailure {
			resultErr = errors.Join(resultErr, h.flushWaitingNoticePostFailure(ctx, key, r.Token))
		}
	}()
	state, err := h.messages.currentState(ctx, key, r)
	if err != nil {
		return err
	}
	if state.Refused || messageTerminal(state.TaskState) || request.AnswerByUnixMs <= h.messages.now().UnixMilli() {
		return h.closeMessageNotice(ctx, key, r.Token)
	}
	running, err := h.messages.inboxProgramsInclude(ctx, r.Actor.Account, r.Receiver, request.Context, func(program string) (bool, error) {
		return h.receiverNoticeRunning(ctx, program, request.Context)
	})
	if err != nil || running {
		if err != nil {
			return err
		}
		return h.closeMessageNotice(ctx, key, r.Token)
	}
	current, err := h.messages.readRecord(ctx, key)
	if err != nil || current == nil || current.Token != r.Token || current.Profile != "messages-record@1" || current.ExpiresUnixMs <= h.messages.now().UnixMilli() {
		return err
	}
	// A notice an earlier version posted in the runtime's name is withdrawn
	// and posted again in the sender's name, so the chat keeps one notice.
	if n := current.WaitingNotice; n != nil && !n.fromSender() && !n.Closed && newWaitingNoticeProfile == senderNoticeProfile {
		if err = h.closeMessageNotice(ctx, key, r.Token); err != nil {
			return err
		}
		if err = h.messages.updateMessageNotice(ctx, key, r.Token, func(record *messageRecord) {
			if record.WaitingNotice != nil && !record.WaitingNotice.fromSender() {
				record.WaitingNotice = nil
			}
		}); err != nil {
			return err
		}
		current, err = h.messages.readRecord(ctx, key)
		if err != nil || current == nil || current.Token != r.Token || current.Profile != "messages-record@1" || current.ExpiresUnixMs <= h.messages.now().UnixMilli() {
			return err
		}
	}
	if current.WaitingNotice == nil {
		now := h.messages.now().UnixMilli()
		ref := "message-wait-" + r.Token
		if newWaitingNoticeProfile == senderNoticeProfile {
			ref += "-sender"
		}
		until := min(request.AnswerByUnixMs, request.ExpiresUnixMs, now+int64(time.Hour/time.Millisecond))
		q := awire.NotificationRequest{RequestRef: awire.RequestRef{Key: ref, ReplayUntilMs: now + int64(time.Hour/time.Millisecond)}, Title: "Waiting for an answer", Body: "“" + messageNoticeName(h.messageNoticeSender(ctx, r.Actor)) + "” is waiting for an answer from “" + messageNoticeName(h.directory.messageApplicationTitle(ctx, strings.TrimPrefix(request.To, "app:"))) + "”.", Tag: waitingNoticeTag(r.Actor, request.To), Delivery: awire.NotificationDeliveryNow, ExpiresMs: until, Actions: []awire.NotificationAction{}}
		notice := &messageNotice{Request: q, ReceiverProgram: r.Receiver, Profile: newWaitingNoticeProfile}
		if r.Actor.Remote == nil {
			notice.SenderAccount, notice.SenderProgram = r.Actor.Account, r.Actor.Program
		}
		if err = h.messages.at("before_notice_record"); err != nil {
			return err
		}
		if err = h.messages.updateMessageNotice(ctx, key, r.Token, func(record *messageRecord) {
			if record.WaitingNotice == nil {
				record.WaitingNotice = notice
			}
		}); err != nil {
			return err
		}
		current, err = h.messages.readRecord(ctx, key)
		if err != nil || current == nil || current.Profile != "messages-record@1" || current.Token != r.Token || current.ExpiresUnixMs <= h.messages.now().UnixMilli() || current.WaitingNotice == nil {
			return err
		}
	}
	if current.WaitingNotice.Settled {
		flushFailure = flushFailure || waitingNoticeFailurePending(current)
		return nil
	}
	if current.WaitingNotice.fromSender() {
		return h.progressSenderNotice(ctx, key, r, request, *current.WaitingNotice)
	}
	flushFailure = flushFailure || waitingNoticeFailurePending(current)
	selected, owned, err := h.messages.reserveReceiverNotice(ctx, h.messageNotices.rights.owner, r.Receiver, key, r.Token, *current.WaitingNotice)
	if err != nil {
		return err
	}
	if !owned {
		return h.messages.updateMessageNotice(ctx, key, r.Token, func(record *messageRecord) { record.WaitingNotice.Settled = true; record.WaitingNotice.Closed = true })
	}
	if err = h.messages.at("notification_reserved"); err != nil {
		return err
	}
	post := h.messages.beginWaitingNoticePost(key, r.Token)
	if post == nil {
		return nil
	}
	var postFailure *waitingNoticeFailure
	defer func() {
		h.messages.finishWaitingNoticePost(key, post, postFailure)
		flushFailure = flushFailure || postFailure != nil
	}()
	// Confirm the original occurrence after taking ownership. Expiry or key
	// reuse may already have won while the receiver reservation was read.
	current, err = h.messages.readRecord(ctx, key)
	if err != nil || current == nil || current.Token != r.Token || current.Profile != "messages-record@1" ||
		current.ExpiresUnixMs <= h.messages.now().UnixMilli() || current.WaitingNotice == nil ||
		current.WaitingNotice.Settled || current.WaitingNotice.Request.RequestRef != selected.Request.RequestRef {
		return err
	}
	flushFailure = flushFailure || waitingNoticeFailurePending(current)
	result, err := h.postMessageNotice(ctx, h.messageNotices.scope, selected.Request, func() error {
		current, e := h.messages.readRecord(ctx, key)
		if e != nil {
			return e
		}
		if current == nil || current.Token != r.Token || current.ExpiresUnixMs <= h.messages.now().UnixMilli() {
			return asks.ErrNotificationSuppressed
		}
		state, e := h.messages.currentState(ctx, key, current)
		if e != nil {
			return e
		}
		if state.Refused || messageTerminal(state.TaskState) || request.AnswerByUnixMs <= h.messages.now().UnixMilli() {
			return asks.ErrNotificationSuppressed
		}
		return h.messages.at("notification_post_authorized")
	})
	if err != nil {
		postFailure = h.messages.observeWaitingNoticeFailure(ctx, current, "post_error", err)
		return waitingNoticePostError{cause: err}
	}
	if err = h.messages.at("notification_posted"); err != nil {
		return err
	}
	if !messageNoticeSettled(result.Outcome) {
		postFailure = h.messages.observeWaitingNoticeFailure(ctx, current, result.Outcome.String(), errMessageNotificationPending)
		return waitingNoticePostError{cause: errMessageNotificationPending}
	}
	return h.messages.updateMessageNotice(ctx, key, r.Token, func(record *messageRecord) {
		record.WaitingNotice.Settled = true
		record.WaitingNotice.NotificationID = result.ID
		record.WaitingNotice.Closed = result.ID == "" || !messageNoticeLive(result.Outcome)
	})
}

func messageNoticeLive(outcome awire.NotificationOutcome) bool {
	return outcome == awire.NotificationOutcomePosted || outcome == awire.NotificationOutcomeScheduled
}

func (h *applicationsHost) closeMessageNotice(ctx context.Context, key, token string) error {
	r, err := h.messages.readRecord(ctx, key)
	if err != nil || r == nil || r.Token != token || r.WaitingNotice == nil || r.WaitingNotice.Closed {
		return err
	}
	a := h.messageNotices
	program := a.rights.self().Program
	if r.WaitingNotice.fromSender() && r.WaitingNotice.SenderProgram != "" {
		program = r.WaitingNotice.SenderProgram
	}
	scope := a.scope
	if r.WaitingNotice.fromSender() {
		scope = waitingNoticeScope(a)
	}
	result, err := a.book.WithdrawOwnNotification(scope, r.WaitingNotice.Request.RequestRef, program, func(poster string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !oasetup.SamePrograms(poster, program) {
			return errors.New("messages: notification owner changed")
		}
		return nil
	})
	if err != nil {
		return err
	}
	switch result.Outcome {
	case awire.NotificationDecisionOutcomeWithdrawn, awire.NotificationDecisionOutcomeExpired, awire.NotificationDecisionOutcomeGone, awire.NotificationDecisionOutcomeDismissed, awire.NotificationDecisionOutcomeActed:
		return h.messages.updateMessageNotice(ctx, key, token, func(record *messageRecord) { record.WaitingNotice.Closed = true })
	}
	return errors.New("messages: waiting notice withdrawal pending")
}
