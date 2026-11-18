package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// registrationDuringAdoption is a directory whose runtime adopts host
// permissions at start and holds that adoption open.
func registrationDuringAdoption(t *testing.T) (*applicationDirectory, *runtimeHostBindings, rights.Subject) {
	t.Helper()
	state := privatetest.Dir(t)
	app := rights.Subject{Account: "account", Program: filepath.Join(state, "editor.exe")}
	d, err := openTestApplications(state, "account", func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := &runtimeHostBindings{startedView: make(chan struct{})}
	d.hostBindingOwner.Store(&runtimeProviders{hostBindings: b})
	b.current.Store(&hostBindingPublication{adopting: true})
	return d, b, app
}

// An app registers while the start adopts host permissions. The
// registration waits outside the directory lock and is applied once the
// adoption ends.
func TestARegistrationDuringStartupAdoptionIsAppliedAfterIt(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	d, b, app := registrationDuringAdoption(t)
	waiting := make(chan struct{}, 1)
	signal := func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	b.adoptionWaits.Store(&signal)
	got := make(chan wire.ApplicationChange, 1)
	go func() {
		got <- d.register(ctx, app, wire.ApplicationDescriptor{Name: "editor", Program: app.Program, Title: "Editor"})
	}()
	select {
	case <-waiting:
	case change := <-got:
		t.Fatalf("the registration answered during the adoption: %+v", change)
	case <-ctx.Done():
		t.Fatal("the registration never met the adoption")
	}
	// The directory lock is free while the registration waits.
	if !d.lock(ctx) {
		t.Fatal("the waiting registration kept the directory lock")
	}
	d.unlock()
	if !b.swapCurrent(b.current.Load(), &hostBindingPublication{}) {
		t.Fatal("the adoption could not end")
	}
	if change := <-got; change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the registration after the adoption: %+v", change)
	}
	if !d.lockRead(ctx) {
		t.Fatal(ctx.Err())
	}
	_, kept := d.descriptors["editor"]
	d.mu.RUnlock()
	if !kept {
		t.Fatal("the registration was not kept")
	}
}

// A caller whose deadline ends during the adoption gets its own deadline,
// and nothing is written.
func TestARegistrationWhoseDeadlineEndsDuringAdoptionAnswersItsDeadline(t *testing.T) {
	d, b, app := registrationDuringAdoption(t)
	ctx, cancel := context.WithCancel(t.Context())
	stop := func() { cancel() }
	b.adoptionWaits.Store(&stop)
	if change := d.register(ctx, app, wire.ApplicationDescriptor{Name: "editor", Program: app.Program, Title: "Editor"}); change.Outcome != wire.ApplicationOutcomeUnavailable {
		t.Fatalf("the registration at its deadline: %+v", change)
	}
	if !d.lock(t.Context()) {
		t.Fatal("the directory lock stayed taken")
	}
	_, kept := d.descriptors["editor"]
	d.unlock()
	if ctx.Err() == nil || kept {
		t.Fatalf("the registration was kept after its deadline: %t", kept)
	}
}

// A writer that meets the adoption while it holds the directory lock stored
// nothing; it runs again once the adoption ends, holding no lock meanwhile.
func TestAWriterThatMeetsStartupAdoptionRunsAgainAfterIt(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	d, b, _ := registrationDuringAdoption(t)
	end := func() {
		if !d.lock(ctx) {
			t.Error("the waiting writer kept the directory lock")
			return
		}
		d.unlock()
		b.swapCurrent(b.current.Load(), &hostBindingPublication{})
	}
	b.adoptionWaits.Store(&end)
	runs := 0
	err := d.afterStartupAdoption(ctx, func() error {
		runs++
		if !d.lock(ctx) {
			return ctx.Err()
		}
		defer d.unlock()
		return d.persistLocked(ctx, map[string]wire.ApplicationDescriptor{})
	})
	if err != nil || runs != 2 {
		t.Fatalf("runs %d: %v", runs, err)
	}
}

// heldAdoption holds the start's adoption open until the test ends it, and
// reports each time a caller waits for it.
func heldAdoption(t *testing.T, d *applicationDirectory, b *runtimeHostBindings) (waits <-chan struct{}, end func()) {
	t.Helper()
	waiting := make(chan struct{}, 1)
	signal := func() {
		select {
		case waiting <- struct{}{}:
		default:
		}
	}
	b.adoptionWaits.Store(&signal)
	return waiting, func() {
		if !d.lock(t.Context()) {
			t.Fatal("the waiting writer kept the directory lock")
		}
		d.unlock()
		if !b.swapCurrent(b.current.Load(), &hostBindingPublication{}) {
			t.Fatal("the adoption could not end")
		}
	}
}

// A pending app's question mark written while the start adopts host
// permissions waits for the adoption and is kept after it.
func TestAQuestionMarkDuringStartupAdoptionIsKeptAfterIt(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	d, b, app := registrationDuringAdoption(t)
	adopting := b.current.Load()
	b.current.Store(&hostBindingPublication{})
	// A registration revision is 48 hex digits.
	const revision = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718"
	mark := newSelfMark(app.Program, asks.Publisher{})
	mark.RegistrationRevision = revision
	if r := d.addDescriptor(ctx, wire.ApplicationDescriptor{Name: "editor", Program: app.Program, Title: "Editor"}, &mark); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	b.current.Store(adopting)
	waits, end := heldAdoption(t, d, b)
	got := make(chan bool, 1)
	go func() { got <- d.setQuestionForRevision(ctx, "editor", app.Program, "question-1", revision) }()
	select {
	case <-waits:
	case changed := <-got:
		t.Fatalf("the question mark answered %t during the adoption", changed)
	case <-ctx.Done():
		t.Fatal("the question mark never met the adoption")
	}
	end()
	if !<-got {
		t.Fatal("the question mark was not kept after the adoption")
	}
	if !d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
	d.unlock()
	if err != nil || marks["editor"].Question != "question-1" {
		t.Fatalf("the kept mark: %+v %v", marks["editor"], err)
	}
}

// A program review recorded while the start adopts host permissions waits
// for the adoption and then runs once more.
func TestAProgramReviewMarkDuringStartupAdoptionRunsAfterIt(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	d, b, _ := registrationDuringAdoption(t)
	waits, end := heldAdoption(t, d, b)
	got := make(chan error, 1)
	go func() { got <- (&shippedProgramReview{d: d, question: "question-1"}).markReview(ctx, nil) }()
	select {
	case <-waits:
	case err := <-got:
		t.Fatalf("the review mark answered during the adoption: %v", err)
	case <-ctx.Done():
		t.Fatal("the review mark never met the adoption")
	}
	end()
	if err := <-got; errors.Is(err, errHostAdoptionActive) {
		t.Fatalf("the review mark did not run again after the adoption: %v", err)
	}
}
