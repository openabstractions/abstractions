package main

import (
	"context"
	"os"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-asks/go/catalogue"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// fullToolsFixture is the runtime's promotion record over a real asks Book,
// asking as the runtime program, on a clock the test moves.
func fullToolsFixture(t *testing.T) (*messageFullTools, *asks.Book, *time.Time) {
	t.Helper()
	a, book := firstUseBook(t)
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	f := newMessageFullTools(ctx, a, func() string { return probeSelf().Program })
	f.now = func() time.Time { return now }
	t.Cleanup(func() { cancel(); f.workers.Wait() })
	return f, book, &now
}

func fullToolsQuestion(t *testing.T, f *messageFullTools, thread messageFullToolsThread) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.threads[thread]
	if state == nil || state.question == "" {
		t.Fatal("no open question for", thread)
	}
	return state.question
}

// fullToolsSettled waits, at most ten seconds, until the thread's question
// is settled.
func fullToolsSettled(t *testing.T, f *messageFullTools, thread messageFullToolsThread) {
	t.Helper()
	for range 1000 {
		f.mu.Lock()
		open := f.threads[thread] != nil && f.threads[thread].question != ""
		f.mu.Unlock()
		if !open {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the question did not settle")
}

// fullToolsAsked counts the questions the Book holds.
func fullToolsAsked(t *testing.T, book *asks.Book) int {
	t.Helper()
	records, _, err := book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	return len(records)
}

var (
	fullToolsWords = messageFullToolsWords{Sender: "Codex", Receiver: "Claude", SenderChat: "Refactor build", ReceiverChat: "Release notes"}
	// fullToolsOpen are the two chats' inboxes, open since the fixture began.
	fullToolsOpen = [2]time.Time{time.Unix(1000, 0), time.Unix(2000, 0)}
)

func fullToolsThread(receivingProgram, senderChat string) messageFullToolsThread {
	return messageFullToolsThread{Account: "account", Program: receivingProgram, Application: "oa-claude-integration", Context: "chat-claude", Sender: "app:oa-codex-integration", SenderContext: senderChat}
}

// WARM-WAKE-TOOL-SCOPE item 1 acceptance (decisions/RULING-2026-11-28-s5-
// promotion.md): the runtime asks the person with the ruling's words naming
// both chats; pending returns the question id; a second request raises no
// second question; an agent's own answer is refused and grants nothing; the
// person's Allow holds for that one thread for 24 hours.
func TestMessagesFullToolsOnlyThePersonAllowsOneThreadFor24Hours(t *testing.T) {
	f, book, now := fullToolsFixture(t)
	thread := fullToolsThread("claude.exe", "chat-codex")
	other := fullToolsThread("claude.exe", "chat-codex-other")

	if got := f.decide(thread, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("a read asked or allowed", got)
	}
	pending := f.decide(thread, true, fullToolsWords, fullToolsOpen)
	id := fullToolsQuestion(t, f, thread)
	if pending.Outcome != msg.FullToolsOutcomePending || pending.Question != id {
		t.Fatal("pending returns the question id", pending, id)
	}
	// A repeat, and a request about another thread of the same receiving
	// program, answer with the open question and raise no second one.
	for _, again := range []messageFullToolsThread{thread, other} {
		if got := f.decide(again, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending || got.Question != id {
			t.Fatal("a second request while one is open", got)
		}
	}
	if n := fullToolsAsked(t, book); n != 1 {
		t.Fatal("a second question was raised", n)
	}
	record, found, err := book.ApplicationRecord(id)
	if err != nil || !found || record.Key != asks.MessagesFullToolsKey || record.AskerProgram != probeSelf().Program {
		t.Fatal(record, found, err)
	}
	words, ok := asks.QuestionPresentation(record.Key, "runtime", record.Content.Slots)
	if want := "Let Codex's messages (chat 'Refactor build') use all of Claude's tools in this conversation (chat 'Release notes')?"; !ok || words.Heading != want {
		t.Fatal("the popup names both chats", words, ok)
	}
	if policy, ok := catalogue.QuestionPopupChoices(record.Key); !ok || policy.Labels["allow"] != "Allow for this conversation" || policy.Labels["not_now"] != "Not now" || policy.DefaultOption != "not_now" {
		t.Fatal("the popup buttons", policy, ok)
	}
	// Only the person answers it: no responder, no application.
	if !asks.PersonOnly(record) || !asks.RuntimeOnlyKey(record.Key) || !catalogue.AutomaticNativeQuestion(record.Key) {
		t.Fatal("the promotion is not person-only")
	}

	// An agent's own answer, recorded as a responder's, is refused: the
	// runtime counts only an operator Allow, and the turn stays reply-only.
	agent, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, outcome, err := book.AnswerApplicationAsResponder(id, "allow", agent, func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
		t.Fatal("the fixture's responder answer", outcome, err)
	}
	fullToolsSettled(t, f, thread)
	if got := f.decide(thread, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("an agent's own answer allowed full use", got)
	}
	*now = now.Add(messageFullToolsAgain)

	// The person chooses "Allow for this conversation".
	if got := f.decide(thread, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(got)
	}
	id = fullToolsQuestion(t, f, thread)
	if _, outcome, err := book.AnswerApplicationIfPendingAuthorized(id, "allow", nil); err != nil || outcome != "answered" {
		t.Fatal("the person's Allow", outcome, err)
	}
	fullToolsSettled(t, f, thread)
	answered, _, _ := book.ApplicationRecord(id)
	got := f.decide(thread, false, fullToolsWords, fullToolsOpen)
	if got.Outcome != msg.FullToolsOutcomeAllowed || got.UntilUnixMs != answered.Answered.Add(24*time.Hour).UnixMilli() {
		t.Fatal("the person's Allow", got)
	}
	// Another thread of the same sender is not allowed.
	if got := f.decide(other, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("another thread was allowed", got)
	}
	// 24 hours later the thread is reply-only again.
	*now = answered.Answered.Add(24 * time.Hour)
	if got := f.decide(thread, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("the Allow outlived 24 hours", got)
	}
}

// Ruling 2026-11-28, 3 and 4: the Allow ends when either chat's inbox closes
// and with a restart; after Not now the receiving chat raises no question for
// ten minutes, about any thread.
func TestMessagesFullToolsEndsWithAnInboxAndPacesNotNow(t *testing.T) {
	f, book, now := fullToolsFixture(t)
	thread := fullToolsThread("claude.exe", "chat-codex")
	allow := func(th messageFullToolsThread) {
		t.Helper()
		if got := f.decide(th, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending {
			t.Fatal(got)
		}
		if _, outcome, err := book.AnswerApplicationIfPendingAuthorized(fullToolsQuestion(t, f, th), "allow", nil); err != nil || outcome != "answered" {
			t.Fatal(outcome, err)
		}
		fullToolsSettled(t, f, th)
	}
	allow(thread)
	if got := f.decide(thread, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeAllowed {
		t.Fatal(got)
	}
	// The sender chat's inbox closed and opened again: the Allow ended.
	reopened := fullToolsOpen
	reopened[1] = reopened[1].Add(time.Minute)
	if got := f.decide(thread, false, fullToolsWords, reopened); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("the Allow outlived the sender chat's inbox", got)
	}
	if got := f.decide(thread, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("an ended Allow came back", got)
	}
	// The same for the receiving chat's inbox.
	allow(thread)
	reopened = fullToolsOpen
	reopened[0] = reopened[0].Add(time.Minute)
	if got := f.decide(thread, false, fullToolsWords, reopened); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("the Allow outlived the receiving chat's inbox", got)
	}
	// A restart: the runtime's new record holds no Allow.
	allow(thread)
	restarted := newMessageFullTools(context.Background(), f.asks, f.self)
	if got := restarted.decide(thread, false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("an Allow survived a restart", got)
	}

	// Not now paces the receiving chat for ten minutes, about every thread.
	notNow := fullToolsThread("claude.exe", "chat-codex-2")
	if got := f.decide(notNow, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(got)
	}
	if _, outcome, err := book.AnswerApplicationIfPendingAuthorized(fullToolsQuestion(t, f, notNow), "not_now", nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	fullToolsSettled(t, f, notNow)
	before := fullToolsAsked(t, book)
	for _, th := range []messageFullToolsThread{notNow, fullToolsThread("claude.exe", "chat-codex-3")} {
		if got := f.decide(th, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeNotAllowed {
			t.Fatal("a request within ten minutes of Not now", got)
		}
	}
	if after := fullToolsAsked(t, book); after != before {
		t.Fatal("a question was raised within ten minutes of Not now", before, after)
	}
	*now = now.Add(messageFullToolsAgain)
	if got := f.decide(notNow, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending {
		t.Fatal("the chat could not ask again after ten minutes", got)
	}
}

// A peer-steered agent cannot flood the person: one open question per
// receiving program, and at most four across programs.
func TestMessagesFullToolsBoundsOpenQuestions(t *testing.T) {
	f, _, _ := fullToolsFixture(t)
	for i := range messageFullToolsPending + 1 {
		thread := fullToolsThread("agent-"+string(rune('a'+i))+".exe", "chat-codex")
		want := msg.FullToolsOutcomePending
		if i == messageFullToolsPending {
			want = msg.FullToolsOutcomeUnavailable
		}
		if got := f.decide(thread, true, fullToolsWords, fullToolsOpen); got.Outcome != want {
			t.Fatal(i, got)
		}
	}
}
