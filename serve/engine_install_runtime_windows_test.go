//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// templatePackage is the engine template built once per test process: a
// repeated run installs the same bytes again, as a person's repeated install
// of one Catalog version does.
var templatePackage struct {
	once sync.Once
	dir  string
}

func templatePackageOnce(t *testing.T, vcvars string) string {
	t.Helper()
	templatePackage.once.Do(func() {
		built := buildEngineTemplate(t, vcvars)
		dir, err := os.MkdirTemp("", "oa-engine-template-")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(dir, os.DirFS(built)); err != nil {
			t.Fatal(err)
		}
		templatePackage.dir = dir
	})
	if templatePackage.dir == "" {
		t.Fatal("the engine template did not build")
	}
	return templatePackage.dir
}

// buildTestModelhostd builds modelhostd from this checkout with the test
// build tag, under which OA_TEST_STARTER_IS_INSTALLED=1 makes the runtime
// that starts it the account's installed runtime.
func buildTestModelhostd(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "modelhostd.exe")
	module, err := filepath.Abs(privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "-C", module, "build", "-buildvcs=false", "-tags", "oa_identitytest", "-o", target, "./cmd/modelhostd").CombinedOutput(); err != nil {
		t.Fatalf("build modelhostd: %v\n%s", err, out)
	}
	return filepath.Join(trustedpathtest.PlaceTree(t, dir), "modelhostd.exe")
}

// An OA Catalog engine package goes through the one engine installer onto a
// runtime that stands where the person's installed runtime does. The
// runtime shows the package's provider row, lists its model, and the
// runtime's chat@3 reaches the package's engine, which modelhostd
// serve-package starts under a lease from that runtime.
func TestEngineInstallServesAPackageFromTheInstalledRuntime(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		vcvars = `C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat`
	}
	pkg := templatePackageOnce(t, vcvars)
	modelhostd := buildTestModelhostd(t)
	t.Setenv("OA_TEST_STARTER_IS_INSTALLED", "1")

	manifest, err := os.ReadFile(filepath.Join(pkg, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	archive, size, digest := zipPackage(t, pkg)
	sum := sha256.Sum256(manifest)
	entry := engineCatalogEntry{Name: "engine-template", Version: "0.1.0", Publisher: engineCatalogPublisher, ManifestSHA256: hex.EncodeToString(sum[:])}
	entry.Archive.Size, entry.Archive.SHA256 = size, digest
	root := trustedpathtest.PlaceTree(t, t.TempDir())
	savedCatalog, savedRoot, savedHost := engineCatalog, enginePackagesRoot, engineInstallHost
	engineCatalog = []engineCatalogEntry{entry}
	enginePackagesRoot = func() (string, error) { return root, nil }
	engineInstallHost = func() string { return modelhostd }
	t.Cleanup(func() { engineCatalog, enginePackagesRoot, engineInstallHost = savedCatalog, savedRoot, savedHost })

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)

	var out, diagnostics bytes.Buffer
	if err := engineInstall([]string{entry.Name, "--archive", archive, "--endpoint", options.endpoint}, &out, &diagnostics); err != nil {
		t.Fatalf("engine install: %v\n%s%s", err, out.String(), diagnostics.String())
	}
	provider := engineInstallProvider(entry.Name)
	if !strings.Contains(out.String(), "declared it as "+provider) {
		t.Fatalf("engine install printed %q", out.String())
	}
	if state := declarationState(t, options.endpoint, provider); state == nil {
		t.Fatalf("the runtime lists no %s", provider)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	deadline := testWaitDeadline(t)
	c := &engineCheck{w: newWaiting(time.Until(deadline)), machine: client.New(options.endpoint), self: filepath.Clean(self),
		account: account.Uid, provider: provider, modelhost: modelhostd, profiles: packageProfiles([]string{inference.ChatV3Contract}),
		cases: map[string]*engineCase{}}
	defer c.w.stop()
	c.manifest = &engine.EngineManifest{Name: entry.Name}
	c.add(caseInstall)
	c.add(caseListing)
	c.add(inference.ChatV3Contract)
	if !c.grant() {
		t.Fatalf("rules: %+v", c.cases[caseInstall])
	}
	c.listing()
	c.callContract(inference.ChatV3Contract)
	for _, name := range []string{caseListing, inference.ChatV3Contract} {
		if k := c.cases[name]; k.Result != enginePass {
			t.Errorf("%s: %s %s", name, k.Result, k.Reason)
			if recs, err := c.modelhostRecords(context.Background()); err != nil {
				t.Logf("modelhostd records: %v", err)
			} else {
				for _, r := range recs {
					t.Logf("modelhostd: %+v", r)
				}
			}
		}
	}
}
