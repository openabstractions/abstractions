package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// declarerFixture is a per-machine installation with OA's programs in its
// tools folder, a registry whose rights let every program of the account
// manage providers, and the runtime's providers reading that installation.
type declarerFixture struct {
	tools    string
	r        *runtimeRights
	p        *runtimeProviders
	registry *runtimeRegistry
}

func newDeclarerFixture(t *testing.T) declarerFixture {
	t.Helper()
	tools := installedShippedDeclarations(t, "lemonade-image")
	signedByRuntimeSigner(t)
	saved := standingOriginalName
	t.Cleanup(func() { standingOriginalName = saved })
	standingOriginalName = func(string) string { return "" }
	exampleShippedEngine(t)
	f := declarerFixture{tools: tools}
	for _, program := range []string{"pytorchd.exe", "example-provider.exe", "modelhostd.exe", "Abstraction Panel.exe", "openabstractions.exe"} {
		if err := os.WriteFile(f.program(program), []byte("MZ"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r, p, o := cardRulesFixture(t)
	p.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	// The runtime admits the installed Panel image alone.
	panel := f.program("Abstraction Panel.exe")
	presenter := f.program("OpenAbstractions Presenter.exe")
	p.admittedOperator = func(component, program string) bool {
		return component == "oa:panel" && oasetup.SamePrograms(program, panel) || component == "oa:presenter" && oasetup.SamePrograms(program, presenter)
	}
	return declarerFixture{tools: tools, r: r, p: p, registry: &runtimeRegistry{providers: p, operator: o}}
}

// exampleShippedEngine adds a component row to the table product standing
// reads: example-provider ships example-image, and the Panel declares it.
func exampleShippedEngine(t *testing.T) {
	t.Helper()
	ships, lists := standingShipsProvider, standingListsDeclarer
	t.Cleanup(func() { standingShipsProvider, standingListsDeclarer = ships, lists })
	example := func(program, name string) bool {
		return name == "example-image" && strings.TrimSuffix(filepath.Base(program), ".exe") == "example-provider"
	}
	standingShipsProvider = func(program, name string) bool {
		return ships(program, name) || filepath.IsAbs(program) && example(program, name)
	}
	standingListsDeclarer = func(program, name, component string) bool {
		return lists(program, name, component) || component == "oa:panel" && example(program, name)
	}
}

func (f declarerFixture) program(name string) string {
	return filepath.Join(f.tools, shippedFixtureProgram(name))
}

// declare makes one declaration through the registry as caller, replacing a
// declaration of the same name.
func (f declarerFixture) declare(t *testing.T, caller string, d wire.Declaration) {
	t.Helper()
	files, revision, err := f.p.read()
	if err != nil {
		t.Fatal(err)
	}
	subject := inference.Subject{Account: f.r.owner, Program: caller}
	// The caller may manage providers; the person granted it.
	if err := f.r.policy.Set(rwire.Subject{Account: f.r.owner, Program: caller}, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	var change wire.DeclarationChange
	if slices.ContainsFunc(files, func(file providerFile) bool { return file.Declaration.Name == d.Name }) {
		change = f.registry.ReplacePinned(context.Background(), subject, revision, wire.PinnedDeclaration{Declaration: d})
	} else {
		change = f.registry.Declare(context.Background(), subject, revision, d)
	}
	if change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("%s declaring %s: %+v", filepath.Base(caller), d.Name, change)
	}
}

// listed is the registry's standing and the stored declaration of name.
func (f declarerFixture) listed(t *testing.T, name string) (wire.ProductStanding, providerFile) {
	t.Helper()
	standings, _, err := f.p.standings()
	if err != nil {
		t.Fatal(err)
	}
	files, _, err := f.p.read()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(files, func(file providerFile) bool { return file.Declaration.Name == name })
	for _, s := range standings {
		if s.Name == name && at >= 0 {
			return s.Standing, files[at]
		}
	}
	t.Fatalf("%s is not listed with a standing", name)
	return 0, providerFile{}
}

// setupDeclaration is a native engine declaration as Setup writes one, with
// arguments that name the engine's own folders.
func setupDeclaration(name, program, root string) wire.Declaration {
	return wire.Declaration{Name: name, Program: program, Arguments: []string{"serve", "--endpoint", "{endpoint}", "--root", root},
		Endpoint: name, Transport: wire.DeclarationTransportNative, Contracts: []string{inference.ImageContract},
		Resources: []string{"card:0", "profile:image"}, Models: []string{}, Activation: wire.ActivationOnDemand}
}

// A-SEC6 declarer amendment (architect ruling 2026-11-22, FAC-R9): a
// declaration of a shipped name has product standing when its recorded
// declarer, the caller's program resolved by identity, is a component the
// table lists as a declarer of that name, or when it repeats the
// installation's declaration exactly. These are the ruling's seven cases.
func TestDeclarerStandingFollowsTheRecordedComponent(t *testing.T) {
	t.Run("Setup declares example-image", func(t *testing.T) {
		f := newDeclarerFixture(t)
		f.declare(t, f.program("Abstraction Panel.exe"), setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir()))
		standing, file := f.listed(t, "example-image")
		if standing != wire.ProductStandingProduct || !f.p.shippedProvider(file) {
			t.Fatalf("Setup's example-image reads %v", standing)
		}
	})
	t.Run("the Panel declares modelhost", func(t *testing.T) {
		// The llama.cpp package declares modelhost itself; the Panel lends
		// it no standing, for 0.9.0's modelhostd neither.
		f := newDeclarerFixture(t)
		d := setupDeclaration(product.ModelHost, f.program("modelhostd.exe"), t.TempDir())
		d.Contracts = []string{inference.Contract}
		f.declare(t, f.program("Abstraction Panel.exe"), d)
		if standing, _ := f.listed(t, product.ModelHost); standing != wire.ProductStandingThirdParty {
			t.Fatalf("the Panel's modelhost reads %v", standing)
		}
	})
	t.Run("a third-party program with Setup's exact arguments", func(t *testing.T) {
		f := newDeclarerFixture(t)
		d := setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir())
		f.declare(t, filepath.Join(t.TempDir(), "other-app.exe"), d)
		if standing, _ := f.listed(t, "example-image"); standing != wire.ProductStandingThirdParty {
			t.Fatalf("a third-party declaration of example-image reads %v", standing)
		}
	})
	t.Run("a third-party program re-declares over Setup's record", func(t *testing.T) {
		f := newDeclarerFixture(t)
		d := setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir())
		f.declare(t, f.program("Abstraction Panel.exe"), d)
		if standing, _ := f.listed(t, "example-image"); standing != wire.ProductStandingProduct {
			t.Fatalf("Setup's example-image reads %v", standing)
		}
		d.Arguments = append(slices.Clone(d.Arguments), "--source", t.TempDir())
		f.declare(t, filepath.Join(t.TempDir(), "other-app.exe"), d)
		standing, file := f.listed(t, "example-image")
		if standing != wire.ProductStandingThirdParty || f.p.declarerComponent(file) != "" {
			t.Fatalf("a re-declaration over Setup's record reads %v, declarer %q", standing, f.p.declarerComponent(file))
		}
	})
	t.Run("Setup declares a name it is not listed for", func(t *testing.T) {
		f := newDeclarerFixture(t)
		d := setupDeclaration("lemonade-image", f.program("lemonaded.exe"), t.TempDir())
		f.p.mu.Lock()
		f.p.installation = filepath.Join(t.TempDir(), oasetup.InstallationDeclarationsDir)
		f.p.mu.Unlock()
		f.declare(t, f.program("Abstraction Panel.exe"), d)
		if standing, _ := f.listed(t, "lemonade-image"); standing != wire.ProductStandingThirdParty {
			t.Fatalf("Setup's lemonade-image reads %v", standing)
		}
	})
	t.Run("a Panel image the runtime does not admit", func(t *testing.T) {
		// Security check of A-SEC6: an OA-signed copy of the Panel in the
		// per-user folder, with the Panel's own version resource, is no
		// Panel; neither is the installed path while the runtime admits no
		// image there.
		f := newDeclarerFixture(t)
		user := t.TempDir()
		copyOfPanel := filepath.Join(user, shippedFixtureProgram("Abstraction Panel.exe"))
		if err := os.WriteFile(copyOfPanel, []byte("MZ"), 0o755); err != nil {
			t.Fatal(err)
		}
		standingUserInstallFolder = func() string { return user }
		signedByRuntimeSigner(t, copyOfPanel)
		standingOriginalName = func(string) string { return "Abstraction Panel.exe" }
		f.declare(t, copyOfPanel, setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir()))
		standing, file := f.listed(t, "example-image")
		if standing != wire.ProductStandingThirdParty || f.p.declarerComponent(file) != "" {
			t.Fatalf("a signed copy of the Panel: %v, declarer %q", standing, f.p.declarerComponent(file))
		}
		if product.DeclarerComponent(copyOfPanel, standingInstallFolders(), []string{user}, standingSameSigner, standingOriginalName) != "oa:panel" {
			t.Fatal("the fixture's copy does not resolve to oa:panel by file identity alone")
		}
		f.p.admittedOperator = func(string, string) bool { return false }
		f.declare(t, f.program("Abstraction Panel.exe"), setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir()))
		if standing, _ := f.listed(t, "example-image"); standing != wire.ProductStandingThirdParty {
			t.Fatalf("an unadmitted Panel path reads %v", standing)
		}
	})
	t.Run("the same declaration through the command line", func(t *testing.T) {
		f := newDeclarerFixture(t)
		f.declare(t, f.program("openabstractions.exe"), setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir()))
		standing, file := f.listed(t, "example-image")
		if standing != wire.ProductStandingThirdParty || f.p.declarerComponent(file) != "oa:cli" {
			t.Fatalf("the command line's example-image reads %v, declarer %q", standing, f.p.declarerComponent(file))
		}
	})
	t.Run("an exact repeat of the installation's declaration", func(t *testing.T) {
		f := newDeclarerFixture(t)
		installed := f.p.installedDeclarations(nil)
		at := slices.IndexFunc(installed, func(file providerFile) bool { return file.Declaration.Name == "lemonade-image" })
		if at < 0 {
			t.Fatal("no installed lemonade-image")
		}
		repeat := installed[at]
		repeat.Source, repeat.DeclaredBy = declarationSourceOperator, filepath.Join(t.TempDir(), "other-app.exe")
		if !f.p.shippedProvider(repeat) {
			t.Fatal("an exact repeat of the installation's lemonade-image lost its standing")
		}
		if standing, _ := f.listed(t, "lemonade-image"); standing != wire.ProductStandingProduct {
			t.Fatalf("the installation's lemonade-image reads %v", standing)
		}
	})
}

// RULING-2026-12-06-presenter-declarer item 2 and its security review: the
// Presenter's declarer standing needs the Presenter image this runtime
// admits. With admittedOperator refusing oa:presenter, as for an OA-signed
// copy outside the roster or the installed image reached through a link,
// the Presenter's residency reads third_party and the composed change gate
// holds it for the person, with the registry unchanged; with no hook at all
// the same holds.
func TestPresenterOutsideTheRosterHasNoStanding(t *testing.T) {
	f := newPresenterFixture(t)
	residency := presenterResidency(f)
	declared := providerFile{Version: providerFileVersion, Source: declarationSourceOperator, Declaration: declarationOf(residency), DeclaredBy: f.presenter}
	if f.p.standing(declared) != wire.ProductStandingProduct {
		t.Fatal("the admitted Presenter's residency has no standing")
	}
	admitted := f.p.admittedOperator
	for _, refuse := range []func(string, string) bool{
		func(component, program string) bool {
			return component != "oa:presenter" && admitted(component, program)
		},
		nil,
	} {
		f.p.admittedOperator = refuse
		if got := f.p.standing(declared); got != wire.ProductStandingThirdParty {
			t.Fatalf("an unadmitted Presenter's residency reads %v", got)
		}
		_, revision, err := f.p.read()
		if err != nil {
			t.Fatal(err)
		}
		f.waits(t, "an unadmitted Presenter's residency", f.edit(t, residency), revision)
	}
}
