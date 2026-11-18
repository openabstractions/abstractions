package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// presenterFixture is the declarer fixture with the change gate and an Asks
// book composed, an installed Presenter the runtime holds in its presenter
// roster, and the runtime's own admission hook (runtime_inference.go).
type presenterFixture struct {
	declarerFixture
	changes   *rightsChanges
	presenter string
}

func newPresenterFixture(t *testing.T) presenterFixture {
	t.Helper()
	return newPresenterFixtureFrom(t, nil)
}

// newPresenterFixtureFrom is newPresenterFixture with the installed
// Presenter made by place, or a stub image when place is nil.
func newPresenterFixtureFrom(t *testing.T, place func(path string) error) presenterFixture {
	t.Helper()
	f := newDeclarerFixture(t)
	if err := os.WriteFile(f.program("residencyd.exe"), []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	presenter := f.program("OpenAbstractions Presenter.exe")
	if place == nil {
		place = func(path string) error { return os.WriteFile(path, []byte("MZ"), 0o755) }
	}
	if err := place(presenter); err != nil {
		t.Fatal(err)
	}
	held, err := openPanelImage(t.Context(), fileid.Self, presenter, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	f.r.panels.presenters = append(f.r.panels.presenters, held)
	f.r.panels.presenterPaths = append(f.r.panels.presenterPaths, presenter)
	panel := f.program("Abstraction Panel.exe")
	f.p.admittedOperator = func(component, program string) bool {
		switch component {
		case "oa:panel":
			return oasetup.SamePrograms(program, panel)
		case "oa:presenter":
			return f.r.matchesPresenter(context.Background(), fileid.Self, program, fileid.RefuseLinks)
		}
		return false
	}
	a, _ := firstUseBook(t)
	a.rights = f.r
	a.scope = "asks-owner-program@1:runtime"
	ctx, cancel := context.WithCancel(context.Background())
	var options host.Options
	changes := f.r.configureChanges(ctx, &options, a)
	t.Cleanup(func() { cancel(); changes.wait() })
	f.r.operatorDirect = nil
	if err := f.r.policy.Set(rwire.Subject{Account: f.r.owner, Program: presenter}, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	pf := presenterFixture{declarerFixture: f, changes: changes, presenter: presenter}
	pf.earlierResidencyLine(t)
	return pf
}

// earlierResidencyLine writes the registry line model residency carries
// from an earlier release, declared from the command line. residencyd sits
// in the tools folder, where the installation declares residency itself
// while no registry line shadows it; the Presenter's edits replace this line.
func (f presenterFixture) earlierResidencyLine(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(f.p.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := providerFile{Version: providerFileVersion, Declaration: declarationOf(presenterResidency(f)), DeclaredBy: f.r.operators[0]}
	line.Declaration.Arguments = []string{"serve", "--endpoint", "{endpoint}", "--earlier"}
	raw, err := json.Marshal(line)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.p.dir, product.Residency+".json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// edit declares d as the Presenter, replacing a declaration of its name.
func (f presenterFixture) edit(t *testing.T, d wire.Declaration) wire.DeclarationChange {
	t.Helper()
	files, revision, err := f.p.read()
	if err != nil {
		t.Fatal(err)
	}
	caller := inference.Subject{Account: f.r.owner, Program: f.presenter}
	if slices.ContainsFunc(files, func(file providerFile) bool { return file.Declaration.Name == d.Name }) {
		return f.registry.ReplacePinned(context.Background(), caller, revision, wire.PinnedDeclaration{Declaration: d})
	}
	return f.registry.Declare(context.Background(), caller, revision, d)
}

// unchanged fails unless change waits for the person and the registry
// stayed at revision.
func (f presenterFixture) waits(t *testing.T, what string, change wire.DeclarationChange, revision string) {
	t.Helper()
	if id, pending := strings.CutPrefix(change.Reason, "pending:"); change.Outcome != wire.DeclarationEditOutcomeForbidden || !pending || id == "" {
		t.Fatalf("%s did not wait for the person: %+v", what, change)
	}
	if _, now, err := f.p.read(); err != nil || now != revision {
		t.Fatalf("%s changed the registry: %v", what, err)
	}
}

func presenterResidency(f presenterFixture) wire.Declaration {
	return wire.Declaration{Name: product.Residency, Program: f.program("residencyd.exe"),
		Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: "residency", Transport: wire.DeclarationTransportNative,
		Contracts: []string{storageLoan}, Resources: []string{"card:0"}, Models: []string{}, Activation: wire.ActivationOnDemand}
}

// The Presenter's start duty declares residency with product standing. The
// model host program and pytorch-image from the Presenter wait for the
// person, and that question names it "OpenAbstractions".
func TestPresenterRedeclaresResidencyWithStanding(t *testing.T) {
	f := newPresenterFixture(t)
	residency := presenterResidency(f)
	if change := f.edit(t, residency); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the Presenter's residency: %+v", change)
	}
	standing, file := f.listed(t, residency.Name)
	if standing != wire.ProductStandingProduct || f.p.declarerComponent(file) != "oa:presenter" {
		t.Fatalf("the Presenter's residency reads %v, declarer %q", standing, f.p.declarerComponent(file))
	}

	_, revision, err := f.p.read()
	if err != nil {
		t.Fatal(err)
	}
	modelhost := setupDeclaration(product.ModelHost, f.program("modelhostd.exe"), t.TempDir())
	modelhost.Contracts = []string{inference.Contract}
	f.waits(t, "the Presenter's modelhost", f.edit(t, modelhost), revision)
	pytorch := setupDeclaration(product.Diffusers, f.program("pytorchd.exe"), t.TempDir())
	f.waits(t, "the Presenter's pytorch-image", f.edit(t, pytorch), revision)
	by := rwire.Subject{Account: f.r.owner, Program: f.presenter}
	if got := f.changes.questionSlots(t.Context(), requester{words: f.changes.requesterWords(t.Context(), by.Program)}, rwire.PolicyChange{Kind: rwire.ChangeKindDeclaration, Name: pytorch.Name, Program: pytorch.Program}, "code", time.Now())["requester"]; got != "OpenAbstractions" {
		t.Fatalf("the Presenter's question slot names it %q", got)
	}
	if got := f.changes.requesterWords(t.Context(), by.Program); got != "OpenAbstractions" {
		t.Fatalf("the Presenter's question names it %q", got)
	}
	if got := f.changes.requesterWords(t.Context(), f.r.operators[0]); got != "the command line" {
		t.Fatalf("the command line reads %q", got)
	}
}

// Item 3: a permission the person removed stays removed. The Presenter's
// re-declaration of residency applies, and the lend rule the person revoked
// is not written again.
func TestPresenterRedeclarationKeepsARemovedRuleRemoved(t *testing.T) {
	f := newPresenterFixture(t)
	residency := presenterResidency(f)
	if change := f.edit(t, residency); change.Outcome != wire.DeclarationEditOutcomeApplied || change.Reason != "" {
		t.Fatalf("the Presenter's residency: %+v", change)
	}
	subject := rwire.Subject{Account: f.r.owner, Program: residency.Program}
	if read := f.r.policy.ReadRule(subject, resourceservice.LendAction, "card:0"); read.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("residency's lend rule was not written: %+v", read)
	}
	if err := f.r.policy.Revoke(subject, resourceservice.LendAction, "card:0"); err != nil {
		t.Fatal(err)
	}
	residency.Arguments = append(slices.Clone(residency.Arguments), "--idle", "10m")
	if change := f.edit(t, residency); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the Presenter's re-declaration: %+v", change)
	}
	if _, file := f.listed(t, product.Residency); !slices.Equal(file.Declaration.Arguments, residency.Arguments) {
		t.Fatalf("the re-declaration was not stored: %v", file.Declaration.Arguments)
	}
	if read := f.r.policy.ReadRule(subject, resourceservice.LendAction, "card:0"); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the removed lend rule came back: %+v", read)
	}
}
