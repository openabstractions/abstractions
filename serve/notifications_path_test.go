package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// TestNotificationsCountPerAppAndTurnOff starts the runtime; an app posts a
// notification, and the Panel's operator reads that app's count for today.
// The person turns the app's notifications off, and the next post shows
// nothing and adds nothing to the count.
func TestNotificationsCountPerAppAndTurnOff(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startRevokeRuntime(t, options)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	rules, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	app := rightsclient.Subject{Account: probeSelf().Account, Program: testProgram(t)}
	setPost := func(permit bool) {
		t.Helper()
		page, err := rules.ListPolicyContext(ctx, "", 1)
		if err != nil {
			t.Fatal(err)
		}
		edit, err := rules.SetRuleContext(ctx, page.Revision, rightsclient.PolicyRule{Subject: app, Action: grants.NotificationPostAction, Resource: "account", Permit: permit})
		if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("set notifications %v: %+v %v", permit, edit, err)
		}
	}
	setPost(true)
	poster, err := machine.ResolveAsksNotification(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	person, err := machine.ResolveAsksNotificationOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	deadline, _ := ctx.Deadline()
	post := func(key string) asksapi.NotificationObservation {
		t.Helper()
		got, err := poster.WithContext(ctx).Post(asksapi.NotificationRequest{RequestRef: asksapi.RequestRef{Key: key, ReplayUntilMs: deadline.Add(time.Hour).UnixMilli()},
			Title: "Export finished", Body: "Your picture is saved.", ExpiresMs: deadline.Add(time.Hour).UnixMilli(), Delivery: asksapi.NotificationDeliveryNow})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	count := func() int64 {
		t.Helper()
		page, err := person.WithContext(ctx).ListNotifiers("", 64)
		if err != nil {
			t.Fatal(err)
		}
		var n int64
		for _, notifier := range page.Notifiers {
			if notifier.Program == app.Program {
				for _, day := range notifier.Days {
					n += day.Posts
				}
			}
		}
		return n
	}
	if got := post("first"); got.Outcome != asksapi.NotificationOutcomePosted && got.Outcome != asksapi.NotificationOutcomeScheduled {
		t.Fatalf("first post: %+v", got)
	}
	if n := count(); n != 1 {
		t.Fatalf("the app's count after one post is %d", n)
	}
	setPost(false)
	if got := post("second"); got.Outcome == asksapi.NotificationOutcomePosted || got.Outcome == asksapi.NotificationOutcomeScheduled {
		t.Fatalf("a post after notifications were turned off: %+v", got)
	}
	if n := count(); n != 1 {
		t.Fatalf("the app's count after a turned-off post is %d", n)
	}
}
