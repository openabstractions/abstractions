package main

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	facade "github.com/openabstractions/abstraction-facade/go"
	client "github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// trayTestBook starts an isolated runtime exposing only a question operator
// this test process is authorized against, the way first_use_panel_test.go
// trusts a fixture runtime. It returns the loaded book, so the test can admit
// questions directly, and the operator client the tray polls through.
func trayTestBook(t *testing.T, session ...func(*identity.Peer) (string, bool)) (*asks.Book, *askclient.Operator) {
	t.Helper()
	own(t)
	dir := t.TempDir()
	book, err := asks.LoadApplicationBook(dir + "/questions.json")
	if err != nil {
		t.Fatal(err)
	}
	self := func(ctx context.Context, peer *identity.Peer) bool {
		process, err := peer.Process.AtLeast(listen.Program.Process)
		return err == nil && process.PID == os.Getpid() && ctx.Err() == nil
	}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.QuestionBook = book
		if len(session) > 0 {
			o.QuestionPresenter = session[0]
		}
		o.QuestionEndpoint = listen.Endpoint(fmt.Sprintf("tray-asks-%d", os.Getpid()))
		o.QuestionOperator = func(ctx context.Context, peer *identity.Peer) error {
			if !self(ctx, peer) {
				return fmt.Errorf("not this test")
			}
			return nil
		}
	})
	operator, err := panelMachine().ResolveAsksOperator(context.Background(), facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	return book, operator
}

func ask(t *testing.T, book *asks.Book, requestKey, program, action, resource string) string {
	t.Helper()
	// Permission occurrences carry a canonical program tuple, even when the
	// fixture's visible requester name is a short file name.
	if !filepath.IsAbs(program) {
		absolute, err := filepath.Abs(program)
		if err != nil {
			t.Fatal(err)
		}
		program = absolute
	}
	record, outcome, err := book.AskApplication("test-scope", "test-program", requestKey, asks.FirstUseKey,
		map[string]string{"program": program, "action": action, "resource": resource}, listen.Seen{Why: "test"})
	if err != nil || outcome != "pending" {
		t.Fatalf("admit %s: outcome %q err %v", requestKey, outcome, err)
	}
	return record.ID
}

// trayObserve resolves the tray's operator as the presenter loops do and
// reads one observation after cursor without waiting.
func trayObserve(t *testing.T, cursor string, announcer *trayAnnouncer) (trayChanges, *askclient.Operator) {
	t.Helper()
	operator, err := resolveTrayOperator(t.Context(), panelMachine())
	if err != nil {
		t.Fatal(err)
	}
	observed, err := observeTray(t.Context(), operator, defaultPresenterPermissions, cursor, 0, announcer)
	if err != nil {
		t.Fatal(err)
	}
	return observed, operator
}

func TestTrayAnnouncerAnnouncesEachNewPendingQuestionOnce(t *testing.T) {
	book, operator := trayTestBook(t)
	firstID := ask(t, book, "q1", "one.exe", "abstraction.model/lookup", "hf")

	announcer := newTrayAnnouncer()
	observed, polled := trayObserve(t, "", announcer)
	if polled == nil || observed.next == "" {
		t.Fatal("the present returns the cursor of the next observation")
	}
	if len(observed.fresh) != 1 || observed.fresh[0].ID != firstID {
		t.Fatalf("the present should announce the one pending question, got %+v", observed.fresh)
	}

	// Observing again with nothing new announces nothing.
	observed, _ = trayObserve(t, observed.next, announcer)
	if !observed.quiet || len(observed.fresh) != 0 {
		t.Fatalf("second observation re-announced: %+v", observed)
	}

	// A second, distinct pending question is announced once, on its own.
	secondID := ask(t, book, "q2", "two.exe", "abstraction.inference/complete", "openai")
	observed, _ = trayObserve(t, observed.next, announcer)
	if len(observed.fresh) != 1 || observed.fresh[0].ID != secondID {
		t.Fatalf("third observation should announce only the new question, got %+v", observed)
	}

	// Answering the first question and retiring the second settle both; a
	// later present still never re-announces either id.
	if _, err := operator.AnswerQuestionContext(context.Background(), firstID, "allow"); err != nil {
		t.Fatal(err)
	}
	if _, err := operator.RetireQuestionContext(context.Background(), secondID); err != nil {
		t.Fatal(err)
	}
	observed, _ = trayObserve(t, observed.next, announcer)
	if len(observed.fresh) != 0 || !slices.Contains(observed.settled, firstID) || !slices.Contains(observed.settled, secondID) {
		t.Fatalf("answered/retired questions: %+v", observed)
	}
	if present, _ := trayObserve(t, "", announcer); len(present.fresh) != 0 {
		t.Fatalf("answered/retired questions were re-announced: %+v", present)
	}
}

func TestTrayPollOnlyServiceAdmittedConsent(t *testing.T) {
	book, _ := trayTestBook(t)
	ordinary, outcome, err := book.AskApplication("app-scope", "ordinary-app", "ordinary", "download.reach", map[string]string{"host": "example.com"}, listen.Seen{})
	if err != nil || outcome != "pending" {
		t.Fatalf("ordinary admission: %s %v", outcome, err)
	}
	serviceID := ask(t, book, "service", "one.exe", "abstraction.model/lookup", "hf")
	observed, _ := trayObserve(t, "", newTrayAnnouncer())
	if fresh := observed.fresh; len(fresh) != 1 || fresh[0].ID != serviceID {
		t.Fatalf("automatic observation included application request: %+v", fresh)
	}
	manual := trayQuestionViewForAsker(askclient.RecordMetadata{ID: ordinary.ID, Key: ordinary.Key, Text: ordinary.Text, Options: ordinary.Options}, trayPublisher{}, nil, "")
	if selection, err := selectNativeQuestionPresentation(manual); err != nil || selection.consent {
		t.Fatalf("manual legacy review acquired security presentation: %+v %v", selection, err)
	}
}

func TestTrayAnnouncerCanRequeuePromptDismissedBySessionLock(t *testing.T) {
	announcer := newTrayAnnouncer()
	record := askclient.RecordMetadata{ID: "lock-question", Key: asks.AgentEnrollmentKey}
	if got := announcer.update([]askclient.RecordMetadata{record}); len(got) != 1 {
		t.Fatalf("first poll should announce the question, got %+v", got)
	}
	if got := announcer.update([]askclient.RecordMetadata{record}); len(got) != 0 {
		t.Fatalf("question should not repeat before lock, got %+v", got)
	}
	announcer.forget(record.ID)
	if got := announcer.update([]askclient.RecordMetadata{record}); len(got) != 1 {
		t.Fatalf("lock dismissal should leave question ready after unlock, got %+v", got)
	}
}

func TestTrayUnavailableRuntimeResolvesNoOperator(t *testing.T) {
	own(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	principal := identity.User{Kind: "windows", SID: account.Uid, UID: -1, GID: -1}
	if runtime.GOOS != "windows" {
		uid, _ := strconv.Atoi(account.Uid)
		gid, _ := strconv.Atoi(account.Gid)
		principal = identity.User{Kind: "posix", UID: uid, GID: gid}
	}
	// An endpoint nothing is listening on: resolution fails the way an
	// absent or not-yet-started runtime does, the same fixture
	// explore_panel_test.go builds for the same purpose.
	absent := client.NewVerified(listen.Endpoint(fmt.Sprintf("tray-absent-%d", time.Now().UnixNano())),
		listen.ServerExpectation{Principal: principal, Program: exe})
	previous := panelMachine
	panelMachine = func() *facade.Machine { return absent }
	t.Cleanup(func() { panelMachine = previous })

	if operator, err := resolveTrayOperator(t.Context(), panelMachine()); err == nil || operator != nil {
		t.Fatal("expected an unavailable runtime to resolve no operator")
	}
}

func TestTrayMixedQuestionOrderSurvivesDeferral(t *testing.T) {
	record := func(id, key, at string) askclient.RecordMetadata {
		return askclient.RecordMetadata{ID: id, Key: key, Asked: at}
	}
	legacy := []askclient.RecordMetadata{
		record("legacy-tie", asks.FirstUseKey, "2026-11-13T09:00:01Z"),
		record("legacy-later", asks.FirstUseKey, "2026-11-13T09:00:02Z"),
	}
	typed := []askclient.RecordMetadata{
		record("typed-first", asksTypedPermissionKey, "2026-11-13T09:00:00.5Z"),
		record("typed-tie", asksTypedPermissionKey, "2026-11-13T10:00:01+01:00"),
	}
	pending := orderTrayQuestions(legacy, typed)
	announcer := newTrayAnnouncer()
	fresh := announcer.update(pending)
	var presented []string
	present := func(_ context.Context, row askclient.RecordMetadata) presentResult {
		presented = append(presented, row.ID)
		if row.ID == "legacy-tie" && len(presented) == 2 {
			return presentResult{Outcome: presentDeferred}
		}
		return presentResult{Outcome: presentClosed}
	}
	for attempt := range 2 {
		batch := fresh
		if attempt != 0 {
			batch = announcer.update(orderTrayQuestions(legacy, typed))
		}
		if !presentFresh(t.Context(), batch, present, announcer, func() { t.Fatal("opened Questions") }) {
			t.Fatal("presentation ended")
		}
	}
	want := []string{"typed-first", "legacy-tie", "legacy-tie", "typed-tie", "legacy-later"}
	if !slices.Equal(presented, want) {
		t.Fatalf("presented %v, want %v", presented, want)
	}
}
