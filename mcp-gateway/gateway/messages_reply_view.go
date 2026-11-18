package gateway

import (
	"context"
	"errors"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A cold view owns only its current native body page and at most ten
// question IDs. The runtime commits a page at its reader's next Wait, so
// while the page holds unfinished work the view answers from the page it
// holds and reads nothing. A process that ends with unfinished work leaves
// the page unread, and the runtime offers it to the chat's next process.
// A question whose answer-by time has passed takes no reply, so it no
// longer holds the page.
type messagesReplyView struct {
	mu            sync.Mutex
	after, cursor string
	page          wire.Page
	questions     map[string]coldQuestionState
	blocked       bool
	now           func() time.Time // tests; nil is time.Now
}

type coldQuestionState uint8

const (
	coldQuestionPending coldQuestionState = iota
	coldQuestionSent
	coldQuestionUncertain
)

func (v *messagesReplyView) ready() bool {
	if v.blocked || v.cursor == "" {
		return false
	}
	now := time.Now
	if v.now != nil {
		now = v.now
	}
	closed := now().UnixMilli()
	for _, message := range v.page.Messages {
		h := message.Header
		if v.questions[h.MessageID] != coldQuestionSent && h.AnswerByUnixMs > closed {
			return false
		}
	}
	return true
}

func (v *messagesReplyView) wait(ctx context.Context, in MessagesWaitInput, read func(context.Context, MessagesWaitInput) (wire.Page, error)) (wire.Page, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.blocked {
		return wire.Page{}, errors.New("gateway: cold reply view cannot confirm non-question processing")
	}
	if v.cursor != "" && !v.ready() {
		// A model-supplied after never advances past unfinished cold work,
		// and a reread would commit it.
		return v.page, nil
	}
	if v.cursor != "" {
		v.after = v.cursor
	}
	in.After = v.after
	page, err := read(ctx, in)
	if err != nil || page.Outcome != wire.OutcomePage {
		return page, err
	}
	if len(page.Messages) > 10 || len(page.Cursor) > 256 {
		return wire.Page{}, errors.New("gateway: cold reply page exceeds native bounds")
	}
	questions := map[string]coldQuestionState{}
	blocked := false
	for _, message := range page.Messages {
		h := message.Header
		if h.Kind != wire.KindQuestion {
			blocked = true
			continue
		}
		if h.MessageID == "" {
			return wire.Page{}, errors.New("gateway: cold reply question missing ID")
		}
		state := v.questions[h.MessageID]
		// An uncertain Reply requires explicit identical reconciliation on
		// this connection. A later terminal hint cannot substitute for sent.
		if state != coldQuestionUncertain && h.Refused {
			state = coldQuestionSent
		}
		if state != coldQuestionUncertain && h.TaskState != nil {
			switch *h.TaskState {
			case wire.TaskStateCompleted, wire.TaskStateCanceled, wire.TaskStateFailed, wire.TaskStateRejected:
				state = coldQuestionSent
			}
		}
		questions[h.MessageID] = state
	}
	v.cursor, v.page, v.questions, v.blocked = page.Cursor, page, questions, blocked
	if blocked {
		return wire.Page{}, errors.New("gateway: cold reply view cannot confirm non-question processing")
	}
	return page, nil
}

func (v *messagesReplyView) reply(ctx context.Context, in MessagesReplyInput, send func(context.Context, MessagesReplyInput) (wire.SendResult, error)) (wire.SendResult, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	out, err := send(ctx, in)
	// question_closed is the runtime's word that the question was answered,
	// cancelled or is past its answer-by time, so it takes no reply here.
	if err == nil && (out.Outcome == wire.OutcomeSent || out.Outcome == wire.OutcomeForbidden && out.Reason == "question_closed") {
		if _, read := v.questions[in.MessageID]; read {
			v.questions[in.MessageID] = coldQuestionSent
		}
	} else if err != nil || out.Outcome == wire.OutcomeUnknown || out.Outcome == wire.OutcomeUnavailable {
		if state, read := v.questions[in.MessageID]; read && state != coldQuestionSent {
			v.questions[in.MessageID] = coldQuestionUncertain
		}
	}
	return out, err
}
