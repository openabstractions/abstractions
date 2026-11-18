package main

import (
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type messageLoopPairState struct {
	messageLoopPairIdentity
	Replies *int
	Stops   []messageLoopStop
}

type messageLoopSettingsPage struct {
	Revision string
	Replies  int
	Pairs    []messageLoopPairState
}

// These native service methods carry only the Panel's private settings and
// exact stopped generations. The owner checks each operation itself.
func (r *messagesReceiver) LoopsForPerson() (msg.LoopPage, error) {
	return r.LoopsForPersonWithCursor(nil)
}

func (r *messagesReceiver) LoopsForPersonWithCursor(cursor *string) (msg.LoopPage, error) {
	var after string
	if cursor != nil {
		after = *cursor
	}
	var page msg.LoopPage
	outcome := r.withMessageLoopPerson(func(check func() msg.Outcome) msg.Outcome {
		d := r.host.directory
		pin, err := r.call.RetainProcess()
		if err != nil {
			return msg.OutcomeForbidden
		}
		defer pin.Close()
		_, caller, _, process, err := nativeInboxPeer(pin, d.now())
		if err != nil {
			return msg.OutcomeForbidden
		}
		operator := fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%d", caller.Account, caller.Program, process.PID, process.StartTime, process.Generation)
		cursor := messageLoopCursor{d.messageLoopCursorKey, d.epoch, operator}
		position, cursorRevision, ok := cursor.decode(after)
		if !ok {
			return msg.OutcomeGap
		}
		settings, revision, err := r.host.messages.readMessageLoopSettings(r.ctx)
		if err != nil {
			return msg.OutcomeUnavailable
		}
		if after != "" && cursorRevision != revision {
			return msg.OutcomeGap
		}
		state, err := r.messageLoopSettingsSnapshot(settings, revision)
		if errors.Is(err, errMessageLoopSettingsChanged) && after != "" {
			return msg.OutcomeGap
		}
		if err != nil {
			return msg.OutcomeUnavailable
		}
		page = pageMessageLoopSettings(state, cursor, position)
		if current := check(); current != msg.OutcomePage {
			return current
		}
		return page.Outcome
	})
	if outcome != msg.OutcomePage {
		return emptyMessageLoopPage(outcome), nil
	}
	return page, nil
}

func (r *messagesReceiver) SetLoopRepliesForPerson(edit msg.LoopRepliesEdit) (msg.LoopEditResult, error) {
	var replies *int
	if edit.Replies != nil {
		value := int(*edit.Replies)
		replies = &value
	}
	return msg.LoopEditResult{Outcome: r.setMessageLoopRepliesForPerson(edit.Revision, edit.Pair, replies)}, nil
}

func (r *messagesReceiver) ContinueLoopForPerson(conversation, stop string) (msg.LoopEditResult, error) {
	return msg.LoopEditResult{Outcome: r.continueMessageLoopForPerson(conversation, stop)}, nil
}

type messageLoopOperatorError struct{ outcome msg.Outcome }

func (messageLoopOperatorError) Error() string {
	return "messages: reply loop operator admission ended"
}

func messageLoopOperatorCommit(check func() msg.Outcome) func() error {
	return func() error {
		if outcome := check(); outcome != msg.OutcomePage {
			return messageLoopOperatorError{outcome}
		}
		return nil
	}
}

func (r *messagesReceiver) withMessageLoopPerson(run func(check func() msg.Outcome) msg.Outcome) msg.Outcome {
	check, release, outcome := r.personOperator()
	if outcome != msg.OutcomePage {
		return outcome
	}
	defer release()
	if outcome := check(); outcome != msg.OutcomePage {
		return outcome
	}
	return run(check)
}

func (r *messagesReceiver) messageLoopSettingsSnapshot(settings messageLoopSettings, revision string) (messageLoopSettingsPage, error) {
	store := r.host.messages
	stops, err := store.messageLoopStops(r.ctx)
	if err != nil {
		return messageLoopSettingsPage{}, err
	}
	pairs, err := r.host.messageLoopPairs(r.ctx)
	if err != nil {
		return messageLoopSettingsPage{}, err
	}
	if _, current, err := store.readMessageLoopSettings(r.ctx); err != nil || current != revision {
		return messageLoopSettingsPage{}, errMessageLoopSettingsChanged
	}
	byPair := make(map[string][]messageLoopStop)
	for _, stop := range stops {
		limit, overridden := settings.Pairs[stop.Pair]
		if !overridden {
			limit = settings.Replies
		}
		if limit > 0 && limit <= stop.Replies {
			byPair[stop.Pair] = append(byPair[stop.Pair], stop)
		}
	}
	page := messageLoopSettingsPage{Revision: revision, Replies: settings.Replies, Pairs: make([]messageLoopPairState, 0, len(pairs))}
	for _, pair := range pairs {
		row := messageLoopPairState{messageLoopPairIdentity: pair, Stops: byPair[pair.ID]}
		if replies, ok := settings.Pairs[pair.ID]; ok {
			row.Replies = &replies
		}
		page.Pairs = append(page.Pairs, row)
	}
	return page, nil
}

func (r *messagesReceiver) setMessageLoopRepliesForPerson(revision, pair string, replies *int) msg.Outcome {
	return r.withMessageLoopPerson(func(check func() msg.Outcome) msg.Outcome {
		if pair != "" {
			pairs, err := r.host.messageLoopPairs(r.ctx)
			if err != nil {
				return msg.OutcomeUnavailable
			}
			found := false
			for _, item := range pairs {
				if item.ID == pair {
					found = true
					break
				}
			}
			if !found {
				return msg.OutcomeConflict
			}
		}
		err := r.host.messages.replaceMessageLoopSetting(r.ctx, revision, pair, replies, messageLoopOperatorCommit(check))
		var denied messageLoopOperatorError
		switch {
		case err == nil:
			return msg.OutcomePage
		case errors.As(err, &denied):
			return denied.outcome
		case errors.Is(err, errMessageLoopSettingsChanged):
			return msg.OutcomeConflict
		case errors.Is(err, errMessageLoopSettingsInvalid):
			return msg.OutcomeInvalid
		default:
			return msg.OutcomeUnavailable
		}
	})
}

func (r *messagesReceiver) continueMessageLoopForPerson(conversation, generation string) msg.Outcome {
	return r.withMessageLoopPerson(func(check func() msg.Outcome) msg.Outcome {
		if !oasetup.AgentHex(conversation, 32) || !oasetup.AgentHex(generation, 24) {
			return msg.OutcomeInvalid
		}
		reset, err := r.host.messages.resetMessageLoop(r.ctx, r.host.directory.owner, conversation, generation, messageLoopOperatorCommit(check))
		var denied messageLoopOperatorError
		switch {
		case errors.As(err, &denied):
			return denied.outcome
		case err != nil:
			return msg.OutcomeUnavailable
		case !reset:
			return msg.OutcomeConflict
		default:
			return msg.OutcomePage
		}
	})
}
