package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// One chat's read state.
// Owner names the receiving process a Wait answered with the live page, and
// is empty while the page has not been answered. That process's next Wait
// commits the page as read; a page whose process ended is offered again.
type messageDelivery struct {
	Profile, Owner, LastAck, Cursor string
	Pointers                        []messagePointer
	// Earlier cursors of the live page. A replay that grew the page keeps
	// each earlier cursor able to acknowledge exactly the pointers it showed.
	Earlier []messageEarlierCursor `json:",omitempty"`
	// Acked holds the most recent acknowledged cursors, newest last. Each
	// stays a no-op position (architect ruling 2026-11-28, 5).
	Acked []string `json:",omitempty"`
}

// messageAckedCursors bounds the acknowledged cursors a delivery file keeps.
const messageAckedCursors = 8

// messageOwnerProcess names one receiving process occurrence in a delivery
// owner: its PID, start time and handle generation.
func messageOwnerProcess(p identity.Process) string {
	return fmt.Sprintf("%d/%s/%d", p.PID, p.StartTime.UTC().Format(time.RFC3339Nano), p.Generation)
}

// messageDeliveryOwner is the owner a body Wait records once it answered:
// the inbox session and instance, then the receiving process.
func messageDeliveryOwner(session, instance string, p identity.Process) string {
	return session + "/" + instance + "/" + messageOwnerProcess(p)
}

// messageDeliveryRead is the one read rule. The live page a Wait answered to
// a process is read once that process waits again, so the next Wait of that
// process commits it and the header count leaves it out. For any other
// process the page is still unread and its next Wait offers it again.
func messageDeliveryRead(d messageDelivery, process string) []messagePointer {
	if d.Cursor == "" || d.Owner == "" || messageOwnerProcessOf(d.Owner) != process {
		return nil
	}
	return d.Pointers
}

type messageEarlierCursor struct {
	Cursor string
	Shown  []string
	// Owner is the receiving process the page was answered to, when it was:
	// that process's next Wait commits what Shown names.
	Owner string `json:",omitempty"`
}

// messageDeliveryLimit bounds one inbox's delivery cursor file.
const messageDeliveryLimit = 32 << 10

// A pointer's identity is a fixed-size digest: a delivery report embeds its
// whole header, and earlier cursors retain identities in the bounded file.
func messagePointerIdentity(ref messagePointer) string {
	return messageDigest(ref.Key + "\x00" + ref.Token + "\x00" + strconv.FormatUint(ref.EventVersion, 10) + "\x00" + ref.DeliveryReport)
}

func readMessageDelivery(raw []byte) (messageDelivery, error) {
	d := messageDelivery{Profile: "messages-delivery@1", Pointers: []messagePointer{}}
	if raw == nil {
		return d, nil
	}
	if err := messageStoredJSON(raw, &d); err != nil || d.Profile != "messages-delivery@1" || d.Pointers == nil || len(d.Pointers) > 10 || len(d.Earlier) > 10 || len(d.Acked) > messageAckedCursors {
		return d, errors.New("messages: invalid delivery state")
	}
	for _, ref := range d.Pointers {
		if !oasetup.AgentHex(ref.Key, 32) || ref.Token == "" {
			return d, errors.New("messages: invalid delivery pointer")
		}
	}
	for _, earlier := range d.Earlier {
		if earlier.Cursor == "" || earlier.Cursor == d.Cursor || len(earlier.Shown) == 0 || len(earlier.Shown) > 10 {
			return d, errors.New("messages: invalid earlier delivery cursor")
		}
		for _, id := range earlier.Shown {
			if !oasetup.AgentHex(id, 32) {
				return d, errors.New("messages: invalid earlier delivery identity")
			}
		}
	}
	return d, nil
}

func (s *messageStore) deliveryPath(account, receiver, contextName string) string {
	return filepath.Join(s.dir, "cursors", messageDigest(account+"\x00"+receiver+"\x00"+contextName)+".json")
}

func (s *messageStore) queueCandidates(ctx context.Context, account, receiver, contextName string) ([]messagePointer, error) {
	programs, err := s.inboxPrograms(ctx, account, receiver, contextName)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var refs []messagePointer
	for _, program := range programs {
		err := cas.ChangeLimitContext(ctx, s.queuePath(account, program, contextName), 64<<10, func(raw []byte) ([]byte, error) {
			q, err := readMessageQueue(raw)
			if err != nil {
				return nil, err
			}
			if err = s.recoverQueue(ctx, &q); err != nil {
				return nil, err
			}
			refs = append(refs, q.Pointers...)
			return json.Marshal(q)
		})
		if err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// Header observation must preserve uncertainty about canonical acceptance.
// Queue recovery can replace a damaged body with a lost-delivery tombstone;
// observing headers must not turn that damage into an authoritative empty page.
func (s *messageStore) headerQueueCandidates(ctx context.Context, account, receiver, contextName string) ([]messagePointer, error) {
	programs, err := s.inboxPrograms(ctx, account, receiver, contextName)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var pointers []messagePointer
	for _, program := range programs {
		raw, err := cas.ReadLimitContext(ctx, s.queuePath(account, program, contextName), 64<<10)
		if err != nil {
			return nil, err
		}
		q, err := readMessageQueue(raw)
		if err != nil {
			return nil, err
		}
		pointers = append(pointers, q.Pointers...)
	}
	refs := make([]messagePointer, 0, len(pointers))
	for _, ref := range pointers {
		if ref.ExpiresUnixMs <= s.now().UnixMilli() {
			continue
		}
		record, err := s.readRecord(ctx, ref.Key)
		if err != nil {
			return nil, err
		}
		if record == nil && ref.Pending {
			continue
		}
		if record == nil || record.Token != ref.Token {
			return nil, errors.New("messages: headers lost canonical acceptance")
		}
		if record.Lost {
			continue
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func messageRecordView(r *messageRecord, state messageState) (msg.Message, error) {
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		return msg.Message{}, err
	}
	h := msg.Header{MessageID: r.ID, From: "app:" + r.Actor.Application, FromContext: r.Actor.returnContext(), To: request.To, Context: request.Context, Kind: request.Kind, Subject: nativeMessageHeader(request.Subject), ContextID: r.ContextID, ExpiresUnixMs: r.ExpiresUnixMs, ReplyTo: request.ReplyTo, AnswerByUnixMs: request.AnswerByUnixMs, Refused: state.Refused}
	if remote := r.Actor.Remote; remote != nil {
		h.Reference = &msg.MessageRef{OwnerPeerKey: remote.LocalKey, MessageID: r.ID}
		h.RemoteOrigin = &msg.RemoteOrigin{PeerKey: remote.PeerKey, Claim: msg.OriginClaim{Namespace: remote.Namespace, Application: r.Actor.Application, ProgramLabel: remote.ProgramLabel, ReturnContext: remote.ReturnContext}}
		h.ReplyReference = request.ReplyReference
	}
	if request.Kind == msg.KindQuestion {
		task := state.TaskState
		h.TaskState = &task
	}
	return msg.Message{Header: h, IdempotencyKey: request.IdempotencyKey, Body: request.Body}, nil
}

func (s *messageStore) acknowledge(ctx context.Context, ref messagePointer) error {
	return s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryDelivered, "")
}

// bodyPage receives the bounded set of records permitted at this operation's
// receiving decision point. Native ownership and current class are held by the
// outer receiver. No policy, enrollment or blocking wait runs under these locks.
// The persisted page exists before it can be replied, and only its cursor can
// acknowledge those exact records for this native occurrence.
func (s *messageStore) bodyPage(ctx context.Context, account, receiver, contextName, owner, after string, permitted map[string]string) msg.Page {
	page, _ := s.deliveryPage(ctx, account, receiver, contextName, owner, after, true, permitted, nil)
	return page
}

// deliveryPage also returns the incoming bodies the persisted page holds.
// The receiving Wait records its owner once it answers with the page
// (markAnswered). commit is set on a Wait's first read only: a reread inside
// the same Wait never commits a page that Wait has not answered.
func (s *messageStore) deliveryPage(ctx context.Context, account, receiver, contextName, owner, after string, commit bool, permitted map[string]string, outgoing []messageEventRef) (msg.Page, []messagePointer) {
	return s.deliveryRun(ctx, account, receiver, contextName, owner, after, commit, permitted, outgoing, nil, nil)
}

// deliveryRun is deliveryPage for one turn. levels holds each incoming
// message's tool level by record key, true for full tools; a message it does
// not name reads as reply-only. With only set, the page holds the incoming
// messages of that level in arrival order and goes on past the others, which
// stay unread and unacknowledged at their place in the inbox. With only nil
// the page holds every level. Delivery reports and state events carry no
// level. Each pointer is acknowledged by itself, by the page that showed it,
// so a message left out of one page is read by a later one.
func (s *messageStore) deliveryRun(ctx context.Context, account, receiver, contextName, owner, after string, commit bool, permitted map[string]string, outgoing []messageEventRef, levels map[string]bool, only *bool) (msg.Page, []messagePointer) {
	programs, err := s.inboxPrograms(ctx, account, receiver, contextName)
	if err != nil {
		return msg.Page{Outcome: msg.OutcomeUnavailable, Messages: []msg.Message{}, Headers: []msg.Header{}}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	page := msg.Page{Outcome: msg.OutcomeUnknown, Messages: []msg.Message{}, Headers: []msg.Header{}}
	var handed []messagePointer // incoming bodies on the persisted page
	path := s.deliveryPath(account, receiver, contextName)
	err = cas.ChangeLimitContext(ctx, path, messageDeliveryLimit, func(raw []byte) ([]byte, error) {
		d, err := readMessageDelivery(raw)
		if err != nil {
			return nil, err
		}
		fresh, err := s.deliveryFresh(ctx, programs, account, contextName, outgoing)
		if err != nil {
			return nil, err
		}
		// A body cursor lives as long as its inbox (architect ruling
		// 2026-11-28, 3): inbox renewal, helper re-admission and runtime
		// restart keep the live page, its earlier cursors and the
		// acknowledged positions. The caller is the verified current owner.
		// Its process read every page it was answered with: this Wait
		// commits them whatever after says, each exactly as it was shown.
		if commit {
			process := messageOwnerProcessOf(owner)
			kept := make([]messageEarlierCursor, 0, len(d.Earlier))
			for _, earlier := range d.Earlier {
				if earlier.Owner == "" || messageOwnerProcessOf(earlier.Owner) != process {
					kept = append(kept, earlier)
					continue
				}
				if err := s.acknowledgePointers(ctx, account, receiver, contextName, messageShownPointers(earlier, d.Pointers, fresh)); err != nil {
					return nil, err
				}
				d.noteAcked(earlier.Cursor)
			}
			d.Earlier = kept
			if len(messageDeliveryRead(d, process)) > 0 {
				after = d.Cursor
			}
		}
		unknown := false
		if after != "" {
			earlier := slices.IndexFunc(d.Earlier, func(e messageEarlierCursor) bool { return e.Cursor == after })
			switch {
			case after == d.Cursor:
				// The live cursor acknowledges the whole live page.
				if err := s.acknowledgeShown(ctx, account, receiver, contextName, &d, after, d.Pointers); err != nil {
					return nil, err
				}
			case earlier >= 0:
				// An earlier cursor acknowledges exactly what it showed; the
				// live page stays.
				if err := s.acknowledgePointers(ctx, account, receiver, contextName, messageShownPointers(d.Earlier[earlier], d.Pointers, fresh)); err != nil {
					return nil, err
				}
				d.Earlier = slices.Delete(d.Earlier, earlier, earlier+1)
				d.noteAcked(after)
			case after != d.LastAck && !slices.Contains(d.Acked, after):
				// An unknown cursor answers gap with the live page: the
				// unacknowledged messages under that page's cursor. It
				// acknowledges nothing (ruling 2026-11-28, 5).
				unknown = true
			}
		}
		// A replayed page must not hide a newer eligible body. The live page's
		// records come first, then the newer ones.
		refs := fresh
		if d.Cursor != "" {
			live := map[string]bool{}
			for _, ref := range d.Pointers {
				live[messagePointerIdentity(ref)] = true
			}
			refs = append([]messagePointer{}, d.Pointers...)
			for _, ref := range fresh {
				if !live[messagePointerIdentity(ref)] {
					refs = append(refs, ref)
				}
			}
		}
		selected := make([]messagePointer, 0, 10)
		seenMessages := map[string]bool{}
		for _, ref := range refs {
			if permitted[ref.Key] != ref.Token {
				continue
			}
			if ref.DeliveryReport != "" {
				live, err := s.deliveryReportPending(ctx, messageActor{Account: account, Program: receiver, Context: contextName}, messageEventRef{Key: ref.Key, Token: ref.Token, Change: ref.EventChange, Version: ref.EventVersion, ExpiresUnixMs: ref.ExpiresUnixMs, AcceptedAt: ref.AcceptedAt, DeliveryReport: ref.DeliveryReport})
				if err != nil {
					return nil, err
				}
				if !live {
					continue
				}
				h, err := decodeRetainedMessageHeader([]byte(ref.DeliveryReport))
				if err != nil {
					return nil, err
				}
				identity := ref.EventChange
				if !seenMessages[identity] {
					page.Messages = append(page.Messages, msg.Message{Header: *h, Body: messageDeliveryReportBody(h), IdempotencyKey: ref.EventChange})
					seenMessages[identity] = true
				}
				selected = append(selected, ref)
				if len(selected) == 10 {
					break
				}
				continue
			}
			r, err := s.readRecord(ctx, ref.Key)
			if err != nil {
				return nil, err
			}
			if r == nil || r.Token != ref.Token || r.ExpiresUnixMs <= s.now().UnixMilli() {
				continue
			}
			state, err := s.currentState(ctx, ref.Key, r)
			if err != nil {
				return nil, err
			}
			request, err := decodeRetainedMessageRequest(r.Spec)
			if err != nil || r.Actor.Account != account {
				return nil, errors.New("messages: delivery routing mismatch")
			}
			if ref.EventVersion > 0 {
				actor := messageActor{Account: account, Program: receiver, Context: contextName}
				ready, err := s.checkScopedEvent(ctx, messageEventRef{Key: ref.Key, Token: ref.Token, Change: ref.EventChange, Version: ref.EventVersion, ExpiresUnixMs: ref.ExpiresUnixMs}, &actor)
				if err != nil {
					return nil, err
				}
				if ready != messageEventReady {
					continue
				}
			} else if r.Acked || r.Refused || state.Refused || state.Held {
				continue
			} else if !slices.ContainsFunc(programs, func(p string) bool { return p == r.Receiver || identity.SameSubjectProgram(p, r.Receiver) }) || request.Context != contextName {
				return nil, errors.New("messages: body routing mismatch")
			} else if only != nil && levels[ref.Key] != *only {
				// A message of another level waits for a turn of its own level.
				continue
			} else if launcher, err := s.recordToLauncherChat(ctx, ref.Key, r, request); err != nil {
				// This message waits for a later page; the others go.
				log.Printf("messages: the launcher marker of %s did not read, so it waits: %v", r.ID, err)
				continue
			} else if launcher {
				if _, err := s.launcherDeliveryTarget(ctx, account, receiver, contextName); errors.Is(err, errMessageChatRetired) {
					continue
				} else if err != nil {
					return nil, err
				}
			}
			view, err := messageRecordView(r, state)
			if err != nil {
				return nil, err
			}
			if !seenMessages[r.ID] {
				page.Messages = append(page.Messages, view)
				seenMessages[r.ID] = true
			}
			selected = append(selected, ref)
			if len(selected) == 10 {
				break
			}
		}
		// A live page never changes under its cursor. A page that grew or
		// shrank on replay gets a fresh cursor; the replayed one, and the
		// process it was answered to, keep acknowledging exactly what it
		// showed. The oldest earlier cursor retires past the page bound and
		// answers gap, which reopens and replays.
		if d.Cursor != "" && !messageSamePointers(d.Pointers, selected) {
			d.retireLive()
		}
		if len(selected) == 0 {
			d.Cursor, d.Pointers, d.Owner = "", []messagePointer{}, ""
		} else {
			if d.Cursor == "" {
				d.Cursor, err = applicationToken()
				if err != nil {
					return nil, err
				}
				// A new page is unread until a Wait answers it.
				d.Owner = ""
			}
			d.Pointers = selected
		}
		handed = handed[:0]
		for _, ref := range selected {
			if ref.EventVersion == 0 && ref.DeliveryReport == "" {
				handed = append(handed, ref)
			}
		}
		page.Outcome, page.Cursor = msg.OutcomePage, d.Cursor
		if unknown {
			page.Outcome = msg.OutcomeGap
		}
		if err = s.at("before_delivery_page"); err != nil {
			return nil, err
		}
		// The oldest earlier cursors retire first when the file would
		// exceed its bound; a retired cursor answers gap.
		out, err := json.Marshal(d)
		for err == nil && len(out) > messageDeliveryLimit && len(d.Earlier) > 0 {
			d.Earlier = d.Earlier[1:]
			out, err = json.Marshal(d)
		}
		return out, err
	})
	if err != nil || s.at("delivery_page_persisted") != nil {
		return msg.Page{Outcome: msg.OutcomeUnknown, Messages: []msg.Message{}, Headers: []msg.Header{}}, nil
	}
	if after != "" && page.Outcome == msg.OutcomePage {
		s.advance()
	}
	return page, handed
}

// deliveryFresh is what an inbox holds for a page: its queues' incoming
// pointers and the outgoing reports, interleaved, so each read makes
// progress on both, also when an incoming queue is continuously
// replenished. The caller holds s.mu.
func (s *messageStore) deliveryFresh(ctx context.Context, programs []string, account, contextName string, outgoing []messageEventRef) ([]messagePointer, error) {
	var q messageQueue
	for _, program := range programs {
		queueRaw, err := cas.ReadLimitContext(ctx, s.queuePath(account, program, contextName), 64<<10)
		if err != nil {
			return nil, err
		}
		read, err := readMessageQueue(queueRaw)
		if err != nil {
			return nil, err
		}
		q.Pointers = append(q.Pointers, read.Pointers...)
	}
	events := []messagePointer{}
	incomingKeys := map[string]bool{}
	for _, ref := range q.Pointers {
		incomingKeys[ref.Key+"\x00"+ref.Token] = true
	}
	for _, event := range outgoing {
		// The incoming pointer owns body ACK when the same question also
		// has a receiving state event.
		if event.DeliveryReport == "" && incomingKeys[event.Key+"\x00"+event.Token] {
			continue
		}
		events = append(events, messageEventPointer(event))
	}
	fresh := make([]messagePointer, 0, len(q.Pointers)+len(events))
	for i := 0; i < len(q.Pointers) || i < len(events); i++ {
		if i < len(q.Pointers) {
			fresh = append(fresh, q.Pointers[i])
		}
		if i < len(events) {
			fresh = append(fresh, events[i])
		}
	}
	return fresh, nil
}

// messageEventPointer is the page pointer of an outgoing state event or
// delivery report.
func messageEventPointer(event messageEventRef) messagePointer {
	return messagePointer{Key: event.Key, Token: event.Token, ExpiresUnixMs: event.ExpiresUnixMs, AcceptedAt: event.AcceptedAt, EventVersion: event.Version, EventChange: event.Change, DeliveryReport: event.DeliveryReport}
}

// messageShownPointers is what earlier showed, in its order, among the live
// page and the inbox's current pointers. A pointer the inbox no longer holds
// was acknowledged or ended and is left out.
func messageShownPointers(earlier messageEarlierCursor, live, fresh []messagePointer) []messagePointer {
	byID := map[string]messagePointer{}
	for _, refs := range [][]messagePointer{fresh, live} {
		for _, ref := range refs {
			byID[messagePointerIdentity(ref)] = ref
		}
	}
	shown := make([]messagePointer, 0, len(earlier.Shown))
	for _, id := range earlier.Shown {
		if ref, ok := byID[id]; ok {
			shown = append(shown, ref)
		}
	}
	return shown
}

// messageSamePointers reports whether two pages hold the same pointers.
func messageSamePointers(a, b []messagePointer) bool {
	if len(a) != len(b) {
		return false
	}
	ids := map[string]bool{}
	for _, ref := range a {
		ids[messagePointerIdentity(ref)] = true
	}
	for _, ref := range b {
		if !ids[messagePointerIdentity(ref)] {
			return false
		}
	}
	return true
}

// retireLive keeps the live page as an earlier cursor, with the process it
// was answered to, and leaves no live page.
func (d *messageDelivery) retireLive() {
	if d.Cursor != "" && len(d.Pointers) > 0 {
		ids := make([]string, 0, len(d.Pointers))
		for _, ref := range d.Pointers {
			ids = append(ids, messagePointerIdentity(ref))
		}
		d.Earlier = append(d.Earlier, messageEarlierCursor{Cursor: d.Cursor, Shown: ids, Owner: d.Owner})
		if len(d.Earlier) > 10 {
			d.Earlier = d.Earlier[len(d.Earlier)-10:]
		}
	}
	d.Cursor, d.Owner = "", ""
}

// noteAcked keeps cursor as an acknowledged position, a no-op when it comes
// again (architect ruling 2026-11-28, 5).
func (d *messageDelivery) noteAcked(cursor string) {
	d.LastAck = cursor
	d.Acked = append(slices.DeleteFunc(d.Acked, func(c string) bool { return c == cursor }), cursor)
	if len(d.Acked) > messageAckedCursors {
		d.Acked = d.Acked[len(d.Acked)-messageAckedCursors:]
	}
}

// answeredCursor is the cursor of the page a Wait answered to process last:
// the live page, or else the newest earlier page answered to it; empty when
// no page belongs to a Wait of process.
func (s *messageStore) answeredCursor(ctx context.Context, account, receiver, contextName, process string) string {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil {
		return ""
	}
	d, err := readMessageDelivery(raw)
	if err != nil {
		return ""
	}
	if len(messageDeliveryRead(d, process)) > 0 {
		return d.Cursor
	}
	for i := len(d.Earlier) - 1; i >= 0; i-- {
		if d.Earlier[i].Owner != "" && messageOwnerProcessOf(d.Earlier[i].Owner) == process {
			return d.Earlier[i].Cursor
		}
	}
	return ""
}

// messageAnsweredShown is the identities of every page a Wait answered to a
// process for which answered reports true: the live page and the earlier
// pages it keeps for their processes.
func messageAnsweredShown(d messageDelivery, answered func(process string) bool) map[string]bool {
	shown := map[string]bool{}
	if d.Cursor != "" && d.Owner != "" && answered(messageOwnerProcessOf(d.Owner)) {
		for _, ref := range d.Pointers {
			shown[messagePointerIdentity(ref)] = true
		}
	}
	for _, earlier := range d.Earlier {
		if earlier.Owner != "" && answered(messageOwnerProcessOf(earlier.Owner)) {
			for _, id := range earlier.Shown {
				shown[id] = true
			}
		}
	}
	return shown
}

// commitTurnPage commits the live page a Wait answered to process under
// cursor, in one edit of the delivery file, with the acknowledge step a Wait
// of process runs. It reports false when the live page belongs to no Wait of
// process or carries another cursor.
func (s *messageStore) commitTurnPage(ctx context.Context, account, receiver, contextName, process, cursor string) (bool, error) {
	programs, err := s.inboxPrograms(ctx, account, receiver, contextName)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	committed := false
	err = cas.ChangeLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit, func(raw []byte) ([]byte, error) {
		committed = false
		d, err := readMessageDelivery(raw)
		if err != nil || raw == nil {
			return raw, err
		}
		if shown := messageDeliveryRead(d, process); len(shown) > 0 && d.Cursor == cursor {
			if err := s.acknowledgeShown(ctx, account, receiver, contextName, &d, d.Cursor, shown); err != nil {
				return nil, err
			}
			committed = true
			return json.Marshal(d)
		}
		// A page that changed on a replay after it was answered is kept as
		// an earlier cursor with its process, and commits as it was shown.
		earlier := slices.IndexFunc(d.Earlier, func(e messageEarlierCursor) bool {
			return e.Cursor == cursor && e.Owner != "" && messageOwnerProcessOf(e.Owner) == process
		})
		if earlier < 0 {
			return raw, nil
		}
		fresh, err := s.deliveryFresh(ctx, programs, account, contextName, nil)
		if err != nil {
			return nil, err
		}
		if err := s.acknowledgePointers(ctx, account, receiver, contextName, messageShownPointers(d.Earlier[earlier], d.Pointers, fresh)); err != nil {
			return nil, err
		}
		d.Earlier = slices.Delete(d.Earlier, earlier, earlier+1)
		d.noteAcked(cursor)
		committed = true
		return json.Marshal(d)
	})
	if errors.Is(err, cas.ErrNoValue) {
		return false, nil
	}
	return committed, err
}

// markAnswered records that a body Wait answered owner with the live page
// under cursor: that owner's process has read
// it, and its next Wait commits it. A page the Wait dropped stays unanswered
// and is offered again.
func (s *messageStore) markAnswered(ctx context.Context, account, receiver, contextName, cursor, owner string) {
	if cursor == "" || owner == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := cas.ChangeLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit, func(raw []byte) ([]byte, error) {
		d, err := readMessageDelivery(raw)
		if err != nil || raw == nil || d.Cursor != cursor || d.Owner == owner {
			return raw, err
		}
		d.Owner = owner
		return json.Marshal(d)
	})
	if err != nil && !errors.Is(err, cas.ErrNoValue) {
		log.Printf("messages: answered page not recorded: %T", err)
	}
}

// readOnNextWait is the identities of the pages the next Wait of process
// commits, for the header count: the same rule deliveryPage applies.
func (s *messageStore) readOnNextWait(ctx context.Context, account, receiver, contextName, process string) map[string]bool {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil {
		return nil
	}
	d, err := readMessageDelivery(raw)
	if err != nil {
		return nil
	}
	return messageAnsweredShown(d, func(p string) bool { return p == process })
}

// seenByLiveTurn is the identities of the pages a Wait answered to a process
// that still holds an inbox of this chat: a turn has seen them, so they wake
// nobody. A page
// whose process ended wakes the chat again.
func (s *messageStore) seenByLiveTurn(ctx context.Context, account, receiver, contextName string, live func(process string) bool) map[string]bool {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil || live == nil {
		return nil
	}
	d, err := readMessageDelivery(raw)
	if err != nil {
		return nil
	}
	return messageAnsweredShown(d, live)
}

// answeredOnLivePage reports that a Wait answered this acceptance to its
// receiving process on the chat's live page.
func (s *messageStore) answeredOnLivePage(ctx context.Context, account, receiver, contextName, key, token string) bool {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil {
		return false
	}
	d, err := readMessageDelivery(raw)
	if err != nil || d.Owner == "" {
		return false
	}
	for _, ref := range d.Pointers {
		if ref.Key == key && ref.Token == token && ref.EventVersion == 0 && ref.DeliveryReport == "" {
			return true
		}
	}
	return false
}

// messageOwnerProcessOf is the process part of a delivery owner.
func messageOwnerProcessOf(owner string) string {
	parts := strings.SplitN(owner, "/", 3)
	if len(parts) != 3 {
		return owner
	}
	return parts[2]
}

// acknowledgeShown commits shown, the pointers the live page under after
// showed, inside the caller's edit of the delivery file d: each entry is
// acknowledged, and d's live page ends with after kept as an acknowledged
// position. The earlier cursors of that page end with it; a page answered to
// another process stays until that process commits it. The caller holds
// s.mu. A Wait and the runtime's commit at the end of a woken turn share it.
func (s *messageStore) acknowledgeShown(ctx context.Context, account, receiver, contextName string, d *messageDelivery, after string, shown []messagePointer) error {
	if err := s.acknowledgePointers(ctx, account, receiver, contextName, shown); err != nil {
		return err
	}
	d.Cursor, d.Pointers, d.Owner = "", []messagePointer{}, ""
	d.Earlier = slices.DeleteFunc(d.Earlier, func(e messageEarlierCursor) bool { return e.Owner == "" || e.Cursor == after })
	d.noteAcked(after)
	return nil
}

// acknowledgePointers acknowledges each pointer a page showed, each by
// itself. The caller holds s.mu.
func (s *messageStore) acknowledgePointers(ctx context.Context, account, receiver, contextName string, shown []messagePointer) error {
	var err error
	// An entry that expired since its page was read is skipped;
	// collection may have replaced its body with a tombstone
	// already. The page's other entries are acknowledged (ruling
	// 2026-11-28, 4).
	for _, ref := range shown {
		if ref.ExpiresUnixMs <= s.now().UnixMilli() {
			continue
		}
		if ref.DeliveryReport != "" {
			if err := s.observeDeliveryReport(ctx, messageActor{Account: account, Program: receiver, Context: contextName}, messageEventRef{Key: ref.Key, Token: ref.Token, Change: ref.EventChange, Version: ref.EventVersion, ExpiresUnixMs: ref.ExpiresUnixMs, AcceptedAt: ref.AcceptedAt, DeliveryReport: ref.DeliveryReport}); err != nil {
				return err
			}
			continue
		}
		if ref.EventVersion > 0 {
			record, e := s.readRecord(ctx, ref.Key)
			if e != nil {
				return e
			}
			if record == nil || record.Token != ref.Token {
				return errors.New("messages: acknowledged event lost acceptance")
			}
			incoming, e := s.messageEventReceiverFor(ctx, record, messageActor{Account: account, Program: receiver, Context: contextName})
			if e != nil {
				return e
			}
			err = s.observeScopedEvent(ctx, messageEventRef{Key: ref.Key, Token: ref.Token, Change: ref.EventChange, Version: ref.EventVersion, ExpiresUnixMs: ref.ExpiresUnixMs}, incoming)
		} else {
			err = s.acknowledge(ctx, ref)
		}
		if err != nil {
			return err
		}
	}
	return s.at("records_acknowledged")
}
