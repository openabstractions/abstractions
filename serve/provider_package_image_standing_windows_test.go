//go:build windows

package main

import (
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// TestAPackageFileWhoseFilesDifferWaitsForKeep judges the declaration that
// is registered by its own reading: an account root of ours whose files on
// disk match its manifest stands, and the same declaration read while they
// differed (unbound) waits for the person's Keep.
func TestAPackageFileWhoseFilesDifferWaitsForKeep(t *testing.T) {
	_, declarations := newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	root, err := writePackageRoot(entry, archive, account)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "invented-provider.exe")
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	signedByRuntimeSigner(t, program)
	files := p.readPackageDeclarations(nil, nil, nil)
	if len(files) != 1 || files[0].unbound != "" {
		t.Fatalf("the account root's declarations: %+v", files)
	}
	if !p.shippedProvider(files[0]) || p.awaitsApproval(files[0]) {
		t.Fatal("a matching root of ours does not stand")
	}
	read := files[0]
	read.unbound = packageDeclarationFile + " differs from oa-engine.json"
	if p.shippedProvider(read) {
		t.Fatal("a declaration read while its files differed has product standing")
	}
	if !p.awaitsApproval(read) {
		t.Fatal("a declaration read while its files differed registers without the person's Keep")
	}
}

// TestPackageTakeoverInThePersonsFolderNeedsOurImage takes a 0.9.0
// registration over to a package root outside the protected engines folder
// only on the image the takeover observes: while the path check says yes,
// an image that is unsigned or another publisher's leaves the registration
// where it is, a declaration read while its files differed is refused, and
// an image of ours takes it over.
func TestPackageTakeoverInThePersonsFolderNeedsOurImage(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	imageIsOurs(t, false)
	if p.takePackageNamesOver(t.Context()) {
		t.Fatal("a package whose image is not ours took the registration over")
	}
	if _, ok := programRegistrationNow(k.run.d, k.key); !ok {
		t.Fatal("the 0.9.0 registration left its program")
	}
	if _, ok := programRegistrationNow(k.run.d, identity.NormalizeSubjectProgram(program)); ok {
		t.Fatal("the package's program holds a registration")
	}
	imageIsOurs(t, true)
	packages := p.packageDeclarationsWithStanding()
	if len(packages) != 1 {
		t.Fatalf("packages with standing: %+v", packages)
	}
	read := packages[0]
	read.unbound = packageDeclarationFile + " differs from oa-engine.json"
	if c, err := p.prepareTakeover(t.Context(), k.key, read); err == nil {
		_ = c.release()
		t.Fatal("a declaration read while its files differed prepared a takeover")
	}
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("a package whose image is ours did not take the registration over")
	}
}
