//go:build oa_identitytest && windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// declarationAuthorityRun is one runtime and one adopter declaring a vendor
// host, registered through the real applications@3 registry, with the machine
// facts of a developer machine injected.
type declarationAuthorityRun struct {
	run                *selfRegisteredRun
	install, localData string
	adopter, vendor    string
	vendorKey          string
	otherVendor        []byte
}

// The fixture's signers, by the SHA-256 of each image it builds.
var (
	authorityVendor = identity.Code{Organization: "Example Host Vendor Inc", CommonName: "Example Host Vendor Inc", Country: "US", Product: "Host", OriginalName: "Host.exe"}
	authorityOther  = identity.Code{Organization: "Other Publisher Inc", CommonName: "Other Publisher Inc", Country: "US", Product: "Host", OriginalName: "Host.exe"}
)

type authorityPlaces struct {
	runtimeInInstall bool
	adopterFolder    func(install, account string) string
	developerMode    bool
	// releaseSigned gives the adopter OpenAbstractions' release signer.
	releaseSigned bool
	// catalog, when set, is the content of install\catalogs\0.9.1.sha256
	// for the adopter image's SHA-256; looseCatalogs makes that folder one
	// other users can change.
	catalog       func(adopterSHA string) string
	looseCatalogs bool
	// laterCatalogs are later builds' catalogs beside it, by file name.
	laterCatalogs map[string]string
	// version is the adopter's own FileVersion, none when versioned is
	// false.
	version   identity.FileVersion
	versioned bool
}

// authorityRelease is the fixture's OpenAbstractions release signer.
var authorityRelease = identity.SignerKeys{Publisher: "authenticode-dn-sha256:" + strings.Repeat("0a", 32), Issuer: "authenticode-issuer-dn-sha256:" + strings.Repeat("0b", 32)}

func newDeclarationAuthorityRun(t *testing.T, places authorityPlaces) *declarationAuthorityRun {
	t.Helper()
	install, account, localData := t.TempDir(), t.TempDir(), t.TempDir()
	identity.IdentityTestDeveloperMachine(t, places.developerMode, install, func(path string) error {
		lower := strings.ToLower(path)
		if strings.Contains(lower, "loose") || places.looseCatalogs && strings.Contains(lower, `\catalogs\`) {
			return errors.New("a folder other users can change")
		}
		return nil
	})
	savedSigners, savedVersion := oaReleaseSigners, packageVersion
	oaReleaseSigners = []identity.SignerKeys{authorityRelease}
	packageVersion = func(*os.File) (identity.FileVersion, bool, error) { return places.version, places.versioned, nil }
	t.Cleanup(func() { oaReleaseSigners, packageVersion = savedSigners, savedVersion })
	// The runtime is unsigned: either in the install folder or in a folder
	// of the account's own.
	runtimeFolder := account
	if places.runtimeInInstall {
		runtimeFolder = install
	}
	runtimeImage := filepath.Join(runtimeFolder, "OpenAbstractions", "oa.exe")
	if err := os.MkdirAll(filepath.Dir(runtimeImage), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := runtimeImageName
	runtimeImageName = func() (string, error) { return runtimeImage, nil }
	t.Cleanup(func() { runtimeImageName = saved })

	vendor := filepath.Join(localData, "Programs", "Vendor", "Host.exe")
	vendorBytes := manifestPE([]byte(`{"vendor":"`+t.Name()+`"}`), false)
	otherVendor := manifestPE([]byte(`{"other vendor":"`+t.Name()+`"}`), false)
	run, subject, _ := newPanelRun(t)
	adopter := filepath.Join(places.adopterFolder(install, account), "panel-sections.exe")
	if err := os.MkdirAll(filepath.Dir(adopter), 0o700); err != nil {
		t.Fatal(err)
	}
	trust := map[string]identity.Code{buildSHA(vendorBytes): authorityVendor, buildSHA(otherVendor): authorityOther}
	if err := os.MkdirAll(filepath.Dir(vendor), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vendor, vendorBytes, 0o700); err != nil {
		t.Fatal(err)
	}
	// Each vendor image carries its signer's P-06 key through the trust
	// anchor; the adopter's Panel manifest names the first.
	vendorKey := "authenticode-dn-sha256:" + strings.Repeat("ab", 32)
	panel := fixturePanelManifest()
	panel.AgentHost = &registrationwire.AgentHost{Program: "Programs/Vendor/Host.exe", Signer: vendorKey}
	writePanelImage(t, adopter, registrationwire.EncodePanelManifest(panel))
	adopterBytes, err := os.ReadFile(adopter)
	if err != nil {
		t.Fatal(err)
	}
	adopterSHA := buildSHA(adopterBytes)
	publishers := map[string]string{buildSHA(vendorBytes): vendorKey, buildSHA(otherVendor): "authenticode-dn-sha256:" + strings.Repeat("cd", 32)}
	issuers := map[string]string{}
	if places.releaseSigned {
		trust[adopterSHA] = identity.Code{Organization: "OpenAbstractions Release", CommonName: "OpenAbstractions Release", Country: "LV"}
		publishers[adopterSHA], issuers[adopterSHA] = authorityRelease.Publisher, authorityRelease.Issuer
	}
	identity.IdentityTestTrust(t, trust)
	identity.IdentityTestPublisherKeys(t, publishers)
	identity.IdentityTestIssuerKeys(t, issuers)
	if places.catalog != nil {
		catalogs := filepath.Join(install, "catalogs")
		if err := os.MkdirAll(catalogs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(catalogs, "0.9.1.sha256"), []byte(places.catalog(adopterSHA)), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, content := range places.laterCatalogs {
			if err := os.WriteFile(filepath.Join(catalogs, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	subject.Program = identity.NormalizeSubjectProgram(adopter)
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, adopter, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		return run.d.v3.entries[fixturePanelApp].State == "enabled"
	})
	return &declarationAuthorityRun{run: run, install: install, localData: localData, adopter: adopter, vendor: vendor, vendorKey: vendorKey, otherVendor: otherVendor}
}

// bind holds the vendor host through the kept declaration, as Keep does.
func (r *declarationAuthorityRun) bind(t *testing.T, prior catalogueHostRecord) (catalogueHostRecord, error) {
	t.Helper()
	r.run.d.mu.RLock()
	snapshot := r.run.d.panelAdopterSnapshotLocked(r.run.ctx, fixturePanelApp)
	r.run.d.mu.RUnlock()
	if snapshot == nil {
		t.Fatal("no kept declaration")
	}
	hold, err := r.run.d.holdCatalogueBinding(r.run.ctx, fixturePanelApp, applicationAgentImage{Program: r.adopter, Key: snapshot.file.Source.FileKey}, r.localData, prior)
	if err != nil {
		return catalogueHostRecord{}, err
	}
	host := hold.host
	if err := hold.close(); err != nil {
		t.Fatal(err)
	}
	return host, nil
}

// declaresHost reports whether the Panel read carries the adopter's host,
// which it does only when the runtime trusts the declaration.
func (r *declarationAuthorityRun) declaresHost(t *testing.T) bool {
	t.Helper()
	got := r.run.d.readPanel(r.run.ctx, fixturePanelApp)
	if got.Outcome != applications.OutcomePage || got.Manifest == nil {
		t.Fatalf("Panel read: %+v", got)
	}
	return got.Manifest.AgentHost != nil
}

func inInstall(sub string) func(install, account string) string {
	return func(install, _ string) string { return filepath.Join(install, sub, fixturePanelApp) }
}

func TestUnsignedRuntimeOnDeveloperMachineReadsDeclarations(t *testing.T) {
	r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: inInstall("integrations")})
	if !r.declaresHost(t) {
		t.Fatal("a developer machine's runtime ignored the declaration of an adopter in its install folder")
	}
	host, err := r.bind(t, catalogueHostRecord{})
	if err != nil {
		t.Fatal(err)
	}
	if host.PublisherKey != r.vendorKey || !identity.SameSubjectProgram(host.Image.Program, r.vendor) || !host.Image.signed() {
		t.Fatalf("the host did not bind by the vendor's key: %+v", host)
	}
}

func TestUnsignedRuntimeOutsideFolderIgnoresDeclarations(t *testing.T) {
	for name, places := range map[string]authorityPlaces{
		"outside the install folder": {runtimeInInstall: false, developerMode: true, adopterFolder: inInstall("integrations")},
		"Developer Mode off":         {runtimeInInstall: true, developerMode: false, adopterFolder: inInstall("integrations")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeclarationAuthorityRun(t, places)
			if r.declaresHost(t) {
				t.Fatal("the runtime trusted a declaration without a developer machine's authority")
			}
			if host, err := r.bind(t, catalogueHostRecord{}); err == nil {
				t.Fatalf("a host bound: %+v", host)
			}
		})
	}
}

func TestDeclarationOutsideInstallFolderIgnored(t *testing.T) {
	for name, folder := range map[string]func(install, account string) string{
		"a folder of the account": func(_, account string) string { return filepath.Join(account, "integrations", fixturePanelApp) },
		// Condition 1: a subfolder of the install folder with a looser
		// access list trusts nothing.
		"a loose subfolder of the install folder": inInstall("loose"),
	} {
		t.Run(name, func(t *testing.T) {
			r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: folder})
			if r.declaresHost(t) {
				t.Fatal("the runtime trusted a declaration from outside its machine-owned install folder")
			}
			if host, err := r.bind(t, catalogueHostRecord{}); err == nil {
				t.Fatalf("a host bound: %+v", host)
			}
		})
	}
}

func TestKeptHostWithoutKeyProvedAgainstDeclaration(t *testing.T) {
	r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: inInstall("integrations")})
	fresh, err := r.bind(t, catalogueHostRecord{})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	// A 0.9.0 record: the same image, no key.
	kept := catalogueHostRecord{Reference: ref, Source: catalogueHostSource, Image: fresh.Image}
	if !validCatalogueHosts(map[string]catalogueHostRecord{"app": kept}) {
		t.Fatal("a keyless kept record is not valid")
	}
	proved, err := r.bind(t, kept)
	if err != nil {
		t.Fatal(err)
	}
	if proved.Reference != ref || proved.PublisherKey != r.vendorKey || proved.Image != kept.Image {
		t.Fatalf("the kept record did not gain its key: %+v", proved)
	}
	// Condition 5: a record carrying the key binds nothing once its host
	// image has another signer.
	if err := os.Rename(r.vendor, r.vendor+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.vendor, r.otherVendor, 0o700); err != nil {
		t.Fatal(err)
	}
	if host, err := r.bind(t, proved); err == nil {
		t.Fatalf("a host with another signer bound: %+v", host)
	}
	if host, err := r.bind(t, kept); err == nil {
		t.Fatalf("a keyless record bound a host with another signer: %+v", host)
	}
}

func inAccount(install, account string) string {
	return filepath.Join(account, "Programs", "OpenAbstractions", "integrations", fixturePanelApp)
}

// A developer machine's runtime trusts a per-account app package that
// carries OpenAbstractions' release signer (per-account packages 1).
func TestAccountHelperWithReleaseKeyCountsOnDeveloperMachine(t *testing.T) {
	r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: inAccount, releaseSigned: true})
	if !r.declaresHost(t) {
		t.Fatal("a release-signed per-account package was not trusted")
	}
	if _, err := r.bind(t, catalogueHostRecord{}); err != nil {
		t.Fatal(err)
	}
}

func catalogOf(floor string) func(string) string {
	return func(sha string) string { return "floor " + floor + "\n" + sha + " oa-fixture-integration.exe 0.9.1\n" }
}

// A per-account package whose image the build's catalog lists, at or above
// the floor, counts (per-account packages 2, condition 9).
func TestAccountHelperInCatalogCounts(t *testing.T) {
	r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: inAccount,
		catalog: catalogOf("0.9.1"), version: identity.FileVersion{0, 9, 1, 0}, versioned: true})
	if !r.declaresHost(t) {
		t.Fatal("a catalogued per-account package was not trusted")
	}
	if _, err := r.bind(t, catalogueHostRecord{}); err != nil {
		t.Fatal(err)
	}
}

// A later build withdraws an earlier build's package by raising the floor:
// the older catalog stays in the install folder, and its line counts only
// while its line version meets the highest floor line.
func TestRaisedFloorVoidsOlderCatalogLines(t *testing.T) {
	later := strings.Repeat("cd", 32) + " oa-fixture-integration.exe 0.9.2\n"
	for name, c := range map[string]struct {
		floor   string
		trusted bool
	}{"the same floor": {"0.9.1", true}, "a raised floor": {"0.9.2", false}} {
		t.Run(name, func(t *testing.T) {
			r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: inAccount,
				catalog: catalogOf("0.9.1"), laterCatalogs: map[string]string{"0.9.2.sha256": "floor " + c.floor + "\n" + later},
				version: identity.FileVersion{0, 9, 1, 0}, versioned: true})
			if r.declaresHost(t) != c.trusted {
				t.Fatalf("the package of the older catalog: trusted %v, want %v", !c.trusted, c.trusted)
			}
			if _, err := r.bind(t, catalogueHostRecord{}); (err == nil) != c.trusted {
				t.Fatalf("bind: %v, want trusted %v", err, c.trusted)
			}
		})
	}
}

func TestAccountHelperNotInCatalogIgnored(t *testing.T) {
	for name, places := range map[string]authorityPlaces{
		// One byte of the listed digest changed.
		"another image": {catalog: func(sha string) string {
			other := []byte(sha)
			if other[0] == '0' {
				other[0] = '1'
			} else {
				other[0] = '0'
			}
			return "floor 0.9.1\n" + string(other) + " oa-fixture-integration.exe 0.9.1\n"
		}, version: identity.FileVersion{0, 9, 1, 0}, versioned: true},
		"below the floor":          {catalog: catalogOf("0.9.2"), version: identity.FileVersion{0, 9, 1, 0}, versioned: true},
		"a line without a version": {catalog: func(sha string) string { return "floor 0.9.1\n" + sha + " oa-fixture-integration.exe\n" }, version: identity.FileVersion{0, 9, 1, 0}, versioned: true},
		"a malformed line":         {catalog: func(sha string) string { return catalogOf("0.9.1")(sha) + "not a digest line\n" }, version: identity.FileVersion{0, 9, 1, 0}, versioned: true},
		"a malformed floor":        {catalog: catalogOf("0.9.01"), version: identity.FileVersion{0, 9, 1, 0}, versioned: true},
		"no catalog, unsigned":     {version: identity.FileVersion{0, 9, 1, 0}, versioned: true},
	} {
		t.Run(name, func(t *testing.T) {
			places.runtimeInInstall, places.developerMode, places.adopterFolder = true, true, inAccount
			r := newDeclarationAuthorityRun(t, places)
			if r.declaresHost(t) {
				t.Fatal("an uncatalogued per-account package was trusted")
			}
			if host, err := r.bind(t, catalogueHostRecord{}); err == nil {
				t.Fatalf("a host bound: %+v", host)
			}
		})
	}
}

func TestCatalogOutsideMachineOwnedFolderIgnored(t *testing.T) {
	r := newDeclarationAuthorityRun(t, authorityPlaces{runtimeInInstall: true, developerMode: true, adopterFolder: inAccount,
		catalog: catalogOf("0.9.1"), looseCatalogs: true, version: identity.FileVersion{0, 9, 1, 0}, versioned: true})
	if r.declaresHost(t) {
		t.Fatal("a catalog other users can change vouched for a package")
	}
}

func TestPackageCatalogParsesStrictly(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	good := "floor 0.9.1\n" + sha + " oa-claude-integration.exe 0.9.1\n"
	if c := parsePackageCatalog([]byte(good)); !c.valid || c.digests[sha] != (identity.FileVersion{0, 9, 1, 0}) || c.floor != (identity.FileVersion{0, 9, 1, 0}) {
		t.Fatalf("a good catalog: %+v", c)
	}
	for _, bad := range []string{
		"", sha + " a.exe 0.9.1\n", "floor 0.9.1\nfloor 0.9.1\n" + sha + " a.exe 0.9.1\n", "floor 0.9.1\r\n" + sha + " a.exe 0.9.1\n",
		"floor 0.9.1\n" + strings.ToUpper(sha) + " a.exe 0.9.1\n", "floor 0.9.1\n" + sha + "\n", "floor 0.9.1\n" + sha + " a.exe 0.9.1",
		"floor 0.9.1\n" + sha + " a.exe\n", "floor 0.9.1\n" + sha + " a.exe  0.9.1\n", "floor 0.9.1\n" + sha + " a.exe v0.9.1\n",
		"floor 0.9.1\n\n" + sha + " a.exe 0.9.1\n", "floor v0.9.1\n" + sha + " a.exe 0.9.1\n", "floor 0.9.65536\n" + sha + " a.exe 0.9.1\n",
		"floor 0.9.1\n" + strings.Repeat("x", maxPackageCatalogBytes),
	} {
		if c := parsePackageCatalog([]byte(bad)); c.valid || len(c.digests) != 0 {
			t.Fatalf("a malformed catalog listed: %q", bad[:min(len(bad), 80)])
		}
	}
	// The highest floor line among the catalogs applies to every line, and a
	// void catalog's floor that parsed still counts: a rollback that brings
	// an older catalog never lowers it.
	older := parsePackageCatalog([]byte("floor 0.9.0\n" + sha + " a.exe 0.9.0\n"))
	void := parsePackageCatalog([]byte("floor 0.9.2\nnot a line\n"))
	joined := joinPackageCatalogs([]packageCatalog{older, void})
	if joined.vouches(sha) || joined.floor != (identity.FileVersion{0, 9, 2, 0}) {
		t.Fatalf("the highest floor did not apply: %+v", joined)
	}
	if !joinPackageCatalogs([]packageCatalog{older}).vouches(sha) {
		t.Fatal("a listed digest at the floor did not vouch")
	}
}
