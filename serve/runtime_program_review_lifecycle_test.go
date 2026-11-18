package main

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func TestGroupedEngineReviewTitleMatchesEveryConfiguredProvider(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct {
		file, title string
		providers   []string
	}{
		// pytorchd outside its package root is no program the table lists;
		// in the Diffusers Image root its manifest gives the title.
		{"pytorchd", "", []string{product.Diffusers, product.DiffusersModelsHost}},
		{"lemonaded", "Lemonade Image", []string{"lemonade-image"}},
		{"pytorchd", "", []string{product.Diffusers, "lemonade-image"}},
		{"pytorchd", "", []string{product.Diffusers, "unmatched-provider"}},
		{"renamed", "", []string{product.Diffusers}},
		{"inventoryd", "", []string{"local-stores"}},
	} {
		name := test.file
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		spec := registration.RegistrationSpec{Program: filepath.Join(root, name)}
		for _, provider := range test.providers {
			spec.Providers = append(spec.Providers, registration.ProviderFacet{Name: provider})
		}
		if got := groupedEngineReviewTitle(spec); got != test.title {
			t.Errorf("%s %v title %q, want %q", name, test.providers, got, test.title)
		}
	}
}

func TestGroupedQuestionUnclearSaveRetainsItsRequest(t *testing.T) {
	for _, persisted := range []bool{false, true} {
		name := "before-save"
		if persisted {
			name = "after-save"
		}
		t.Run(name, func(t *testing.T) {
			run := newSelfRegisteredRun(t)
			fact := asks.ProgramReviewTarget{Program: "fixture/program.exe", Revision: "fixture-rev",
				Image: strings.Repeat("a", 64), Spec: strings.Repeat("b", 64), FileKey: "fixture-key",
				Cause: "shipped:unrecorded", Supported: true}
			slots, err := asks.ProgramReviewSlots(asks.ProgramReviewFacts{Targets: []asks.ProgramReviewTarget{fact}})
			if err != nil {
				t.Fatal(err)
			}
			g := &shippedProgramReview{k: run.k, ctx: run.ctx, requestScope: "fixture-review-scope",
				requestKey: "fixture-review-request", requestSlots: slots, occurrence: slots["occurrence"]}
			saves, observations, savedID := 0, 0, ""
			g.admit = func(scope, request string, content map[string]string) (asks.Record, string, error) {
				saves++
				if scope != g.requestScope || request != g.requestKey || content["occurrence"] != g.occurrence {
					t.Fatalf("changed request on retry: %q %q %v", scope, request, content)
				}
				if saves == 1 && !persisted {
					return asks.Record{}, "", errors.New("inert failure before save")
				}
				record, outcome, err := run.f.a.book.AskApplicationFrom(scope, run.f.a.display, request,
					asks.ProgramReviewKey, content, listen.Seen{}, asks.Publisher{})
				if err != nil {
					return record, outcome, err
				}
				savedID = record.ID
				if saves == 1 {
					return asks.Record{}, "", errors.New("inert failure after save")
				}
				return record, outcome, nil
			}
			g.observe = func(scope, request string) (asks.Record, string, error) {
				observations++
				if observations == 1 {
					return asks.Record{}, "", errors.New("inert observation failure")
				}
				return run.f.a.book.ObserveApplication(scope, request)
			}
			if record, _, err := g.saveReviewRequest(); err == nil || record.ID != "" {
				t.Fatalf("unclear save was treated as final: %+v %v", record, err)
			}
			got, outcome, err := g.saveReviewRequest()
			if err != nil || outcome != "pending" || got.ID == "" || got.ID != savedID {
				t.Fatalf("original request was not recovered: %+v %q %v", got, outcome, err)
			}
			wantSaves := 2
			if persisted {
				wantSaves = 1
			}
			if saves != wantSaves || observations != 2 {
				t.Fatalf("saves %d, observations %d, want %d and 2", saves, observations, wantSaves)
			}

			g.question = got.ID
			g.withdraw = func(string) (bool, error) { return false, errors.New("inert withdrawal failure") }
			if err := g.retireLocked(); err == nil || !g.stale || g.question != got.ID || g.requestKey == "" {
				t.Fatalf("failed withdrawal released the original question's local state: %v", err)
			}
			g.withdraw = nil
			if err := g.retireLocked(); err != nil || g.stale || g.question != "" || g.requestKey != "" {
				t.Fatalf("withdrawal retry failed to clear state: %v", err)
			}
			if _, found, err := run.f.a.book.ApplicationRecord(got.ID); err != nil || found {
				t.Fatalf("withdrawn question is still visible: found=%v err=%v", found, err)
			}
		})
	}
}
