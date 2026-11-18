//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func copyContainedProgramReviewImage(t *testing.T, executable string, data []byte) string {
	t.Helper()
	file, err := os.CreateTemp(filepath.Dir(executable), "program-review-*.exe")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	t.Cleanup(func() { os.Remove(path); os.Remove(path + ".old") })
	if _, err := file.Write(data); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCommittedProgramReviewQueuesEveryChangedRegistration(t *testing.T) {
	for _, count := range []int{17, 33} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			run, folder := committedProgramReviewFixture(t)
			programs := make([]shippedImageReviewCandidate, count)
			// Store the rows in reverse order. Startup reads the committed
			// Registry and chooses each batch by registration key.
			for i := count - 1; i >= 0; i-- {
				programs[i] = publishChangedProgramForReview(t, run, folder, i)
			}
			group := startCommittedProgramReview(t, run)
			ctx, cancel := runtimeTestContext(t, run.ctx)
			defer cancel()
			var previous string
			for len(programs) > 0 {
				next := waitCommittedProgramReview(t, ctx, run, previous)
				size := min(16, len(programs))
				requireCommittedProgramReview(t, next, programs[:size])
				answer(t, run.f, next.ID, "not_now")
				previous = next.ID
				programs = programs[size:]
			}
			if err := group.recheck.Load().RequestAndWait(); err != nil {
				t.Fatal(err)
			}
			records, _, err := run.f.a.book.ApplicationHistory()
			if err != nil {
				t.Fatal(err)
			}
			groups := 0
			for _, record := range records {
				if record.Key == asks.ProgramReviewKey {
					groups++
					if record.Pending() || record.Option != "not_now" || record.AnsweredBy != asks.AnsweredByOperator {
						t.Fatalf("unexpected Program Review after all batches were answered: %+v", record)
					}
				}
			}
			if want := (count + 15) / 16; groups != want {
				t.Fatalf("retained %d native groups, want %d", groups, want)
			}
		})
	}
}

func TestCommittedProgramReviewKeepsItsPendingGroupWhenTheQueueGrows(t *testing.T) {
	run, folder := committedProgramReviewFixture(t)
	initial := make([]shippedImageReviewCandidate, 16)
	for i := range initial {
		initial[i] = publishChangedProgramForReview(t, run, folder, i+1)
	}
	group := startCommittedProgramReview(t, run)
	ctx, cancel := runtimeTestContext(t, run.ctx)
	defer cancel()
	first := waitCommittedProgramReview(t, ctx, run, "")
	requireCommittedProgramReview(t, first, initial)

	earlier := publishChangedProgramForReview(t, run, folder, 0)
	if err := group.recheck.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	live := waitCommittedProgramReview(t, ctx, run, "")
	if live.ID != first.ID {
		t.Fatalf("a new row withdrew the pending group: started %q, current %q", first.ID, live.ID)
	}
	requireCommittedProgramReview(t, live, initial)
	answer(t, run.f, live.ID, "not_now")
	requireCommittedProgramReview(t, waitCommittedProgramReview(t, ctx, run, live.ID), []shippedImageReviewCandidate{earlier})
}

func TestCommittedProgramReviewIncludesNativeReplacementBeyondTheGroupLimit(t *testing.T) {
	run, folder := committedProgramReviewFixture(t)
	initial := make([]shippedImageReviewCandidate, 16)
	for i := range initial {
		initial[i] = publishChangedProgramForReview(t, run, folder, i+1)
	}
	group := startCommittedProgramReview(t, run)
	ctx, cancel := runtimeTestContext(t, run.ctx)
	defer cancel()
	first := waitCommittedProgramReview(t, ctx, run, "")
	requireCommittedProgramReview(t, first, initial)

	earlier := publishChangedProgramForReview(t, run, folder, 0)
	if err := group.recheck.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	live := waitCommittedProgramReview(t, ctx, run, "")
	if live.ID != first.ID {
		t.Fatalf("the lower registration key changed an already pending group: %q, want %q", live.ID, first.ID)
	}
	requireCommittedProgramReview(t, live, initial)

	target := initial[len(initial)-1]
	current, _, _, found := run.d.programReviewRecord(ctx, target.Key)
	if !found || current.Revision != target.Revision {
		t.Fatalf("the selected highest key is not current: %+v", current)
	}
	held, digest, err := captureProgramReviewImage(ctx, current.Spec.Program)
	if err != nil {
		t.Fatal(err)
	}
	fileKey := applicationV3HeldKey(held)
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	current.Spec.Providers[0].Arguments = []string{"--fixture-new-arguments"}
	panel, _ := committedProgramReviewPanel(t, run)
	replacement, err := panel.Replace(ctx, target.Revision, current.Spec)
	if err != nil || replacement.Outcome != registration.OutcomeApplied || replacement.Revision == "" || replacement.Revision == target.Revision {
		t.Fatalf("native conditional Replace did not commit a new revision: %+v %v", replacement, err)
	}
	rebuilt := waitCommittedProgramReview(t, ctx, run, live.ID)
	if rebuilt.Content == nil {
		t.Fatal("the rebuilt group has no captured facts")
	}
	facts, err := asks.ProgramReviewFactsFromSlots(rebuilt.Content.Slots)
	if err != nil || len(facts.Targets) != 16 {
		t.Fatalf("rebuilt group has %d targets, want 16: %v", len(facts.Targets), err)
	}
	eligible := map[string]string{earlier.Key: earlier.Revision}
	for _, candidate := range initial {
		eligible[candidate.Key] = candidate.Revision
	}
	eligible[target.Key] = replacement.Revision
	found = false
	for _, fact := range facts.Targets {
		if revision, ok := eligible[fact.Program]; !ok || revision != fact.Revision {
			t.Fatalf("the rebuilt group included a wrong or duplicate target: %+v", fact)
		}
		delete(eligible, fact.Program)
		if fact.Program == target.Key {
			found = true
			if fact.Image != digest || fact.FileKey != fileKey || fact.Spec != programReviewSpecDigest(current.Spec) {
				t.Fatalf("the new revision did not carry the replacement's exact image and recipe: %+v", fact)
			}
		}
	}
	if !found {
		t.Fatalf("the native Replace target was left behind the group limit: %s", target.Key)
	}
	old, found, err := run.f.a.book.ApplicationRecord(live.ID)
	if err != nil || found {
		t.Fatalf("the superseded group still exists: %+v %v", old, err)
	}
	for _, record := range run.f.a.book.List(true) {
		if record.ID != rebuilt.ID {
			t.Fatalf("the replacement admitted a parallel question: %+v", record)
		}
	}
}

func TestCommittedProgramReviewNativeRepairAdvancesWithoutReaskingTheSameFacts(t *testing.T) {
	run, folder := committedProgramReviewFixture(t)
	programs := make([]shippedImageReviewCandidate, 17)
	for i := range programs {
		programs[i] = publishChangedProgramForReview(t, run, folder, i)
	}
	shipped := programs[0]
	shipped.Cause = "shipped:hash-mismatch"
	group := startCommittedProgramReview(t, run, shipped)
	ctx, cancel := runtimeTestContext(t, run.ctx)
	defer cancel()
	first := waitCommittedProgramReview(t, ctx, run, "")
	requireCommittedProgramReview(t, first, programs[:16])
	if !slices.Contains(first.Options, "repair") {
		t.Fatalf("the held shipped mismatch was not offered Repair: %v", first.Options)
	}
	_, panel := committedProgramReviewPanel(t, run)
	decision, err := panel.AnswerQuestionIfPendingContext(ctx, first.ID, "repair")
	if err != nil || decision.Outcome != askswire.OperatorDecisionOutcomeAnswered || decision.Record == nil || decision.Record.ID != first.ID || decision.Record.Option != "repair" {
		t.Fatalf("native Panel Repair did not answer the exact occurrence: %+v %v", decision, err)
	}
	next := waitCommittedProgramReview(t, ctx, run, first.ID)
	requireCommittedProgramReview(t, next, programs[16:])
	if err := group.recheck.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	record := waitCommittedProgramReview(t, ctx, run, first.ID)
	if record.ID != next.ID {
		t.Fatalf("another observation changed the advanced group: %q, want %q", record.ID, next.ID)
	}
	for _, candidate := range programs[:16] {
		row, _, _, found := run.d.programReviewRecord(ctx, candidate.Key)
		if !found || row.Revision != candidate.Revision || row.Verification != registration.VerificationChanged {
			t.Fatalf("Repair changed a registration before any repaired image arrived: %+v", row)
		}
	}
}

func TestCommittedProgramReviewExpiryAdvancesTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run, folder := committedProgramReviewFixture(t)
		programs := make([]shippedImageReviewCandidate, 17)
		for i := range programs {
			programs[i] = publishChangedProgramForReview(t, run, folder, i)
		}
		// Only the virtual clock crosses this fixture's chosen Book expiry.
		const lifetime = time.Second
		if err := run.f.a.book.SetKeyLifetime(asks.ProgramReviewKey, lifetime); err != nil {
			t.Fatal(err)
		}
		group := startCommittedProgramReview(t, run)
		const expiryTestBudget = 3 * lifetime
		ctx, cancel := context.WithTimeout(run.ctx, expiryTestBudget)
		defer cancel()
		first := waitCommittedProgramReview(t, ctx, run, "")
		requireCommittedProgramReview(t, first, programs[:16])
		second := waitCommittedProgramReview(t, ctx, run, first.ID)
		requireCommittedProgramReview(t, second, programs[16:])
		if err := group.recheck.Load().RequestAndWait(); err != nil {
			t.Fatal(err)
		}
		last := programs[16]
		if id := group.openQuestion(last.Key, last.Revision); id != second.ID {
			t.Fatalf("the advanced group was not admitted: %q, want %q", id, second.ID)
		}
		if _, found, err := run.f.a.book.ApplicationRecord(first.ID); err != nil || found {
			t.Fatalf("the expired group was still live after advancement: found=%t err=%v", found, err)
		}
	})
}

func committedProgramReviewFixture(t *testing.T) (*selfRegisteredRun, string) {
	t.Helper()
	self := testProgram(t)
	folder, err := os.MkdirTemp(filepath.Dir(self), "program-review-queue-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(folder) })
	return newSelfRegisteredRunWith(t, true), folder
}

func publishChangedProgramForReview(t *testing.T, run *selfRegisteredRun, folder string, i int) shippedImageReviewCandidate {
	t.Helper()
	name := fmt.Sprintf("program-%02d", i)
	program := identity.NormalizeSubjectProgram(filepath.Join(folder, name+".exe"))
	if err := os.WriteFile(program, []byte("previous inert image"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(program) })
	held, err := openRegistryProgramImage(run.ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	source := &applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("changed inert image"), 0600); err != nil {
		t.Fatal(err)
	}
	changed := registry3Candidate(t, name)
	changed.Key, changed.Spec.Program = program, program
	changed.Verification, changed.VerificationReason = registration.VerificationChanged, "identity:changed"
	result := run.d.publishProgramRegistration(run.ctx, "", true, changed, source, "fixture-native-owner")
	if result.Outcome != registration.OutcomeApplied {
		t.Fatal(result)
	}
	return shippedImageReviewCandidate{Key: program, Revision: result.Revision}
}

func startCommittedProgramReview(t *testing.T, run *selfRegisteredRun, shipped ...shippedImageReviewCandidate) *shippedProgramReview {
	t.Helper()
	run.start(t)
	if err := run.f.a.withdrawStale(); err != nil {
		t.Fatal(err)
	}
	group := &shippedProgramReview{report: func(err error) { t.Error(err) }}
	group.snapshot(run.ctx, shipped)
	group.attach(run.k)
	t.Cleanup(group.stop)
	return group
}

func committedProgramReviewPanel(t *testing.T, run *selfRegisteredRun) (modelHostOperatorNative, *askclient.Operator) {
	t.Helper()
	registry, _ := registryObserverFixture(t)
	registry.providers.registrationDirectory = func() *applicationDirectory { return run.d }
	expected := runtimeExpectation(t)
	return modelHostReviewPanel(t, registry, run, listen.FrameClient{Server: &expected})
}

func waitCommittedProgramReview(t *testing.T, ctx context.Context, run *selfRegisteredRun, previous string) asks.Record {
	t.Helper()
	var current asks.Record
	book := run.f.a.book
	outcome, err := book.Gate().Wait(ctx, watch.MaxWait, watch.Probe{
		Read: func() (bool, error) {
			records, _, err := book.ApplicationHistory()
			if err != nil {
				return false, err
			}
			current = asks.Record{}
			for _, record := range records {
				if record.Key == asks.ProgramReviewKey && record.Pending() {
					if current.ID != "" {
						return false, fmt.Errorf("two Program Review groups were pending: %q and %q", current.ID, record.ID)
					}
					current = record
				}
			}
			return current.ID != "" && current.ID != previous, nil
		},
		Recheck: func() error { return nil },
	})
	if err != nil || outcome != watch.Answered {
		t.Fatalf("waiting for Program Review after %q: %v %v (last id %q)", previous, outcome, err, current.ID)
	}
	return current
}

func requireCommittedProgramReview(t *testing.T, record asks.Record, want []shippedImageReviewCandidate) {
	t.Helper()
	if record.Content == nil {
		t.Fatal("Program Review had no captured facts")
	}
	facts, err := asks.ProgramReviewFactsFromSlots(record.Content.Slots)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(facts.Targets, want, func(target asks.ProgramReviewTarget, candidate shippedImageReviewCandidate) bool {
		return target.Program == candidate.Key && target.Revision == candidate.Revision && target.Image != ""
	}) {
		t.Fatalf("Program Review %q targeted %+v, want %+v", record.ID, facts.Targets, want)
	}
}

func TestShippedProgramGroupReviewUsesOneActualAnswerAndCapturedImages(t *testing.T) {
	for _, mode := range []string{"keep", "predecessor", "restart", "admission-retry", "panel-replace", "not_now", "outside", "changed-image", "changed-identity", "changed-revision", "mixed-mask", "mask-admission-retry", "mask-before-keep", "removed-before-keep", "off-during-save", "remove-during-save", "reason-after-save", "not-now-restart"} {
		t.Run(mode, func(t *testing.T) {
			run := newSelfRegisteredRun(t)
			if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
				t.Fatal(err)
			}
			run.d.askKeep = nil
			self := testProgram(t)
			data, err := os.ReadFile(self)
			if err != nil {
				t.Fatal(err)
			}
			copyImage := func() string {
				t.Helper()
				return copyContainedProgramReviewImage(t, self, data)
			}
			program, other := copyImage(), copyImage()
			if mode == "outside" {
				folder := t.TempDir()
				program, other = filepath.Join(folder, "first.exe"), filepath.Join(folder, "second.exe")
				for _, path := range []string{program, other} {
					if err := os.WriteFile(path, data, 0700); err != nil {
						t.Fatal(err)
					}
				}
			}
			candidates := []shippedImageReviewCandidate{}
			originals := map[string]registration.RegistrationSpec{}
			predecessor := ""
			for i, path := range []string{program, other} {
				held, err := openRegistryProgramImage(run.ctx, fileid.Self, identity.NormalizeSubjectProgram(path))
				if err != nil {
					t.Fatal(err)
				}
				candidate := registry3Candidate(t, []string{"first", "second"}[i])
				candidate.Key = identity.NormalizeSubjectProgram(path)
				candidate.Spec.Program = candidate.Key
				candidate.State = registration.StateEnabled
				candidate.IdentityEvidence = registration.IdentityEvidenceProgram
				candidate.Verification = registration.VerificationChanged
				if i == 0 && (mode == "mixed-mask" || mode == "mask-before-keep") {
					candidate.Source = registration.SourceInstallation
				}
				if mode == "predecessor" && i == 0 {
					candidate.State = registration.StatePendingApproval
					run.d.askKeep = run.k.ask
				}
				source := &applicationV3Source{Program: candidate.Key, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
				held.Close()
				change := run.d.publishProgramRegistration(run.ctx, "", true, candidate, source, "fixture-native-owner")
				if change.Outcome != registration.OutcomeApplied {
					t.Fatal(change)
				}
				candidates = append(candidates, shippedImageReviewCandidate{Key: candidate.Key, Revision: change.Revision, Cause: "shipped:unrecorded"})
				originals[candidate.Key] = candidate.Spec
				if mode == "predecessor" && i == 0 {
					_, _, mark, ok := run.d.programSelfEntry(candidate.Key)
					if !ok || mark.Question == "" {
						t.Fatal("missing old native question")
					}
					predecessor = mark.Question
				}
			}
			errors := make(chan error, 16)
			g := &shippedProgramReview{report: func(err error) { errors <- err }}
			defer g.stop()
			var setMask func()
			if mode == "mixed-mask" || mode == "mask-before-keep" {
				p, _, _ := registry3LegacyFixture(t)
				p.registrationDirectory = func() *applicationDirectory { return run.d }
				t.Cleanup(func() { p.Close() })
				g.lockProviderMask = p.lockProgramReviewMask
				setMask = func() {
					t.Helper()
					p.mu.Lock()
					defer p.mu.Unlock()
					if err := p.disable(originals[candidates[0].Key].Providers[0].Name); err != nil {
						t.Fatal(err)
					}
				}
				if mode == "mixed-mask" {
					setMask()
				}
			}
			if mode == "mask-admission-retry" {
				g.lockProviderMask = func(context.Context, []string) (func(), bool) {
					return nil, false
				}
			}
			if mode == "off-during-save" || mode == "remove-during-save" {
				providers, _, _ := registry3LegacyFixture(t)
				t.Cleanup(func() { providers.Close() })
				providers.registrationDirectory = func() *applicationDirectory { return run.d }
				g.lockProviderMask = providers.lockProgramReviewMask
				g.lockProviderIntent = providers.lockProgramReviewIntent
				var oldID string
				g.admit = func(scope, key string, slots map[string]string) (asks.Record, string, error) {
					if oldID == "" {
						// A paused Book path must not hold the unrelated provider
						// owner. The old implementation waited here for itself.
						if !providers.mu.TryLock() {
							t.Fatal("Book save held the provider lock")
						}
						providers.mu.Unlock()
						member := candidates[0]
						facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: originals[member.Key].Providers[0].Name}
						var choice *bool
						if mode == "off-during-save" {
							off := false
							choice = &off
						}
						if change := run.d.changeProgramFacet(run.ctx, member.Revision, facet, choice); change.Outcome != registration.OutcomeApplied {
							t.Fatal("facet change could not commit before Book save", change)
						}
					}
					record, outcome, err := run.f.a.book.AskApplicationFrom(scope, run.f.a.display, key,
						asks.ProgramReviewKey, slots, listen.Seen{}, asks.Publisher{})
					if oldID == "" {
						oldID = record.ID
					}
					return record, outcome, err
				}
				g.snapshot(run.ctx, candidates)
				g.attach(run.k)
				if oldID == "" || g.question != "" {
					t.Fatal("stale result from the raced Book save remained owned", oldID, g.question)
				}
				if _, found, err := run.f.a.book.ApplicationRecord(oldID); err != nil || found {
					t.Fatal("stale result from the raced Book save remained pending", found, err)
				}
				g.snapshot(run.ctx, candidates)
				q, found, err := run.f.a.book.ApplicationRecord(g.question)
				if err != nil || !found || !q.Pending() || q.Content == nil {
					t.Fatal("independent member did not get its own pending question", q, err)
				}
				facts, err := asks.ProgramReviewFactsFromSlots(q.Content.Slots)
				if err != nil || len(facts.Targets) != 1 || facts.Targets[0].Program != candidates[1].Key {
					t.Fatal("an off or removed member returned to the question", facts, err)
				}
				return
			}
			g.snapshot(run.ctx, candidates)
			g.attach(run.k)
			if mode == "mask-admission-retry" {
				if g.question != "" {
					t.Fatal("a refused fence published a native question")
				}
				g.lockProviderMask = nil
				g.snapshot(run.ctx, candidates)
				if g.question == "" {
					t.Fatal("a refused fence stranded the identical later review")
				}
				return
			}
			if mode == "outside" {
				if g.question != "" || len(g.members) != 0 {
					t.Fatal("outside identical native images entered service popup", g.members)
				}
				return
			}
			if g.question == "" {
				select {
				case err := <-errors:
					t.Fatal(err)
				default:
					t.Fatal("no native group")
				}
			}
			id := g.question
			if mode == "reason-after-save" {
				old := candidates[0]
				run.d.programsChanged = g.requestRecheck
				change := run.d.editProgramRegistration(run.ctx, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
					record := rows.programs[old.Key]
					record.VerificationReason = "fixture-new-reading"
					rows.programs[old.Key] = record
					return registration.Change{Outcome: registration.OutcomeApplied, Revision: record.Revision}, nil
				})
				if change.Outcome != registration.OutcomeApplied || change.Revision != old.Revision {
					t.Fatal("fixture failed to change the verification reason at the same revision", change)
				}
				if err := g.recheck.Load().RequestAndWait(); err != nil {
					t.Fatal(err)
				}
				if _, found, err := run.f.a.book.ApplicationRecord(id); err != nil || found {
					t.Fatal("asynchronous check did not withdraw the stale verification reading", found, err)
				}
				return
			}
			if mode == "not-now-restart" {
				answer(t, run.f, id, "not_now")
				g.stop()
				run.cancel()
				run.start(t)
				if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
					t.Fatal(err)
				}
				restarted := &shippedProgramReview{report: func(err error) { errors <- err }}
				defer restarted.stop()
				restarted.snapshot(run.ctx, candidates)
				restarted.attach(run.k)
				if restarted.question != "" {
					t.Fatal("unchanged facts opened a new question after Not now and restart", restarted.question)
				}
				return
			}
			if predecessor != "" {
				if _, found, err := run.f.a.book.ApplicationRecord(predecessor); err != nil || found {
					t.Fatal("old PROGRAM prompt remains", found, err)
				}
				if _, outcome, err := run.f.a.book.AnswerApplication(predecessor, "keep"); err != nil || outcome == "answered" {
					t.Fatal("old PROGRAM answer survived", outcome, err)
				}
			}
			g.snapshot(run.ctx, candidates)
			if g.question != id {
				t.Fatal("same snapshot duplicated native question")
			}
			if mode == "panel-replace" || mode == "restart" || mode == "admission-retry" {
				run.d.askKeep = run.k.ask
				attempts := 0
				for step := 0; step < 3; step++ {
					selected := 0
					if mode == "restart" {
						selected = step % 2
					}
					if mode == "admission-retry" && step == 0 {
						g.admit = func(string, string, map[string]string) (asks.Record, string, error) {
							attempts++
							return asks.Record{}, "unavailable", fmt.Errorf("inert native admission unavailable")
						}
					} else {
						g.admit = nil
					}
					current, _, _, ok := run.d.programReviewRecord(run.ctx, candidates[selected].Key)
					if !ok {
						t.Fatal("missing current record")
					}
					held, _, err := captureProgramReviewImage(run.ctx, current.Spec.Program)
					if err != nil {
						t.Fatal(err)
					}
					source := &applicationV3Source{Program: current.Spec.Program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
					current.State = registration.StatePendingApproval
					current.Verification = registration.VerificationUnverified
					change := run.d.publishProgramRegistration(run.ctx, current.Revision, false, current, source, "fixture-native-owner")
					held.Close()
					if mode == "admission-retry" && step == 0 {
						if change.Outcome != registration.OutcomeApplied || change.Reason != "approval:unavailable" || g.question != "" || !g.unavailable(current.Key, change.Revision) {
							t.Fatal("false pending on native admission failure", change, g.question)
						}
						run.k.resume()
						if attempts != 1 {
							t.Fatal("unexpected immediate repeated admission", attempts)
						}
						continue
					}
					if change.Outcome != registration.OutcomeApplied || g.question == id {
						t.Fatal("Panel replacement did not update native group", change, g.question)
					}
					if _, found, err := run.f.a.book.ApplicationRecord(id); err != nil || found {
						t.Fatal("superseded group remains visible", found, err)
					}
					if _, outcome, err := run.f.a.book.AnswerApplication(id, "keep"); err != nil || outcome == "answered" {
						t.Fatal("superseded group authorized", outcome, err)
					}
					id = g.question
					_, _, mark, ok := run.d.programSelfEntry(current.Key)
					if !ok || mark.Question != "" {
						t.Fatal("parallel one-program question", mark, ok)
					}
					pending := 0
					for _, record := range run.f.a.book.List(true) {
						if record.Key == asks.ProgramReviewKey {
							pending++
						}
					}
					if pending != 1 {
						t.Fatal("visible native groups", pending)
					}
				}
				if mode == "restart" {
					g.stop()
					run.cancel()
					if _, err := run.f.a.book.WithdrawRuntimeBound(); err != nil {
						t.Fatal(err)
					}
					run.start(t)
					if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
						t.Fatal(err)
					}
					g = &shippedProgramReview{report: func(err error) { errors <- err }}
					defer g.stop()
					g.snapshot(run.ctx, nil)
					g.attach(run.k)
					run.k.resume()
					if g.question == "" || g.question == id {
						t.Fatal("restart lost grouped fresh pending review")
					}
					id = g.question
					pending := 0
					for _, record := range run.f.a.book.List(true) {
						if asks.IsSelfRegistered(record.Key) {
							t.Fatal("restart admitted per-program fallback")
						}
						if record.Key == asks.ProgramReviewKey {
							pending++
						}
					}
					if pending != 1 {
						t.Fatal("restart native groups", pending)
					}
				}
			}
			question, found, err := run.f.a.book.ApplicationRecord(id)
			if err != nil || !found || question.Key != asks.ProgramReviewKey || question.AskerProgram != "" {
				t.Fatal(question, found, err)
			}
			facts, err := asks.ProgramReviewFactsFromSlots(question.Content.Slots)
			if mode == "mixed-mask" {
				if err != nil || len(facts.Targets) != 1 || facts.Targets[0].Program != candidates[1].Key {
					t.Fatal("an off installation member suppressed or entered an independent review", facts, err)
				}
				return
			}
			if err != nil || len(facts.Targets) != 2 || !facts.Targets[0].Supported || !facts.Targets[1].Supported {
				t.Fatal(facts, err)
			}
			if _, err := run.f.a.authorizeAnswerer(run.ctx, answerer{subject: run.f.answerer}, question, run.f.a.scope, "keep"); err == nil {
				t.Fatal("application responder acquired group Keep")
			}
			if mode == "changed-image" {
				file := facts.Targets[0].Program
				current, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				current = append(current, 0)
				if err := os.WriteFile(file, current, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "changed-identity" {
				file := facts.Targets[0].Program
				current, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(file, file+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, current, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "changed-revision" {
				run.d.editProgramRegistration(run.ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
					record := s.programs[facts.Targets[0].Program]
					record.Revision = "competing-review"
					s.programs[record.Key] = record
					return registration.Change{Outcome: registration.OutcomeApplied}, nil
				})
			}
			if mode == "mask-before-keep" || mode == "removed-before-keep" {
				if mode == "mask-before-keep" {
					setMask()
				} else {
					first := candidates[0]
					facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: originals[first.Key].Providers[0].Name}
					if out := run.d.changeProgramFacet(run.ctx, first.Revision, facet, nil); out.Outcome != registration.OutcomeApplied {
						t.Fatal("the person could not remove a pending review member", out)
					}
				}
				answer(t, run.f, id, "keep")
				ctx, cancel := runtimeTestContext(t, run.ctx)
				defer cancel()
				select {
				case <-errors:
				case <-ctx.Done():
					t.Fatal("the obsolete group answer did not settle", ctx.Err())
				}
				for _, candidate := range candidates {
					row, _, _, ok := run.d.programReviewRecord(run.ctx, candidate.Key)
					if mode == "removed-before-keep" && candidate == candidates[0] {
						if ok {
							t.Fatal("a group answer restored a removed member", row)
						}
						continue
					}
					if !ok || row.Revision != candidate.Revision || row.Verification != registration.VerificationChanged {
						t.Fatal("an off choice failed to fence the group's durable answer", row)
					}
				}
				return
			}
			option := "keep"
			if mode == "not_now" {
				option = "not_now"
			}
			answer(t, run.f, id, option)
			positive := mode == "keep" || mode == "panel-replace" || mode == "predecessor" || mode == "restart" || mode == "admission-retry"
			// A kept answer is waited for until the test's deadline; an
			// answer that keeps nothing is watched for unchangedWindow.
			const unchangedWindow = 3 * time.Second
			deadline := time.Now().Add(unchangedWindow)
			if positive {
				deadline = testWaitDeadline(t)
			}
			// Each read hands back the registry's change signal: the loop
			// reads again when the registry changes and ends at deadline.
			window := time.NewTimer(time.Until(deadline))
			defer window.Stop()
			for settled := false; !settled; {
				rows, _, _, _, changed, err := run.d.programRegistrations(run.ctx)
				if err != nil {
					t.Fatal(err)
				}
				kept := 0
				for _, record := range rows {
					if record.Verification != registration.VerificationChanged && record.State == registration.StateEnabled {
						kept++
					}
					if !reflect.DeepEqual(record.Spec, originals[record.Key]) {
						t.Fatal("group changed Spec", record)
					}
				}
				if positive && kept == 2 {
					return
				}
				if !positive && kept != 0 {
					t.Fatal("unanswered or stale snapshot enabled a provider")
				}
				if mode == "not_now" {
					return
				}
				var failed <-chan error
				if mode == "changed-image" || mode == "changed-identity" || mode == "changed-revision" {
					failed = errors
				}
				select {
				case <-changed:
				case <-failed:
					return
				case <-window.C:
					settled = true
				}
			}
			t.Fatal("group did not settle", mode)
		})
	}
}
