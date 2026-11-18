package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

var importedField = regexp.MustCompile(`,"imported":\{[^}]*\}`)

// A permission the person removed under .5 to .18 stays removed when the
// next start takes the previous Book's answers again: the Allow's receipt
// is in the rights state, so neither the start nor a later request applies
// it again.
func TestRetriedAllowThePersonRemovedStaysRemoved(t *testing.T) {
	retriedAllowRemoved(t, "abstraction.model/lookup", "hf", func(a *runtimeAsks, target, panel rwire.Subject, action, resource string) {
		snapshot, err := a.rights.policy.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		if edit, err := a.rights.policy.ChangeRule(snapshot.Revision, target, action, resource, rights.RuleEdit{By: panel}, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
			t.Fatalf("remove: %+v %v", edit, err)
		}
	})
}

func retriedAllowRemoved(t *testing.T, action, resource string, remove func(a *runtimeAsks, target, panel rwire.Subject, action, resource string)) {
	t.Helper()
	options, _ := isolatedRuntime(t)
	state, err := credentialsState(options)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "asks")
	start := func() *runtimeAsks {
		t.Helper()
		policy, err := composeRights(options)
		closeRightsAtCleanup(t, policy)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(policy.close)
		questions, err := composeAsks(options, policy, func(error) {})
		if err != nil {
			t.Fatalf("the runtime did not start: %v", err)
		}
		if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(policy.policy.BoxOwnApplications())); err != nil {
			t.Fatal(err)
		}
		questions.openAfterRights(t.Context(), policy.policy, false)
		if err := questions.withdrawStale(); err != nil {
			t.Fatal(err)
		}
		return questions
	}
	// The earlier version: an Allow answered and saved with its receipt.
	a := start()
	target := rwire.Subject{Account: a.rights.owner, Program: filepath.Join(t.TempDir(), "requester.exe")}
	panel := rwire.Subject{Account: a.rights.owner, Program: filepath.Join(t.TempDir(), "Panel.exe")}
	// The requester is a program on disk, and its admission keeps its image.
	asked := writeImage(t, target.Account, target.Program, []byte("the requester that asked"), time.Now())
	a.admit(t.Context(), target, func() asks.Publisher { return asks.Publisher{Image: asked} }, action, resource)
	records, _, err := a.book.ApplicationHistory()
	if err != nil || len(records) != 1 {
		t.Fatalf("question: %+v %v", records, err)
	}
	id := records[0].ID
	if _, outcome, err := a.book.AnswerApplication(id, "allow"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	snapshot, err := a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.applyOperatorAllow(t.Context(), panel, snapshot.Revision, id, func() error { return nil }); err != nil || got.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("save: %+v %v", got, err)
	}
	if carried, err := a.rights.policy.PermitCarriesAnswer(t.Context(), id); err != nil || !carried {
		t.Fatalf("the saved permit: %v %v", carried, err)
	}
	if !(a.rights.decide(t.Context(), target, action, resource).Outcome == rwire.DecisionOutcomePermitted) {
		t.Fatal("the saved Allow permits nothing")
	}
	// That Book becomes the previous file, in the earlier profile.
	own, err := os.ReadFile(filepath.Join(dir, asks.BookFileName))
	if err != nil {
		t.Fatal(err)
	}
	epoch := regexp.MustCompile(`"epoch":"([^"]*)"`).FindSubmatch(own)
	if epoch == nil {
		t.Fatal("the Book records no epoch")
	}
	previous := strings.Replace(importedField.ReplaceAllString(string(own), ""), `"profile":"asks-application@15"`, `"profile":"asks-application@13"`, 1)
	resetWrite(t, filepath.Join(dir, asks.PreviousBookFileName), previous)
	// .18 refused the import and started empty, recording the file without
	// saying whether it was read.
	mark := markJSON(t, []byte(previous), string(epoch[1]))
	resetWrite(t, filepath.Join(dir, asks.BookFileName), `{"asks":[],"profile":"asks-application@14","imported":`+mark+`}`)
	// The person removes the permission.
	remove(a, target, panel, action, resource)
	// The start that takes the previous answers again.
	a = start()
	if carried, err := a.rights.policy.PermitCarriesAnswer(t.Context(), id); err != nil || carried {
		t.Fatalf("the removed permission came back: %v %v", carried, err)
	}
	// The Allow is back in the Book as it would be after a working import,
	// with its receipt: a request applies nothing again.
	if r, found, err := a.book.ApplicationRecord(id); err != nil || !found || r.Option != "allow" {
		t.Fatalf("the previous Allow after the start: %+v %v %v", r, found, err)
	}
	a.admit(t.Context(), target, nil, action, resource)
	if a.rights.decide(t.Context(), target, action, resource).Outcome == rwire.DecisionOutcomePermitted {
		t.Fatal("the removed permission permits again after the start")
	}
	if carried, err := a.rights.policy.PermitCarriesAnswer(t.Context(), id); err != nil || carried {
		t.Fatalf("a request after the start restored the removed permission: %v %v", carried, err)
	}
}

func markJSON(t *testing.T, data []byte, epoch string) string {
	t.Helper()
	sum := sha256.Sum256(data)
	return fmt.Sprintf(`{"sha256":"%s","size":%d,"epoch":"%s"}`, hex.EncodeToString(sum[:]), len(data), epoch)
}
