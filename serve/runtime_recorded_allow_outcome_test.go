package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

// An Allow rights refuses is released once, with one "Permission not
// saved" line for the notifier; a second completion finds nothing to tell.
func TestRefusedAllowTellsOnce(t *testing.T) {
	f := newOperatorAllowFixture(t, []string{rights.MetaAnswerAction})
	var mu sync.Mutex
	notSaved := 0
	f.a.logs = remoteTestSink(func(row logstore.Record) error {
		if row.Msg == "Permission not saved" {
			mu.Lock()
			notSaved++
			mu.Unlock()
		}
		return nil
	})
	q := f.question(t, rights.MetaAnswerAction, rights.MetaScopeApps)
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(q.ID, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	// Rights now refuses the requester as a holder of the answering right.
	f.a.rights.policy.MetaHolder = func(rwire.Subject) error { return errors.New("test: not an answerer") }
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowRefused {
		t.Fatalf("completion %+v", flight)
	}
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowNotRecorded {
		t.Fatalf("second completion %+v", flight)
	}
	f.a.completeRecordedAllows(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if notSaved != 1 {
		t.Fatalf("%d Permission not saved lines, want 1", notSaved)
	}
	if _, found, err := f.a.book.ApplicationRecord(q.ID); err != nil || found {
		t.Fatalf("the refused Allow stayed: %t %v", found, err)
	}
}

// writeImage writes content at path and returns the asking image of it.
func writeImage(t *testing.T, account, path string, content []byte, at time.Time) *rights.AskerImage {
	t.Helper()
	if err := os.WriteFile(path, content, 0o700); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return &rights.AskerImage{Account: account, Program: path, Digest: hex.EncodeToString(sum[:]), Size: int64(len(content)), Unsigned: true, At: at.UTC().Format(rights.StampFormat)}
}

// A save after the file at the app's path changed pins the image that asked,
// as the question kept it, never the file at the path at save time.
func TestLateSavePinsTheAskedImage(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	asked := writeImage(t, f.target.Account, f.target.Program, []byte("the image that asked"), time.Now())
	if !asked.Valid() {
		t.Fatalf("the fixture image is not valid: %+v", asked)
	}
	f.a.admit(t.Context(), f.target, func() asks.Publisher { return asks.Publisher{Image: asked} }, action, resource)
	records, _, err := f.a.book.ApplicationHistory()
	if err != nil || len(records) != 1 || records[0].AskerImage == nil || records[0].AskerImage.Digest != asked.Digest {
		t.Fatalf("the question did not keep the asking image: %+v %v", records, err)
	}
	id := records[0].ID
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(id, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	later := writeImage(t, f.target.Account, f.target.Program, []byte("another file put at the path"), time.Now())
	if flight := waitAllowFlight(t, f.a, id); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	raw, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(raw, asked.Digest) || containsString(raw, later.Digest) {
		t.Fatalf("the save pinned another image: asked %t, later %t", containsString(raw, asked.Digest), containsString(raw, later.Digest))
	}
}

func containsString(raw []byte, s string) bool {
	return s != "" && strings.Contains(string(raw), s)
}

// A typed permission's late save pins the image that asked, as the
// question kept it, never the file at the path at save time.
func TestLateTypedSavePinsTheAskedImage(t *testing.T) {
	dir := t.TempDir()
	rightsPath := filepath.Join(dir, "rights.json")
	a, _ := typedRuntimeAt(t, rightsPath)
	policy := a.rights.policy
	a.book.SetAuditSeq(func() (uint64, string, error) { return policy.AuditMark(context.Background()) })
	subject := rwire.Subject{Account: a.rights.owner, Program: filepath.Join(dir, "typed-requester.exe")}
	asked := writeImage(t, subject.Account, subject.Program, []byte("the typed requester that asked"), time.Now())
	effect := rwire.PermissionEffect{Subject: subject, Selections: []rwire.PermissionSelection{typedTestSelection(true)}}
	p, err := a.permissionPresentation(effect, "service", "")
	if err != nil {
		t.Fatal(err)
	}
	record, outcome, err := a.book.AskTypedPermissionAuthorizedFrom(a.scope, subject.Program, "typed-first-use:late-pin:0", p, listen.Seen{Why: "test"}, asks.Publisher{Image: asked}, func() error { return nil })
	if err != nil || outcome != "pending" || record.AskerImage == nil {
		t.Fatalf("question %+v %s %v", record, outcome, err)
	}
	if _, outcome, err := a.book.AnswerTypedPermissionIfPendingAs(record.ID, "allow", filepath.Join(dir, "Panel.exe"), func(asks.Record, string) error { return nil }); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	later := writeImage(t, subject.Account, subject.Program, []byte("another typed file put at the path"), time.Now())
	if flight := waitAllowFlight(t, a, record.ID); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	raw, err := os.ReadFile(rightsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(raw, asked.Digest) || containsString(raw, later.Digest) {
		t.Fatalf("the typed save pinned another image: asked %t, later %t", containsString(raw, asked.Digest), containsString(raw, later.Digest))
	}
}

// A provider pair Allowed before the provider's setup is complete waits;
// the wake the provider's setup brings completes it with no new question.
func TestProviderPairCompletesOnProviderSetup(t *testing.T) {
	r, a, book := inputAsks(t)
	definitions, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{Credentials: true})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = definitions
	r.policy.CurrentHostBinding = func(string) (string, bool) { return "provider-setup-binding", true }
	if err := r.policy.AdoptHostBindings(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: askingProgram(t, "requester")}
	panel := rwire.Subject{Account: r.owner, Program: appProgram("Panel")}
	// The runtime and the installed Panel are configured as on every PC.
	a.rights.operators = []string{appProgram("openabstractions"), panel.Program}
	a.rights.panels = panelRoster{imagePaths: []string{panel.Program}}
	binding, err := hostedcatalogue.Select("deepseek")
	if err != nil {
		t.Fatal(err)
	}
	permission, ok := providerPermission(subject, binding.Name)
	if !ok {
		t.Fatal("provider permission")
	}
	id := a.admitPermissionPrepared(subject, nil, permission)
	holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}}, Namespace: "provider-pair-wake"})
	if err != nil {
		t.Fatal(err)
	}
	if stored := holder.Store(cwire.Subject{Account: r.owner, Program: panel.Program}, "", cwire.Registration{Name: binding.Name, Kind: "bearer", Scope: cwire.Scope{Targets: []string{binding.Target}, Consumers: []string{router.CredentialConsumer, inference.Contract}}, Secret: []byte("synthetic-only")}); stored.Outcome != cwire.StoreOutcomeStored {
		t.Fatal(stored)
	}
	c := &runtimeCredentials{runtimeRights: r, holder: holder}
	files := []providerFile{{Declaration: providerDeclaration{Name: binding.Name, Host: &providerHost{Base: binding.Base, Kind: binding.Kind, Credential: binding.Credential, Hosted: true}}}}
	hosts := []*router.Host{router.NewHosted(binding.Name, binding.Base, binding.Kind, binding.Credential)}
	var budgets providerSetupBudgets
	r.providerSetupGuard = func(ctx context.Context, p asks.PermissionRequest) (func() error, error) {
		return c.providerSetupGuard(ctx, p, func() []*router.Host { return hosts }, func() []providerFile { return files }, budgets)
	}
	answered, err := grants.AnswerQuestion(context.Background(), pendingQuestion{book: book}, policyRules{policy: r.policy, by: panel, asks: a}, r.owner, id, "allow")
	if err != nil || answered.Edit == nil || answered.Edit.Outcome == rwire.PolicyEditOutcomeApplied {
		t.Fatalf("answer before the setup: %+v %v", answered, err)
	}
	if record, found, err := book.ApplicationRecord(id); err != nil || !found || record.Option != "allow" {
		t.Fatalf("the waiting pair was not kept: %t %v", found, err)
	}
	// The provider's setup completes: its budget is set, and its change
	// wakes the completions.
	budgets = providerSetupBudgets{{Program: subject.Program, Budget: &inference.Ceiling{}}}
	a.completeRecordedAllows(t.Context())
	if flight := waitAllowFlight(t, a, id); flight.outcome != allowSaved {
		t.Fatalf("completion after the setup %+v", flight)
	}
	for _, target := range permission.Targets {
		if got := r.policy.Decide(subject, target.Action, target.Resource); got.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatal(target, got)
		}
	}
	if again := a.admitPermissionPrepared(subject, nil, permission); again != "" && again != id {
		t.Fatalf("a second question: %q", again)
	}
}

// pathImageQuestion asks for f.target from a decision that carries no peer,
// with an unsigned program of content at the path, and returns the question.
func pathImageQuestion(t *testing.T, f *operatorAllowFixture, content []byte, action, resource string) (asks.Record, *rights.AskerImage) {
	t.Helper()
	asked := writeImage(t, f.target.Account, f.target.Program, content, time.Now())
	q := f.question(t, action, resource)
	if q.AskerImage == nil || q.AskerImage.Digest != asked.Digest || !q.AskerImage.Unsigned || q.AskerImage.Publisher != "" {
		t.Fatalf("the question did not keep the image at the path: %+v", q.AskerImage)
	}
	if _, outcome, err := f.a.book.AnswerLegacyApplicationAs(q.ID, "allow", true, f.panel.Program, nil); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	return q, asked
}

// A question from a decision without a peer keeps the image at the path at
// admission. The file is replaced before the Allow: the Allow pins the image
// of the question and the replaced program is not permitted.
func TestPathImageOfTheQuestionIsPinnedAfterAReplace(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	q, asked := pathImageQuestion(t, f, []byte("the unsigned program that asked"), action, resource)
	later := writeImage(t, f.target.Account, f.target.Program, []byte("another file put at the path"), time.Now())
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	raw, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(raw, asked.Digest) || containsString(raw, later.Digest) {
		t.Fatalf("the save pinned another image: asked %t, later %t", containsString(raw, asked.Digest), containsString(raw, later.Digest))
	}
	if d := f.a.rights.decide(context.Background(), f.target, action, resource); d.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("the replaced program is permitted: %+v", d)
	}
}

// A question from a decision without a peer keeps the image at the path;
// with nothing replaced the Allow is applied and the retry is permitted.
func TestPathImageOfTheQuestionPermitsTheRetry(t *testing.T) {
	const action, resource = "abstraction.model/lookup", "hf"
	f := newOperatorAllowFixture(t, []string{action})
	q, _ := pathImageQuestion(t, f, []byte("the unsigned program that asked"), action, resource)
	if flight := waitAllowFlight(t, f.a, q.ID); flight.outcome != allowSaved {
		t.Fatalf("completion %+v", flight)
	}
	if d := f.a.rights.decide(context.Background(), f.target, action, resource); d.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the retry: %+v", d)
	}
}
