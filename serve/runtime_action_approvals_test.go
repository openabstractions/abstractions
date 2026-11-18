package main

import (
	"bytes"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestActionAnswerCause(t *testing.T) {
	allowed := actionAnswerFacts{answeringApp: "claude", askingApp: "opencode", answeringChat: "c1", askingChat: "o1",
		sharedThread: true, fullTools: rwire.DecisionOutcomeNotGranted, pair: rwire.DecisionOutcomePermitted}
	for _, tc := range []struct {
		name  string
		edit  func(*actionAnswerFacts)
		cause string
	}{
		{"allowed", func(*actionAnswerFacts) {}, ""},
		{"same app", func(f *actionAnswerFacts) { f.askingApp = "claude" }, "answers for itself"},
		{"same program", func(f *actionAnswerFacts) { f.sameProgram = true }, "answers for itself"},
		{"same chat", func(f *actionAnswerFacts) { f.askingChat = "c1" }, "asking chat answers itself"},
		{"no thread", func(f *actionAnswerFacts) { f.sharedThread = false }, "no message thread"},
		{"full tools", func(f *actionAnswerFacts) { f.fullTools = rwire.DecisionOutcomePermitted }, "full tools"},
		{"full tools unreadable", func(f *actionAnswerFacts) { f.fullTools = rwire.DecisionOutcomeUnavailable }, "full tools"},
		{"agent woke the turn", func(f *actionAnswerFacts) { f.woken = true }, "started this turn"},
		{"no turn start", func(f *actionAnswerFacts) { f.needsStart = true }, causeNoTurnStart},
		{"person's turn", func(f *actionAnswerFacts) { f.needsStart, f.start = true, turnStartedByPerson }, ""},
		{"not allowed yet", func(f *actionAnswerFacts) { f.pair = rwire.DecisionOutcomeNotGranted }, causeNotAllowedYet},
		{"refused", func(f *actionAnswerFacts) { f.pair = rwire.DecisionOutcomeDenied }, "refused"},
		{"rights unavailable", func(f *actionAnswerFacts) { f.pair = rwire.DecisionOutcomeUnavailable }, causeRightsUnavailable},
	} {
		f := allowed
		tc.edit(&f)
		got := actionAnswerCause(f)
		if tc.cause == "" && got != "" || tc.cause != "" && !strings.Contains(got, tc.cause) {
			t.Errorf("%s: cause %q", tc.name, got)
		}
	}
}

func TestActionAnsweredLineLeavesOutTheCommand(t *testing.T) {
	line := actionAnsweredLine("Claude", "OpenCode", "Release notes", "Fix build", `Use C:\src\other`, "once", turnStartedByPerson)
	want := `Claude allowed OpenCode once: Use C:\src\other (OpenCode chat 'Fix build'), from Claude chat 'Release notes'. You started Claude's turn.`
	if line != want {
		t.Fatalf("line %q", line)
	}
	if woken := actionAnsweredLine("Claude", "OpenCode", "", "", "Run make", "refuse", turnStartedByOA); woken != "Claude refused OpenCode: Run make. OpenAbstractions started Claude's turn." {
		t.Fatalf("woken line %q", woken)
	}
	// After a runtime restart nobody knows who started the turn.
	if unknown := actionAnsweredLine("Claude", "OpenCode", "", "", "Run make", "once", turnStarterUnknown); unknown != "Claude allowed OpenCode once: Run make." {
		t.Fatalf("unknown starter line %q", unknown)
	}
	if unused := actionUnusedLine("Claude", "OpenCode", "Run make"); unused != "OpenCode did not use Claude's answer: Run make. The answer given in OpenCode stands." {
		t.Fatalf("unused line %q", unused)
	}
}

// A turn OpenAbstractions started for an approval lasts until its end
// signal, and at most the wake lease: a turn whose end signal never comes
// no longer reads as started by OpenAbstractions after that.
func TestAnApprovalTurnLastsUntilItsEndSignalOrTheLease(t *testing.T) {
	var w messageWakes
	now := time.Now()
	w.holdTurn("claude", "chat", []string{"approval-1"}, now)
	if !w.woken("claude", "chat", now.Add(messageTurnWakeLease-time.Minute)) {
		t.Fatal("the approval turn ended before the lease")
	}
	if w.woken("claude", "chat", now.Add(messageTurnWakeLease+time.Minute)) {
		t.Fatal("an approval turn without its end signal outlived the lease")
	}
	w.holdTurn("claude", "chat", []string{"approval-2"}, now)
	w.endTurn("claude", "chat")
	if w.woken("claude", "chat", now) {
		t.Fatal("the end signal did not end the approval turn")
	}
}

func TestWakingChatPicksTheLastOpenPermittedPeer(t *testing.T) {
	store := &messageStore{dir: t.TempDir()}
	asking := messageChat{Program: "app:opencode", Context: "ask"}
	send := func(from, to messageChat, at int64) {
		if err := store.noteThread(t.Context(), "acct", from, to, at); err != nil {
			t.Fatal(err)
		}
	}
	early, late := messageChat{Program: "app:claude", Context: "early"}, messageChat{Program: "app:claude", Context: "late"}
	stranger := messageChat{Program: "app:codex", Context: "latest"}
	chosenByAsker := messageChat{Program: "app:claude", Context: "picked-by-asker"}
	send(early, asking, 10)
	send(late, asking, 20)
	send(stranger, asking, 30)
	// The asking app's own message makes a thread but chooses nobody.
	send(asking, chosenByAsker, 40)
	peers, err := store.threads(t.Context(), "acct", asking)
	if err != nil {
		t.Fatal(err)
	}
	closed := map[string]bool{}
	eligible := func(application, contextName string) bool {
		return application == "claude" && !closed[contextName]
	}
	if got, ok := wakingChat("opencode", peers, eligible); !ok || got.Context != "late" {
		t.Fatal("the later sender of the permitted app must wake, over a later unpermitted one and the asker's own pick", got, ok)
	}
	closed["late"] = true
	if got, ok := wakingChat("opencode", peers, eligible); !ok || got.Context != "early" {
		t.Fatal("with the chosen chat closed the next open one wakes", got, ok)
	}
	closed["early"] = true
	if got, ok := wakingChat("opencode", peers, eligible); ok {
		t.Fatal("no open permitted chat: nobody wakes", got)
	}
	lone, err := store.threads(t.Context(), "acct", messageChat{Program: "app:opencode", Context: "alone"})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := wakingChat("opencode", lone, func(string, string) bool { return true }); ok {
		t.Fatal("no shared thread: nobody wakes", got)
	}
	tied := []messageThreadPeer{{Program: "app:claude", Context: "b", Sent: 5}, {Program: "app:claude", Context: "a", Sent: 5}}
	for range 3 {
		if got, ok := wakingChat("opencode", tied, func(string, string) bool { return true }); !ok || got.Context != "a" {
			t.Fatal("equal times choose one chat", got)
		}
		slices.Reverse(tied)
	}
}

// A chat that keeps listing approvals it may not answer writes its refusal
// once per chat and reason, not once per listing.
func TestAnActionRefusalIsLoggedOncePerChatAndReason(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	c := asks.ChoiceCandidate{Record: askswire.ChoiceRecord{ID: "approval-1"}}
	for range 3 {
		_ = actionAnswerRefused(c, "chat-refusal-once", "the two chats share no message thread")
	}
	_ = actionAnswerRefused(c, "chat-refusal-once", "rights unavailable")
	if n := strings.Count(logged.String(), "refused for chat chat-refusal-once"); n != 2 {
		t.Fatalf("%d refusal lines: %s", n, logged.String())
	}
}
