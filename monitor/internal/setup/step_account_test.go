package setup

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
)

// Ruling 2026-11-28 adopters-declared-only 1.7: an app the runtime admitted
// from its kept ModelNeed declaration asks through RequestSetup, and the
// step sets up the account's model for that use. No catalog app is named
// or consulted: the question names only the requester, and no app gets a
// rule or a Keep. An image request brings the picture engine this computer
// fits, with its package download and licences in the one question.
func TestStepRequestSetupPreparesTheModelWithNoCatalogApp(t *testing.T) {
	for _, use := range []string{UseCode, UseImage} {
		t.Run(use, func(t *testing.T) {
			ctx := context.Background()
			w := newStepWorld(t)
			picture := newPictureFake(w)
			picture.offer.EngineReady, picture.offer.PlanID, picture.offer.Packages = false, "engine-plan", []AppID{SelectionEngine}
			picture.offer.PackageBytes, picture.offer.PackagePeakBytes, picture.offer.PackageLicenses = 2_000_000_000, 3_000_000_000, []string{"BSD-3-Clause"}
			s := picture.with(w, w.step())
			s.AccountDefaults = true
			s.Requester = &StepRequester{App: "Easel Studio", Use: use, Request: "id"}
			s.JournalPath = filepath.Join(w.root, "account-request.json")
			w.answer = false
			if got, err := s.Run(ctx); err != nil || got != stepAnsweredNotNow {
				t.Fatalf("Not now = %q, %v", got, err)
			}
			if picture.chosen != "" || w.selects != 0 || picture.transfer.reserves != 0 || w.transfer.reserves != 0 || picture.engineSteps != 0 {
				t.Fatal("Not now started setup effects")
			}
			w.answer = true
			if got, err := s.Run(ctx); err != nil || got != stepSetUp {
				t.Fatalf("Set up = %q, %v", got, err)
			}
			for _, q := range w.questions {
				facts, err := asks.SetupFactsFromSlots(q.Facts)
				if err != nil || len(facts.Targets) != 0 || facts.Requester != s.Requester.App ||
					facts.RequestUse != use || (facts.Picture != nil) != (use == UseImage) ||
					(facts.Code != nil) != (use == UseCode) || !strings.HasPrefix(q.Title, s.Requester.App+" wants to set up ") || !strings.Contains(q.Title, "for this account") {
					t.Fatalf("account request facts = %+v, %v; title %q", facts, err, q.Title)
				}
			}
			if use == UseImage {
				if picture.chosen != picture.plan.Model || picture.configures != 1 || w.selects != 0 || picture.engineSteps != 2 {
					t.Fatalf("image choice = %q, configured %d, chat selections %d, engine steps %d", picture.chosen, picture.configures, w.selects, picture.engineSteps)
				}
				facts, _ := asks.SetupFactsFromSlots(w.questions[len(w.questions)-1].Facts)
				if q := w.questions[len(w.questions)-1]; q.Instruction != "About 17 GB to download." || !strings.Contains(q.Details, "BSD-3-Clause") ||
					facts.Picture.Ref.Packages != "engine-plan" {
					t.Fatalf("image question = %+v; packages %q", q, facts.Picture.Ref.Packages)
				}
				if n := w.last(); n.Title != "Picture default is ready" || n.Body != "FLUX.2 Klein 4B is the default picture model on this account." {
					t.Fatalf("notice = %+v", n)
				}
			} else if w.lastFamily != w.pick().Family || w.selects != 1 || picture.chosen != "" {
				t.Fatalf("chat choice = %q, selections %d, image choice %q", w.lastFamily, w.selects, picture.chosen)
			}
			if got, err := s.Run(ctx); err != nil || got != stepAlreadySetUp || w.asked != 2 {
				t.Fatalf("repeat = %q, %v; questions %d", got, err, w.asked)
			}
			if _, err := s.save(ctx, func(state *StepState) error {
				state.Progress, state.ApprovalOccurrence = stepApproved, "forged-answer-id"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			w.answer = false
			if got, err := s.Run(ctx); err != nil || got != stepAnsweredNotNow || w.asked != 3 {
				t.Fatalf("forged account continuation = %q, %v; questions %d", got, err, w.asked)
			}
			if state, err := w.step().Load(ctx); err != nil || state.Progress != "" {
				t.Fatalf("Settings journal = %+v, %v", state, err)
			}
		})
	}
}

func TestStepAlreadyHostedModelDoesNotAcquireAnotherCopy(t *testing.T) {
	ctx := context.Background()
	w := newStepWorld(t)
	s := w.step()
	pick := w.pick()
	pick.Hosted = true
	pick.Local = &StepLocal{Store: "hub", Object: "already-hosted"}
	s.Owners.Adopt = func(context.Context, StepLocal, StepHosting) error {
		t.Fatal("already hosted model adopted again")
		return nil
	}
	if _, err := s.finishChat(ctx, StepState{}, StepTitles{}, pick, w.plan); err != nil {
		t.Fatal(err)
	}
	if w.transfer.reserves != 0 || w.hosted != 0 || w.lastFamily != pick.Family {
		t.Fatalf("hosted model reserved %d jobs, hosted %d copies, chooser %q", w.transfer.reserves, w.hosted, w.lastFamily)
	}
}
