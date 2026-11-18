package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func notificationConfirmation(frame nativeAsksFrame, option string) nativeAsksReply {
	return nativeAsksReply{Kind: "notification-confirmed", ID: frame.ID,
		NotificationAttempt: frame.NotificationAttempt, Option: option}
}

// ASK-N7 on macOS: the launcher receives one notification frame with the
// sender as its own field, each action's prepared click arguments and OA's
// Turn off last; removal names the record; replies carry a click's
// arguments or a closed record back, and malformed ones are refused.
func TestBridgeNotificationFramesAndReplies(t *testing.T) {
	bridge, frames := nativeBridgeFixture(t)
	surface := bridgeNotificationSurface{bridge: bridge}
	n := shownNotification{ID: "a1", Token: "t1", Title: "Done", Body: "ready", Sender: "Pretend Lemonade",
		Actions: []asksapi.NotificationAction{{ID: "copy", Title: "Copy now", Activation: asksapi.NotificationActivationApp}}}
	shown := make(chan error, 1)
	go func() { shown <- surface.Show(n) }()
	frame := nextNativeFrame(t, frames, "notification")
	got := frame.Notification
	if frame.ID != "a1" || len(frame.NotificationAttempt) != 32 || got == nil || got.Sender != "Pretend Lemonade" || len(got.Actions) != 2 || !strings.Contains(got.Actions[1].Title, "Turn off") {
		t.Fatalf("%+v", frame)
	}
	if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: frame.NotificationAttempt, Option: "posted"}, nil); err != nil {
		t.Fatal(err)
	}
	if confirmed := nextNativeFrame(t, frames, "notification-confirm"); confirmed.ID != frame.ID || confirmed.NotificationAttempt != frame.NotificationAttempt {
		t.Fatal("the child confirmed a different notification attempt", confirmed)
	}
	if err := bridge.accept(notificationConfirmation(frame, "accepted"), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-shown:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("native notification receipt was lost")
	}
	if click, ok := parseNotificationClick(got.Actions[0].Args); !ok || click.Action != "copy" || click.Token != "t1" {
		t.Fatal(click, ok)
	}
	if click, ok := parseNotificationClick(got.Actions[1].Args); !ok || !click.TurnOff {
		t.Fatal(click, ok)
	}
	if click, ok := parseNotificationClick(got.Open); !ok || click.Action != "" {
		t.Fatal(click, ok)
	}
	if err := surface.Remove("a1", ""); err != nil {
		t.Fatal(err)
	}
	if removed := nextNativeFrame(t, frames, "notification-remove"); removed.ID != "a1" {
		t.Fatal(removed)
	}
	clicked, closed := make(chan string, 1), make(chan string, 1)
	bridge.onNotification = func(args string) { clicked <- args }
	bridge.onNotificationClosed = func(id string) { closed <- id }
	if err := bridge.accept(nativeAsksReply{Kind: "notification-click", Args: got.Actions[0].Args}, nil); err != nil {
		t.Fatal(err)
	}
	if err := bridge.accept(nativeAsksReply{Kind: "notification-closed", ID: "a1"}, nil); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []chan string{clicked, closed} {
		select {
		case <-ch:
		case <-time.After(testWait(t)):
			t.Fatal("reply not delivered")
		}
	}
	for _, bad := range []nativeAsksReply{{Kind: "notification-click"}, {Kind: "notification-click", Args: "x", ID: "a1"}, {Kind: "notification-closed"}, {Kind: "answer", ID: "1", Option: "allow", Args: "x"}} {
		if err := bridge.accept(bad, nil); err == nil {
			t.Fatalf("malformed reply accepted: %+v", bad)
		}
	}
}

func TestBridgeNotificationRequiresCurrentNativePostResult(t *testing.T) {
	bridge, frames := nativeBridgeFixture(t)
	surface := bridgeNotificationSurface{bridge: bridge}
	out := make(chan error, 1)
	show := func(outcome string, prior *nativeAsksFrame) nativeAsksFrame {
		t.Helper()
		go func() { out <- surface.Show(shownNotification{ID: "same-record"}) }()
		frame := nextNativeFrame(t, frames, "notification")
		if prior != nil {
			if prior.NotificationAttempt == frame.NotificationAttempt {
				t.Fatal("the retry reused the native attempt")
			}
			if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: prior.NotificationAttempt, Option: "posted"}, nil); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case <-out:
			t.Fatal("writing the frame or accepting a stale receipt completed the Post")
		default:
		}
		if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: frame.NotificationAttempt, Option: outcome, Error: "SECRET_NATIVE_ERROR"}, nil); err == nil {
			t.Fatal("raw diagnostics were accepted")
		}
		if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: frame.NotificationAttempt, Option: outcome}, nil); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	first := show("disabled", nil)
	select {
	case err := <-out:
		if !errors.Is(err, errNotificationSurfaceDisabled) {
			t.Fatal(err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("disabled receipt was lost")
	}
	second := show("posted", &first)
	if confirmed := nextNativeFrame(t, frames, "notification-confirm"); confirmed.ID != second.ID || confirmed.NotificationAttempt != second.NotificationAttempt {
		t.Fatal("the retry confirmed a stale receipt", confirmed)
	}
	if err := bridge.accept(notificationConfirmation(second, "accepted"), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-out:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("posted receipt was lost")
	}
}

func TestBridgeNotificationConfirmsOnlyTheCurrentAttempt(t *testing.T) {
	bridge, frames := nativeBridgeFixture(t)
	surface := bridgeNotificationSurface{bridge: bridge}
	out := make(chan error, 1)
	go func() { out <- surface.Show(shownNotification{ID: "same-record"}) }()
	post := nextNativeFrame(t, frames, "notification")
	if err := bridge.accept(notificationConfirmation(post, "accepted"), nil); err != nil {
		t.Fatal(err) // An early disposition has no confirming attempt to commit.
	}
	posted := nativeAsksReply{Kind: "notification-result", ID: post.NotificationAttempt, Option: "posted"}
	if err := bridge.accept(posted, nil); err != nil {
		t.Fatal(err)
	}
	_ = nextNativeFrame(t, frames, "notification-confirm")
	if err := bridge.accept(posted, nil); err != nil {
		t.Fatal(err) // A repeated provisional result has no final disposition.
	}
	wrongID := notificationConfirmation(post, "accepted")
	wrongID.ID = "other-record"
	wrongAttempt := notificationConfirmation(post, "accepted")
	wrongAttempt.NotificationAttempt = strings.Repeat("0", 32)
	if wrongAttempt.NotificationAttempt == post.NotificationAttempt {
		wrongAttempt.NotificationAttempt = strings.Repeat("f", 32)
	}
	for _, stale := range []nativeAsksReply{wrongID, wrongAttempt} {
		if err := bridge.accept(stale, nil); err != nil {
			t.Fatal(err)
		}
	}
	malformed := notificationConfirmation(post, "accepted")
	malformed.Error = "PRIVATE_OS_ERROR"
	if err := bridge.accept(malformed, nil); err == nil {
		t.Fatal("confirmation accepted raw OS diagnostics")
	}
	if err := bridge.accept(notificationConfirmation(post, "refused"), nil); err != nil {
		t.Fatal(err)
	}
	if canceled := nextNativeFrame(t, frames, "notification-cancel"); canceled.ID != post.ID || canceled.NotificationAttempt != post.NotificationAttempt {
		t.Fatal("refusal canceled a different attempt", canceled)
	}
	select {
	case err := <-out:
		if !errors.Is(err, errNotificationSurfaceUnavailable) {
			t.Fatal("refused confirmation counted as shown", err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("refusal did not reach Show")
	}
}

func TestBridgeNotificationConfirmationTimeoutCannotCountAsShown(t *testing.T) {
	bridge, frames := nativeBridgeFixture(t)
	out := make(chan error, 1)
	go func() { out <- bridge.postNotification(shownNotification{ID: "same-record"}) }()
	post := nextNativeFrame(t, frames, "notification")
	if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: post.NotificationAttempt, Option: "posted"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = nextNativeFrame(t, frames, "notification-confirm")
	if canceled := nextNativeFrame(t, frames, "notification-cancel"); canceled.ID != post.ID || canceled.NotificationAttempt != post.NotificationAttempt {
		t.Fatal("timeout canceled a different attempt", canceled)
	}
	if err := bridge.accept(notificationConfirmation(post, "accepted"), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-out:
		if !errors.Is(err, errNotificationSurfaceUnavailable) {
			t.Fatal("late confirmation counted as shown", err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("timeout did not reach Show")
	}
}

func TestBridgeNotificationChildExitDuringConfirmationFails(t *testing.T) {
	bridge, frames := nativeBridgeFixture(t)
	out := make(chan error, 1)
	go func() { out <- bridge.postNotification(shownNotification{ID: "same-record"}) }()
	post := nextNativeFrame(t, frames, "notification")
	if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: post.NotificationAttempt, Option: "posted"}, nil); err != nil {
		t.Fatal(err)
	}
	_ = nextNativeFrame(t, frames, "notification-confirm")
	bridge.close(io.EOF)
	select {
	case err := <-out:
		if !errors.Is(err, errNotificationSurfaceUnavailable) {
			t.Fatal("child exit counted as shown", err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("child exit did not reach Show")
	}
}

func TestBridgeNotificationTimeoutCancelsTheExactAttempt(t *testing.T) {
	bridge, frames := nativeBridgeFixture(t)
	surface := bridgeNotificationSurface{bridge: bridge}
	out := make(chan error, 1)
	go func() { out <- surface.Show(shownNotification{ID: "same-record"}) }()
	post := nextNativeFrame(t, frames, "notification")
	if post.NotificationDeadlineMS <= 0 {
		t.Fatal("the launcher has no posting deadline")
	}
	cancel := nextNativeFrame(t, frames, "notification-cancel")
	if cancel.ID != post.ID || cancel.NotificationAttempt != post.NotificationAttempt {
		t.Fatal("timeout canceled a different native attempt", cancel)
	}
	if err := bridge.accept(nativeAsksReply{Kind: "notification-result", ID: post.NotificationAttempt, Option: "posted"}, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-out:
		if !errors.Is(err, errNotificationSurfaceUnavailable) {
			t.Fatal(err)
		}
	case <-time.After(testWait(t)):
		t.Fatal("the timed out Post had no result")
	}
	if err := surface.Show(shownNotification{ID: "expired", Expires: time.Now().Add(-time.Minute)}); !errors.Is(err, errNotificationSurfaceUnavailable) {
		t.Fatal("an expired request reached the launcher", err)
	}
	select {
	case frame := <-frames:
		t.Fatal("expiry should not send any frame", frame.Kind)
	default:
	}
}
