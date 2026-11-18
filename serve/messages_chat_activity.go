package main

import (
	"strings"
	"sync"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// chatActivities holds, per application and inbox context, the newest
// activity the chat's retained native owner stated and the inbox instance
// that stated it. It lives in memory only; a closed inbox drops its row.
type chatActivities struct {
	mu   sync.Mutex
	rows map[string]chatActivity
	// askedPerson reports whether an open action approval names the chat
	// context as its asking chat; nil reads none.
	askedPerson func(contextName string) bool
}

type chatActivity struct {
	instance string
	activity msg.ChatActivity
}

func (c *chatActivities) state(application, contextName, instance string, activity msg.ChatActivity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rows == nil {
		c.rows = map[string]chatActivity{}
	}
	c.rows[application+"\x00"+contextName] = chatActivity{instance: instance, activity: activity}
}

// endInstance removes the chat's row when instance stated it: its inbox
// closed.
func (c *chatActivities) endInstance(application, contextName, instance string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := application + "\x00" + contextName
	if got, ok := c.rows[key]; ok && got.instance == instance {
		delete(c.rows, key)
	}
}

// of is the chat's stated activity, nil when none is held. program is the
// registered app resource app:<name>.
func (c *chatActivities) of(program, contextName string) *msg.ChatActivity {
	if c == nil {
		return nil
	}
	application, ok := strings.CutPrefix(program, "app:")
	if !ok {
		return nil
	}
	c.mu.Lock()
	row, ok := c.rows[application+"\x00"+contextName]
	asked := c.askedPerson
	c.mu.Unlock()
	if !ok {
		return nil
	}
	activity := row.activity
	if activity != msg.ChatActivityWaitingForPerson && asked != nil && asked(contextName) {
		activity = msg.ChatActivityWaitingForPerson
	}
	return &activity
}

// askPerson sets how an open action approval of a chat is read.
func (c *chatActivities) askPerson(asked func(contextName string) bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.askedPerson = asked
}

// approvalAsksPerson reports whether a waiting action approval names
// contextName as its asking chat. The runtime admitted each approval only
// for an open chat of the asking program, and a chat context names one chat.
// An unreadable book reads none.
func approvalAsksPerson(questions *runtimeAsks, now func() time.Time) func(string) bool {
	return func(contextName string) bool {
		if questions == nil || questions.book == nil {
			return false
		}
		waiting, _, err := questions.book.ActionApprovals()
		if err != nil {
			return false
		}
		at := now().UnixMilli()
		for _, c := range waiting {
			if c.Action != nil && c.Action.Context == contextName && c.Record.Request.PendingUntilMs > at {
				return true
			}
		}
		return false
	}
}

// TurnActivity records what the exact chat admitted by the retained native
// inbox is doing now. It grants, acknowledges and wakes nothing. A chat
// that states idle while a question that woke it is unanswered tells the
// asking chat.
func (r *messagesReceiver) TurnActivity(instance, sourceContext string, activity msg.ChatActivity) (msg.TurnWakeResult, error) {
	if r.remote != nil || r.call == nil || r.selectedPeer != "" {
		return msg.TurnWakeResult{Outcome: msg.OutcomeForbidden}, nil
	}
	if r.host == nil || r.host.directory == nil {
		return msg.TurnWakeResult{Outcome: msg.OutcomeUnavailable}, nil
	}
	switch activity {
	case msg.ChatActivityIdle, msg.ChatActivityBusy, msg.ChatActivityWaitingForPerson:
	default:
		return msg.TurnWakeResult{Outcome: msg.OutcomeInvalid}, nil
	}
	actor, _, _, ok := r.owner(instance, sourceContext)
	if !ok {
		return msg.TurnWakeResult{Outcome: msg.OutcomeForbidden}, nil
	}
	r.host.directory.chatActivities.state(actor.Application, actor.Context, instance, activity)
	if activity == msg.ChatActivityIdle {
		r.endedUnanswered(actor)
	}
	return msg.TurnWakeResult{Outcome: msg.OutcomePage}, nil
}
