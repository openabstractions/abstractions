//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// Owner's PC, 2026-11-12: the model host read program:changed, its review
// question had expired, and nothing raised it again: chat refused for hours
// with no question to answer. A need for a model of a changed program now
// answers program:changed and raises its review again when the one asked
// expired.
func TestChangedProgramIsAskedAgainAtTheNextNeed(t *testing.T) {
	r, run, caller, _ := registry3UnsignedPersonFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	// The review reads only programs in the runtime's own folder.
	file, err := os.CreateTemp(filepath.Dir(self), "oa-changed-need-*.exe")
	if err != nil {
		t.Fatal(err)
	}
	program := file.Name()
	t.Cleanup(func() { os.Remove(program) })
	if _, err := file.Write(data); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	record := registry3RegisterUnsigned(t, r, run, caller, program)
	answer(t, run.f, programKeepQuestion(t, run, record.Key).ID, "keep")
	waitDirectory(t, run.d, func() bool {
		v, ok := programRegistrationNow(run.d, record.Key)
		return ok && v.State == registration.StateEnabled
	})
	out := run.d.editProgramRegistration(run.ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		v := s.programs[record.Key]
		v.Verification, v.VerificationReason = registration.VerificationChanged, "identity:changed"
		s.programs[record.Key] = v
		source := s.programSources[record.Key]
		source.FileKey = "the-image-before"
		s.programSources[record.Key] = source
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	group := &shippedProgramReview{report: func(err error) { t.Log(err) }}
	group.attach(run.k)
	r.providers.programReviewNeed = group.need

	if why := r.providers.waitingReason(run.ctx, "literal:model", "chat"); why != programChangedReason {
		t.Fatal("chat's wait", why)
	}
	asked := group.question
	if q, found, err := run.f.a.book.ApplicationRecord(asked); asked == "" || err != nil || !found || !q.Pending() || q.Key != asks.ProgramReviewKey {
		t.Fatal("the need raised no review", asked, found, err)
	}
	r.providers.waitingReason(run.ctx, "literal:model", "chat")
	if group.question != asked {
		t.Fatal("a second need asked another question", group.question, asked)
	}

	if err := run.f.a.book.SetPendingLifetime(time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if _, found, err := run.f.a.book.ApplicationRecord(asked); err != nil || found {
		t.Fatal("question did not expire", found, err)
	}
	// The need comes while the Book's clock stays past the first question's
	// lifetime, as in TestRegistryV3ExpiredKeepIsAskedAgainAtTheNextNeed.
	if why := r.providers.waitingReason(run.ctx, "literal:model", "chat"); why != programChangedReason {
		t.Fatal("chat's wait after expiry", why)
	}
	if err := run.f.a.book.SetPendingLifetime(asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	again := group.question
	if q, found, err := run.f.a.book.ApplicationRecord(again); again == asked || err != nil || !found || !q.Pending() {
		t.Fatal("the need after expiry did not ask again", again, asked, found, err)
	}
	pending := 0
	for _, q := range run.f.a.book.List(true) {
		if q.Key == asks.ProgramReviewKey {
			pending++
		}
	}
	if pending != 1 {
		t.Fatal("pending reviews", pending)
	}
}

func TestProviderCloseCancelsReturnedImageReadingBeforeJoiningItsFence(t *testing.T) {
	r, run, original, _, _ := keptUnpinnedContainedProvider(t)
	p := r.providers
	source, revision, err := run.d.programImage(run.ctx, original.Key)
	if err != nil || source == nil {
		t.Fatal(source, err)
	}
	held, digest, err := captureReturnedProviderImage(run.ctx, source.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if reason := observedProviderChangeReason(held, digest, *source); reason != "identity:unpinned" {
		t.Fatal("expected the actual old proof to need review", reason)
	}
	files, _, _, err := p.readWithDisabled(true)
	if err != nil || len(files) != 1 || !p.providerImageReadingCurrent(files[0], "") {
		t.Fatalf("fixture lacked a current provider for the Registry CAS: %+v %v", files, err)
	}

	parent, cancelParent := context.WithCancel(run.ctx)
	leave := make(chan struct{})
	release := sync.OnceFunc(func() { close(leave) })
	guard := &shutdownImageRecheck{
		activationImageHold: held,
		entered:             make(chan struct{}),
		cancelled:           make(chan error, 1),
		leave:               leave,
	}
	changed := make(chan registration.Change, 1)
	worker := watch.NewRecheck(parent, 0, func(ctx context.Context) {
		changed <- p.writeProviderImageReading(ctx, files[0], savedProviderLaunch{source: *source, revision: revision}, guard,
			false, registration.VerificationChanged, "identity:unpinned", nil)
	})
	p.returnedImageReview.Store(worker)
	defer func() {
		cancelParent()
		release()
		worker.Stop()
	}()
	worker.Request()
	// This bound guards the fixture's channel joins if the old lock order
	// returns. The observing pass itself has only its parent's lifetime.
	limit, cancelLimit := context.WithTimeout(t.Context(), watch.MaxWait)
	defer cancelLimit()
	select {
	case <-guard.entered:
	case out := <-changed:
		t.Fatal("the pass left before reaching the Registry CAS", out)
	case <-limit.Done():
		t.Fatal("the observing pass never reached the Registry CAS")
	}
	if p.mu.TryLock() {
		p.mu.Unlock()
		t.Fatal("the pass did not hold the provider fence")
	}

	closed := make(chan error, 1)
	go func() { closed <- p.Close() }()
	select {
	case err := <-guard.cancelled:
		if !errors.Is(err, context.Canceled) || parent.Err() != nil {
			t.Fatalf("Close did not independently cancel the pass: pass=%v parent=%v", err, parent.Err())
		}
	case <-limit.Done():
		t.Fatal("Close did not cancel the pass while it held the provider fence")
	}
	select {
	case err := <-closed:
		t.Fatal("Close returned before the cancelled pass left the Registry CAS", err)
	default:
	}
	release()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-limit.Done():
		t.Fatal("Close did not finish after the pass released the provider fence")
	}
	if out := <-changed; out.Outcome == registration.OutcomeApplied {
		t.Fatal("the cancelled reading committed during shutdown", out)
	}
	reading, found := run.d.programReviewReading(run.ctx, original.Key)
	if !found || reading.record.Revision != revision || reading.record.Verification == registration.VerificationChanged || reading.approval.Review != "" {
		t.Fatalf("shutdown altered the committed registration or its review: %+v", reading)
	}
}

type shutdownImageRecheck struct {
	activationImageHold
	entered   chan struct{}
	cancelled chan error
	leave     <-chan struct{}
}

func (h *shutdownImageRecheck) Recheck(ctx context.Context) error {
	close(h.entered)
	<-ctx.Done()
	err := ctx.Err()
	h.cancelled <- err
	<-h.leave
	return err
}
