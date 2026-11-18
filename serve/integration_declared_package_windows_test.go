//go:build oa_identitytest && windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const packageHostSigner = "authenticode-dn-sha256:3274e033ec485fa437c2dd32dece1ff2e0239de186821285781ddc0f748ba7c8"

// packagePanel is a Panel manifest naming app with a path agent_host.
func packagePanel(app string) []byte {
	return []byte(`{"name":"` + app + `","panel":{"sections":[{"id":"assistant","title":"Assistant","kind":"agent"}]},` +
		`"agent_host":{"program":"Programs/Drafts/Drafts.exe","signer":"` + packageHostSigner + `"}}`)
}

type packageDeclarationRun struct {
	account, apps, program, catalog string
}

// newPackageDeclarationRun places the account's package of drafts with a
// settings program carrying panel, on a developer machine whose package
// catalog lists catalogued.
func newPackageDeclarationRun(t *testing.T, panel []byte, catalogued func(placed []byte) []byte) *packageDeclarationRun {
	t.Helper()
	install, account := t.TempDir(), t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	savedVersion, savedRuntime, savedRoot, savedMachine := oasetup.PackageVersion, oasetup.RuntimeImageName, oasetup.IntegrationAccountRoot, oasetup.IntegrationMachineRoot
	oasetup.PackageVersion = func(*os.File) (identity.FileVersion, bool, error) {
		return identity.FileVersion{0, 9, 1, 0}, true, nil
	}
	runtimeImage := filepath.Join(install, "OpenAbstractions", "oa.exe")
	if err := os.MkdirAll(filepath.Dir(runtimeImage), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runtimeImage, manifestPE([]byte(`{"runtime":"`+t.Name()+`"}`), false), 0o700); err != nil {
		t.Fatal(err)
	}
	machine := t.TempDir()
	oasetup.RuntimeImageName = func() (string, error) { return runtimeImage, nil }
	oasetup.IntegrationAccountRoot = func() string { return filepath.Join(account, "integrations") }
	oasetup.IntegrationMachineRoot = func() string { return machine }
	t.Cleanup(func() {
		oasetup.PackageVersion, oasetup.RuntimeImageName, oasetup.IntegrationAccountRoot, oasetup.IntegrationMachineRoot = savedVersion, savedRuntime, savedRoot, savedMachine
	})
	apps := filepath.Join(account, "apps")
	program := filepath.Join(apps, "drafts", "installer", "drafts-settings.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	var image []byte
	if panel == nil {
		image = manifestPE([]byte(`{"older":"`+t.Name()+`"}`), true)
	} else {
		image = namedResourcesPE(true, []string{"OA_PANEL_MANIFEST"}, [][]byte{panel})
	}
	if err := os.WriteFile(program, image, 0o700); err != nil {
		t.Fatal(err)
	}
	listed := catalogued(image)
	if listed != nil {
		catalogs := filepath.Join(install, "catalogs")
		if err := os.MkdirAll(catalogs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(catalogs, "0.9.1.sha256"), []byte("floor 0.9.1\n"+buildSHA(listed)+" drafts-settings.exe 0.9.1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &packageDeclarationRun{account: account, apps: apps, program: program, catalog: filepath.Join(install, "catalogs", "0.9.1.sha256")}
}

func samePlaced(placed []byte) []byte { return placed }

// The account's package declares its app's host from a program with this
// runtime's authority whose Panel manifest names the app, and the
// declared-host answer reads it when no machine integration declares the
// app.
func TestAccountPackageDeclaresItsAppsHost(t *testing.T) {
	run := newPackageDeclarationRun(t, packagePanel("drafts"), samePlaced)
	d, ok, _ := realAccountPackageDeclaration(context.Background(), "drafts")
	if !ok || d.Signer != packageHostSigner || !strings.HasSuffix(d.Program, filepath.Join("Programs", "Drafts", "Drafts.exe")) || d.Integration != filepath.Join(run.apps, "drafts") {
		t.Fatalf("the package's declaration: %+v %v", d, ok)
	}
	var asked []string
	saved := accountPackageDeclaration
	accountPackageDeclaration = func(ctx context.Context, name string) (integrationDeclaration, bool, bool) {
		asked = append(asked, name)
		return saved(ctx, name)
	}
	t.Cleanup(func() { accountPackageDeclaration = saved })
	realIntegrationDeclaredHost(context.Background(), "drafts")
	if len(asked) != 1 || asked[0] != "drafts" {
		t.Fatalf("the declared-host answer read the account package for %v", asked)
	}
}

// Each guard leaves the package declaring nothing: its app asks once.
func TestAccountPackageGuardsDeclareNothing(t *testing.T) {
	changed := func([]byte) []byte {
		return namedResourcesPE(true, []string{"OA_PANEL_MANIFEST"}, [][]byte{packagePanel("drafts-changed")})
	}
	for name, c := range map[string]struct {
		panel     []byte
		catalogue func([]byte) []byte
		link      bool
	}{
		"no authority":        {panel: packagePanel("drafts"), catalogue: func([]byte) []byte { return nil }},
		"changed manifest":    {panel: packagePanel("drafts"), catalogue: changed},
		"another name":        {panel: packagePanel("other"), catalogue: samePlaced},
		"older preview":       {catalogue: samePlaced},
		"link in the package": {panel: packagePanel("drafts"), catalogue: samePlaced, link: true},
	} {
		t.Run(name, func(t *testing.T) {
			run := newPackageDeclarationRun(t, c.panel, c.catalogue)
			if c.link {
				real := filepath.Join(run.account, "elsewhere")
				if err := os.Rename(filepath.Join(run.apps, "drafts"), real); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(run.apps, "drafts"), real).CombinedOutput(); err != nil {
					t.Fatalf("junction: %v %s", err, out)
				}
				t.Cleanup(func() { _ = os.Remove(filepath.Join(run.apps, "drafts")) })
			}
			if d, ok, _ := realAccountPackageDeclaration(context.Background(), "drafts"); ok {
				t.Fatalf("the package declared %+v", d)
			}
		})
	}
}

// A machine integration that declares the app answers alone: the account's
// package is not read, and the app gets one answer.
func TestMachineDeclarationAnswersBeforeTheAccountPackage(t *testing.T) {
	newPackageDeclarationRun(t, packagePanel("drafts"), samePlaced)
	savedDeclarations, savedAccount := integrationDeclarations, accountPackageDeclaration
	integrationDeclarations = func(string) ([]integrationDeclaration, []string) {
		return []integrationDeclaration{{Integration: "machine", Program: `C:\nowhere\Drafts.exe`, Signer: packageHostSigner}}, nil
	}
	read := false
	accountPackageDeclaration = func(context.Context, string) (integrationDeclaration, bool, bool) {
		read = true
		return integrationDeclaration{}, false, false
	}
	t.Cleanup(func() { integrationDeclarations, accountPackageDeclaration = savedDeclarations, savedAccount })
	realIntegrationDeclaredHost(context.Background(), "drafts")
	if read {
		t.Fatal("the account package was read beside a machine declaration")
	}
}

// A receiver name the account's package granted stays with its host while
// the package declares it: the runtime's start keeps it with no Activity
// line, and another program of the account that registers the name is
// refused it as held, with no question. A package that cannot be read
// keeps the name; a package that is gone frees it; the person's Remove
// stays across a start. A package whose catalog cannot be read keeps the
// name too.
func TestPackageGrantedNameSurvivesStartAndImposter(t *testing.T) {
	pkg := newPackageDeclarationRun(t, packagePanel("opencode"), samePlaced)
	if err := os.Rename(filepath.Join(pkg.apps, "drafts"), filepath.Join(pkg.apps, "opencode")); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(pkg.apps, "opencode", "installer", "drafts-settings.exe")
	run, policy := receiverPathRun(t)
	ctx, f := run.ctx, run.f
	lines := &recordSink{}
	f.a.rights.elevated.logs = lines
	d, ok, _ := realAccountPackageDeclaration(ctx, "opencode")
	if !ok {
		t.Fatal("the account package declares no host")
	}
	host := rwire.Subject{Account: f.lemonade.Account, Program: identity.NormalizeSubjectProgram(d.Program)}
	grant := func() {
		t.Helper()
		if err := f.a.rights.setRuleOnce(host, installationRule{Action: grants.ApplicationReceiveAction, Resource: "app:opencode"}, installedIntegrationHostWhy); err != nil {
			t.Fatal(err)
		}
	}
	holds := func() bool {
		got := policy.ReadRule(host, grants.ApplicationReceiveAction, "app:opencode")
		return got.Outcome == rwire.RuleReadOutcomeFound && got.Record != nil && got.Record.Rule.Permit
	}
	activity := func() int {
		lines.mu.Lock()
		defer lines.mu.Unlock()
		n := 0
		for _, r := range lines.records {
			if strings.HasPrefix(r.Attrs["oa_event"], "application.integration.host") {
				n++
			}
		}
		return n
	}
	grant()

	f.a.rights.followIntegrationDeclarations(ctx, "")
	if !holds() || activity() != 0 {
		t.Fatalf("the start pass freed the package's name: held %v, Activity lines %d", holds(), activity())
	}
	if refusal := f.a.rights.receiveGrant(withDeclaredHostCaller(ctx, true), f.comfy, nil, "opencode", identity.Code{}, identity.ProofUnsigned); refusal != "name" {
		t.Fatalf("another program registering the held name: %q", refusal)
	}
	if q := receiveQuestions(run, f.comfy.Program, "opencode"); len(q) != 0 || !holds() {
		t.Fatalf("another program registering the held name: %d questions, held %v", len(q), holds())
	}

	unread := holdProgram(t, pkg.catalog)
	f.a.rights.followIntegrationDeclarations(ctx, "")
	unread()
	if !holds() || activity() != 0 {
		t.Fatalf("a package whose catalog could not be read freed its name: held %v, Activity lines %d", holds(), activity())
	}

	release := holdProgram(t, program)
	f.a.rights.followIntegrationDeclarations(ctx, "")
	release()
	if !holds() {
		t.Fatal("a package that could not be read freed its name")
	}

	if err := policy.Revoke(host, grants.ApplicationReceiveAction, "app:opencode"); err != nil {
		t.Fatal(err)
	}
	f.a.rights.followIntegrationDeclarations(ctx, "")
	if holds() {
		t.Fatal("the start pass undid the person's Remove")
	}

	grant()
	if err := os.RemoveAll(filepath.Join(pkg.apps, "opencode")); err != nil {
		t.Fatal(err)
	}
	f.a.rights.followIntegrationDeclarations(ctx, "")
	if holds() {
		t.Fatal("the name of a package that is gone stayed held")
	}
}
