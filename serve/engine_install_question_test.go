package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// Ruling 46.4 and batch-2 ruling 4.1 (2026-12-05): a Catalog engine package
// whose publisher is not OpenAbstractions is declared only on the person's
// Install of engine.install, "Install the <engine> engine from
// <publisher>?", even for a caller whose own changes apply at once. The
// question is person-only, and Install declares the package.
func TestThirdPartyEnginePackageIsDeclaredOnlyOnThePersonsInstall(t *testing.T) {
	if runtime.GOOS == "linux" {
		// The declared host must lie in root's folders alone, which only root
		// can create, and enginefiles refuses to install as root.
		t.Skip("not run on Linux: a declared host needs a root-only folder, and the install refuses root")
	}
	pkg := enginePackageFixture(t, "catalog-engine", "cpu")
	manifest, err := os.ReadFile(filepath.Join(pkg, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	archive, size, digest := zipPackage(t, pkg)
	sum := sha256.Sum256(manifest)
	entry := engineCatalogEntry{Name: "catalog-engine", Version: "0.1.0", Publisher: "OpenAbstractions tests", ManifestSHA256: hex.EncodeToString(sum[:])}
	entry.Archive.Size, entry.Archive.SHA256 = size, digest
	root := t.TempDir()
	savedCatalog, savedRoot := engineCatalog, enginePackagesRoot
	engineCatalog = []engineCatalogEntry{entry}
	enginePackagesRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { engineCatalog, enginePackagesRoot = savedCatalog, savedRoot })
	dir, err := installEnginePackage(context.Background(), entry, archive, root)
	if err != nil {
		t.Fatal(err)
	}

	g := startChangeGate(t, 0)
	// An elevated command line's changes apply at once; this one still asks.
	g.elevated.Store(true)
	host := filepath.Join(t.TempDir(), "modelhostd.exe")
	if err := os.WriteFile(host, []byte("modelhostd"), 0o700); err != nil {
		t.Fatal(err)
	}
	provider := engineInstallProvider(entry.Name)
	d := fwire.Declaration{Name: provider, Program: host, Endpoint: provider,
		Arguments: []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", dir},
		Transport: fwire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@3"}, Activation: fwire.ActivationOnDemand}
	machine := fixtureMachine(t, g.options.endpoint)
	w := newWaiting(time.Until(testWaitDeadline(t)))
	defer w.stop()
	err = declareEnginePackage(w, machine, d)
	if err == nil || !strings.Contains(err.Error(), "pending:") {
		t.Fatalf("a third-party package was declared without the person: %v", err)
	}
	id := err.Error()[strings.Index(err.Error(), "pending:")+len("pending:"):]
	id = strings.Fields(id)[0]
	question := g.question(t, id)
	if question.Key != asks.EngineInstallKey || !strings.HasPrefix(question.Text, "Install the catalog-engine engine from OpenAbstractions tests?") {
		t.Fatalf("the person's question: %+v", question)
	}
	if !asks.PersonOnly(asks.Record{Key: question.Key}) {
		t.Fatal("engine.install is not the person's alone")
	}
	declared := func() bool {
		ctx, cancel := runtimeTestContext(t, context.Background())
		defer cancel()
		registry, err := machine.ResolveRegistry(ctx, client.Requirements{})
		if err != nil {
			t.Fatal(err)
		}
		list, err := registry.WithContext(ctx).Declarations()
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(list.Declarations, func(s fwire.DeclarationState) bool { return s.Declaration.Name == provider })
	}
	if declared() {
		t.Fatal("the pending install declared the package")
	}
	if decision := g.asPanel(t, id, "install"); decision.Outcome != askclient.OperatorDecisionOutcomeAnswered {
		t.Fatalf("the person's Install: %+v", decision)
	}
	eventuallyInTest(t, "the declaration on Install", declared)
}

// The Catalog admits the folder modelhostd serve-package serves. Its flag
// parser keeps the last --package, so a declaration naming an admitted OA
// package first and another folder after it names that other folder, and a
// program inside an engine package folder stays a package by path whatever
// folder its arguments name (rulings 48.4 and 46.4). Both are refused at
// Declare even for a caller whose changes apply at once.
func TestAdmittedPackageDoesNotVouchForAnotherFolderOrProgram(t *testing.T) {
	pkg := enginePackageFixture(t, "catalog-engine", "cpu")
	manifest, err := os.ReadFile(filepath.Join(pkg, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	archive, size, digest := zipPackage(t, pkg)
	sum := sha256.Sum256(manifest)
	entry := engineCatalogEntry{Name: "catalog-engine", Version: "0.1.0", Publisher: "OpenAbstractions tests", ManifestSHA256: hex.EncodeToString(sum[:])}
	entry.Archive.Size, entry.Archive.SHA256 = size, digest
	root := t.TempDir()
	savedCatalog, savedRoot := engineCatalog, enginePackagesRoot
	engineCatalog = []engineCatalogEntry{entry}
	enginePackagesRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { engineCatalog, enginePackagesRoot = savedCatalog, savedRoot })
	dir, err := installEnginePackage(context.Background(), entry, archive, root)
	if err != nil {
		t.Fatal(err)
	}

	g := startChangeGate(t, 0)
	g.elevated.Store(true)
	host := filepath.Join(t.TempDir(), "modelhostd.exe")
	if err := os.WriteFile(host, []byte("modelhostd"), 0o700); err != nil {
		t.Fatal(err)
	}
	inPackage := filepath.Join(pkg, "modelhostd.exe")
	trustedpathtest.WriteFile(t, inPackage, []byte("modelhostd"), 0o700)
	machine := fixtureMachine(t, g.options.endpoint)
	w := newWaiting(time.Minute)
	defer w.stop()
	for _, c := range []struct {
		why, program string
		args         []string
	}{
		{"a second --package after the admitted one", host, []string{"--package", dir, "--package", pkg}},
		{"an inline second --package", host, []string{"--package=" + dir, "-package=" + pkg}},
		{"a program inside a package folder", inPackage, []string{"--package", dir}},
	} {
		provider := engineInstallProvider(entry.Name)
		d := fwire.Declaration{Name: provider, Program: c.program, Endpoint: provider,
			Arguments: append([]string{servePackageCommand, "--endpoint", providerEndpointToken}, c.args...),
			Transport: fwire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@3"}, Activation: fwire.ActivationOnDemand}
		err := declareEnginePackage(w, machine, d)
		if err == nil || !strings.Contains(err.Error(), enginePackageByPathReason) {
			t.Fatalf("%s: the runtime did not refuse it as a package by path: %v", c.why, err)
		}
	}
	// The admitted package alone, by the model host outside it, passes the
	// by-path refusal and reaches the person's engine.install question.
	provider := engineInstallProvider(entry.Name)
	d := fwire.Declaration{Name: provider, Program: host, Endpoint: provider,
		Arguments: []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", dir},
		Transport: fwire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@3"}, Activation: fwire.ActivationOnDemand}
	if err := declareEnginePackage(w, machine, d); err == nil || !strings.Contains(err.Error(), "pending:") {
		t.Fatalf("the admitted package: %v", err)
	}
}
