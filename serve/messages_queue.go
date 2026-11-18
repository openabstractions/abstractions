package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
)

type messageQueue struct {
	Profile  string
	Pointers []messagePointer
}

func (s *messageStore) queuePath(account, receiver, contextName string) string {
	return filepath.Join(s.dir, "queues", messageDigest(account+"\x00"+receiver+"\x00"+contextName)+".json")
}

// heldQueuePath is the receiving chat's file of messages held for the
// person's permission. A held message moves to the chat's queue when the
// person allows it, and its queue keeps at most 50 messages.
func (s *messageStore) heldQueuePath(account, receiver, contextName string) string {
	return filepath.Join(s.dir, "queues", messageDigest(account+"\x00"+receiver+"\x00"+contextName)+"-held.json")
}

func readMessageQueue(raw []byte) (messageQueue, error) {
	q := messageQueue{Profile: "messages-queue@1", Pointers: []messagePointer{}}
	if raw == nil {
		return q, nil
	}
	if err := messageStoredJSON(raw, &q); err != nil || q.Profile != "messages-queue@1" || q.Pointers == nil || len(q.Pointers) > 50 {
		return q, errors.New("messages: invalid inbox queue")
	}
	for _, ref := range q.Pointers {
		if !oasetup.AgentHex(ref.Key, 32) || ref.Token == "" || ref.Alias {
			return q, errors.New("messages: invalid inbox pointer")
		}
	}
	return q, nil
}

// acceptanceQueueVisible proves the occurrence the existing readers can see.
// A pending queue pointer is readable once its exact canonical record exists.
// Queue recovery still owns promotion. This check only publishes an edge.
func (s *messageStore) acceptanceQueueVisible(ctx context.Context, key string, record *messageRecord) (bool, error) {
	if record.Profile != "messages-record@1" || record.Control || record.Acked || record.Refused || record.Lost ||
		record.ExpiresUnixMs <= s.now().UnixMilli() {
		return false, nil
	}
	request, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil {
		return false, err
	}
	paths := []string{s.queuePath(record.Actor.Account, record.Receiver, request.Context)}
	if record.Held {
		paths = append(paths, s.heldQueuePath(record.Actor.Account, record.Receiver, request.Context))
	}
	var pointers []messagePointer
	for _, path := range paths {
		raw, err := cas.ReadLimitContext(ctx, path, 64<<10)
		if err != nil {
			return false, err
		}
		q, err := readMessageQueue(raw)
		if err != nil {
			return false, err
		}
		pointers = append(pointers, q.Pointers...)
	}
	for _, ref := range pointers {
		if !ref.Queued || ref.Expired || ref.Key != key || ref.Token != record.Token || ref.ID != record.ID ||
			ref.Context != request.Context || ref.AcceptedAt != record.AcceptedAt || ref.ExpiresUnixMs != record.ExpiresUnixMs {
			continue
		}
		current, currentKey, err := s.readByID(ctx, ref.ID)
		if err != nil || current == nil {
			return false, err
		}
		return currentKey == key && current.Token == ref.Token && !current.Alias && !current.Acked &&
			!current.Refused && !current.Lost && current.Actor.Account == record.Actor.Account &&
			current.Receiver == record.Receiver && bytes.Equal(current.Spec, record.Spec), nil
	}
	return false, nil
}

func (s *messageStore) recoverQueue(ctx context.Context, q *messageQueue) error {
	out := q.Pointers[:0]
	for _, ref := range q.Pointers {
		if _, running := s.accepting.Load(ref.Token); ref.Pending && running {
			// An acceptance of this runtime is between its reservation and
			// its publication; it publishes or removes the pointer itself.
			out = append(out, ref)
			continue
		}
		r, err := s.recordForPointer(ctx, ref)
		if err != nil {
			return err
		}
		if r == nil || r.Token != ref.Token {
			if ref.Pending || ref.ExpiresUnixMs <= s.now().UnixMilli() {
				if ref.Pending {
					slog.Warn("messages: queue drops a pending reservation", "pid", os.Getpid(), "store", fmt.Sprintf("%p", s), "token", shortToken(ref.Token))
				}
				continue
			}
			return errors.New("messages: inbox lost canonical acceptance")
		}
		if r.Lost || r.Alias || r.Acked || r.Refused || r.ExpiresUnixMs <= s.now().UnixMilli() {
			continue
		}
		state, err := s.currentState(ctx, ref.Key, r)
		if err != nil {
			if errors.Is(err, errMessageStateInvalid) {
				if err := s.finishDelivery(ctx, ref.Key, ref.Token, msg.DeliveryUndelivered, msg.UndeliveredReasonLost); err != nil {
					return err
				}
				continue
			}
			return err
		}
		if state.Refused {
			continue
		}
		ref.Pending = false
		out = append(out, ref)
	}
	q.Pointers = out
	return nil
}

func (s *messageStore) reserveQueue(ctx context.Context, actor messageActor, receiver string, ref messagePointer, held bool) (bool, error) {
	reserved := false
	path := s.queuePath(actor.Account, receiver, ref.Context)
	if held {
		path = s.heldQueuePath(actor.Account, receiver, ref.Context)
	}
	err := cas.ChangeLimitContext(ctx, path, 64<<10, func(raw []byte) ([]byte, error) {
		q, err := readMessageQueue(raw)
		if err != nil {
			return nil, err
		}
		if err = s.recoverQueue(ctx, &q); err != nil {
			return nil, err
		}
		if len(q.Pointers) < 50 {
			q.Pointers = append(q.Pointers, ref)
			reserved = true
		}
		return json.Marshal(q)
	})
	return reserved, err
}

// Lock order: pair -> queue -> expiry head/page -> canonical record. Neither
// queue reads nor expiry cleanup acquire a pair lock. The short publication
// callback performs no policy/enrollment lookup or blocking observation.
func (s *messageStore) publishQueue(ctx context.Context, actor messageActor, receiver string, ref messagePointer, held, launcherTarget bool, publish func() error) error {
	path := s.queuePath(actor.Account, receiver, ref.Context)
	if held {
		path = s.heldQueuePath(actor.Account, receiver, ref.Context)
	}
	return cas.ChangeLimitContext(ctx, path, 64<<10, func(raw []byte) ([]byte, error) {
		if launcherTarget {
			if _, err := s.launcherDeliveryTarget(ctx, actor.Account, receiver, ref.Context); err != nil {
				return nil, err
			}
		}
		q, err := readMessageQueue(raw)
		if err != nil {
			return nil, err
		}
		for i := range q.Pointers {
			if q.Pointers[i].Token == ref.Token && q.Pointers[i].Pending {
				if err = publish(); err != nil {
					return nil, err
				}
				q.Pointers[i].Pending = false
				return json.Marshal(q)
			}
		}
		if _, retired := s.retiredAccepting.Load(ref.Token); retired {
			return nil, errMessageChatRetired
		}
		s.logLostReservation(path, raw, len(q.Pointers), ref.Token)
		return nil, errors.New("messages: queue reservation reconciled before publication")
	})
}

// heldCandidates lists the receiving chat's messages held for the person's
// permission.
func (s *messageStore) heldCandidates(ctx context.Context, account, receiver, contextName string) ([]messagePointer, error) {
	programs, err := s.inboxPrograms(ctx, account, receiver, contextName)
	if err != nil {
		return nil, err
	}
	var pointers []messagePointer
	for _, program := range programs {
		raw, err := cas.ReadLimitContext(ctx, s.heldQueuePath(account, program, contextName), 64<<10)
		if err != nil {
			return nil, err
		}
		if raw == nil {
			continue
		}
		q, err := readMessageQueue(raw)
		if err != nil {
			return nil, err
		}
		pointers = append(pointers, q.Pointers...)
	}
	return pointers, nil
}

// moveReleasedQueue moves a message the person allowed from its receiving
// chat's held file to the chat's queue. A full queue leaves it held there
// until a later pass finds room; a message already in the queue is only
// removed from the held file.
func (s *messageStore) moveReleasedQueue(ctx context.Context, key string, record *messageRecord, request *msg.SendRequest) error {
	heldPath := s.heldQueuePath(record.Actor.Account, record.Receiver, request.Context)
	raw, err := cas.ReadLimitContext(ctx, heldPath, 64<<10)
	if err != nil || raw == nil {
		return err
	}
	held, err := readMessageQueue(raw)
	if err != nil {
		return err
	}
	var ref *messagePointer
	for i := range held.Pointers {
		if held.Pointers[i].Key == key && held.Pointers[i].Token == record.Token && !held.Pointers[i].Pending {
			ref = &held.Pointers[i]
		}
	}
	if ref == nil {
		return nil
	}
	moved := false
	err = cas.ChangeLimitContext(ctx, s.queuePath(record.Actor.Account, record.Receiver, request.Context), 64<<10, func(raw []byte) ([]byte, error) {
		q, err := readMessageQueue(raw)
		if err != nil {
			return nil, err
		}
		if err = s.recoverQueue(ctx, &q); err != nil {
			return nil, err
		}
		for _, p := range q.Pointers {
			if p.Key == key && p.Token == record.Token {
				moved = true
				return json.Marshal(q)
			}
		}
		if len(q.Pointers) < 50 {
			q.Pointers = append(q.Pointers, *ref)
			moved = true
		}
		return json.Marshal(q)
	})
	if err != nil || !moved {
		return err
	}
	s.advance()
	return cas.ChangeLimitContext(ctx, heldPath, 64<<10, func(raw []byte) ([]byte, error) {
		q, err := readMessageQueue(raw)
		if err != nil || raw == nil {
			return raw, err
		}
		out := q.Pointers[:0]
		for _, p := range q.Pointers {
			if p.Key != key || p.Token != record.Token {
				out = append(out, p)
			}
		}
		q.Pointers = out
		return json.Marshal(q)
	})
}

// logLostReservation records what publishQueue found when its reservation
// was gone, and a second look at the queue file.
func (s *messageStore) logLostReservation(path string, raw []byte, pointers int, token string) {
	look := "absent"
	if info, err := os.Stat(path); err == nil {
		look = fmt.Sprintf("%d bytes, modified %s", info.Size(), info.ModTime().Format("15:04:05.000000"))
	} else if !errors.Is(err, os.ErrNotExist) {
		look = fmt.Sprintf("%T", err)
	}
	slog.Warn("messages: reservation gone at publication", "pid", os.Getpid(), "store", fmt.Sprintf("%p", s), "token", shortToken(token),
		"read_nil", raw == nil, "bytes", len(raw), "pointers", pointers, "file_now", look, "queue", filepath.Base(path))
}

// shortToken is the start of an acceptance token, enough to match log lines.
func shortToken(token string) string { return token[:min(6, len(token))] }
