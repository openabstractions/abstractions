package main

import (
	"encoding/base64"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestMessageAccessContextFromKey(t *testing.T) {
	context := "chat-" + strings.Repeat("a", 48)
	key := "message-access:" + base64.RawURLEncoding.EncodeToString([]byte(context)) + ":" + strings.Repeat("b", 24)
	if got, ok := messageAccessContextFromKey(key); !ok || got != context {
		t.Fatal(got, ok)
	}
	for _, old := range []string{"", "message-access:" + strings.Repeat("c", 40), "message-access:not-base64:abc"} {
		if _, ok := messageAccessContextFromKey(old); ok {
			t.Fatal(old)
		}
	}
}

func TestMessageAccessSettledNoticeMapping(t *testing.T) {
	a := &runtimeAsks{}
	var gotTargets []messageAccessTarget
	var gotOutcome string
	var calls int
	a.messageAccess.notice = func(_ asks.Record, targets []messageAccessTarget, outcome string) {
		calls++
		gotTargets = append([]messageAccessTarget(nil), targets...)
		gotOutcome = outcome
	}
	record := asks.Record{TypedPermission: &asks.TypedPermission{Digest: "digest-access", Effect: rwire.PermissionEffect{
		Selections: []rwire.PermissionSelection{{Permission: rwire.PermissionKey{Action: grants.ApplicationMessageAction}}},
	}}}
	first := messageAccessTarget{Account: "account", Program: "sender.exe", Application: "oa-claude-integration", Context: "chat-one"}
	second := messageAccessTarget{Account: "account", Program: "sender.exe", Application: "oa-claude-integration", Context: "chat-two"}
	a.noteMessageAccessTarget(record.TypedPermission.Digest, first)
	a.settledMessageAccess(record, asks.SettledAllowed)
	if calls != 1 || gotOutcome != "allowed" || len(gotTargets) != 1 || gotTargets[0] != first {
		t.Fatal(calls, gotOutcome, gotTargets)
	}
	a.settledMessageAccess(record, asks.SettledDeclined)
	if calls != 1 {
		t.Fatal("settled notice repeated for a target already cleared")
	}
	record.TypedPermission.Digest = "digest-two"
	a.noteMessageAccessTarget(record.TypedPermission.Digest, second)
	a.settledMessageAccess(record, asks.SettledExpired)
	if calls != 2 || gotOutcome != "expired" || len(gotTargets) != 1 || gotTargets[0] != second {
		t.Fatal(calls, gotOutcome, gotTargets)
	}
}

func TestMessageAccessNoticeReachesRequestingChat(t *testing.T) {
	for _, outcome := range []string{"allowed", "not-now", "expired"} {
		t.Run(outcome, func(t *testing.T) {
			s, _, actor, _ := messagesStoreFixture(t)
			ctx := t.Context()
			if err := s.publishMessageAccessAnswerNotice(ctx, actor, "question", outcome); err != nil {
				t.Fatal(err)
			}
			events, err := s.messageEventCandidates(ctx, actor, s.stateEventCheckFor(actor))
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 1 || events[0].DeliveryReport == "" {
				t.Fatalf("expected one permission report, got %+v", events)
			}
			// The runtime admits delivery reports by their event key and token.
			permitted := map[string]string{events[0].Key: events[0].Token}
			page, _ := s.deliveryPage(ctx, actor.Account, actor.Program, actor.Context, "worker", "", true, permitted, events)
			if page.Outcome != msg.OutcomePage || len(page.Messages) != 1 {
				t.Fatal(page)
			}
			h := page.Messages[0].Header
			if h.FromContext != actor.Context || h.Context != actor.Context || h.From != "app:"+actor.Application || h.To != h.From {
				t.Fatal(h)
			}
		})
	}
}

func TestMessageAccessNoticeBodies(t *testing.T) {
	delivered := msg.DeliveryDelivered
	for _, tc := range []struct {
		prefix string
		want   string
	}{
		{messageMessageAccessAllowedNotice, "allowed"},
		{messageMessageAccessNotNowNotice, "Not now"},
		{messageMessageAccessExpiredNotice, "ask again"},
	} {
		h := msg.Header{MessageID: tc.prefix + "x", Delivery: &delivered}
		if body := messageDeliveryReportBody(&h); !strings.Contains(body, tc.want) {
			t.Fatal(tc.prefix, body)
		}
		if _, _, ok := permissionAnswerNotice(&h); !ok {
			t.Fatal("notice not recognized", tc.prefix)
		}
	}
}
