//go:build oa_identitytest && windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// publishedHelper090 is the gateway of the published 0.9.0 Windows x64
// package, which 0.9.0's Setup copied under each helper name. It lives in
// the private workspace beside the published packages.
func publishedHelper090(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		t.Fatalf("the checkout's common folder: %v", err)
	}
	primary := filepath.Dir(strings.TrimSpace(string(out)))
	exe := filepath.Join(primary, ".forks", "release", "published-packages-1222", "0.9.0", "windows-x64", "openabstractions-mcp.exe")
	if _, err := os.Stat(exe); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			t.Skipf("%s: the published 0.9.0 package is kept only in the private workspace", filepath.ToSlash(exe))
		}
		t.Fatal(err)
	}
	return exe
}

// writePublishedCatalogue stages catalogs\published.sha256 in install with
// release/published_catalog.py, the step every package build runs, and
// answers its text.
func writePublishedCatalogue(t *testing.T, install string) string {
	t.Helper()
	script := privateInput(t, "..", "release", "published_catalog.py")
	cmd := exec.Command("py", "-3.12", "-I", "-B", script, "--write", install)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("published_catalog.py --write: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(install, "catalogs", "published.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A 0.9.0 helper, the published bytes under each helper name, connects and
// stays connected when the runtime is started again as the next version:
// no question, no refusal, its registration and name permission kept. The
// line of the published catalogue every package carries admits it alone,
// with its release signature left unread; without that line and signature
// it is refused with its reason. A changed copy that the catalogue does not
// list gets no name.
func TestPublished090HelperStaysConnectedByTheCatalogue(t *testing.T) {
	t.Run("release signature and catalogue", func(t *testing.T) { published090Connects(t, true, true) })
	t.Run("catalogue line alone", func(t *testing.T) { published090Connects(t, false, true) })
	t.Run("neither", func(t *testing.T) { published090Connects(t, false, false) })
}

func published090Connects(t *testing.T, signature, listed bool) {
	helper := publishedHelper090(t)
	published, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	digest := buildSHA(published)

	r := newProtectedRun(t)
	// The runtime's own name check, as runtime_applications.go wires it.
	policy := r.f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	r.f.a.rights.firstUse = r.f.a.admitFirstUse
	r.f.a.rights.firstUseAnswered = r.f.a.firstUseAnswered
	wireNames := func() {
		r.d.receiveGrant = r.f.a.rights.receiveGrant
		r.f.a.rights.installedHostOnce = r.d
	}
	wireNames()
	catalogue := writePublishedCatalogue(t, r.install)
	if !listed {
		if err := os.Remove(filepath.Join(r.install, "catalogs", "published.sha256")); err != nil {
			t.Fatal(err)
		}
	}
	if !signature {
		identity.IdentityTestTrust(t, map[string]identity.Code{digest: {Trusted: false}})
	}
	if !strings.Contains(catalogue, "\n"+digest+" openabstractions-mcp.exe 0.9.0\n") {
		t.Fatalf("the published catalogue does not list the 0.9.0 helper %s:\n%s", digest, catalogue)
	}

	raw, err := os.ReadFile(filepath.Join("testdata", "update-carry-090", "declarations-090.json"))
	if err != nil {
		t.Fatal(err)
	}
	var declarations map[string]struct{ Name, Title string }
	if err := json.Unmarshal(raw, &declarations); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(t.TempDir(), "agent-integrations")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	programs := map[string]string{}
	for _, d := range declarations {
		programs[d.Name] = filepath.Join(folder, d.Name+".exe")
		if err := os.WriteFile(programs[d.Name], published, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The person's yes under 0.9.0: each helper holds its name.
	for _, d := range declarations {
		helperSubject := rwire.Subject{Account: r.subject.Account, Program: identity.NormalizeSubjectProgram(programs[d.Name])}
		if err := policy.Set(helperSubject, grants.ApplicationReceiveAction, "app:"+d.Name, true); err != nil {
			t.Fatal(err)
		}
	}
	connect := func(stage string) {
		t.Helper()
		for party, d := range declarations {
			got := r.d.register(r.ctx, r.f.panel, wire.ApplicationDescriptor{Name: d.Name, Title: d.Title, Program: programs[d.Name]})
			if !signature && !listed {
				if got.Outcome == wire.ApplicationOutcomeApplied || got.Reason != "protected_name" ||
					!strings.Contains(r.logged.String(), "no package catalog lists the image") {
					t.Fatalf("%s: %s without its catalogue line or signature: %+v\n%s", stage, d.Name, got, r.logged.String())
				}
				continue
			}
			if got.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("%s: %s: the published 0.9.0 helper %s was refused: %+v\n%s", stage, party, d.Name, got, r.logged.String())
			}
		}
		r.noQuestion(t)
		if !signature && !listed {
			return
		}
		r.expectConnected(t, len(declarations))
	}
	connect("before the update")
	if !signature && !listed {
		r.noQuestion(t)
		return
	}
	held := func(stage string) {
		t.Helper()
		for _, d := range declarations {
			r.d.mu.Lock()
			v, ok := r.d.descriptors[d.Name]
			r.d.mu.Unlock()
			if !ok || !oasetup.SamePrograms(v.Program, programs[d.Name]) {
				t.Fatalf("%s: %s is not registered to the published helper: %v %+v", stage, d.Name, ok, v)
			}
			helperSubject := rwire.Subject{Account: r.subject.Account, Program: identity.NormalizeSubjectProgram(programs[d.Name])}
			if got := r.f.a.rights.decide(r.ctx, helperSubject, grants.ApplicationReceiveAction, "app:"+d.Name); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("%s: %s lost its name permission: %v", stage, d.Name, got.Outcome)
			}
		}
	}
	held("before the update")

	// The next version's runtime starts on the same state folder.
	trust, move := r.d.imageTrust, r.d.takeOverName
	r.restart(t)
	r.d.imageTrust, r.d.takeOverName = trust, move
	wireNames()
	r.trustReads.Store(0)
	r.logged.Reset()
	held("after the restart")
	connect("after the update")
	held("after the update")

	// A copy the catalogue does not list: one byte of the published image
	// changed, so its signature and its digest both differ.
	changed := bytes.Clone(published)
	changed[len(changed)/2] ^= 0xff
	stranger := filepath.Join(t.TempDir(), "agent-integrations", "oa-codex-integration.exe")
	if err := os.MkdirAll(filepath.Dir(stranger), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stranger, changed, 0o700); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(catalogue, buildSHA(changed)) {
		t.Fatal("the changed copy is listed")
	}
	r.logged.Reset()
	got := r.d.register(r.ctx, r.f.panel, wire.ApplicationDescriptor{Name: "oa-codex-integration", Title: "Codex integration", Program: stranger})
	if got.Outcome == wire.ApplicationOutcomeApplied && len(r.f.a.book.List(true)) == 0 {
		t.Fatalf("an unlisted copy took a helper name without a question: %+v\n%s", got, r.logged.String())
	}
	if got.Outcome != wire.ApplicationOutcomeApplied && got.Reason == "" && r.logged.Len() == 0 {
		t.Fatalf("the unlisted copy was refused without a reason: %+v", got)
	}
	t.Logf("unlisted copy: %+v; log:\n%s", got, r.logged.String())
	held("after the unlisted copy")
}
