package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		if !agentHex(ref.Key, 32) || ref.Token == "" {
			return d, errors.New("messages: invalid delivery pointer")
		}
	}
	for _, earlier := range d.Earlier {
		if earlier.Cursor == "" || earlier.Cursor == d.Cursor || len(earlier.Shown) == 0 || len(earlier.Shown) > 10 {
			return d, errors.New("messages: invalid earlier delivery cursor")
		}
		for _, id := range earlier.Shown {
			if !agentHex(id, 32) {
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
		// A body cursor lives as long as its inbox (architect ruling
		// 2026-11-28, 3): inbox renewal, helper re-admission and runtime
		// restart keep the live page, its earlier cursors and the
		// acknowledged positions. The caller is the verified current owner.
		// Its process read the live page it was answered with: this Wait
		// commits that page whatever after says.
		if commit && len(messageDeliveryRead(d, messageOwnerProcessOf(owner))) > 0 {
			after = d.Cursor
		}
		unknown := false
		if after != "" {
			// The live cursor acknowledges the whole page. An earlier cursor of
			// a page that grew on replay acknowledges only what it showed.
			matched, shown := after == d.Cursor, d.Pointers
			for _, earlier := range d.Earlier {
				if after != earlier.Cursor {
					continue
				}
				matched, shown = true, []messagePointer{}
				ids := map[string]bool{}
				for _, id := range earlier.Shown {
					ids[id] = true
				}
				for _, ref := range d.Pointers {
					if ids[messagePointerIdentity(ref)] {
						shown = append(shown, ref)
					}
				}
			}
			if matched {
				if err := s.acknowledgeShown(ctx, account, receiver, contextName, &d, after, shown); err != nil {
					return nil, err
				}
			} else if after != d.LastAck && !slices.Contains(d.Acked, after) {
				// An unknown cursor answers gap with the live page: the
				// unacknowledged messages under that page's cursor. It
				// acknowledges nothing (ruling 2026-11-28, 5).
				unknown = true
			}
		}
		// A replayed page must not hide a newer eligible body. The live page's
		// records come first; newer ones extend it under a fresh cursor while
		// the replayed cursor still acknowledges exactly what it showed.
		for scan := 0; scan < 2; scan++ {
			refs := d.Pointers
			{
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
					ref := messagePointer{Key: event.Key, Token: event.Token, ExpiresUnixMs: event.ExpiresUnixMs, AcceptedAt: event.AcceptedAt, EventVersion: event.Version, EventChange: event.Change, DeliveryReport: event.DeliveryReport}
					// The incoming pointer owns body ACK when the same question
					// also has a receiving state event.
					if event.DeliveryReport == "" && incomingKeys[event.Key+"\x00"+event.Token] {
						continue
					}
					events = append(events, ref)
				}
				// Each read makes progress on incoming bodies and outgoing reports,
				// including when an incoming queue is continuously replenished.
				fresh := make([]messagePointer, 0, len(q.Pointers)+len(outgoing))
				for i := 0; i < len(q.Pointers) || i < len(events); i++ {
					if i < len(q.Pointers) {
						fresh = append(fresh, q.Pointers[i])
					}
					if i < len(events) {
						fresh = append(fresh, events[i])
					}
				}
				if d.Cursor == "" {
					refs = fresh
				} else {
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
			if len(selected) == 0 {
				d.Owner = ""
				if d.Cursor != "" {
					d.Cursor, d.Pointers, d.Earlier = "", []messagePointer{}, nil
					continue
				}
				d.Cursor, d.Pointers, d.Earlier = "", []messagePointer{}, nil
			} else {
				if d.Cursor != "" {
					shown := map[string]bool{}
					ids := make([]string, 0, len(d.Pointers))
					for _, ref := range d.Pointers {
						shown[messagePointerIdentity(ref)] = true
						ids = append(ids, messagePointerIdentity(ref))
					}
					grew := false
					for _, ref := range selected {
						grew = grew || !shown[messagePointerIdentity(ref)]
					}
					if grew {
						// The replayed cursor stays valid for what it showed. The
						// oldest earlier cursor retires past the page bound and
						// answers gap, which reopens and replays.
						d.Earlier = append(d.Earlier, messageEarlierCursor{Cursor: d.Cursor, Shown: ids})
						if len(d.Earlier) > 10 {
							d.Earlier = d.Earlier[len(d.Earlier)-10:]
						}
						d.Cursor = ""
					}
				}
				if d.Cursor == "" {
					d.Cursor, err = applicationToken()
					if err != nil {
						return nil, err
					}
					// A new or grown page is unread until a Wait answers it.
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
		}
		return nil, errors.New("messages: delivery refresh did not settle")
	})
	if err != nil || s.at("delivery_page_persisted") != nil {
		return msg.Page{Outcome: msg.OutcomeUnknown, Messages: []msg.Message{}, Headers: []msg.Header{}}, nil
	}
	if after != "" && page.Outcome == msg.OutcomePage {
		s.advance()
	}
	return page, handed
}

// answeredCursor is the cursor of the live page a Wait answered to process,
// or empty when the live page belongs to no Wait of process.
func (s *messageStore) answeredCursor(ctx context.Context, account, receiver, contextName, process string) string {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil {
		return ""
	}
	d, err := readMessageDelivery(raw)
	if err != nil || len(messageDeliveryRead(d, process)) == 0 {
		return ""
	}
	return d.Cursor
}

// commitTurnPage commits the live page a Wait answered to process under
// cursor, in one edit of the delivery file, with the acknowledge step a Wait
// of process runs. It reports false when the live page belongs to no Wait of
// process or carries another cursor.
func (s *messageStore) commitTurnPage(ctx context.Context, account, receiver, contextName, process, cursor string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	committed := false
	err := cas.ChangeLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit, func(raw []byte) ([]byte, error) {
		committed = false
		d, err := readMessageDelivery(raw)
		if err != nil || raw == nil {
			return raw, err
		}
		shown := messageDeliveryRead(d, process)
		if len(shown) == 0 || d.Cursor != cursor {
			return raw, nil
		}
		if err := s.acknowledgeShown(ctx, account, receiver, contextName, &d, d.Cursor, shown); err != nil {
			return nil, err
		}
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

// readOnNextWait is the live page the next Wait of process commits, for the
// header count: the same rule deliveryPage applies.
func (s *messageStore) readOnNextWait(ctx context.Context, account, receiver, contextName, process string) map[string]bool {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil {
		return nil
	}
	d, err := readMessageDelivery(raw)
	if err != nil {
		return nil
	}
	read := map[string]bool{}
	for _, ref := range messageDeliveryRead(d, process) {
		read[ref.Key+"\x00"+ref.Token+"\x00"+ref.DeliveryReport] = true
	}
	return read
}

// seenByLiveTurn is the live page a Wait answered to a process that still
// holds an inbox of this chat: a turn has seen it, so it wakes nobody. A page
// whose process ended wakes the chat again.
func (s *messageStore) seenByLiveTurn(ctx context.Context, account, receiver, contextName string, live func(process string) bool) map[string]bool {
	raw, err := cas.ReadLimitContext(ctx, s.deliveryPath(account, receiver, contextName), messageDeliveryLimit)
	if err != nil || raw == nil || live == nil {
		return nil
	}
	d, err := readMessageDelivery(raw)
	if err != nil || d.Cursor == "" || d.Owner == "" || !live(messageOwnerProcessOf(d.Owner)) {
		return nil
	}
	seen := map[string]bool{}
	for _, ref := range d.Pointers {
		seen[ref.Key+"\x00"+ref.Token+"\x00"+ref.DeliveryReport] = true
	}
	return seen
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

// acknowledgeShown commits shown, the pointers a page under cursor after
// showed, inside the caller's edit of the delivery file d: each entry is
// acknowledged, and d's live page ends with after kept as an acknowledged
// position. The caller holds s.mu. A Wait and the runtime's commit at the
// end of a woken turn share it.
func (s *messageStore) acknowledgeShown(ctx context.Context, account, receiver, contextName string, d *messageDelivery, after string, shown []messagePointer) error {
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
	if err = s.at("records_acknowledged"); err != nil {
		return err
	}
	d.LastAck, d.Cursor, d.Pointers, d.Earlier, d.Owner = after, "", []messagePointer{}, nil, ""
	d.Acked = append(slices.DeleteFunc(d.Acked, func(c string) bool { return c == after }), after)
	if len(d.Acked) > messageAckedCursors {
		d.Acked = d.Acked[len(d.Acked)-messageAckedCursors:]
	}
	return nil
}
