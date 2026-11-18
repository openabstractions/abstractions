package main

import (
	"context"
	"errors"
	"math"
	"path/filepath"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The services and states OpenAbstractions writes as records into a party's
// inbox.
const (
	serviceEventAsks           = "abstraction.asks"
	serviceEventStateWaiting   = "waiting"
	serviceEventStateAnswered  = "answered"
	serviceEventStateAllowed   = "allowed"
	serviceEventStateNotNow    = "not_now"
	serviceEventStateExpired   = "expired"
	serviceEventMessageIDLabel = "oa-event-"
)

// serviceEventWakes reports whether a service record starts a turn of the
// chat whose inbox holds it. An answer to the chat's own request wakes it.
// An approval record shows in the inbox only: the approval wake starts the
// turn of a waiting approval, an answered one is the chat's own act or
// another chat's, and an expired one asks nothing of the chat.
func serviceEventWakes(e *msg.ServiceEvent) bool {
	if e != nil && e.Service == serviceEventMessages && e.State == serviceEventStateInterrupt {
		return false
	}
	return e != nil && !(e.Service == serviceEventAsks && (e.State == serviceEventStateWaiting || e.State == serviceEventStateAnswered || e.State == serviceEventStateExpired))
}

// messageReportWakes reports whether a body-free report in an inbox
// projects a wake key: an undelivered or released report, an answer to the
// chat's own permission request, or a service record that wakes.
func messageReportWakes(h *msg.Header) bool {
	_, _, answer := permissionAnswerNotice(h)
	if answer {
		return true
	}
	if h.Event != nil {
		return serviceEventWakes(h.Event)
	}
	return h.Delivery != nil && (*h.Delivery == msg.DeliveryUndelivered || *h.Delivery == msg.DeliveryQueued)
}

// serviceEventValid reports whether e fits the record's field bounds.
func serviceEventValid(e msg.ServiceEvent) bool {
	bounded := func(s string, most int) bool {
		if s == "" || len(s) > most {
			return false
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				return false
			}
		}
		return true
	}
	return bounded(e.Service, 128) && bounded(e.Subject, 128) && bounded(e.State, 32)
}

// publishServiceEvent puts one service's record for actor's inbox. The
// inbox holds one record per service and subject: a newer state replaces
// the record in place and shows as unread again, and the same state again
// changes nothing. from is the app whose act the record is. A full event
// log drops the record and logs nothing more.
func (s *messageStore) publishServiceEvent(ctx context.Context, actor messageActor, from string, e msg.ServiceEvent) error {
	if s == nil || !serviceEventValid(e) {
		return nil
	}
	subject := e.Service + "\x00" + e.Subject
	key := messageDigest("service-event\x00" + subject)
	token := messageDigest("service-event-state\x00" + subject + "\x00" + e.State)[:48]
	contextName := actor.returnContext()
	h := msg.Header{
		MessageID:     serviceEventMessageIDLabel + messageDigest(subject + "\x00" + e.State)[:32],
		From:          from,
		FromContext:   contextName,
		To:            "app:" + actor.Application,
		Context:       contextName,
		Kind:          msg.KindNote,
		ContextID:     contextName,
		ExpiresUnixMs: math.MaxInt64,
		Delivery:      new(msg.DeliveryDelivered),
		Count:         new(int64(1)),
		Event:         &e,
	}
	ref := messageEventRef{Key: key, Token: token, Change: "delivery-" + token, Version: 1, ExpiresUnixMs: math.MaxInt64,
		AcceptedAt: s.now().UnixMilli(), DeliveryReport: string(msg.EncodeHeader(&h))}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	if err := s.recoverDeliveryEvent(ctx, actor); err != nil {
		return err
	}
	replaced, err := s.replaceServiceEvent(ctx, actor, ref)
	if err != nil || replaced {
		return err
	}
	if err := s.reserveMessageEvent(ctx, actor, ref, s.checkEvent); err != nil {
		if errors.Is(err, errMessageEventsFull) {
			return nil
		}
		return err
	}
	if err := s.publishMessageEvent(ctx, actor, ref, func() error { return nil }); err != nil {
		return err
	}
	s.advance()
	return nil
}

// replaceServiceEvent finds the record of ref's service and subject in
// actor's event log. The same state is found and kept; another state is
// replaced by ref. It reports whether the log holds ref afterwards.
func (s *messageStore) replaceServiceEvent(ctx context.Context, actor messageActor, ref messageEventRef) (bool, error) {
	dir := s.eventPath(actor)
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(dir, "head.json"), 4096)
	if err != nil {
		return false, err
	}
	head, err := readMessageEventHead(raw)
	if err != nil {
		return false, err
	}
	page := head.First
	for scans := 0; page != "" && scans < messageActorEventPages; scans++ {
		p, err := s.eventPage(ctx, dir, page)
		if err != nil {
			return false, err
		}
		for _, entry := range p.Entries {
			if entry.Pending || entry.Canceled || entry.Ref.Key != ref.Key {
				continue
			}
			if entry.Ref == ref {
				return true, nil
			}
			found := false
			if err := s.changeEventPage(ctx, dir, page, func(p *messageEventPage) error {
				for i, e := range p.Entries {
					if e.Ref == entry.Ref && !e.Pending && !e.Canceled {
						p.Entries[i].Ref = ref
						found = true
						return nil
					}
				}
				return nil
			}); err != nil {
				return false, err
			}
			if found {
				s.advance()
			}
			return found, nil
		}
		page = p.Next
	}
	return false, nil
}
