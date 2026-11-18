//go:build windows

package main

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A kept provider that serves chat is declared again with video, and the
// change waits for the person's Keep. Chat keeps its declaration and binding
// unchanged; the video model answers approval:pending. Keeping the change
// serves both (owner's R31 PC, 2026-11-12: `models host --get` disabled
// every chat model while its Keep question waited).
func TestRegistryV3ChangeWaitsWhileLastKeptDeclarationServes(t *testing.T) {
	testRegistryV3KeepCarriesServedHost(t, false)
}

func TestGroupedKeepCarriesExactlyServedHostAllow(t *testing.T) {
	testRegistryV3KeepCarriesServedHost(t, true)
}

func testRegistryV3KeepCarriesServedHost(t *testing.T, grouped bool) {
	t.Helper()
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	if grouped {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		program = copyContainedProgramReviewImage(t, self, data)
	}
	record := registry3RegisterUnsigned(t, r, run, caller, program)
	initialQuestion := programKeepQuestion(t, run, record.Key).ID
	answer(t, run.f, initialQuestion, "keep")
	waitDirectory(t, run.d, func() bool {
		v, ok := programRegistrationNow(run.d, record.Key)
		return ok && v.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, initialQuestion)
	served := func() providerFile {
		t.Helper()
		files, _, _, err := run.d.programProviderSnapshot(run.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range servingView(files) {
			if f.Declaration.Name == "unsigned" {
				return f
			}
		}
		t.Fatal("provider not projected", files)
		return providerFile{}
	}
	binding := func() string {
		r.providers.mu.Lock()
		defer r.providers.mu.Unlock()
		bindings, _ := r.providers.registrationBindingsLocked()
		return bindings["unsigned"]
	}
	kept := served()
	keptBinding := binding()
	if kept.Disabled || keptBinding == "" || keptBinding != kept.bindingID() {
		t.Fatal("kept provider does not serve", kept.Disabled, keptBinding)
	}
	rightsState := run.f.a.rights
	const action = inference.ActionComplete
	if err := rightsState.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, r.providers, rightsState)
	run.d.hostBindingOwner.Store(r.providers)
	rule := rwire.PolicyRule{Subject: run.f.cli, Action: action, Resource: inference.ResourceHost("unsigned"), Permit: true}
	if err := rightsState.ensureAutomaticPermissions(run.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: rightsState.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	if got := rightsState.policy.Decide(rule.Subject, action, rule.Resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("initial served host Allow: %+v", got)
	}

	current, _ := programRegistrationNow(run.d, record.Key)
	spec := current.Spec
	spec.Providers = slices.Clone(spec.Providers)
	spec.Providers[0].Services = append(slices.Clone(spec.Providers[0].Services), inference.VideoContract)
	spec.Providers[0].Models = append(slices.Clone(spec.Providers[0].Models), registration.ScopedModel{Modality: "video", Model: "ltx-2.5"})
	if grouped {
		run.d.askKeep = nil
	}
	out := r.registerProgram(run.ctx, caller, current.Revision, false, spec, fileid.Self)
	if out.Outcome != registration.OutcomeApplied || out.Reason != approvalPendingReason {
		t.Fatal("re-declaration", out)
	}
	waiting := served()
	if waiting.Disabled || waiting.bindingID() != kept.bindingID() || binding() != keptBinding ||
		!slices.Equal(waiting.Declaration.Models, kept.Declaration.Models) || !slices.Equal(waiting.waiting, []string{"video:ltx-2.5"}) {
		t.Fatal("the kept declaration stopped serving while the change waits", waiting.Disabled, waiting.Declaration.Models, waiting.waiting)
	}
	// Listings and edits read the change as declared, waiting.
	listed, _, _, err := run.d.programProviderSnapshot(run.ctx)
	if err != nil || !slices.ContainsFunc(listed, func(f providerFile) bool {
		return f.Declaration.Name == "unsigned" && f.Disabled && f.disabledReason() == approvalPendingReason && slices.Contains(f.Declaration.Models, "video:ltx-2.5")
	}) {
		t.Fatal("the listing does not show the waiting change", listed, err)
	}
	if why := r.providers.waitingReason(run.ctx, "literal:model", "chat"); why != "" {
		t.Fatal("chat reads as waiting", why)
	}
	if why := r.providers.waitingReason(run.ctx, "ltx-2.5", "video"); why != approvalPendingReason {
		t.Fatal("video's wait", why)
	}

	var group *shippedProgramReview
	var question string
	if grouped {
		group = &shippedProgramReview{
			report:             func(err error) { t.Error(err) },
			lockProviderIntent: r.providers.lockProgramReviewIntent,
		}
		group.snapshot(run.ctx, []shippedImageReviewCandidate{{record.Key, out.Revision, "approval:pending"}})
		group.attach(run.k)
		t.Cleanup(group.stop)
		group.mu.Lock()
		question = group.question
		group.mu.Unlock()
		if question == "" {
			t.Fatal("the native grouped question was not admitted")
		}
		if got, known := r.providers.hostBindings.currentHostBinding("unsigned"); !known || got != keptBinding {
			t.Fatalf("recording the grouped question displaced the serving binding: got %q, known %t", got, known)
		}
		if got := rightsState.policy.Decide(rule.Subject, action, rule.Resource); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("recording the grouped question displaced the serving Allow: %+v", got)
		}
	} else {
		question = programKeepQuestion(t, run, record.Key).ID
	}
	answer(t, run.f, question, "keep")
	waitDirectory(t, run.d, func() bool {
		v, ok := programRegistrationNow(run.d, record.Key)
		return ok && v.State == registration.StateEnabled
	})
	if group != nil {
		group.effectMu.Lock()
		group.effectMu.Unlock()
	} else {
		waitUnfollowed(t, run.k, question)
	}
	after := served()
	if after.Disabled || !slices.Contains(after.Declaration.Models, "video:ltx-2.5") || len(after.waiting) != 0 {
		t.Fatal("the kept change does not serve", after.Disabled, after.Declaration.Models, after.waiting)
	}
	if why := r.providers.waitingReason(run.ctx, "ltx-2.5", "video"); why != "" {
		t.Fatal("video still waits after Keep", why)
	}
	if after.bindingID() == keptBinding {
		t.Fatal("the new Keep still serves the old binding")
	}
	if got := rightsState.policy.Decide(rule.Subject, action, rule.Resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the exact kept replacement lost the bound Allow: %+v", got)
	}
}

func TestTypedProgramEditsRespectReservedSibling(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	candidate := registry3Candidate(t, "unsigned")
	candidate.Spec.Program = program
	sibling := candidate.Spec.Providers[0]
	sibling.Name, sibling.Endpoint = "sibling", "sibling"
	candidate.Spec.Providers = append(candidate.Spec.Providers, sibling)
	out := r.registerProgram(run.ctx, caller, "", true, candidate.Spec, fileid.Self)
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("registered program: %+v, %v", rows, err)
	}
	key := rows[0].Key
	question := programKeepQuestion(t, run, key).ID
	answer(t, run.f, question, "keep")
	waitDirectory(t, run.d, func() bool {
		record, found := programRegistrationNow(run.d, key)
		return found && record.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question)

	p := r.providers
	bindFixtureHostRights(t, p, run.f.a.rights)
	run.d.hostBindingOwner.Store(p)
	reserved, err := p.selectedHostDeclaration("unsigned")
	if err != nil || reserved.Disabled || !hostRightsDeclaration(reserved) {
		t.Fatalf("reserve serving sibling: %+v, %v", reserved, err)
	}
	receipt := p.newHostRemoval()
	defer receipt.finish()
	_, finish := p.beginHostRemovalEdit(run.ctx, reserved.Declaration.Name)
	if finish == nil {
		t.Fatal("removal edit unavailable")
	}
	defer finish()
	p.mu.Lock()
	ok := receipt.reserveLocked(reserved)
	p.mu.Unlock()
	if !ok {
		t.Fatal("removal reservation unavailable")
	}

	record, _ := programRegistrationNow(run.d, key)
	spec := record.Spec
	spec.Providers = []registration.ProviderFacet{sibling}
	if out := r.registerProgram(run.ctx, caller, record.Revision, false, spec, fileid.Self); out.Outcome != registration.OutcomeConflict || out.Reason != "retiring" {
		t.Fatalf("replace omitted the reserved sibling: %+v", out)
	}
	off := false
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: sibling.Name}
	if out := r.changeProgram(run.ctx, caller, record.Revision, facet, &off); out.Outcome != registration.OutcomeConflict || out.Reason != "retiring" {
		t.Fatalf("setting sibling intent changed the reserved declaration: %+v", out)
	}
	if after, found := programRegistrationNow(run.d, key); !found || after.Revision != record.Revision || after.State != registration.StateEnabled || len(after.Spec.Providers) != 2 {
		t.Fatalf("refused edits changed the registration: %+v", after)
	}
}

func TestTypedRemoveRetiresServedPredecessorWithAnotherFacetKind(t *testing.T) {
	registry, run, caller, program := registry3UnsignedPersonFixture(t)
	record := registry3RegisterUnsigned(t, registry, run, caller, program)
	question := programKeepQuestion(t, run, record.Key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		current, found := programRegistrationNow(run.d, record.Key)
		return found && current.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	current, _ := programRegistrationNow(run.d, record.Key)
	const name, sibling = "unsigned", "sibling"
	spec := current.Spec
	spec.Providers = slices.Clone(spec.Providers)
	spec.Providers[0].Name, spec.Providers[0].Endpoint = sibling, sibling
	spec.Servers = []registration.ServerFacet{{Name: name, Base: "https://host.fixture.invalid", Kind: "openai-compatible", Hosted: true, Modalities: []string{"chat"}}}
	pending := registry.registerProgram(run.ctx, caller, current.Revision, false, spec, fileid.Self)
	if pending.Outcome != registration.OutcomeApplied || pending.Reason != approvalPendingReason {
		t.Fatalf("pending change: %+v", pending)
	}
	p, r := registry.providers, run.f.a.rights
	const action = inference.ActionComplete
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, p, r)
	run.d.hostBindingOwner.Store(p)
	old, err := p.selectedHostDeclaration(name)
	if err != nil || old.Disabled || old.RegistrationKey != record.Key || legacyProviderFacet(old).Kind != registration.FacetKindProvider {
		t.Fatalf("served predecessor: %+v, %v", old, err)
	}
	resource := inference.ResourceHost(name)
	rule := rwire.PolicyRule{Subject: run.f.cli, Action: action, Resource: resource, Permit: true}
	if err := r.ensureAutomaticPermissions(run.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: r.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(rule.Subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("served predecessor had no bound Allow: %+v", got)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindHost, Name: name}
	operator := inference.Subject{Account: run.f.panel.Account, Program: run.f.panel.Program}
	if out := registry.changeProgram(run.ctx, operator, pending.Revision, facet, nil); out.Outcome != registration.OutcomeApplied || out.Removal == nil || out.Removal.Facet != facet {
		t.Fatalf("typed Remove named the wrong facet: %+v", out)
	}
	if read := r.policy.ReadRule(rule.Subject, action, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("served predecessor's Allow remains: %+v", read)
	}
	after, found := programRegistrationNow(run.d, record.Key)
	if !found || len(after.Spec.Servers) != 0 || len(after.Spec.Providers) != 1 || after.Spec.Providers[0].Name != sibling {
		t.Fatalf("typed Remove touched the wrong Registry data: %+v", after)
	}
}

func TestLegacyWithdrawRetiresLastKeptHostWhileReplacementWaits(t *testing.T) {
	registry, run, record := redeclareWithVideo(t)
	providers, rightsState := registry.providers, run.f.a.rights
	const name, action = "unsigned", inference.ActionComplete
	resource := inference.ResourceHost(name)
	if err := rightsState.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, providers, rightsState)
	run.d.hostBindingOwner.Store(providers)
	var activity []logstore.Record
	rightsState.useLogs(remoteTestSink(func(row logstore.Record) error {
		activity = append(activity, row)
		return nil
	}))
	files, revision, err := providers.read()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(files, func(f providerFile) bool { return f.Declaration.Name == name })
	before, known := providers.hostBindings.currentHostBinding(name)
	if i < 0 || !known || before == "" || files[i].serving == nil ||
		before != files[i].serving.bindingID() || before == files[i].bindingID() {
		t.Fatal("expected a pending declaration with a different served binding", before, known)
	}
	rule := rwire.PolicyRule{Subject: run.f.cli, Action: action, Resource: resource, Permit: true}
	if err := rightsState.ensureAutomaticPermissions(run.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: rightsState.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	if got := rightsState.policy.Decide(rule.Subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the existing host did not have its permit: %+v", got)
	}
	caller := inference.Subject{Account: run.f.panel.Account, Program: run.f.panel.Program}
	if out := registry.Withdraw(run.ctx, caller, revision, name); out.Outcome != legacy.DeclarationEditOutcomeApplied {
		t.Fatalf("legacy Withdraw: %+v", out)
	}
	if read := rightsState.policy.ReadRule(rule.Subject, action, resource); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the last kept host's permit remains stored: %+v", read)
	}
	if len(activity) != 1 || activity[0].Attrs["oa_event"] != retiredHostActivity ||
		activity[0].Attrs["program"] != rule.Subject.Program || activity[0].Attrs["host"] != name || activity[0].Attrs["undo"] != "" {
		t.Fatalf("legacy Withdraw Activity: %+v", activity)
	}
	if out := registry.registerProgram(run.ctx, caller, "", true, record.Spec, fileid.Self); out.Outcome != registration.OutcomeApplied {
		t.Fatalf("register host again: %+v", out)
	}
	answer(t, run.f, programKeepQuestion(t, run, record.Key).ID, "keep")
	waitDirectory(t, run.d, func() bool {
		current, found := programRegistrationNow(run.d, record.Key)
		return found && current.State == registration.StateEnabled
	})
	if err := providers.reconcileHostBindings(run.ctx, false); err != nil {
		t.Fatal(err)
	}
	if after, known := providers.hostBindings.currentHostBinding(name); !known || after == "" || after == before {
		t.Fatalf("the newly kept host did not have a fresh binding: %q, %t", after, known)
	}
	if got := rightsState.policy.Decide(rule.Subject, action, resource); got.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("a new declaration revived the withdrawn permit: %+v", got)
	}
}

// The model host's Keep question expired unanswered (15 minutes) and the
// changed declaration stayed approval:pending with no question to answer
// (owner's R31 PC, 2026-11-12). The kept declaration serves throughout, and
// the next need for the waiting change raises exactly one new question.
func TestRegistryV3ExpiredKeepIsAskedAgainAtTheNextNeed(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	record := registry3RegisterUnsigned(t, r, run, caller, program)
	answer(t, run.f, programKeepQuestion(t, run, record.Key).ID, "keep")
	waitDirectory(t, run.d, func() bool {
		v, ok := programRegistrationNow(run.d, record.Key)
		return ok && v.State == registration.StateEnabled
	})
	current, _ := programRegistrationNow(run.d, record.Key)
	spec := current.Spec
	spec.Providers = slices.Clone(spec.Providers)
	spec.Providers[0].Services = append(slices.Clone(spec.Providers[0].Services), inference.VideoContract)
	spec.Providers[0].Models = append(slices.Clone(spec.Providers[0].Models), registration.ScopedModel{Modality: "video", Model: "ltx-2.5"})
	if out := r.registerProgram(run.ctx, caller, current.Revision, false, spec, fileid.Self); out.Outcome != registration.OutcomeApplied || out.Reason != approvalPendingReason {
		t.Fatal("re-declaration", out)
	}
	first := programKeepQuestion(t, run, record.Key)

	if err := run.f.a.book.SetPendingLifetime(time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if _, found, err := run.f.a.book.ApplicationRecord(first.ID); err != nil || found {
		t.Fatal("question did not expire", found, err)
	}
	files, _, _, err := run.d.programProviderSnapshot(run.ctx)
	if err != nil || !slices.ContainsFunc(servingView(files), func(f providerFile) bool { return f.Declaration.Name == "unsigned" && !f.Disabled }) {
		t.Fatal("the kept declaration stopped serving when the question expired", files, err)
	}
	// The need: a video request for the waiting model. The Book's clock
	// stays past the first question's lifetime until the new one is written.
	if why := r.providers.waitingReason(run.ctx, "ltx-2.5", "video"); why != approvalPendingReason {
		t.Fatal("video's wait", why)
	}
	if err := run.f.a.book.SetPendingLifetime(asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	_, _, mark, ok := run.d.programSelfEntry(record.Key)
	if !ok || mark.Question == "" || mark.Question == first.ID {
		t.Fatal("the need did not ask again", ok, mark)
	}
	if q, found, err := run.f.a.book.ApplicationRecord(mark.Question); err != nil || !found || !q.Pending() {
		t.Fatal("the question asked again is not pending", found, err)
	}
	second := mark.Question
	if why := r.providers.waitingReason(run.ctx, "ltx-2.5", "video"); why != approvalPendingReason {
		t.Fatal("video's wait", why)
	}
	if _, _, mark, _ := run.d.programSelfEntry(record.Key); mark.Question != second {
		t.Fatal("a second need asked another question", mark.Question, second)
	}
	pending := 0
	for _, q := range run.f.a.book.List(true) {
		if q.Key == asks.SelfRegisteredNoRequestsKey {
			pending++
		}
	}
	if pending != 1 {
		t.Fatal("pending Keep questions", pending)
	}
}

// redeclareWithVideo keeps the fixture's provider, then declares it again
// with a video model, so the change waits for the person's Keep while the
// kept declaration serves.
func redeclareWithVideo(t *testing.T) (*runtimeRegistry, *selfRegisteredRun, registration.Registration) {
	t.Helper()
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	record := registry3RegisterUnsigned(t, r, run, caller, program)
	keepAndRedeclareWithVideo(t, r, run, caller, record)
	return r, run, record
}

func keepAndRedeclareWithVideo(t *testing.T, r *runtimeRegistry, run *selfRegisteredRun, caller inference.Subject, record registration.Registration) {
	t.Helper()
	question := programKeepQuestion(t, run, record.Key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		v, ok := programRegistrationNow(run.d, record.Key)
		return ok && v.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	current, _ := programRegistrationNow(run.d, record.Key)
	spec := current.Spec
	spec.Providers = slices.Clone(spec.Providers)
	spec.Providers[0].Services = append(slices.Clone(spec.Providers[0].Services), inference.VideoContract)
	spec.Providers[0].Models = append(slices.Clone(spec.Providers[0].Models), registration.ScopedModel{Modality: "video", Model: "ltx-2.5"})
	if out := r.registerProgram(run.ctx, caller, current.Revision, false, spec, fileid.Self); out.Outcome != registration.OutcomeApplied || out.Reason != approvalPendingReason {
		t.Fatal("re-declaration", out)
	}
}

// keptServes reports whether the fixture's provider serves.
func keptServes(t *testing.T, run *selfRegisteredRun) bool {
	t.Helper()
	files, _, _, err := run.d.programProviderSnapshot(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(servingView(files), func(f providerFile) bool { return f.Declaration.Name == "unsigned" && !f.Disabled })
}

// Needs that arrive together after the Keep question expired raise one
// question between them: the Book joins an ask to the pending question of
// the same scope and content.
func TestRegistryV3ExpiredKeepIsAskedOnceForNeedsTogether(t *testing.T) {
	r, run, record := redeclareWithVideo(t)
	first := programKeepQuestion(t, run, record.Key)
	if err := run.f.a.book.SetPendingLifetime(time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	if _, found, err := run.f.a.book.ApplicationRecord(first.ID); err != nil || found {
		t.Fatal("question did not expire", found, err)
	}
	if err := run.f.a.book.SetPendingLifetime(asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.providers.waitingReason(run.ctx, "ltx-2.5", "video")
		}()
	}
	wg.Wait()
	pending := 0
	for _, q := range run.f.a.book.List(true) {
		if q.Key == asks.SelfRegisteredNoRequestsKey {
			pending++
		}
	}
	if pending != 1 {
		t.Fatal("pending Keep questions", pending)
	}
}

// The last served copy serves only with the image it served with, and the
// person's Remove ends it.
func TestRegistryV3ServedCopyEndsOnAnotherImageAndOnRemove(t *testing.T) {
	registry, run, caller, program := registry3UnsignedPersonFixture(t)
	sibling := registry3Candidate(t, "sibling").Spec.Providers[0]
	record := registry3RegisterUnsigned(t, registry, run, caller, program, sibling)
	keepAndRedeclareWithVideo(t, registry, run, caller, record)
	if !keptServes(t, run) {
		t.Fatal("the kept declaration does not serve while the change waits")
	}
	if !run.d.lock(run.ctx) {
		t.Fatal("directory lock")
	}
	var other bool
	err := run.d.withRegistrationReadLocked(run.ctx, func(map[string]legacy.ApplicationDescriptor) error {
		s := run.d.v3
		source := s.programSources[record.Key]
		moved := source
		moved.FileKey = "another-image"
		s.programSources[record.Key] = moved
		current, _ := s.programRecord(record.Key)
		_, other = s.servedWhilePending(record.Key, current)
		s.programSources[record.Key] = source
		return nil
	})
	run.d.unlock()
	if err != nil || other {
		t.Fatal("the served copy serves with another program image", other, err)
	}
	p, rightsOwner := registry.providers, run.f.a.rights
	const action = inference.ActionComplete
	if err := rightsOwner.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, p, rightsOwner)
	run.d.hostBindingOwner.Store(p)
	rules := []rwire.PolicyRule{
		{Subject: run.f.cli, Action: action, Resource: inference.ResourceHost("unsigned"), Permit: true},
		{Subject: run.f.cli, Action: action, Resource: inference.ResourceHost("sibling"), Permit: true},
	}
	if err := rightsOwner.ensureAutomaticPermissions(run.ctx, rules, rights.RuleEdit{By: rightsOwner.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	for _, rule := range rules {
		if got := rightsOwner.policy.Decide(rule.Subject, action, rule.Resource); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("serving predecessor's Allow: %+v", got)
		}
	}
	reserved, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	question := programKeepQuestion(t, run, record.Key).ID
	answerEarlierRemove(t, run, question, true, func(d *applicationDirectory) {
		d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
		rightsOwner.applications = d
		d.hostBindingOwner.Store(p)
		d.programConfigRemove = func(ctx context.Context, _ string) error {
			close(reserved)
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	})
	if !keptServes(t, run) {
		t.Fatal("Remove replay acted before the host profile was ready")
	}
	for _, rule := range rules {
		if got := rightsOwner.policy.ReadRule(rule.Subject, action, rule.Resource); got.Outcome != rwire.RuleReadOutcomeFound {
			t.Fatalf("held startup answer changed a bound Allow: %+v", got)
		}
	}
	adopted := make(chan struct{})
	run.k.resumeProgramRemovalsAfter(adopted, func() bool { return true })
	close(adopted)
	select {
	case <-reserved:
	case <-time.After(10 * time.Second):
		t.Fatal("Remove did not reserve the registration")
	}
	if keptServes(t, run) {
		t.Fatal("the reserved removal still serves")
	}
	for _, rule := range rules {
		if got := rightsOwner.policy.ReadRule(rule.Subject, action, rule.Resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
			t.Fatalf("Removing became durable before retiring a bound Allow: %+v", got)
		}
	}
	if !run.d.lock(run.ctx) {
		t.Fatal("directory lock")
	}
	approval := run.d.v3.programApprovals[record.Key]
	run.d.unlock()
	if !approval.Removing || approval.Served == "" {
		t.Fatal("reservation must retain the served copy until Remove commits")
	}
	off := false
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "sibling"}
	if out := run.d.changeProgramFacet(run.ctx, approval.Revision, facet, &off); out.Outcome != registration.OutcomeConflict || out.Reason != "removing" {
		t.Fatalf("generic edit displaced the durable Remove intent: %+v", out)
	}
	release()
	waitDirectory(t, run.d, func() bool {
		_, ok := programRegistrationNow(run.d, record.Key)
		return !ok
	})
	if keptServes(t, run) {
		t.Fatal("the removed program still serves")
	}
	if !run.d.lock(run.ctx) {
		t.Fatal("directory lock")
	}
	served := run.d.v3.programApprovals[record.Key].Served
	run.d.unlock()
	if served != "" {
		t.Fatal("Remove kept the served copy")
	}
}

func TestProgramRemoveKeepsConsentForContinuingSibling(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	sibling := registry3Candidate(t, "sibling").Spec.Providers[0]
	record := registry3RegisterUnsigned(t, r, run, caller, program, sibling)
	question := programKeepQuestion(t, run, record.Key).ID
	answer(t, run.f, question, "keep")
	waitDirectory(t, run.d, func() bool {
		current, found := programRegistrationNow(run.d, record.Key)
		return found && current.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question)

	p, rightsOwner := r.providers, run.f.a.rights
	const action = inference.ActionComplete
	if err := rightsOwner.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, p, rightsOwner)
	run.d.hostBindingOwner.Store(p)
	rule := rwire.PolicyRule{Subject: run.f.cli, Action: action, Resource: inference.ResourceHost(sibling.Name), Permit: true}
	if err := rightsOwner.ensureAutomaticPermissions(run.ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: rightsOwner.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	before, err := p.selectedHostDeclaration(sibling.Name)
	if err != nil || before.Disabled || before.RegistrationKey != record.Key {
		t.Fatalf("selected sibling: %+v, %v", before, err)
	}

	// A persisted mixed state can contain a pending facet and an
	// independently enabled facet in the same Program.
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "unsigned"}
	out := run.d.editProgramRegistration(run.ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		current, _ := s.programRecord(record.Key)
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		current.Revision = revision
		s.programs[record.Key] = current
		s.programApprovals[record.Key] = registrationProgramApproval{}
		s.programFacetConditions[record.Key][facet] = registrationFacetCondition{Pending: true}
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("mixed Registry state: %+v", out)
	}
	if err := run.k.ask(selfRegisteredProgramName(record.Key)); err != nil {
		t.Fatal(err)
	}
	question = programKeepQuestion(t, run, record.Key).ID
	answerEarlierRemove(t, run, question, false, func(d *applicationDirectory) {
		d.roleDecode = func([]byte, string) (bool, error) { return false, nil }
		rightsOwner.applications = d
		d.hostBindingOwner.Store(p)
	})
	waitDirectory(t, run.d, func() bool {
		current, found := programRegistrationNow(run.d, record.Key)
		return found && len(current.Spec.Providers) == 1 && current.Spec.Providers[0].Name == sibling.Name
	})
	waitUnfollowed(t, run.k, question)
	after, err := p.selectedHostDeclaration(sibling.Name)
	if err != nil || after.Disabled || after.RegistrationKey != record.Key || after.bindingID() == before.bindingID() {
		t.Fatalf("surviving sibling did not receive the new Program generation: %+v, %v", after, err)
	}
	if got := rightsOwner.policy.Decide(rule.Subject, action, rule.Resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("continuous sibling lost its bound Allow: %+v", got)
	}
}
