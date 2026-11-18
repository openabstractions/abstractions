package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// unopenedAsks composes the asks at a start with configured rights, before
// the Book is compared with them.
func unopenedAsks(t *testing.T, options runtimeFlags) (*runtimeAsks, *rights.DecisionPolicy, *[]error) {
	t.Helper()
	policy, err := composeRights(options)
	closeRightsAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(policy.close)
	var reported []error
	questions, err := composeAsks(options, policy, func(err error) { reported = append(reported, err) })
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(policy.policy.BoxOwnApplications())); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(questions.stopOpening)
	return questions, policy.policy, &reported
}

// testCaller is a caller's context whose deadline is the test's.
func testCaller(t *testing.T) context.Context {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the test runs without a deadline")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	t.Cleanup(cancel)
	return ctx
}

// asksOpened waits for the Book to take questions.
func asksOpened(t *testing.T, a *runtimeAsks) {
	t.Helper()
	if err := a.awaitBook(testCaller(t)); err != nil {
		t.Fatalf("the Book did not open: %v", err)
	}
}

func replaceEpoch(t *testing.T, read func(context.Context, *rights.DecisionPolicy) (string, error)) {
	t.Helper()
	saved := decisionEpoch
	decisionEpoch = read
	t.Cleanup(func() { decisionEpoch = saved })
}

func asksTakeAQuestion(t *testing.T, a *runtimeAsks) {
	t.Helper()
	if _, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{}); err != nil {
		t.Fatalf("the Book takes no question after the opening: %v", err)
	}
}

// An epoch read slower than the rights read budget still opens the Book
// at the same start: the opening reads within its own time.
func TestASlowFirstEpochReadStillOpensTheBook(t *testing.T) {
	options, _ := isolatedRuntime(t)
	a, policy, reported := unopenedAsks(t, options)
	var reads atomic.Int32
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		if reads.Add(1) == 1 {
			// Longer than rights.DecisionReadBudget, as at a cold logon.
			time.Sleep(rights.DecisionReadBudget + 100*time.Millisecond)
		}
		return p.DecisionEpochContext(ctx)
	})
	a.openAfterRights(t.Context(), policy, false)
	asksTakeAQuestion(t, a)
	if len(*reported) != 0 {
		t.Fatalf("a slow read was reported: %v", *reported)
	}
}

// A first epoch read that fails is tried again within the opening's time.
func TestAFailedFirstEpochReadIsTriedAgain(t *testing.T) {
	options, _ := isolatedRuntime(t)
	a, policy, _ := unopenedAsks(t, options)
	var reads atomic.Int32
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		if reads.Add(1) == 1 {
			return "", errors.New("the decisions file is busy")
		}
		return p.DecisionEpochContext(ctx)
	})
	a.openAfterRights(t.Context(), policy, false)
	asksTakeAQuestion(t, a)
}

// heldBookRelease is how long after the first epoch read the test's holder
// keeps the Book: longer than the opening's first retry pause.
const heldBookRelease = 5 * openRetryFirst

// A Book file another process holds for a moment while it is kept aside
// for a new rights state is kept aside on a later try at the same start.
func TestABookHeldDuringTheSetAsideStillOpens(t *testing.T) {
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := asks.OpenApplicationBook(filepath.Join(state, "asks"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := earlier.OpenAfterRights(t.Context(), func() (string, error) { return "an-earlier-epoch", nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	a, policy, _ := unopenedAsks(t, options)
	path, err := syscall.UTF16PtrFromString(filepath.Join(state, "asks", asks.BookFileName))
	if err != nil {
		t.Fatal(err)
	}
	// No sharing: the rename that keeps the Book aside is refused while
	// this handle is open.
	held, err := syscall.CreateFile(path, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The opening waits for the file within its own time: the holder lets
	// go while it waits.
	release := sync.OnceFunc(func() { syscall.CloseHandle(held) })
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		time.AfterFunc(heldBookRelease, release)
		return p.DecisionEpochContext(ctx)
	})
	t.Cleanup(release)
	a.openAfterRights(t.Context(), policy, false)
	// On a busy PC the holder may let go after the start's time: the
	// opening goes on until it can keep the Book aside.
	asksOpened(t, a)
	asksTakeAQuestion(t, a)
	if kept, _ := filepath.Glob(filepath.Join(state, "asks", asks.BookFileName+".bad-*")); len(kept) != 1 {
		t.Fatalf("the Book of the earlier rights state is not kept: %v", kept)
	}
}

// failingEpoch fails every epoch read until the returned release is called.
func failingEpoch(t *testing.T) (release func(), reads *atomic.Int32) {
	t.Helper()
	var released atomic.Bool
	reads = new(atomic.Int32)
	replaceEpoch(t, func(ctx context.Context, p *rights.DecisionPolicy) (string, error) {
		reads.Add(1)
		if !released.Load() {
			return "", os.ErrPermission
		}
		return p.DecisionEpochContext(ctx)
	})
	return func() { released.Store(true) }, reads
}

// shortStart makes the start's opening time the rights read budget.
func shortStart(t *testing.T) {
	t.Helper()
	t.Cleanup(listen.SetIOIdle(rights.DecisionReadBudget))
}

// An epoch that cannot be read for longer than the start's time leaves the
// Book closed while the start goes on; the opening goes on and the Book
// opens once the epoch reads. Nothing is reported for a closing that ends
// within a minute.
func TestEpochReadsFailingPastTheStartOpenTheBookLater(t *testing.T) {
	shortStart(t)
	options, _ := isolatedRuntime(t)
	a, policy, reported := unopenedAsks(t, options)
	release, reads := failingEpoch(t)
	a.openAfterRights(t.Context(), policy, false)
	if _, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{}); err == nil {
		t.Fatal("a Book not yet compared with the rights took a question")
	}
	if err := a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	tried := reads.Load()
	release()
	asksOpened(t, a)
	if reads.Load() <= tried {
		t.Fatal("the Book opened without reading the epoch again")
	}
	asksTakeAQuestion(t, a)
	if len(*reported) != 0 {
		t.Fatalf("a closing shorter than a minute was reported: %v", *reported)
	}
}

// A Book file another process holds past the start's time is kept aside
// once the holder lets go, and the Book opens in the same run.
func TestABookHeldPastTheStartOpensLater(t *testing.T) {
	shortStart(t)
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := asks.OpenApplicationBook(filepath.Join(state, "asks"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := earlier.OpenAfterRights(t.Context(), func() (string, error) { return "an-earlier-epoch", nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	a, policy, _ := unopenedAsks(t, options)
	path, err := syscall.UTF16PtrFromString(filepath.Join(state, "asks", asks.BookFileName))
	if err != nil {
		t.Fatal(err)
	}
	held, err := syscall.CreateFile(path, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { syscall.CloseHandle(held) })
	t.Cleanup(release)
	a.openAfterRights(t.Context(), policy, false)
	if a.opening.closed.Load() == nil {
		t.Fatal("the Book opened while its file was held")
	}
	release()
	asksOpened(t, a)
	asksTakeAQuestion(t, a)
	if kept, _ := filepath.Glob(filepath.Join(state, "asks", asks.BookFileName+".bad-*")); len(kept) != 1 {
		t.Fatalf("the Book of the earlier rights state is not kept: %v", kept)
	}
}

// A first use raised while the Book is closed waits within its caller's
// time and is asked once the Book opens.
func TestAFirstUseRaisedWhileTheBookIsClosedIsAskedOnceItOpens(t *testing.T) {
	shortStart(t)
	options, _ := isolatedRuntime(t)
	a, policy, _ := unopenedAsks(t, options)
	release, _ := failingEpoch(t)
	a.openAfterRights(t.Context(), policy, false)
	if err := a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: a.rights.owner, Program: appProgram("editor")}
	type asked struct {
		decision rwire.Decision
		question string
	}
	done := make(chan asked, 1)
	caller := testCaller(t)
	go func() {
		decision, question := a.rights.decideAskingForQuestion(caller, subject, nil, "abstraction.model/lookup", "hf")
		done <- asked{decision, question}
	}()
	release()
	got := <-done
	if got.decision.Outcome != rwire.DecisionOutcomeNotGranted || got.question == "" {
		t.Fatalf("the first use read %v with question %q after the Book opened", got.decision.Outcome, got.question)
	}
	record, found, err := a.book.ApplicationRecord(got.question)
	if err != nil || !found || !record.Pending() {
		t.Fatalf("the question is not waiting in the Book: %+v %v %v", record, found, err)
	}
}

// An answer the person gives while the Book is closed records nothing and
// reads unavailable, and the question window sends it again; once the Book
// opens the same answer is recorded on the question that waited.
func TestAnAnswerGivenWhileTheBookIsClosedCountsOnceItOpens(t *testing.T) {
	shortStart(t)
	options, _ := isolatedRuntime(t)
	a, policy, _ := unopenedAsks(t, options)
	epoch, err := policy.DecisionEpochContext(t.Context())
	if err != nil || epoch == "" {
		t.Fatalf("the rights state has no epoch: %q %v", epoch, err)
	}
	// The previous run's Book, compared with the same rights state, holds
	// a waiting question.
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := asks.OpenApplicationBook(filepath.Join(state, "asks"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := earlier.OpenAfterRights(t.Context(), func() (string, error) { return epoch, nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	waiting, _, err := earlier.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{})
	if err != nil {
		t.Fatal(err)
	}
	release, _ := failingEpoch(t)
	a.openAfterRights(t.Context(), policy, false)
	if err := a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.book.AnswerLegacyApplicationAs(waiting.ID, "once", true, "", nil); err == nil {
		t.Fatal("a closed Book recorded an answer")
	}
	release()
	asksOpened(t, a)
	record, outcome, err := a.book.AnswerLegacyApplicationAs(waiting.ID, "once", true, "", nil)
	if err != nil || outcome != "answered" || record.Option != "once" {
		t.Fatalf("the answer sent again reads %q: %+v %v", outcome, record, err)
	}
}

// An epoch that never reads keeps the Book closed: the start goes on, a
// question is refused, and the runtime's end stops the opening.
func TestAnEpochThatNeverReadsKeepsTheBookClosedAndTheStartGoesOn(t *testing.T) {
	shortStart(t)
	options, _ := isolatedRuntime(t)
	a, policy, _ := unopenedAsks(t, options)
	failingEpoch(t)
	a.openAfterRights(t.Context(), policy, false)
	if _, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{}); err == nil {
		t.Fatal("a closed Book took a question")
	}
	a.stopOpening()
	if err := a.awaitBook(t.Context()); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("the stopped opening reads %v", err)
	}
}

// A Book file held while the runtime loads it leaves the asks composed and
// the Book closed; the Book opens in the same run once the holder lets go.
func TestABookHeldWhileItLoadsOpensInTheSameRun(t *testing.T) {
	shortStart(t)
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	earlier, err := asks.OpenApplicationBook(filepath.Join(state, "asks"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := earlier.OpenAfterRights(t.Context(), func() (string, error) { return "an-earlier-epoch", nil }, func(string) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	path, err := syscall.UTF16PtrFromString(filepath.Join(state, "asks", asks.BookFileName))
	if err != nil {
		t.Fatal(err)
	}
	held, err := syscall.CreateFile(path, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { syscall.CloseHandle(held) })
	t.Cleanup(release)
	a, policy, reported := unopenedAsks(t, options)
	if a == nil || !slices.ContainsFunc(*reported, func(err error) bool { return strings.Contains(err.Error(), "could not be read at the start") }) {
		t.Fatalf("the asks were not composed with the cause reported: %v %v", a, *reported)
	}
	a.openAfterRights(t.Context(), policy, false)
	if _, _, err := a.book.AskApplication("app-scope", "test app", "req-1", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{}); err == nil {
		t.Fatal("a Book that was never read took a question")
	}
	release()
	asksOpened(t, a)
	asksTakeAQuestion(t, a)
}

// Another account's Book can never open: the opening ends at the start and
// a call that waits for the Book returns at once with the refusal.
func TestAnotherAccountsBookEndsTheOpeningAndAWaitingCallReturns(t *testing.T) {
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(privateInput(t, "..", "openabstractions-flat", "abstraction-asks", "go", "testdata", "published", "0.9.1-preview.4", "permissions.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("FIXTURE-ACCOUNT"), []byte(owner.Uid+"-another"))
	if err := os.MkdirAll(filepath.Join(state, "asks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "asks", asks.BookFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	a, policy, _ := unopenedAsks(t, options)
	waited := make(chan error, 1)
	caller := testCaller(t)
	go func() { waited <- a.awaitBook(caller) }()
	a.openAfterRights(t.Context(), policy, false)
	if err := <-waited; !errors.Is(err, asks.ErrBookRefused) {
		t.Fatalf("the waiting call read %v", err)
	}
	if a.opening.stop != nil {
		t.Fatal("the opening goes on for a Book that can never open")
	}
	after, err := os.ReadFile(filepath.Join(state, "asks", asks.BookFileName))
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatalf("another account's Book changed: %v", err)
	}
}
