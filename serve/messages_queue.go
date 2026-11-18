package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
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

func readMessageQueue(raw []byte) (messageQueue, error) {
	q := messageQueue{Profile: "messages-queue@1", Pointers: []messagePointer{}}
	if raw == nil {
		return q, nil
	}
	if err := messageStoredJSON(raw, &q); err != nil || q.Profile != "messages-queue@1" || q.Pointers == nil || len(q.Pointers) > 50 {
		return q, errors.New("messages: invalid inbox queue")
	}
	for _, ref := range q.Pointers {
		if !agentHex(ref.Key, 32) || ref.Token == "" || ref.Alias {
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
	raw, err := cas.ReadLimitContext(ctx, s.queuePath(record.Actor.Account, record.Receiver, request.Context), 64<<10)
	if err != nil {
		return false, err
	}
	q, err := readMessageQueue(raw)
	if err != nil {
		return false, err
	}
	for _, ref := range q.Pointers {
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
		r, err := s.recordForPointer(ctx, ref)
		if err != nil {
			return err
		}
		if r == nil || r.Token != ref.Token {
			if ref.Pending || ref.ExpiresUnixMs <= s.now().UnixMilli() {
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

func (s *messageStore) reserveQueue(ctx context.Context, actor messageActor, receiver string, ref messagePointer) (bool, error) {
	reserved := false
	err := cas.ChangeLimitContext(ctx, s.queuePath(actor.Account, receiver, ref.Context), 64<<10, func(raw []byte) ([]byte, error) {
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
func (s *messageStore) publishQueue(ctx context.Context, actor messageActor, receiver string, ref messagePointer, launcherTarget bool, publish func() error) error {
	return cas.ChangeLimitContext(ctx, s.queuePath(actor.Account, receiver, ref.Context), 64<<10, func(raw []byte) ([]byte, error) {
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
		return nil, errors.New("messages: queue reservation reconciled before publication")
	})
}
