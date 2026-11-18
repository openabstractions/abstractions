//go:build windows

package main

import (
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Owner 2026-11-28 on installed 0.8.1: Codex sent two notes that woke a
// Claude chat; oa_messages_reply on a note answered forbidden, so a peer's
// note could not be acknowledged. S5 (decisions/RULING-2026-11-22-S5-reply-
// only.md) allows replying in that thread. A reply to a note is a note back
// to the sender's chat, threaded to the note by reply_to and thread ID.
func TestMessagesReplyToANoteThreadsANoteBackToItsSender(t *testing.T) {
	f := messagesObserveFixture(t)
	si, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	ri, receiver := messagesStateOpen(t, f, f.other, "other-agent", "target")
	note, err := sender.Send(si, "source", messagesStateRequest(f, "status-note", msg.KindNote))
	if err != nil || note.Outcome != msg.OutcomeSent {
		t.Fatal(note, err)
	}
	if page, err := receiver.Wait(ri, "target", msg.ViewBody, "", "", 0); err != nil || len(page.Messages) != 1 {
		t.Fatal(page, err)
	}
	reply, err := receiver.Reply(ri, "target", note.MessageID, "Noted, thanks.")
	if err != nil || reply.Outcome != msg.OutcomeSent || reply.ContextID != note.ContextID {
		t.Fatal("a reply to a note", reply, err)
	}
	// The same body is the same message.
	if again, err := receiver.Reply(ri, "target", note.MessageID, "Noted, thanks."); err != nil || again.MessageID != reply.MessageID {
		t.Fatal("a repeated note reply", again, err)
	}
	page, err := sender.Wait(si, "source", msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage {
		t.Fatal(page, err)
	}
	var got *msg.Message
	for i := range page.Messages {
		if page.Messages[i].Header.MessageID == reply.MessageID {
			got = &page.Messages[i]
		}
	}
	if got == nil || got.Header.Kind != msg.KindNote || got.Header.ReplyTo != note.MessageID || got.Header.ContextID != note.ContextID ||
		got.Header.Subject != "Re: status-note" || got.Body != "Noted, thanks." || got.Header.From != "app:other-agent" {
		t.Fatal("the sender did not get the threaded reply", got, page)
	}
	// The reply waits for the sender as a question's reply does.
	record := replyExpiryRecord(t, f, reply.MessageID)
	noteRecord := replyExpiryRecord(t, f, note.MessageID)
	if want := min(max(noteRecord.ExpiresUnixMs, noteRecord.AcceptedAt+messageReplyGrace.Milliseconds()), noteRecord.AcceptedAt+messageSendLifetimeMs); record.ExpiresUnixMs != want {
		t.Fatal("note reply lifetime", record.ExpiresUnixMs, want)
	}

	// The prepared form threads a note the same way.
	threaded := msg.SendRequest{To: "app:native-agent", Context: "source", Kind: msg.KindNote, Subject: "Re: status-note", Body: "One more thing.",
		IdempotencyKey: "threaded-note", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli(), ReplyTo: note.MessageID}
	if out, err := receiver.Send(ri, "target", threaded); err != nil || out.Outcome != msg.OutcomeSent || out.ContextID != note.ContextID {
		t.Fatal("a threaded note", out, err)
	}
	// reply_to threads only back to the note's own sender chat.
	elsewhere := threaded
	elsewhere.IdempotencyKey, elsewhere.Context = "elsewhere-note", "other-chat"
	if out, err := receiver.Send(ri, "target", elsewhere); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("a threaded note to another chat", out, err)
	}
	// The note's sender cannot answer its own note.
	own := msg.SendRequest{To: "app:other-agent", Context: "target", Kind: msg.KindNote, Subject: "own", Body: "own", IdempotencyKey: "own-note",
		ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli(), ReplyTo: note.MessageID}
	if out, err := sender.Send(si, "source", own); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("the sender threaded onto its own note", out, err)
	}
	if out, err := sender.Reply(si, "source", note.MessageID, "own"); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("the sender replied to its own note", out, err)
	}
	// A question still takes a reply_to only as a reply.
	question := threaded
	question.Kind, question.IdempotencyKey, question.AnswerByUnixMs = msg.KindQuestion, "threaded-question", f.now.Add(time.Minute).UnixMilli()
	if out, err := receiver.Send(ri, "target", question); err != nil || out.Outcome != msg.OutcomeInvalid {
		t.Fatal("a question with reply_to", out, err)
	}
}
