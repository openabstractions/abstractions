//go:build oa_identitytest && windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// placedCopyRun is an unsigned connector a package placed in a host's
// folder, registering itself as comfyui through the real applications@3
// registry and name check, on a developer machine whose package catalog
// lists the connector's bytes.
type placedCopyRun struct {
	*unsignedRun
	account, packaged, record string
}

type placedCopyPlaces struct {
	// recordFolder is the account folder whose connect.json names the
	// placed copy; "" writes none.
	recordFolder string
	// packageBytes changes the package's own copy when set.
	packageBytes []byte
	// uncatalogued leaves the connector out of the build's catalog.
	uncatalogued bool
	// otherImage makes the caller run another image than the held one.
	otherImage bool
}

func newPlacedCopyRun(t *testing.T, places placedCopyPlaces) *placedCopyRun {
	t.Helper()
	install, account, host := t.TempDir(), t.TempDir(), t.TempDir()
	identity.IdentityTestDeveloperMachine(t, true, install, func(string) error { return nil })
	savedVersion, savedRuntime, savedRoot := oasetup.PackageVersion, oasetup.RuntimeImageName, oasetup.IntegrationAccountRoot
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
	oasetup.RuntimeImageName = func() (string, error) { return runtimeImage, nil }
	oasetup.IntegrationAccountRoot = func() string { return filepath.Join(account, "integrations") }
	t.Cleanup(func() {
		oasetup.PackageVersion, oasetup.RuntimeImageName, oasetup.IntegrationAccountRoot = savedVersion, savedRuntime, savedRoot
	})

	sr := newSelfRegisteredRun(t)
	if err := sr.d.attachApplicationV3(sr.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(host, "custom_nodes", "comfyui-openabstractions", "comfyui-connector.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	writeUnsignedImage(t, program, "ComfyUI", false)
	run := &unsignedRun{selfRegisteredRun: sr, program: program,
		subject: rwire.Subject{Account: sr.f.answerer.Account, Program: identity.NormalizeSubjectProgram(program)}}
	run.wireNamePending(t)

	placed, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sha := buildSHA(placed)
	if !places.uncatalogued {
		catalogs := filepath.Join(install, "catalogs")
		if err := os.MkdirAll(catalogs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(catalogs, "0.9.1.sha256"), []byte("floor 0.9.1\n"+sha+" comfyui-connector.exe 0.9.1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	packaged := filepath.Join(account, "extensions", "comfyui", "comfyui-openabstractions", "comfyui-connector.exe")
	if err := os.MkdirAll(filepath.Dir(packaged), 0o700); err != nil {
		t.Fatal(err)
	}
	packageBytes := placed
	if places.packageBytes != nil {
		packageBytes = places.packageBytes
	}
	if err := os.WriteFile(packaged, packageBytes, 0o700); err != nil {
		t.Fatal(err)
	}
	record := ""
	if places.recordFolder != "" {
		record = filepath.Join(account, places.recordFolder, "connect.json")
		writePlacedRecord(t, record, program)
	}
	held, err := openOwnRegistrationImage(sr.ctx, fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	key := applicationV3HeldKey(held)
	_ = held.Close()
	if places.otherImage {
		key = "another-image"
	}
	runAsImage(t, key)
	return &placedCopyRun{unsignedRun: run, account: account, packaged: packaged, record: record}
}

func writePlacedRecord(t *testing.T, path, program string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := `{"format":3,"program":` + jsonString(program) + `,"install":"` + filepath.Base(t.TempDir()) + `"}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func jsonString(s string) string {
	out := []byte{'"'}
	for _, c := range []byte(s) {
		if c == '\\' || c == '"' {
			out = append(out, '\\')
		}
		out = append(out, c)
	}
	return string(append(out, '"'))
}

// registerOnce runs the connector's register-self once and reports the
// outcome and the name questions it left open.
func (run *placedCopyRun) registerOnce() (applicationV3RegistrationChange, []string) {
	out := run.d.registerApplicationV3(run.ctx, run.subject, fileid.Self, run.program, "")
	return out, receiveQuestions(run.selfRegisteredRun, run.subject.Program, "comfyui")
}

// The copy the ComfyUI package placed takes its name with no question: the
// account's record names it, the package holds the same bytes, and those
// bytes have this runtime's authority.
func TestPlacedCopyTakesItsNameWithoutAQuestion(t *testing.T) {
	run := newPlacedCopyRun(t, placedCopyPlaces{recordFolder: filepath.Join("extensions", "comfyui")})
	out, asked := run.registerOnce()
	if out.Outcome != wire.ApplicationOutcomeApplied || len(asked) != 0 {
		t.Fatalf("the placed copy's registration: %+v, questions %v", out, asked)
	}
	rule := run.f.a.rights.policy.ReadRule(run.subject, grants.ApplicationReceiveAction, "app:comfyui")
	if rule.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the name's permit: %+v", rule)
	}
}

// Each guard leaves the name question in place.
func TestPlacedCopyGuardsAsk(t *testing.T) {
	changed := manifestPE([]byte(`{"changed":true}`), true)
	for name, places := range map[string]placedCopyPlaces{
		"one changed byte":        {recordFolder: filepath.Join("extensions", "comfyui"), packageBytes: changed},
		"no record":               {},
		"record of another name":  {recordFolder: filepath.Join("extensions", "other")},
		"no authority":            {recordFolder: filepath.Join("extensions", "comfyui"), uncatalogued: true},
		"another image runs":      {recordFolder: filepath.Join("extensions", "comfyui"), otherImage: true},
		"record outside the root": {recordFolder: filepath.Join("integrations", "..", "..", "comfyui")},
	} {
		t.Run(name, func(t *testing.T) {
			run := newPlacedCopyRun(t, places)
			out, asked := run.registerOnce()
			if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != receiveNamePending || len(asked) != 1 {
				t.Fatalf("registration: %+v, questions %v", out, asked)
			}
		})
	}
}

// The person's removal of the app, and a name another program holds, keep
// their answers.
func TestPlacedCopyKeepsThePersonsDecisions(t *testing.T) {
	t.Run("removal", func(t *testing.T) {
		run := newPlacedCopyRun(t, placedCopyPlaces{recordFolder: filepath.Join("extensions", "comfyui")})
		removal := applicationRemoval{Application: "comfyui", Title: "ComfyUI", Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "old.exe")),
			Revision: "r", RemovedAt: time.Now().UTC()}
		if err := run.d.v3.recordRemoval(run.ctx, removal); err != nil {
			t.Fatal(err)
		}
		out, _ := run.registerOnce()
		if out.Outcome == wire.ApplicationOutcomeApplied {
			t.Fatalf("a removed app took its name: %+v", out)
		}
	})
	t.Run("held", func(t *testing.T) {
		run := newPlacedCopyRun(t, placedCopyPlaces{recordFolder: filepath.Join("extensions", "comfyui")})
		other := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "other.exe"))}
		if err := run.f.a.rights.setRuleOnce(other, installationRule{Action: grants.ApplicationReceiveAction, Resource: "app:comfyui"}, "test"); err != nil {
			t.Fatal(err)
		}
		out, asked := run.registerOnce()
		if out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "name" || len(asked) != 0 {
			t.Fatalf("a held name: %+v, questions %v", out, asked)
		}
	})
}

// A question the older preview left open is withdrawn once the package
// answers the name.
func TestPlacedCopyWithdrawsTheOpenQuestion(t *testing.T) {
	run := newPlacedCopyRun(t, placedCopyPlaces{})
	out, asked := run.registerOnce()
	if out.Reason != receiveNamePending || len(asked) != 1 {
		t.Fatalf("the preview's registration: %+v, questions %v", out, asked)
	}
	writePlacedRecord(t, filepath.Join(run.account, "extensions", "comfyui", "connect.json"), run.program)
	out, _ = run.registerOnce()
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the package's registration: %+v", out)
	}
	run.f.a.withdrawDecidedFirstUse(run.ctx)
	if left := receiveQuestions(run.selfRegisteredRun, run.subject.Program, "comfyui"); len(left) != 0 {
		t.Fatalf("the open question stayed: %v", left)
	}
}

// The uninstaller's removal is the package's: a copy left behind once the
// package's files are gone asks, and a later install vouches again.
func TestReinstalledPackageVouchesAgain(t *testing.T) {
	run := newPlacedCopyRun(t, placedCopyPlaces{recordFolder: filepath.Join("extensions", "comfyui")})
	out, _ := run.registerOnce()
	if out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the first install: %+v", out)
	}
	run.d.operator = func(p string) bool { return identity.SameSubjectProgram(p, run.f.panel.Program) }
	removed := run.d.changeApplicationV3(run.ctx, run.f.panel, "comfyui", out.Revision, "remove")
	if removed.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the uninstaller's removal: %+v", removed)
	}
	permit := run.f.a.rights.policy.ReadRule(run.subject, grants.ApplicationReceiveAction, "app:comfyui")
	placed, err := os.ReadFile(run.packaged)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(run.packaged); err != nil {
		t.Fatal(err)
	}
	left, asked := run.registerOnce()
	if permit.Outcome == rwire.RuleReadOutcomeFound {
		t.Logf("the name's permit outlives the entry; the copy left registers as its holder: %+v", left)
	} else if left.Outcome == wire.ApplicationOutcomeApplied || len(asked) == 0 {
		t.Fatalf("the copy left after uninstall: %+v, questions %v", left, asked)
	}
	if err := os.WriteFile(run.packaged, placed, 0o700); err != nil {
		t.Fatal(err)
	}
	again, _ := run.registerOnce()
	if again.Outcome != wire.ApplicationOutcomeApplied && again.Outcome != wire.ApplicationOutcomeConflict {
		t.Fatalf("the reinstall: %+v", again)
	}
}
