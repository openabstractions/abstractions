package main

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func TestRequestSetupRefusesMissingChosenPictureEngineWithoutQuestion(t *testing.T) {
	ctx := context.Background()
	s := rights.Subject{Account: setupTestAccount, Program: setupTestApp}
	operator := &inferenceOperator{dir: t.TempDir(), credentials: &runtimeCredentials{runtimeRights: &runtimeRights{owner: s.Account}}, report: func(error) {}}
	writeSelection := func(accountModel, applicationModel string) {
		t.Helper()
		policy := func(model string) iwire.SelectionPolicyV2 {
			return iwire.SelectionPolicyV2{Name: setupImagePolicy, Candidates: []iwire.SelectionCandidateV2{{Model: model, Placement: iwire.CandidatePlacementLocal}}}
		}
		index := selectionIndex{Version: 1, Next: 2, Records: []selectionRecord{
			{Account: s.Account, Policy: policy(accountModel), Revision: "selection-v1:1"},
			{Account: s.Account, Program: s.Program, Policy: policy(applicationModel), Revision: "selection-v1:2"},
		}}
		body, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(operator.selectionPath(), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSelection("application-custom-model", "z-image-turbo")
	probes := 0
	check := imageSetupCheck(operator.ReadEffective, func(engine string) bool {
		probes++
		return engine == product.DiffusersModelsHost
	})
	q := &setupRequests{lastRead: time.Now()}
	q.bind(check)
	d := setupImageManifestDirectory()
	got := q.request(ctx, d, s, "image")
	if got.Outcome != applications.SetupOutcomeCannotRun || got.Reason != "Install Diffusers Image for OpenAbstractions from its own installer." ||
		q.pending != nil || probes != 1 {
		t.Fatalf("request got %+v, pending %v, probes %d", got, q.pending, probes)
	}
	d.decide = func(context.Context, rights.Subject, string, string) (bool, error) { return false, nil }
	if got = q.request(ctx, d, s, "image"); got.Outcome != applications.SetupOutcomeForbidden || probes != 1 {
		t.Fatalf("unauthorized request got %+v, probes %d", got, probes)
	}
	writeSelection("z-image-turbo", "user.Z-Image-Turbo")
	d = setupImageManifestDirectory()
	if got = q.request(ctx, d, s, "image"); got.Outcome != applications.SetupOutcomeAsked || q.pending == nil || probes != 1 {
		t.Fatalf("program choice did not override the account engine: %+v, pending %v, probes %d", got, q.pending, probes)
	}
	if err := os.WriteFile(operator.selectionPath(), []byte("unreadable selection index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, answered := check(ctx, s, "image"); answered || probes != 1 {
		t.Fatal("an unreadable choice produced a missing-engine answer")
	}
}
