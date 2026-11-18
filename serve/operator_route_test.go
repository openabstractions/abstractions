package main

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	resclient "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// heldUnloadFixture is a model host whose memory the person keeps, an
// agent's residents@1 over the runtime's change gate with a real asks Book,
// and a presenter that watches while watching is set.
type heldUnloadFixture struct {
	in        *askerFixture
	book      *resourceservice.Book
	asks      *asks.Book
	modelHost resourceservice.Subject
	agent     resourceservice.Subject
	residents *runtimeResidents
	watching  atomic.Bool
}

func newHeldUnloadFixture(t *testing.T) *heldUnloadFixture {
	t.Helper()
	f := &heldUnloadFixture{modelHost: askerSubject("modelhostd"), agent: askerSubject("agent")}
	in := newAskerFixture(120 * askersGiB)
	f.in = in
	book, err := resourceservice.OpenBook(resourceservice.BookOptions{
		Table: resourceservice.NewTable(in, nil, time.Nanosecond), Settle: 3 * time.Second, Hold: permitFixtureHold,
		Yield: func(_ context.Context, program string) error {
			if program == f.modelHost.Program {
				return errors.New("the person keeps this app's memory")
			}
			return nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	f.book = book
	held := book.Acquire(context.Background(), f.modelHost, fixturePeer(), instrument.Card0, 40*askersGiB, 0)
	if held.Outcome != rwire.AcquireOutcomeAcquired {
		t.Fatal(held.Outcome)
	}
	book.Label(f.modelHost, held.Lease.ID, "qwen")
	in.occupyAs(f.modelHost, 40*askersGiB)
	c, r := changeGateUnit(t, true)
	r.operatorDirect = func(*identity.Peer) bool { return false }
	c.presenter = f.watching.Load
	f.asks = c.asks.book
	f.residents = &runtimeResidents{book: book, modelHosts: func() []string { return []string{f.modelHost.Program} },
		gate: func() *rightsChanges { return c }, subject: func(*identity.Peer) (resourceservice.Subject, error) { return f.agent, nil }}
	return f
}

// unload calls Unload on its own goroutine.
func (f *heldUnloadFixture) unload(ctx context.Context) <-chan routerwire.ResidentChange {
	out := make(chan routerwire.ResidentChange, 1)
	go func() { out <- f.residents.Unload(ctx, &identity.Peer{}, modelHostName, "qwen") }()
	return out
}

// questionPoll is how often a test reads held questions again; each wait
// itself ends with the test's context.
const questionPoll = time.Millisecond

// pending waits until count questions are pending and returns them.
func (f *heldUnloadFixture) pending(t *testing.T, count int) []asks.Record {
	t.Helper()
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	for {
		records, _, err := f.asks.ApplicationHistory()
		if err != nil {
			t.Fatal(err)
		}
		var open []asks.Record
		for _, q := range records {
			if q.Pending() {
				open = append(open, q)
			}
		}
		if len(open) == count {
			return open
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%d questions pending, want %d", len(open), count)
		case <-time.After(questionPoll):
		}
	}
}

// An agent's Free memory past the keep switch raises one question naming
// the agent, and an identical second call joins it. The Panel window's
// meets the same question, naming the Panel. Allow unloads once as
// the person's, and both calls read unloaded.
func TestAgentFreeMemoryPastKeepAsksOnceAndAllowUnloadsOnce(t *testing.T) {
	f := newHeldUnloadFixture(t)
	f.watching.Store(true)
	first, second := f.unload(context.Background()), f.unload(context.Background())
	questions := f.pending(t, 1)
	if q := questions[0]; q.Key != asks.RightsChangeKey || !strings.Contains(q.Text, "Let "+filepath.Base(f.agent.Program)+" free the 42.9 GB qwen uses, which you keep for "+filepath.Base(f.modelHost.Program)+"? Program ") {
		t.Fatalf("the question %s reads %q", q.Key, q.Text)
	}
	answered := make(chan rwire.YieldRequest, 1)
	go func() {
		page, err := f.book.Observe(context.Background(), f.modelHost, "", 10000)
		if err != nil || len(page.Requests) != 1 {
			close(answered)
			return
		}
		f.in.occupy(f.modelHost.Program, 0)
		f.book.Answer(f.modelHost, page.Requests[0].ID, rwire.YieldAnswerYielded, "")
		answered <- page.Requests[0]
	}()
	if _, _, err := f.asks.AnswerApplication(questions[0].ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if request := <-answered; request.Reason != resclient.UnloadReason(true, f.agent.Program) {
		t.Fatalf("the model host was asked %+v", request)
	}
	for _, call := range []<-chan routerwire.ResidentChange{first, second} {
		if got := <-call; got.Outcome != routerwire.ResidentOutcomeUnloaded {
			t.Fatalf("a call read %+v", got)
		}
	}
	if page, err := f.book.Observe(context.Background(), f.modelHost, "", 0); err == nil && len(page.Requests) > 1 {
		t.Fatalf("Allow unloaded more than once: %+v", page.Requests)
	}
}

// The Panel window's Free memory past the keep switch is held for the same
// question, naming the Panel.
func TestPanelFreeMemoryPastKeepAsksTheQuestion(t *testing.T) {
	f := newHeldUnloadFixture(t)
	f.watching.Store(true)
	gate := f.residents.gate()
	gate.r.operatorDirect = func(*identity.Peer) bool { return true }
	f.agent = resourceservice.Subject{Account: gate.r.owner, Program: gate.r.operators[1]}
	ctx, end := context.WithCancel(context.Background())
	call := f.unload(ctx)
	question := f.pending(t, 1)[0]
	if !strings.Contains(question.Text, "Let the OpenAbstractions Panel free the 42.9 GB qwen uses, which you keep for "+filepath.Base(f.modelHost.Program)+"? Program ") {
		t.Fatalf("the Panel's question reads %q", question.Text)
	}
	end()
	if got := <-call; got.Outcome == routerwire.ResidentOutcomeUnloaded {
		t.Fatalf("the Panel's held call unloaded: %+v", got)
	}
}

// Not now reads kept; with no presenter watching the call reads kept and
// asks nothing; a call that ends before the answer withdraws its question
// and does nothing.
func TestHeldFreeMemoryNotNowNoPresenterAndAnEndedCall(t *testing.T) {
	f := newHeldUnloadFixture(t)
	if got := <-f.unload(context.Background()); got.Outcome != routerwire.ResidentOutcomeKept || got.Reason != errHeldNoPresenter.Error() {
		t.Fatalf("with no presenter the call read %+v", got)
	}
	if records, _, _ := f.asks.ApplicationHistory(); len(records) != 0 {
		t.Fatalf("no presenter, yet asked %v", records)
	}
	f.watching.Store(true)
	call := f.unload(context.Background())
	question := f.pending(t, 1)[0]
	if _, _, err := f.asks.AnswerApplication(question.ID, "not_now"); err != nil {
		t.Fatal(err)
	}
	if got := <-call; got.Outcome != routerwire.ResidentOutcomeKept {
		t.Fatalf("Not now read %+v", got)
	}
	ctx, end := context.WithCancel(context.Background())
	call = f.unload(ctx)
	f.pending(t, 1)
	end()
	if got := <-call; got.Outcome == routerwire.ResidentOutcomeUnloaded {
		t.Fatalf("an ended call unloaded: %+v", got)
	}
	f.pending(t, 0)
	if page, err := f.book.Observe(context.Background(), f.modelHost, "", 0); err == nil && len(page.Requests) != 0 {
		t.Fatalf("an ended call asked the model host: %+v", page.Requests)
	}
}

// Allow frees only what the question showed: a holding the person keeps
// that grew while the question was open reads kept, and the model host is
// asked nothing.
func TestHeldFreeMemoryAllowFreesOnlyWhatWasShown(t *testing.T) {
	f := newHeldUnloadFixture(t)
	f.watching.Store(true)
	call := f.unload(context.Background())
	question := f.pending(t, 1)[0]
	more := f.book.Acquire(context.Background(), f.modelHost, fixturePeer(), instrument.Card0, 10*askersGiB, 0)
	if more.Outcome != rwire.AcquireOutcomeAcquired {
		t.Fatal(more.Outcome)
	}
	f.book.Label(f.modelHost, more.Lease.ID, "qwen")
	if _, _, err := f.asks.AnswerApplication(question.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if got := <-call; got.Outcome != routerwire.ResidentOutcomeKept {
		t.Fatalf("Allow over a grown set read %+v", got)
	}
	if page, err := f.book.Observe(context.Background(), f.modelHost, "", 0); err == nil && len(page.Requests) != 0 {
		t.Fatalf("the model host was asked past what the person was shown: %+v", page.Requests)
	}
}

// A registered title that reads as OpenAbstractions' own requester words
// is not shown; the program reads by its file title.
func TestARegisteredTitleCannotReadAsOpenAbstractions(t *testing.T) {
	at := func(name string) string { return filepath.Join(fixtureProgramFolder, name) }
	c := &rightsChanges{title: func(_ context.Context, program string) (string, error) {
		return map[string]string{at("panel.exe"): "the OpenAbstractions Panel", at("cli.exe"): "The Command-Line",
			at("open.exe"): "My Open Abstractions", at("zero.exe"): "the 0penAbstractions Panel",
			at("cyr.exe"): "the OpеnАbstractions Panel", at("unknown.exe"): "An Unknown-Program", at("claude.exe"): "Claude"}[program], nil
	}}
	for program, want := range map[string]string{at("panel.exe"): "panel.exe", at("cli.exe"): "cli.exe",
		at("open.exe"): "open.exe", at("zero.exe"): "zero.exe", at("cyr.exe"): "cyr.exe", at("unknown.exe"): "unknown.exe",
		at("claude.exe"): "Claude"} {
		if got := c.appWords(t.Context(), program); got != want {
			t.Errorf("%s reads %q, want %q", program, got, want)
		}
	}
}

// fixtureProgramFolder is an absolute folder on this system for programs
// the test names and never runs.
var fixtureProgramFolder = map[bool]string{true: `C:\a`, false: "/a"}[runtime.GOOS == "windows"]
