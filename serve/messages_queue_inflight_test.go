package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A queue recovery that runs while a send is between its queue reservation
// and its publication, as a released held message's move does, keeps that
// reservation: the send is accepted.
func TestQueueRecoveryKeepsAReservationBeingPublished(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	request.Kind = msg.KindQuestion
	request.AnswerByUnixMs = request.ExpiresUnixMs
	recovered := false
	s.boundary = func(at string) error {
		if at != "reserved" || recovered {
			return nil
		}
		recovered = true
		return cas.ChangeLimitContext(ctx, s.queuePath(actor.Account, "native-claude", request.Context), 64<<10, func(raw []byte) ([]byte, error) {
			q, err := readMessageQueue(raw)
			if err != nil {
				return nil, err
			}
			if err := s.recoverQueue(ctx, &q); err != nil {
				return nil, err
			}
			return json.Marshal(q)
		})
	}
	if out := s.accept(ctx, actor, "native-claude", request, false, ""); out.Outcome != msg.OutcomeSent || !recovered {
		t.Fatalf("a send whose reservation a recovery met: %+v (recovery ran %v)", out, recovered)
	}
}

// An acceptance that ends with an error between its reservation and its
// publication leaves its reservation to the next queue recovery, as a
// runtime that stopped there does.
func TestQueueRecoveryDropsTheReservationOfAnEndedAcceptance(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	request.Kind = msg.KindQuestion
	request.AnswerByUnixMs = request.ExpiresUnixMs
	s.boundary = func(at string) error {
		if at == "reserved" {
			return errors.New("inert crash")
		}
		return nil
	}
	if out := s.accept(ctx, actor, "native-claude", request, false, ""); out.Outcome != msg.OutcomeUnknown {
		t.Fatalf("the ended acceptance: %+v", out)
	}
	path := s.queuePath(actor.Account, "native-claude", request.Context)
	raw, err := cas.ReadLimitContext(ctx, path, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	q, err := readMessageQueue(raw)
	if err != nil || len(q.Pointers) != 1 || !q.Pointers[0].Pending {
		t.Fatalf("the reservation before recovery: %+v %v", q, err)
	}
	if err := s.recoverQueue(ctx, &q); err != nil || len(q.Pointers) != 0 {
		t.Fatalf("recovery kept the ended acceptance's reservation: %+v %v", q, err)
	}
}

// A chat retired while a send to it is between its queue reservation and
// its publication ends that send with a definite answer, and the retired
// queue keeps no reservation of it.
func TestRetiredChatAnswersASendBeingPublished(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	request.Kind = msg.KindQuestion
	request.AnswerByUnixMs = request.ExpiresUnixMs
	retired := false
	s.boundary = func(at string) error {
		if at != "reserved" || retired {
			return nil
		}
		retired = true
		return s.retireChatQueue(ctx, actor.Account, "native-claude", request.Context, msg.UndeliveredReasonContextClosed, func(string, *messageRecord, *msg.SendRequest) (bool, error) { return true, nil })
	}
	out := s.accept(ctx, actor, "native-claude", request, false, "")
	if !retired || out.Outcome != msg.OutcomeUnavailable || out.Reason != string(msg.UndeliveredReasonReceiverGone) {
		t.Fatalf("a send to a chat retired before its publication: %+v (retired %v)", out, retired)
	}
	raw, err := cas.ReadLimitContext(ctx, s.queuePath(actor.Account, "native-claude", request.Context), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	if q, err := readMessageQueue(raw); err != nil || len(q.Pointers) != 0 {
		t.Fatalf("the retired queue: %+v %v", q, err)
	}
}

// A pair recovery that runs while a send is between its pair reservation and
// its publication, as a woken start's charge on the same pair does, keeps
// that reservation: the send is accepted.
func TestPairRecoveryKeepsAReservationBeingPublished(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := context.Background()
	recovered := false
	s.boundary = func(at string) error {
		if at != "reserved" || recovered {
			return nil
		}
		recovered = true
		return cas.ChangeLimitContext(ctx, s.pairPath(actor, "native-claude"), messageIndexLimit, func(raw []byte) ([]byte, error) {
			p, err := readMessagePair(raw)
			if err != nil {
				return nil, err
			}
			if err := s.recoverPair(ctx, &p, s.now().UnixMilli()); err != nil {
				return nil, err
			}
			return json.Marshal(p)
		})
	}
	if out := s.accept(ctx, actor, "native-claude", request, false, ""); out.Outcome != msg.OutcomeSent || !recovered {
		t.Fatalf("a send whose pair reservation a recovery met: %+v (recovery ran %v)", out, recovered)
	}
}
