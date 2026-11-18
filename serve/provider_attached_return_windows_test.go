//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

func TestAttachedProviderReturnRequiresSavedImage(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	for _, kind := range []string{"inventory-object", "image-idle", "chat"} {
		t.Run(kind, func(t *testing.T) {
			r, run, caller, program := registry3UnsignedPersonFixture(t)
			prepareSavedProviderFixture(t, r, run)
			p := r.providers
			principal, err := currentPrincipal()
			if err != nil {
				t.Fatal(err)
			}
			p.principal, p.timing = principal, defaultProviderTiming
			p.decide = func(_ context.Context, _, action, resource string) bool {
				return action == ActionInventoryProvide && resource == ResourceStore("ollama")
			}
			const name = "retained-attachment"
			model, profile := "flux2-klein-4b-compact", router.ProfileImage
			spec := registry3Candidate(t, name).Spec
			spec.Program = program
			facet := &spec.Providers[0]
			facet.Activation = registration.ActivationAttach
			inventory := kind == "inventory-object"
			if inventory {
				facet.Services, facet.Models = []string{storageInventorySource}, nil
				facet.Resources = []string{ResourceStore("ollama")}
			} else {
				contract := inference.ImageContract
				if kind == "chat" {
					model, profile, contract = "fixture-model", router.ProfileChat, inference.Contract
				}
				facet.Services = []string{contract}
				facet.Models = []registration.ScopedModel{{Modality: profile, Model: model}}
			}
			if out := r.registerProgram(run.ctx, caller, "", true, spec, fileid.Self); out.Outcome != registration.OutcomeApplied {
				t.Fatal("attach registration", out)
			}
			rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
			if err != nil || len(rows) != 1 {
				t.Fatalf("attach registration list: %+v %v", rows, err)
			}
			key := rows[0].Key
			question := programKeepQuestion(t, run, key)
			answer(t, run.f, question.ID, "keep")
			waitDirectory(t, run.d, func() bool {
				row, found := programRegistrationNow(run.d, key)
				return found && row.State == registration.StateEnabled
			})
			waitUnfollowed(t, run.k, question.ID)
			s := p.lookup(name)
			if s == nil || s.file.Declaration.Activation != legacy.ActivationAttach.String() {
				t.Fatal("fixture did not publish an attached supervisor")
			}
			pin, revision, err := run.d.programImage(run.ctx, key)
			if err != nil || pin == nil || pin.ImageSHA256 == "" {
				t.Fatalf("the attached program has no saved image: %+v %v", pin, err)
			}
			request := router.Request{Model: model, Profile: profile, Fresh: true}
			var route *router.Router
			start := func(mode string) (func(), string) {
				t.Helper()
				stop, dir := startExternalAttachedFixture(t, program, mode, s.endpoint)
				eventually(t, runtimeWait, "the attached provider answering a bound native probe", func() bool {
					readiness, why := s.probe()
					s.set(readiness, why)
					return readiness == legacy.DeclarationReadinessReady
				})
				if !inventory && route == nil {
					route = router.New(p.nativeInferenceHosts()...)
				}
				return stop, dir
			}
			assertOffered := func(want bool) {
				t.Helper()
				if inventory {
					source, offered := s.inventorySource(run.ctx)
					if offered != want {
						t.Fatalf("cached inventory source offered = %t, want %t", offered, want)
					}
					if offered {
						page, err := source.Reader.Snapshot("", 16)
						if err != nil || !slices.Equal(source.Stores, []string{"ollama"}) || page.Outcome != content.SourcePageOutcomePage {
							t.Fatalf("bound attached inventory: %+v %v", page, err)
						}
					}
					return
				}
				offers, _, err := route.OfferContext(run.ctx, request)
				wantOffers := 0
				if want {
					wantOffers = 1
				}
				if err != nil || len(offers) != wantOffers {
					t.Fatalf("cached router offers: %+v %v, want offered %t", offers, err, want)
				}
			}
			assertBlocked := func() {
				t.Helper()
				assertOffered(false)
				if readiness, why := s.probe(); readiness != legacy.DeclarationReadinessNotReady || why != programUnverifiedReason {
					t.Fatalf("attached probe proceeded without current saved proof: %s %s", readiness, why)
				}
				if pid := s.pid(); pid != 0 {
					t.Fatalf("attach became an OA-owned child: %d", pid)
				}
			}

			stop, _ := start(kind)
			assertOffered(true)
			stop()
			away := program + ".away"
			if err := os.Rename(program, away); err != nil {
				t.Fatal(err)
			}
			s.recheckProgram()
			if state := s.state(); state.Why != programMissingReason {
				t.Fatal("the attached supervisor did not record absence", state)
			}
			if err := os.Rename(away, program); err != nil {
				t.Fatal(err)
			}
			writer, err := os.OpenFile(program, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Close() })
			assertBlocked()
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			stop, _ = start(kind)
			assertOffered(true)
			stop()
			returned, current, err := run.d.programImage(run.ctx, key)
			if err != nil || returned == nil || *returned != *pin || current != revision {
				t.Fatalf("same-file attach changed the saved approval: %+v %q %v", returned, current, err)
			}

			original, err := os.Stat(program)
			if err != nil {
				t.Fatal(err)
			}
			changed, err := os.OpenFile(program, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = changed.WriteString("inert fixture byte change")
			if closeErr := changed.Close(); err != nil || closeErr != nil {
				t.Fatalf("change held-image fixture: %v %v", err, closeErr)
			}
			assertBlocked()
			if err := os.Truncate(program, original.Size()); err != nil {
				t.Fatal(err)
			}
			off := false
			ref := registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}
			disable := func() registration.Change { return r.changeProgram(run.ctx, caller, revision, ref, &off) }
			if inventory {
				p.timing.inventoryBudget = fixtureClientTimeout
				stop, dir := start("inventory-blocked")
				defer stop()
				assertOffered(true)
				checkAttachedSnapshotDuringDisable(t, s, dir, disable)
			} else {
				stop, _ = start(kind)
				defer stop()
				assertOffered(true)
				if out := disable(); out.Outcome != registration.OutcomeApplied {
					t.Fatal("superseding the attached binding", out)
				}
			}
			assertBlocked()
		})
	}
}

func startExternalAttachedFixture(t *testing.T, program, kind, endpoint string) (func(), string) {
	t.Helper()
	// Only this fixture starts the earlier-approved test helper. The runtime
	// under review is connected to its real endpoint in attach mode.
	dir := t.TempDir()
	cmd := exec.CommandContext(t.Context(), program, providerFixtureArg, kind, endpoint, dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	t.Cleanup(stop)
	return stop, dir
}

func checkAttachedSnapshotDuringDisable(t *testing.T, s *providerSupervisor, dir string, disable func() registration.Change) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), fixtureClientTimeout)
	defer cancel()
	source, found := s.inventorySource(ctx)
	if !found {
		t.Fatal("the current attached source was not offered")
	}
	if err := os.WriteFile(filepath.Join(dir, attachedSnapshotGate), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(dir, attachedSnapshotRelease)
	defer func() { _ = os.WriteFile(release, nil, 0o600) }()
	type result struct {
		page content.SourcePage
		err  error
	}
	replied := make(chan result, 1)
	go func() {
		page, err := source.Reader.Snapshot("", 16)
		replied <- result{page, err}
	}()
	eventually(t, fixtureClientTimeout, "the real attached Snapshot entering the fixture gate", func() bool {
		_, err := os.Stat(filepath.Join(dir, attachedSnapshotEntered))
		return err == nil
	})
	disabled := make(chan registration.Change, 1)
	go func() { disabled <- disable() }()
	select {
	case out := <-disabled:
		if out.Outcome != registration.OutcomeApplied {
			t.Fatal("disable during the blocked Snapshot", out)
		}
	case <-ctx.Done():
		t.Fatal("the in-flight Snapshot held the registry or provider fence")
	}
	select {
	case answer := <-replied:
		t.Fatalf("the fixture Snapshot finished before release: %+v", answer)
	default:
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case answer := <-replied:
		if answer.err == nil || answer.err.Error() != programUnverifiedReason || answer.page.Outcome != 0 {
			t.Fatalf("a superseded attached Snapshot was not refused: %+v %v", answer.page, answer.err)
		}
	case <-ctx.Done():
		t.Fatal("the released Snapshot did not finish")
	}
}
