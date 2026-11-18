//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
	"golang.org/x/sys/windows"
)

func TestSavedProviderImageLaunchRequiresCurrentHeldProof(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	prepareSavedProviderFixture(t, r, run)
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	r.providers.principal = principal
	spec := registry3Candidate(t, "saved-image-test").Spec
	spec.Program = program
	facet := &spec.Providers[0]
	facet.Services = []string{inference.ImageContract}
	facet.Models = []registration.ScopedModel{{Modality: "image", Model: "flux2-klein-4b-compact"}}
	registered := r.registerProgram(run.ctx, caller, "", true, spec, fileid.Self)
	if registered.Outcome != registration.OutcomeApplied {
		t.Fatal(registered)
	}
	rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	key := rows[0].Key
	question := programKeepQuestion(t, run, key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, key)
		return found && row.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	files, _, _, err := run.d.programProviderSnapshot(run.ctx)
	if err != nil || len(files) != 1 || files[0].Disabled {
		t.Fatalf("native Keep did not publish its provider: %+v %v", files, err)
	}
	f := files[0]
	readPin, _, err := run.d.programImage(run.ctx, key)
	if err != nil || readPin == nil || readPin.ImageSHA256 == "" {
		t.Fatalf("native Keep lacks the image hash: %+v %v", readPin, err)
	}
	assertInventory := func(why string, offered bool) {
		t.Helper()
		list, _, err := r.providers.list()
		if err != nil || len(list) != 1 || list[0].Why != why {
			t.Fatalf("native inventory: %+v %v, want %q", list, err, why)
		}
		if got := slices.ContainsFunc(r.providers.nativeInferenceHosts(), func(host *router.Host) bool {
			return host.Name == spec.Providers[0].Name
		}); got != offered {
			t.Fatalf("router offer = %t, want %t", got, offered)
		}
	}
	assertInventory("", true)
	route := router.New(r.providers.nativeInferenceHosts()...)
	request := router.Request{Profile: router.ProfileImage, Model: "flux2-klein-4b-compact", Fresh: true}
	pick, _, err := route.RouteContext(run.ctx, request)
	if err != nil || pick.Host != spec.Providers[0].Name {
		t.Fatalf("approved passive route: %+v %v", pick, err)
	}
	offers, _, err := route.OfferContext(run.ctx, request)
	if err != nil || len(offers) != 1 {
		t.Fatalf("approved passive offer: %+v %v", offers, err)
	}
	legacyPin := *readPin
	legacyPin.ImageSHA256 = ""
	if held, why := run.d.holdSavedProviderImage(run.ctx, legacyPin); held != nil || why != programChangedReason {
		if held != nil {
			held.Close()
		}
		t.Fatalf("legacy unsigned image with no digest: held=%v, why=%q", held != nil, why)
	}

	// The same native start boundary is called with a sentinel instead of a
	// child process. Opening for writes without truncating tests file custody.
	startResult := errors.New("fixture reached the child start boundary")
	start := func() (providerChild, error) {
		writer, err := os.OpenFile(program, os.O_WRONLY, 0)
		if writer != nil {
			writer.Close()
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			t.Fatalf("approved image was not held across the start boundary: %v", err)
		}
		return nil, startResult
	}
	s := &providerSupervisor{p: r.providers, file: f}
	if child, err, why := s.startWithSavedImage(run.ctx, start); child != nil || !errors.Is(err, startResult) || why != "" {
		t.Fatalf("same pinned image did not reach start: %v %v %q", child, err, why)
	}
	neverStart := func() (providerChild, error) {
		t.Fatal("unproved provider reached the child start boundary")
		return nil, nil
	}
	t.Run("unreadable image", func(t *testing.T) {
		writer, err := os.OpenFile(program, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal("failed child start retained the image hold", err)
		}
		defer writer.Close()
		// The existing router host still points to this supervisor. Neither
		// direct fresh request depends on an inventory refresh to disarm it.
		offers, _, err := route.OfferContext(run.ctx, request)
		if err != nil || len(offers) != 0 {
			t.Fatalf("unreadable image was offered by the existing host: %+v %v", offers, err)
		}
		pick, _, err := route.RouteContext(run.ctx, request)
		if err != nil || pick.Host != "" {
			t.Fatalf("unreadable image was picked from the existing host: %+v %v", pick, err)
		}
		if reading, why, image := observeRegistrationImage(run.ctx, program, readPin); reading != 0 || why != "identity:unavailable" || image != nil {
			t.Fatalf("inconclusive cold read became contradictory: %v %q %+v", reading, why, image)
		}
		assertInventory(programUnverifiedReason, false)
		if child, err, why := s.startWithSavedImage(run.ctx, func() (providerChild, error) {
			t.Fatal("unreadable image reached the child start boundary")
			return nil, nil
		}); child != nil || err != nil || why != programUnverifiedReason {
			t.Fatalf("unreadable image: %v %v %q", child, err, why)
		}
	})
	assertInventory("", true)
	t.Run("native admission publishes outside Start", func(t *testing.T) {
		p := r.providers
		hosts := p.nativeInferenceHosts()
		if len(hosts) != 1 {
			t.Fatal("expected one prepared provider host", hosts)
		}
		host := hosts[0]
		supervisor := p.lookup(host.Name)
		if supervisor == nil || !checksSavedProviderImage(supervisor.file) || supervisor.file.bindingID() != host.BindingID {
			t.Fatal("fixture lacks the exact saved-image binding")
		}
		// Drive only the readiness reading. The fixture never serves or starts
		// the supervised process, including when the underlying file is open.
		supervisor.set(legacy.DeclarationReadinessReady, "")
		t.Cleanup(func() { supervisor.set(legacy.DeclarationReadinessIdle, "") })
		ctx, cancel := runtimeTestContext(t, t.Context())
		defer cancel()
		ctx = inference.WithAdmissionProfile(ctx, router.ProfileImage)
		model := "flux2-klein-4b-compact"
		if why, ok := p.registrationAdmit(ctx, host, model); !ok || why != "" || activated(supervisor) {
			t.Fatalf("readable approved binding: allowed=%t, reason=%q", ok, why)
		}
		p.followReturnedProviderImages(t.Context())
		watchEntered, releaseWatch := make(chan struct{}, 1), make(chan struct{})
		defer close(releaseWatch)
		p.Watch(func() {
			// A real mediation Watch can be waiting for the same Start to
			// leave its admission lock. Park the publication without a cycle.
			select {
			case watchEntered <- struct{}{}:
			default:
			}
			<-releaseWatch
		})
		writer, err := os.OpenFile(program, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
		type admission struct {
			why string
			ok  bool
		}
		result := make(chan admission, 1)
		go func() {
			why, ok := p.registrationAdmit(ctx, host, model)
			result <- admission{why: why, ok: ok}
		}()
		select {
		case <-watchEntered:
		case <-ctx.Done():
			t.Fatal("observed provider image loss did not reach Watch")
		}
		select {
		case blocked := <-result:
			if blocked.ok || blocked.why != programUnverifiedReason || activated(supervisor) {
				t.Fatalf("unreadable approved binding: allowed=%t, reason=%q", blocked.ok, blocked.why)
			}
		case <-ctx.Done():
			t.Fatal("provider Watch still blocks native Start's image admission")
		}
	})
	t.Run("config preflight reopens on later demand", func(t *testing.T) {
		withConfig := f
		facet := *f.ProviderFacet
		facet.ConfigKeys = []string{"fixture.unknownConfigKey"}
		withConfig.ProviderFacet = &facet
		retry := &providerSupervisor{p: r.providers, file: withConfig, wanted: make(chan struct{}), retry: make(chan struct{}, 1)}
		// The first config check fails before output or process creation.
		// A write hold also prevents any later native image guard from starting.
		writer, err := os.OpenFile(program, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
		if more, ready := retry.launch(0); more || ready || retry.imageBlockReason() != programUnverifiedReason || !retry.imageActivationWait {
			t.Fatalf("failed config preflight did not wait for demand: more=%t ready=%t why=%q", more, ready, retry.imageBlockReason())
		}
		retry.activate()
		if len(retry.retry) != 0 {
			t.Fatal("a failed check retried before a new image reading")
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		retry.file = f
		if why := retry.checkRouteImage(run.ctx); why != "" || len(retry.retry) != 0 {
			t.Fatalf("a valid passive image reading should remain idle: %q", why)
		}
		retry.activate()
		if len(retry.retry) != 1 || retry.file.Generation != f.Generation {
			t.Fatal("later demand failed to wake the same registration generation")
		}
	})
	s.file.Declaration.Arguments = append(slices.Clone(f.Declaration.Arguments), "stale-launch")
	if child, err, why := s.startWithSavedImage(run.ctx, neverStart); child != nil || err != nil || why != programUnverifiedReason {
		t.Fatalf("stale provider declaration: %v %v %q", child, err, why)
	}
	s.file = f
	current, _ := programRegistrationNow(run.d, key)
	spec.Providers[0].Models = append(spec.Providers[0].Models, registration.ScopedModel{Modality: "image", Model: "another-fixture-model"})
	if edited := r.registerProgram(run.ctx, caller, current.Revision, false, spec, fileid.Self); edited.Outcome != registration.OutcomeApplied {
		t.Fatal("pending provider change", edited)
	}
	if child, err, why := s.startWithSavedImage(run.ctx, neverStart); child != nil || err != nil || why != programUnverifiedReason {
		t.Fatalf("pending registration authorized a fresh process: %v %v %q", child, err, why)
	}
}

func prepareSavedProviderFixture(t *testing.T, r *runtimeRegistry, run *selfRegisteredRun) {
	t.Helper()
	options, _ := isolatedRuntime(t)
	r.providers.endpointFor = options.endpointFor
	r.providers.retiring = map[string]*providerSupervisor{}
	if err := r.providers.adoptProgramRegistrations(run.ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.providers.Close(); err != nil {
			t.Error(err)
		}
	})
}

func TestProgramReviewMaskRechecksLowerProviderBeforeEffect(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	ctx := t.Context()
	const name = "group-review-mask-fixture"
	registry3WriteLegacy(t, p.installation, registry3LegacyFile(name, program))
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	keys := []string{rows[0].Key}
	release, allowed := p.lockProgramReviewMask(ctx, keys)
	if !allowed {
		t.Fatal("current installation provider could not enter review")
	}
	release()
	// The mask is installed through the same observed-byte writer and lock
	// used by a person withdrawing an installed provider.
	p.mu.Lock()
	_, raw, err := p.disabledDeclarations()
	if err == nil {
		err = p.setDisabledObserved(ctx, name, true, raw, nil)
	}
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	release, allowed = p.lockProgramReviewMask(ctx, keys)
	if release != nil {
		release()
	}
	if allowed {
		t.Fatal("a prior successful preflight overrode the person's off choice")
	}
}

func TestContainedUnsignedProviderWithoutHashGetsCurrentImageReview(t *testing.T) {
	r, run, first, q, prior := keptUnpinnedContainedProvider(t)
	group := &shippedProgramReview{report: func(err error) { t.Error(err) }}
	group.lockProviderIntent = r.providers.lockProgramReviewIntent
	group.attach(run.k)
	t.Cleanup(group.stop)
	r.providers.programReviewChanged = group.requestRecheck
	observe, cancel := context.WithCancel(run.ctx)
	defer cancel()
	programsChanged := run.d.programsChanged
	// Cancel the observing pass immediately after its durable write. The
	// next independent Registry change must deliver the pending review.
	run.d.programsChanged = cancel
	r.providers.reviewReturnedProviderImages(observe)
	run.d.programsChanged = programsChanged
	if observe.Err() == nil || group.openQuestion(first.Key, first.Revision) != "" {
		t.Fatal("the fixture did not leave a committed reading awaiting review")
	}
	list, _, err := r.providers.list()
	if err != nil || len(list) != 1 || list[0].Readiness != legacy.DeclarationReadinessDisabled || list[0].Why != programChangedReason {
		t.Fatalf("legacy unsigned image was offered before its question: %+v %v", list, err)
	}
	changed, found := programRegistrationNow(run.d, first.Key)
	if !found || changed.Verification != registration.VerificationChanged || changed.VerificationReason != "identity:unpinned" {
		t.Fatal("changed provider lost its registration", changed)
	}
	programsChanged()
	if err := group.recheck.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	id := group.openQuestion(first.Key, changed.Revision)
	if id == "" || id == q.ID {
		t.Fatal("the committed image received no new current-image question", id)
	}
	review, found, err := run.f.a.book.ApplicationRecord(id)
	if err != nil || !found || review.Content == nil {
		t.Fatal(review, err)
	}
	facts, err := asks.ProgramReviewFactsFromSlots(review.Content.Slots)
	if err != nil || len(facts.Targets) != 1 || facts.Targets[0].Image != prior.ImageSHA256 || facts.Targets[0].FileKey != prior.FileKey {
		t.Fatalf("question did not capture the exact existing image: %+v %v", facts, err)
	}
	answer(t, run.f, id, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, first.Key)
		return found && row.State == registration.StateEnabled && row.Verification == registration.VerificationUnverified
	})
	current, _, err := run.d.programImage(run.ctx, first.Key)
	if err != nil || current == nil || current.FileKey != prior.FileKey || current.ImageSHA256 != prior.ImageSHA256 {
		t.Fatalf("current-image Keep did not persist the reviewed pin: %+v %v", current, err)
	}
}

func keptUnpinnedContainedProvider(t *testing.T) (*runtimeRegistry, *selfRegisteredRun, registration.Registration, asks.Record, applicationV3Source) {
	t.Helper()
	r, run, caller, initial := registry3UnsignedPersonFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A disposable provider sits in the test runtime's native tools tree.
	// Its file never changes and no provider starts in this test.
	tools, err := os.MkdirTemp(filepath.Dir(self), "oa-returned-image-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(tools) })
	program := copyTestBinaryTo(t, tools, "unsigned-returned")
	t.Cleanup(func() { os.Remove(program) })
	if program == initial {
		t.Fatal("fixture did not use its own contained provider path")
	}
	prepareSavedProviderFixture(t, r, run)
	first := registry3RegisterUnsigned(t, r, run, caller, program)
	q := programKeepQuestion(t, run, first.Key)
	answer(t, run.f, q.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, first.Key)
		return found && row.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, q.ID)
	prior, _, err := run.d.programImage(run.ctx, first.Key)
	if err != nil || prior == nil || prior.ImageSHA256 == "" {
		t.Fatalf("initial pin: %+v %v", prior, err)
	}
	// This is the pre-pin schema's saved source. The real CAS fixture keeps
	// the exact registration, original file key and initial person answer.
	legacyRecord := run.d.editProgramRegistration(run.ctx, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		source := rows.programSources[first.Key]
		source.ImageSHA256 = ""
		rows.programSources[first.Key] = source
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if legacyRecord.Outcome != registration.OutcomeApplied {
		t.Fatal(legacyRecord)
	}
	return r, run, first, q, *prior
}

func TestReturnedProviderReviewResumesAnUnaskedCommitOnRestart(t *testing.T) {
	r, run, original, _, prior := keptUnpinnedContainedProvider(t)
	observe, cancel := context.WithCancel(run.ctx)
	defer cancel()
	run.d.programsChanged = cancel
	r.providers.reviewReturnedProviderImages(observe)
	reading, found := run.d.programReviewReading(run.ctx, original.Key)
	if observe.Err() == nil || !found || reading.record.Verification != registration.VerificationChanged || reading.approval.Review != "" {
		t.Fatalf("lost-pass fixture did not commit an unasked change: %+v", reading)
	}

	run.native = true
	run.start(t)
	if err := run.f.a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	group := &shippedProgramReview{report: func(err error) { t.Error(err) }}
	group.lockProviderIntent = r.providers.lockProgramReviewIntent
	group.attach(run.k)
	t.Cleanup(group.stop)
	id := group.openQuestion(original.Key, reading.record.Revision)
	review, found, err := run.f.a.book.ApplicationRecord(id)
	if id == "" || err != nil || !found || !review.Pending() || review.Content == nil {
		t.Fatalf("restart did not raise the committed review: %+v, %v", review, err)
	}
	facts, err := asks.ProgramReviewFactsFromSlots(review.Content.Slots)
	if err != nil || len(facts.Targets) != 1 || facts.Targets[0].Revision != reading.record.Revision || facts.Targets[0].Image != prior.ImageSHA256 {
		t.Fatalf("restart reviewed a different revision or image: %+v %v", facts, err)
	}
}

func TestReturnedProviderReadingConflictsAfterRevisionMoves(t *testing.T) {
	r, run, original, _, _ := keptUnpinnedContainedProvider(t)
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
	change := run.d.editProgramRegistration(run.ctx, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		row, _ := rows.programRecord(original.Key)
		next, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		row.Revision = next
		rows.keepProgramShape(original.Key, row, row.Spec)
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: next}, nil
	})
	if change.Outcome != registration.OutcomeApplied || change.Revision == revision {
		t.Fatal("fixture did not move the registration", change)
	}
	var publications int
	run.d.programsChanged = func() { publications++ }
	files, _, _, err := r.providers.readWithDisabled(true)
	if err != nil || len(files) != 1 || !r.providers.providerImageReadingCurrent(files[0], "") {
		t.Fatalf("fixture does not reach the registration CAS: %+v %v", files, err)
	}
	got := r.providers.writeProviderImageReading(run.ctx, files[0], savedProviderLaunch{source: *source, revision: revision}, held,
		false, registration.VerificationChanged, "identity:unpinned", nil)
	if got.Outcome != registration.OutcomeConflict || publications != 0 {
		t.Fatalf("stale reading acted after its revision moved: %+v, %d publications", got, publications)
	}
	reading, ok := run.d.programReviewReading(run.ctx, original.Key)
	if !ok || reading.record.Revision != change.Revision || reading.record.Verification == registration.VerificationChanged || reading.approval.Review != "" {
		t.Fatalf("stale reading changed the successor: %+v", reading)
	}
}

func TestPersistedMissingProviderRestoresTheSameImageWithoutRuntimeRestart(t *testing.T) {
	for _, off := range []bool{false, true} {
		name := "enabled"
		if off {
			name = "off"
		}
		t.Run(name, func(t *testing.T) {
			r, run, caller, program := registry3UnsignedPersonFixture(t)
			prepareSavedProviderFixture(t, r, run)
			first := registry3RegisterUnsigned(t, r, run, caller, program)
			question := programKeepQuestion(t, run, first.Key)
			answer(t, run.f, question.ID, "keep")
			waitDirectory(t, run.d, func() bool {
				row, found := programRegistrationNow(run.d, first.Key)
				return found && row.State == registration.StateEnabled
			})
			waitUnfollowed(t, run.k, question.ID)
			if off {
				current, _ := programRegistrationNow(run.d, first.Key)
				enabled := false
				answer := r.changeProgram(run.ctx, caller, current.Revision,
					registration.FacetReference{Kind: registration.FacetKindProvider, Name: first.Spec.Providers[0].Name}, &enabled)
				if answer.Outcome != registration.OutcomeApplied {
					t.Fatal("person could not turn the provider off", answer)
				}
			}
			kept, _, err := run.d.programImage(run.ctx, first.Key)
			if err != nil || kept == nil || kept.ImageSHA256 == "" {
				t.Fatalf("saved image: %+v %v", kept, err)
			}
			away := program + ".away"
			if err := os.Rename(program, away); err != nil {
				t.Fatal(err)
			}
			// Seed the persisted absence observation produced by earlier runtime
			// adoption. The fixture keeps its genuine registry record and proof.
			missing := run.d.editProgramRegistration(run.ctx, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
				row, _ := rows.programRecord(first.Key)
				row.Verification, row.VerificationReason = registration.VerificationMissing, "identity:missing"
				rows.keepProgramShape(first.Key, row, row.Spec)
				return registration.Change{Outcome: registration.OutcomeApplied, Revision: row.Revision}, nil
			})
			if missing.Outcome != registration.OutcomeApplied || r.providers.lookup(first.Spec.Providers[0].Name) != nil {
				t.Fatal("persisted missing registration entered supervision", missing)
			}
			r.providers.followReturnedProviderImages(run.ctx)
			if err := os.Rename(away, program); err != nil {
				t.Fatal(err)
			}
			// This is the same live registry/runtime owner that recorded absence.
			// Requests in the fixture are passive, with no launch or inference.
			list, _, err := r.providers.list()
			if err != nil || len(list) != 1 {
				t.Fatalf("live registry: %+v %v", list, err)
			}
			if err := r.providers.returnedImageReview.Load().RequestAndWait(); err != nil {
				t.Fatal(err)
			}
			current, found := programRegistrationNow(run.d, first.Key)
			if !found || current.Revision != missing.Revision {
				t.Fatal("return changed the saved registration", current)
			}
			image, _, err := run.d.programImage(run.ctx, first.Key)
			if err != nil || image == nil || *image != *kept {
				t.Fatalf("return changed the saved image evidence: %+v %v", image, err)
			}
			if off {
				if current.State != registration.StateDisabled || current.Verification != registration.VerificationMissing ||
					r.providers.lookup(first.Spec.Providers[0].Name) != nil {
					t.Fatal("same-image return reopened a provider the person turned off", current)
				}
				return
			}
			if current.State != registration.StateEnabled || current.Verification != registration.VerificationUnverified ||
				r.providers.lookup(first.Spec.Providers[0].Name) == nil {
				t.Fatal("held same-image return did not recover without restarting", current)
			}
		})
	}
}

func TestProviderWithoutSavedImageCannotApproveReturnedFile(t *testing.T) {
	for _, scenario := range []string{"live", "startup", "history unavailable", "attach live", "attach startup"} {
		t.Run(scenario, func(t *testing.T) {
			p, d, _ := registry3LegacyFixture(t)
			t.Cleanup(func() { p.Close() })
			ctx := t.Context()
			const name = "no-saved-image"
			program := filepath.Join(t.TempDir(), "inert-provider.exe")
			file := registry3LegacyFile(name, program)
			attach := scenario == "attach live" || scenario == "attach startup"
			if attach {
				file.Declaration.Activation = legacy.ActivationAttach.String()
			}
			file.Declaration.Contracts = []string{inference.ImageContract}
			file.Declaration.Models = []string{"image:flux2-klein-4b-compact"}
			registry3WriteLegacy(t, p.dir, file)
			options, _ := isolatedRuntime(t)
			p.endpointFor = options.endpointFor
			principal, err := currentPrincipal()
			if err != nil {
				t.Fatal(err)
			}
			p.principal = principal
			if err := p.adoptProgramRegistrations(ctx); err != nil {
				t.Fatal(err)
			}
			rows, _, _, _, _, err := d.programRegistrations(ctx)
			if err != nil || len(rows) != 1 || rows[0].Verification != registration.VerificationMissing || rows[0].IdentityEvidence != registration.IdentityEvidenceNone {
				t.Fatal("fixture needs a retained program missing before first image proof", rows, err)
			}
			key, revision := rows[0].Key, rows[0].Revision
			if scenario == "history unavailable" {
				// The earlier format can supply a locator without saying
				// whether a lookup ever failed. Keep its real record and CAS.
				out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
					row, _ := s.programRecord(key)
					row.Verification, row.VerificationReason = registration.VerificationUnverified, "identity:none"
					s.keepProgramShape(key, row, row.Spec)
					return registration.Change{Outcome: registration.OutcomeApplied, Revision: row.Revision}, nil
				})
				if out.Outcome != registration.OutcomeApplied {
					t.Fatal(out)
				}
			}
			addInertFile := func() {
				t.Helper()
				if err := os.WriteFile(program, []byte("Inert test data. This file is not an executable."), 0600); err != nil {
					t.Fatal(err)
				}
			}
			reopen := func() {
				t.Helper()
				if err := p.Close(); err != nil {
					t.Fatal(err)
				}
				d = registration1459Directory(t, filepath.Dir(d.dir))
				p = &runtimeProviders{
					dir: p.dir, installation: p.installation, disabledPath: p.disabledPath, report: p.report,
					registrationDirectory: func() *applicationDirectory { return d },
					supervisors:           map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{}),
					endpointFor: options.endpointFor, principal: principal,
				}
				if err := p.adoptProgramRegistrations(ctx); err != nil {
					t.Fatal(err)
				}
			}
			assertNoApproval := func() {
				t.Helper()
				image, gotRevision, err := d.programImage(ctx, key)
				if err != nil || image != nil || gotRevision != revision {
					t.Fatalf("passive return changed source or revision: %+v %q %v", image, gotRevision, err)
				}
				row, found := programRegistrationNow(d, key)
				if !found || row.IdentityEvidence != registration.IdentityEvidenceNone || row.Verification == registration.VerificationVerified {
					t.Fatalf("passive return changed program evidence: %+v", row)
				}
				list, _, err := p.list()
				if err != nil || len(list) != 1 || list[0].Why != programUnverifiedReason || list[0].Readiness != legacy.DeclarationReadinessNotReady {
					t.Fatalf("passive return reading: %+v %v", list, err)
				}
				if hosts := p.nativeInferenceHosts(); len(hosts) != 0 {
					t.Fatalf("passive return entered the router: %+v", hosts)
				}
				if attach {
					if p.lookup(name) != nil {
						t.Fatal("an attach-only registration with no image evidence entered supervision")
					}
					return
				}
				files, _, _, err := d.programProviderSnapshot(ctx)
				if err != nil || len(files) != 1 {
					t.Fatal(files, err)
				}
				supervisor := &providerSupervisor{p: p, file: files[0]}
				child, err, why := supervisor.startWithSavedImage(ctx, func() (providerChild, error) {
					t.Fatal("no-evidence image reached the start boundary")
					return nil, nil
				})
				if child != nil || err != nil || why != programUnverifiedReason {
					t.Fatalf("no-evidence start guard: %v %v %q", child, err, why)
				}
			}
			addInertFile()
			if scenario != "live" && scenario != "attach live" {
				reopen()
			}
			assertNoApproval()
			reopen()
			assertNoApproval()
			_, current, err := p.readCached()
			if err != nil {
				t.Fatal(err)
			}
			if removed := p.removeAdmitted(ctx, current, name, nil); removed.Outcome != legacy.DeclarationEditOutcomeApplied {
				t.Fatalf("person could not remove the no-evidence program: %+v", removed)
			}
			if row, found := programRegistrationNow(d, key); found {
				t.Fatal("removed registration still stands", row)
			}
		})
	}
}
