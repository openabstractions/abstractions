package main

import (
	"log"
	"sync"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The messages service's own record of a woken turn that ended with no
// reply to the question that woke it.
const (
	serviceEventMessages             = "abstraction.facade/messages"
	serviceEventStateEndedUnanswered = "ended_unanswered"
)

// wokenQuestions holds, per application and inbox context, the store key
// and token of the question whose wake started the chat's current turn.
type wokenQuestions struct {
	mu   sync.Mutex
	rows map[string]wokenQuestion
}

type wokenQuestion struct{ key, token string }

func (w *wokenQuestions) set(application, contextName string, q wokenQuestion) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.rows == nil {
		w.rows = map[string]wokenQuestion{}
	}
	w.rows[application+"\x00"+contextName] = q
}

func (w *wokenQuestions) take(application, contextName string) (wokenQuestion, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := application + "\x00" + contextName
	q, ok := w.rows[key]
	delete(w.rows, key)
	return q, ok
}

// noteWokenQuestion records the question wake started actor's turn, when
// the wake's record is a local question.
func (r *messagesReceiver) noteWokenQuestion(actor messageActor, wake string) {
	s := r.host.messages
	target, found := s.indexedWake(wake)
	if !found || target.notice || target.key == "" {
		return
	}
	r.host.directory.wokenQuestions.set(actor.Application, actor.Context, wokenQuestion{key: target.key, token: target.token})
}

// endedUnanswered tells the asking chat when actor's woken turn ended with
// its question unanswered: one ended_unanswered record of the messages
// service in the asking chat's inbox, which wakes it as a delivery report
// does. A later reply is the newer state the asking chat reads.
func (r *messagesReceiver) endedUnanswered(actor messageActor) {
	q, ok := r.host.directory.wokenQuestions.take(actor.Application, actor.Context)
	if !ok || r.host.messages == nil {
		return
	}
	s := r.host.messages
	record, err := s.readRecord(r.ctx, q.key)
	if err != nil || record == nil || record.Token != q.token || record.Actor.Remote != nil || record.Forward != nil || record.Alias || record.Control || record.Lost || record.ExpiresUnixMs <= s.now().UnixMilli() {
		return
	}
	request, err := decodeRetainedMessageRequest(record.Spec)
	if err != nil || request == nil || request.Kind != msg.KindQuestion {
		return
	}
	state, err := s.currentState(r.ctx, q.key, record)
	if err != nil || state.Refused || state.TaskState != msg.TaskStateSubmitted {
		return
	}
	if err := s.publishServiceEvent(r.ctx, messageDeliveryActor(record), request.To, msg.ServiceEvent{Service: serviceEventMessages, Subject: record.ID, State: serviceEventStateEndedUnanswered}); err != nil {
		r.reportMessageError("ended unanswered", err)
		return
	}
	log.Printf("messages: %s chat %s ended its turn without replying to question %s; its asker is told", actor.Application, actor.Context, record.ID)
}
