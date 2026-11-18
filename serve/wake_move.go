package main

import (
	"context"
	"errors"
	"os"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// A wake move runs once per account when an app's wake moves from the
// runtime's start recipe to the app's integration. The integration's wake
// starts off. The move grants nothing and removes nothing: the account's
// recipe start permits stay as they were and stop deciding this app's wake.
// When the person had allowed another assistant to start the app's turns,
// one notification says the app's wake now needs their OK, and its action
// opens the app's permissions, where the person grants
// application.message_full_tools themselves.

// legacyStartRule is one rule of the account's start permits.
type legacyStartRule struct {
	Action    string
	Resource  string
	Permitted bool
}

type wakeMove struct {
	// receiver is the app's name and title its manifest title.
	receiver, title string
	// marker is the file that records the move as done.
	marker string
	rules  func(context.Context) ([]legacyStartRule, error)
	post   func(context.Context, askwire.NotificationRequest) error
}

const wakeMoveAction = "permissions"

// personAllowed reports whether a rule permits another assistant to start
// the receiver's turns through its start recipe.
func (m wakeMove) personAllowed(rules []legacyStartRule) bool {
	for _, r := range rules {
		if r.Action != grants.ApplicationMessageStartAction || !r.Permitted {
			continue
		}
		if name, ok := grants.MessageStartResource(r.Resource); ok && name == m.receiver {
			return true
		}
	}
	return false
}

func (m wakeMove) notice(now time.Time) askwire.NotificationRequest {
	key := "oa-wake-move-" + m.receiver
	until := now.UnixMilli() + asks.MaxChoiceReplayMilliseconds
	return askwire.NotificationRequest{
		RequestRef: askwire.RequestRef{Key: key, ReplayUntilMs: until},
		ExpiresMs:  until,
		Title:      m.title + " wake needs your OK",
		Body:       "Messages from other assistants no longer start " + m.title + " turns. To allow it again, open " + m.title + "'s permissions.",
		Actions:    []askwire.NotificationAction{{ID: wakeMoveAction, Title: "Open permissions", Activation: askwire.NotificationActivationApp}},
		Tag:        key,
		Delivery:   askwire.NotificationDeliveryNow,
	}
}

// run performs the move once. It reports whether it posted the notification.
func (m wakeMove) run(ctx context.Context) (bool, error) {
	if _, err := os.Stat(m.marker); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	rules, err := m.rules(ctx)
	if err != nil {
		return false, err
	}
	posted := false
	if m.personAllowed(rules) {
		q := m.notice(time.Now())
		if !asks.ValidNotificationRequest(q) {
			return false, errors.New("wake move: notification is invalid")
		}
		if err := m.post(ctx, q); err != nil {
			return false, err
		}
		posted = true
	}
	return posted, cas.ChangeLimitContext(ctx, m.marker, 64, func([]byte) ([]byte, error) { return []byte("done\n"), nil })
}
