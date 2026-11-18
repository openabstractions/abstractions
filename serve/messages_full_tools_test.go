package main

import (
	"context"
	"os"
	"strings"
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
	// A repeat of the same chat pair answers with its own open question.
	if got := f.decide(thread, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending || got.Question != id {
		t.Fatal("a repeat while one is open", got)
	}
	// Another chat pair gets its own question and its own id.
	otherPending := f.decide(other, true, fullToolsWords, fullToolsOpen)
	if otherPending.Outcome != msg.FullToolsOutcomePending || otherPending.Question == "" || otherPending.Question == id {
		t.Fatal("another chat pair's question", otherPending, id)
	}
	if got := f.decide(other, true, fullToolsWords, fullToolsOpen); got.Question != otherPending.Question {
		t.Fatal("the other chat pair's own id on repeat", got, otherPending.Question)
	}
	if _, outcome, err := book.RetirePendingApplicationAuthorized(otherPending.Question, func() error { return nil }); err != nil || outcome != "retired" {
		t.Fatal("withdraw the other chat pair's question", outcome, err)
	}
	fullToolsSettled(t, f, other)
	if n := fullToolsAsked(t, book); n != 1 {
		t.Fatal("the other chat pair's question did not retire", n)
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

// A chat whose title OA does not know is left out of the popup's words:
// the popup never calls it "Untitled chat" or shows an empty chat name.
func TestMessagesFullToolsOmitsUnknownChatNames(t *testing.T) {
	f, book, _ := fullToolsFixture(t)
	thread := fullToolsThread("claude.exe", "chat-codex")
	words := messageFullToolsWords{Sender: "Codex", Receiver: "Claude",
		SenderChat: messageFullToolsChatWords(""), ReceiverChat: messageFullToolsChatWords("  ")}
	pending := f.decide(thread, true, words, fullToolsOpen)
	if pending.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(pending)
	}
	record, found, err := book.ApplicationRecord(pending.Question)
	if err != nil || !found {
		t.Fatal(record, found, err)
	}
	const want = "Let Codex's messages use all of Claude's tools in this conversation?"
	view, ok := asks.QuestionPresentation(record.Key, "runtime", record.Content.Slots)
	if !ok || view.Heading != want {
		t.Fatalf("popup heading %q (%v), want %q", view.Heading, ok, want)
	}
	if strings.Contains(record.Text, "Untitled chat") || !strings.HasPrefix(record.Text, want+" ") {
		t.Fatalf("record text %q", record.Text)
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

// An unanswered question is not the person's No. It starts no pause, answers
// pending, and the next need asks again.
func TestUnansweredFullToolsQuestionAsksAgain(t *testing.T) {
	f, book, _ := fullToolsFixture(t)
	thread := fullToolsThread("claude.exe", "chat-codex")
	first := f.decide(thread, true, fullToolsWords, fullToolsOpen)
	if first.Outcome != msg.FullToolsOutcomePending || first.Question == "" {
		t.Fatal("the first request", first)
	}
	id := fullToolsQuestion(t, f, thread)
	if _, outcome, err := book.RetirePendingApplicationAuthorized(id, func() error { return nil }); err != nil || outcome != "retired" {
		t.Fatal("withdraw the unanswered question", outcome, err)
	}
	fullToolsSettled(t, f, thread)
	second := f.decide(thread, true, fullToolsWords, fullToolsOpen)
	if second.Outcome != msg.FullToolsOutcomePending || second.Question == "" || second.Question == id {
		t.Fatal("the next need after an unanswered question", second)
	}
	if next := fullToolsQuestion(t, f, thread); next != second.Question {
		t.Fatal("the second question", next, second)
	}
}

// The person's Allow must outlive a failed model call and the same two chats'
// inboxes opening again. That needs the stored Rights rule; the in-memory
// Allow still ends when an inbox closes.
func TestFullToolsAllowSurvivesFailedModelCallAndReopenedInboxes(t *testing.T) {
	t.Skip("needs step 8: the full-tools yes is stored as a Rights rule; the in-memory Allow ends when an inbox closes")
	f, book, _ := fullToolsFixture(t)
	thread := fullToolsThread("claude.exe", "chat-codex")
	if got := f.decide(thread, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(got)
	}
	if _, outcome, err := book.AnswerApplicationIfPendingAuthorized(fullToolsQuestion(t, f, thread), "allow", nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	fullToolsSettled(t, f, thread)
	reopened := fullToolsOpen
	reopened[0] = reopened[0].Add(time.Minute)
	reopened[1] = reopened[1].Add(time.Minute)
	if got := f.decide(thread, false, fullToolsWords, reopened); got.Outcome != msg.FullToolsOutcomeAllowed {
		t.Fatal("the Allow did not survive the same chats' inboxes opening again", got)
	}
}

func fullToolsThreadAt(program, receiverChat, senderChat string) messageFullToolsThread {
	return messageFullToolsThread{Account: "account", Program: program, Application: "oa-claude-integration", Context: receiverChat, Sender: "app:oa-codex-integration", SenderContext: senderChat}
}

// Each chat pair gets its own question and id, a yes for one allows only that
// one, and at most four questions are open per receiving program. The fifth
// answers pending without a question id.
func TestFullToolsChatsGetOwnQuestionsAndAllowOnlyOne(t *testing.T) {
	f, book, _ := fullToolsFixture(t)
	threads := make([]messageFullToolsThread, 5)
	for i := range threads {
		threads[i] = fullToolsThreadAt("claude.exe", "chat-claude-"+string(rune('a'+i)), "chat-codex-"+string(rune('a'+i)))
	}
	ids := map[messageFullToolsThread]string{}
	seen := map[string]bool{}
	for i := 0; i < messageFullToolsProgramPending; i++ {
		got := f.decide(threads[i], true, fullToolsWords, fullToolsOpen)
		if got.Outcome != msg.FullToolsOutcomePending || got.Question == "" || seen[got.Question] {
			t.Fatal("chat", i, "did not get its own question", got)
		}
		seen[got.Question] = true
		ids[threads[i]] = got.Question
	}
	if n := fullToolsAsked(t, book); n != messageFullToolsProgramPending {
		t.Fatalf("open questions = %d, want %d", n, messageFullToolsProgramPending)
	}
	// At the receiving program's limit: pending with no question id.
	blocked := f.decide(threads[4], true, fullToolsWords, fullToolsOpen)
	if blocked.Outcome != msg.FullToolsOutcomePending || blocked.Question != "" {
		t.Fatal("the fifth chat at the program limit", blocked)
	}
	if fullToolsAsked(t, book) != messageFullToolsProgramPending {
		t.Fatal("a fifth question was raised at the program limit")
	}
	if _, outcome, err := book.AnswerApplicationIfPendingAuthorized(ids[threads[0]], "allow", nil); err != nil || outcome != "answered" {
		t.Fatal("the person's Allow", outcome, err)
	}
	fullToolsSettled(t, f, threads[0])
	if got := f.decide(threads[0], false, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomeAllowed {
		t.Fatal("the allowed chat pair", got)
	}
	for i := 1; i < len(threads); i++ {
		if got := f.decide(threads[i], false, fullToolsWords, fullToolsOpen); got.Outcome == msg.FullToolsOutcomeAllowed {
			t.Fatal("the Allow bound another chat pair", i, got)
		}
	}
}

// At most 16 questions are open in one account.
func TestFullToolsAccountQuestionLimit(t *testing.T) {
	f, book, _ := fullToolsFixture(t)
	opened := 0
	for p := 0; p < messageFullToolsAccountPending/messageFullToolsProgramPending; p++ {
		program := "agent-" + string(rune('a'+p)) + ".exe"
		for i := 0; i < messageFullToolsProgramPending; i++ {
			thread := fullToolsThreadAt(program, "chat-claude-"+string(rune('a'+i)), "chat-codex-"+string(rune('a'+i)))
			got := f.decide(thread, true, fullToolsWords, fullToolsOpen)
			if got.Outcome != msg.FullToolsOutcomePending || got.Question == "" {
				t.Fatal("question", opened, got)
			}
			opened++
		}
	}
	extra := fullToolsThreadAt("agent-extra.exe", "chat-claude", "chat-codex")
	if got := f.decide(extra, true, fullToolsWords, fullToolsOpen); got.Outcome != msg.FullToolsOutcomePending || got.Question != "" {
		t.Fatal("the seventeenth question", got)
	}
	if n := fullToolsAsked(t, book); n != messageFullToolsAccountPending {
		t.Fatalf("open questions = %d, want %d", n, messageFullToolsAccountPending)
	}
}
