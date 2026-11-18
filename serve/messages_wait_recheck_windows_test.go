//go:build windows

package main

import (
	"errors"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A body Wait whose final ownership recheck fails answers no page and reads
// nothing: the note still wakes and counts. A Wait that answers the page
// reads it, so the count and the wake leave it out (ruling 2026-12-12,
// messaging record: the count equals the next Wait's page), and a later
// note wakes again.
func TestFailedWaitRecheckAnswersNoPageAndReadsNothing(t *testing.T) {
	f := messagesObserveFixture(t)
	instance, client := messagesStateOpen(t, f, f.reader, "native-agent", "target")
	actor := messageActor{Account: f.otherSubject.Account, Program: f.otherProgram, ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "source"}
	note := func(key string) string {
		t.Helper()
		request := msg.SendRequest{To: "app:native-agent", Context: "target", Kind: msg.KindNote, Subject: key, Body: key, IdempotencyKey: key, ExpiresUnixMs: f.now.Add(2 * time.Hour).UnixMilli()}
		sent := f.store.accept(f.run.ctx, actor, f.selfProgram, request, false, "")
		if sent.Outcome != msg.OutcomeSent {
			t.Fatal(sent)
		}
		return sent.MessageID
	}
	headers := func() msg.Page {
		t.Helper()
		page := f.reader.headersWait("target", "", 0)
		if page.Outcome != msg.OutcomePage || page.Unread == nil {
			t.Fatal(page)
		}
		return page
	}
	first := note("first")
	if h := headers(); h.Wake == "" || *h.Unread != 1 {
		t.Fatal("an unread note did not wake", h)
	}
	messageWaitRecheckFault = func() error { return errors.New("ownership ended") }
	dropped, err := client.Wait(instance, "target", msg.ViewBody, "", "", 0)
	messageWaitRecheckFault = nil
	if err != nil || dropped.Outcome == msg.OutcomePage || len(dropped.Messages) != 0 {
		t.Fatal("a failed recheck still answered", dropped, err)
	}
	if h := headers(); h.Wake == "" || *h.Unread != 1 {
		t.Fatal("a dropped page read the note", h)
	}
	body, err := client.Wait(instance, "target", msg.ViewBody, "", "", 0)
	if err != nil || body.Outcome != msg.OutcomePage || len(body.Messages) != 1 || body.Messages[0].Header.MessageID != first {
		t.Fatal(body, err)
	}
	if h := headers(); h.Wake != "" || *h.Unread != 0 {
		t.Fatal("an answered note still woke or counted", h)
	}
	note("second")
	if h := headers(); h.Wake == "" || *h.Unread != 1 {
		t.Fatal("a later note did not wake", h)
	}
}
