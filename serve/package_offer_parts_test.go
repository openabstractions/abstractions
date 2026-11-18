package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// Every engine package in the repository names in its offers only parts its
// own oa-engine.json declares, as the engine check reads them.
func TestEveryPackageOffersOnlyItsDeclaredParts(t *testing.T) {
	checked := 0
	for _, top := range []string{"../adopters", "../openabstractions-flat"} {
		err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "testdata" || d.Name() == "node_modules" || d.Name() == ".git") {
				return filepath.SkipDir
			}
			if d.IsDir() || d.Name() != enginePackageManifest {
				return nil
			}
			dir := filepath.Dir(path)
			if _, err := os.Stat(filepath.Join(dir, packageOffersFile)); err != nil {
				return nil
			}
			manifest, err := readRootManifest(dir)
			if err != nil {
				t.Errorf("%s: %v", dir, err)
				return nil
			}
			checked++
			if fault := rootOfferPartFault(dir, manifest); fault != "" {
				t.Errorf("%s: %s", dir, fault)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked == 0 {
		t.Fatal("no engine package with offers found")
	}
}

// An offer kept with one role the manifest does not declare, "weights" from
// sd.cpp or "coding" from llama.cpp, fills the manifest's first required
// part; an offer with two such roles is refused.
func TestKeptOfferRoleFillsTheFirstRequiredPart(t *testing.T) {
	parts := []string{"diffusion_model", "text_encoder", "vae"}
	for _, old := range []string{"weights", "coding"} {
		offer := registration.ModelOffer{Model: "m", Files: []registration.OfferFile{{Role: old}, {Role: "vae"}}}
		roles, role, ok := offerPartRoles(offer, parts, parts)
		if !ok || roles[old] != "diffusion_model" || roles["vae"] != "vae" {
			t.Fatalf("%s: roles %v, refused %q", old, roles, role)
		}
	}
	two := registration.ModelOffer{Model: "m", Files: []registration.OfferFile{{Role: "weights"}, {Role: "coding"}}}
	if roles, role, ok := offerPartRoles(two, parts, parts); ok || role != "coding" {
		t.Fatalf("two unknown roles were taken: %v %q", roles, role)
	}
}
