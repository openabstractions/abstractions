package main

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-identity/listen"
)

func TestMessageLoopStartupWithdrawsOnlyItsOwnLegacyPause(t *testing.T) {
	h, now, _, _ := messagesNoticeFixture(t)
	ctx := t.Context()
	a := h.messageNotices
	until := now.Add(time.Hour).UnixMilli()
	request := func(label string) awire.NotificationRequest {
		return awire.NotificationRequest{
			RequestRef: awire.RequestRef{Key: "message-pair-" + strings.Repeat(label, 24) + "-" + strconv.FormatInt(until, 10), ReplayUntilMs: until},
			Tag:        "message-pair-" + strings.Repeat(label, 24), Title: "Messages paused",
			Body: "Sender sent receiver 20 messages in an hour. Resumes in 8 hours.", ExpiresMs: until,
			Delivery: awire.NotificationDeliveryNow,
			Actions:  []awire.NotificationAction{{ID: "resume", Title: "Resume", Activation: awire.NotificationActivationApp}},
		}
	}
	owned, err := h.postMessageNotice(ctx, request("a"), nil)
	if err != nil || owned.Outcome != awire.NotificationOutcomePosted {
		t.Fatal(owned, err)
	}
	other := filepath.Join(t.TempDir(), "other.exe")
	foreign, _, err := a.book.PostNotificationFrom(a.scope, other, request("c"), listen.Seen{Why: "fixture"}, asks.Publisher{}, nil)
	if err != nil || foreign.Outcome != awire.NotificationOutcomePosted {
		t.Fatal(foreign, err)
	}
	unrelated := request("d")
	unrelated.Title, unrelated.Actions = "Waiting for an answer", nil
	waiting, _, err := a.book.PostNotificationFrom(a.scope, a.rights.self().Program, unrelated, listen.Seen{Why: "fixture"}, asks.Publisher{}, nil)
	if err != nil || waiting.Outcome != awire.NotificationOutcomePosted {
		t.Fatal(waiting, err)
	}
	for range 2 {
		if err := h.withdrawLegacyMessagePauses(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for id, want := range map[string]awire.NotificationState{owned.ID: awire.NotificationStateWithdrawn,
		foreign.ID: awire.NotificationStatePosted, waiting.ID: awire.NotificationStatePosted} {
		row, found, err := a.book.NotificationRecord(id)
		if err != nil || !found || row.State != want {
			t.Fatal(id, row, err)
		}
	}
}
