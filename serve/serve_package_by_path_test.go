package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
)

// A serve-package line is a package served by path whatever folder it
// names: a package the engine installer placed from the catalogue vouches
// for no program. Each line below, the placed folder alone by a program
// outside any package folder included, is refused at Declare even for a
// caller whose changes apply at once.
func TestServePackageLineIsServedByPath(t *testing.T) {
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
	w := newWaiting(time.Until(testWaitDeadline(t)))
	defer w.stop()
	for _, c := range []struct {
		why, program string
		args         []string
	}{
		{"a second --package after the admitted one", host, []string{"--package", dir, "--package", pkg}},
		{"an inline second --package", host, []string{"--package=" + dir, "-package=" + pkg}},
		{"a program inside a package folder", inPackage, []string{"--package", dir}},
		{"the placed folder alone", host, []string{"--package", dir}},
	} {
		provider := "engine-" + entry.Name
		d := fwire.Declaration{Name: provider, Program: c.program, Endpoint: provider,
			Arguments: append([]string{servePackageCommand, "--endpoint", providerEndpointToken}, c.args...),
			Transport: fwire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@3"}, Activation: fwire.ActivationOnDemand}
		err := declareForTest(w, machine, d)
		if err == nil || !strings.Contains(err.Error(), enginePackageByPathReason) {
			t.Fatalf("%s: the runtime did not refuse it as a package by path: %v", c.why, err)
		}
	}
}

// declareForTest writes d on machine's registry as a command line does.
func declareForTest(w *waiting, machine *client.Machine, d fwire.Declaration) error {
	call, done := w.call()
	defer done()
	registry, err := machine.ResolveRegistry(call, client.Requirements{})
	if err != nil {
		return err
	}
	list, err := registry.WithContext(call).Declarations()
	if err == nil && list.Outcome != fwire.DeclarationListOutcomePage {
		err = errors.New(list.Outcome.String())
	}
	if err != nil {
		return err
	}
	change, err := registry.WithContext(call).Declare(list.Revision, d)
	if err != nil {
		return err
	}
	if change.Outcome != fwire.DeclarationEditOutcomeApplied {
		return fmt.Errorf("the runtime refused the declaration of %s: %s %s", d.Name, change.Outcome, change.Reason)
	}
	return nil
}
