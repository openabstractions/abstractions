//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pytorchPackageSource is the Diffusers Image package as its pack step
// takes it: declaration.json, oa-engine.json and models.json.
func pytorchPackageSource(t *testing.T) string {
	t.Helper()
	return privateInput(t, "..", "adopters", "pytorch", "provider", "package")
}

// The record testdata/package-takeover/pytorch-0.9.0.json is the
// registration 0.9.0's own registry code wrote for tools\pytorchd.exe
// (pytorch-0.9.0-record.go.txt, run in a checkout of cca2f3d2ef): Setup's
// picture provider pytorch-image as the Panel declared it, with two sets,
// and the models host's pytorch with a video set and the person's own
// Python. Its tools folder is {tools_json}, its file key is zero, and its
// account folders name C:\Users\person. The update removed
// tools\pytorchd.exe and placed the Diffusers
// Image package root. This runtime's start moves both facets to the
// package's program: enabled as before, with no question, every word and
// set the record holds after the package's own line, and the program's
// rules with it. A second pass and the upkeep change nothing.
func TestDiffusersPackageTakesOverNinetyZeroPyTorch(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	f.takesOver(t, registration.StateEnabled)
}

// pyTorchTakeoverCase is how 0.9.0 left the person's pytorchd.
type pyTorchTakeoverCase struct {
	// accountTools places 0.9.0's tools folder apart from the core's,
	// as a Diffusers Image installed for one account beside a core
	// installed for everyone.
	accountTools bool
	// state is the record's state when it is not enabled.
	state string
}

type pyTorchTakeover struct {
	run          *selfRegisteredRun
	p            *runtimeProviders
	self         string
	old, program string
	before       registration.Registration
	root         string
}

func newPyTorchTakeover(t *testing.T, c pyTorchTakeoverCase) *pyTorchTakeover {
	self := testProgram(t)
	tools := t.TempDir()
	recorded := tools
	if c.accountTools {
		recorded = t.TempDir()
	}
	run := newSelfRegisteredRun(t)
	run.native = true
	raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", "pytorch-0.9.0.json"))
	if err != nil {
		t.Fatal(err)
	}
	escape := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "{tools_json}", escape(recorded)), "{runtime_json}", escape(self))
	if c.state != "" {
		text = strings.Replace(text, `"state": "enabled"`, `"state": "`+c.state+`"`, 1)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(text)); err != nil {
		t.Fatal(err)
	}
	var shape struct {
		Registration registration.Registration `json:"registration"`
	}
	if err := json.Unmarshal(compact.Bytes(), &shape); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(run.state, "applications-v3", "registrations")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("ab", 24)
	if err := os.WriteFile(filepath.Join(dir, token+".json"), compact.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(registrationProgramIndex{Version: 1, Entries: map[string]applicationV3Registration{}, Removals: []registrationProgramFile{},
		Revision: strings.Repeat("cd", 24), Programs: []registrationProgramFile{{Revision: token, Hash: applicationV3Hash(compact.Bytes()), Bytes: int64(compact.Len())}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), index, 0o600); err != nil {
		t.Fatal(err)
	}
	run.start(t)
	old := shape.Registration.Key
	before, ok := programRegistrationNow(run.d, old)
	if !ok || len(before.Spec.Providers) != 2 {
		t.Fatalf("0.9.0's record does not read as a pytorchd with two providers: %+v %v", before, ok)
	}

	declarations := filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.Mkdir(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tools, enginePackagesDir, "pytorch")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{packageDeclarationFile, enginePackageManifest, "models.json"} {
		b, err := os.ReadFile(filepath.Join(pytorchPackageSource(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program := filepath.Join(root, "pytorchd.exe")
	copyProgram(t, self, program)

	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, disabledPath: filepath.Join(run.state, oasetup.DisabledDeclarationsFile), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	p.registrationDirectory = func() *applicationDirectory { return run.d }
	p.takeoverRules = run.f.a.rights.movePackageRules
	p.takeoverBlocks = run.f.a.rights.movePackageBlocks
	p.operatorCaller = func(candidate string) bool {
		return identity.SameSubjectProgram(candidate, self) || run.f.a.rights.isOperator(candidate)
	}
	savedMachine, savedUser, savedImage, savedCheck := standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck = savedMachine, savedUser, savedImage, savedCheck
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, program) }
	// The administrator-only check stands for a machine installation that
	// holds the unsigned test image.
	integrationMachineCheck = func(image string) error {
		if identity.SamePathName(image, program) {
			return nil
		}
		return errors.New("not the package")
	}

	return &pyTorchTakeover{run: run, p: p, self: self, old: old, program: program, before: before, root: root}
}

// takesOver runs the takeover and checks that both names moved with the
// person's words, sets, rule and state, with no question.
func (f *pyTorchTakeover) takesOver(t *testing.T, state registration.State) registration.Registration {
	run, p, old, program, before := f.run, f.p, f.old, f.program, f.before
	// A rule the person set for the old program follows it.
	policy := run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	subject := func(program string) rwire.Subject {
		return rwire.Subject{Account: run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	if err := policy.Set(subject(old), use, "*", true); err != nil {
		t.Fatal(err)
	}

	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the Diffusers Image package did not take 0.9.0's pytorchd over")
	}
	next := identity.NormalizeSubjectProgram(program)
	row, ok := programRegistrationNow(run.d, next)
	if !ok || len(row.Spec.Providers) != 2 {
		t.Fatalf("no registration of both names at the package's program: %+v", row)
	}
	if _, ok := programRegistrationNow(run.d, old); ok {
		t.Fatal("the removed tools\\pytorchd.exe keeps its registration")
	}
	if row.State != state {
		t.Fatalf("the registration is %s after the takeover", row.State)
	}
	for _, was := range before.Spec.Providers {
		i := slices.IndexFunc(row.Spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == was.Name })
		if i < 0 {
			t.Fatalf("%s was lost", was.Name)
		}
		got := row.Spec.Providers[i]
		want := append([]string{"serve", "--endpoint", "{endpoint}"}, withoutServeWords(was.Arguments[3:], takeoverDrops)...)
		if !slices.Equal(got.Arguments, want) {
			t.Fatalf("%s: words after the takeover\n%q\nwant\n%q", was.Name, got.Arguments, want)
		}
		if got.Endpoint != was.Endpoint {
			t.Fatalf("%s: endpoint %s, was %s", was.Name, got.Endpoint, was.Endpoint)
		}
		if !slices.Equal(got.Models, was.Models) {
			t.Fatalf("%s: models %+v, were %+v", was.Name, got.Models, was.Models)
		}
	}
	if title := groupedEngineReviewTitle(row.Spec); title != "OpenAbstractions for Diffusers Image" {
		t.Fatalf("the moved registration reads as %q", title)
	}
	if r := policy.ReadRule(subject(program), use, "*"); r.Record == nil || !r.Record.Rule.Permit {
		t.Fatalf("the person's rule did not follow to the package's program: %+v", r)
	}
	if q := run.f.a.book.List(true); len(q) != 0 {
		t.Fatalf("the takeover asked the person: %+v", q)
	}
	if p.takePackageNamesOver(t.Context()) {
		t.Fatal("a second pass changed the registry")
	}
	if err := p.discoverProviderRegistrations(t.Context(), run.d, false); err != nil {
		t.Fatal(err)
	}
	if after, _ := programRegistrationNow(run.d, next); after.Revision != row.Revision {
		t.Fatalf("the upkeep rewrote the registration: %+v", after.Spec.Providers)
	}
	return row
}

// A Diffusers Image that 0.9.0 installed for one account, beside a core
// installed for everyone. 0.9.0's engine package took the core's scope and
// refused an account install under a core for everyone, so only a person
// who first had a core for their own account and later one for everyone
// holds both. The package installs into the core's tools folder, and the
// account's pytorchd keeps its registration, because it lies outside the
// core's tools. Nothing moves, nothing registers beside it, nothing is
// asked, and the log names the account's program for each name.
func TestDiffusersPackageLeavesAnAccountsNinetyZeroPyTorchBesideAMachineCore(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{accountTools: true})
	var reports []string
	f.p.report = func(err error) { t.Log(err); reports = append(reports, err.Error()) }
	if f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the core's package took over the account's pytorchd")
	}
	row, ok := programRegistrationNow(f.run.d, f.old)
	if !ok || row.Revision != f.before.Revision || row.State != registration.StateEnabled {
		t.Fatalf("the account's pytorchd lost its registration: %+v %v", row, ok)
	}
	if _, ok := programRegistrationNow(f.run.d, identity.NormalizeSubjectProgram(f.program)); ok {
		t.Fatal("the package's program holds a registration of the account's names")
	}
	if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := programRegistrationNow(f.run.d, identity.NormalizeSubjectProgram(f.program)); ok {
		t.Fatal("the upkeep registered the package's program beside the account's pytorchd")
	}
	if after, _ := programRegistrationNow(f.run.d, f.old); after.Revision != f.before.Revision {
		t.Fatalf("the upkeep changed the account's registration: %+v", after)
	}
	if q := f.run.f.a.book.List(true); len(q) != 0 {
		t.Fatalf("the core's package asked the person: %+v", q)
	}
	for _, name := range []string{"pytorch-image", "pytorch"} {
		want := "engine package pytorch: " + name + " stays registered to " + f.old + ", which lies outside the installation's tools"
		if !slices.Contains(reports, want) {
			t.Fatalf("no log line names the account's program for %s: %q", name, reports)
		}
	}
}

// The person turned PyTorch off in 0.9.0 and blocked an app from both
// names. After the takeover the registration stays off, the off list
// still holds both names, and the app is still refused by both.
func TestDiffusersPackageKeepsNinetyZeroPyTorchOffAndAnAppBlocked(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{state: "disabled"})
	names := []string{"pytorch-image", "pytorch"}
	off, err := json.Marshal(names)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.p.disabledPath, off, 0o600); err != nil {
		t.Fatal(err)
	}
	policy := f.run.f.a.rights.policy
	app := rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "blocked-app.exe"))}
	for _, name := range names {
		if err := policy.Set(app, inference.ActionComplete, inference.ResourceHost(name), false); err != nil {
			t.Fatal(err)
		}
	}
	f.takesOver(t, registration.StateDisabled)
	held, _, err := f.p.disabledDeclarations()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if !held[name] {
			t.Fatalf("the off list lost %s: %v", name, held)
		}
		if r := policy.ReadRule(app, inference.ActionComplete, inference.ResourceHost(name)); r.Record == nil || r.Record.Rule.Permit {
			t.Fatalf("the app's block on %s did not stay: %+v", name, r)
		}
	}
}

// declareOnly rewrites the package root's declaration with name alone, as
// a package that declared one name first and the other in a later pass.
func (f *pyTorchTakeover) declareOnly(t *testing.T, name string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pytorchPackageSource(t), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	var kept []any
	for _, provider := range d["providers"].([]any) {
		if provider.(map[string]any)["name"] == name {
			kept = append(kept, provider)
		}
	}
	d["providers"] = kept
	out, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, packageDeclarationFile), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// declareBoth puts the package's own declaration back.
func (f *pyTorchTakeover) declareBoth(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pytorchPackageSource(t), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// When the two names move in separate passes, the person's choices on the
// package's program between them stand: a Turn off of the whole program
// keeps it off as the second name joins, and a permit the person deleted
// from the package's program is not carried from the old program again.
func TestDiffusersPackageSecondPassKeepsThePersonsChoices(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	policy := f.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	subject := func(program string) rwire.Subject {
		return rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	if err := policy.Set(subject(f.old), use, "*", true); err != nil {
		t.Fatal(err)
	}
	f.declareOnly(t, "pytorch-image")
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the first name did not move")
	}
	next := identity.NormalizeSubjectProgram(f.program)
	if r := policy.ReadRule(subject(f.program), use, "*"); r.Record == nil || !r.Record.Rule.Permit {
		t.Fatalf("the first pass did not carry the person's permit: %+v", r)
	}
	// The person deletes the permit from the package's program and turns
	// the whole program off.
	if err := policy.Revoke(subject(f.program), use, "*"); err != nil {
		t.Fatal(err)
	}
	if out := f.run.d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, ok := s.programRecord(next)
		if !ok {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		spec, err := s.programSpec(t.Context(), next, entries)
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		record.State = registration.StateDisabled
		image := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "pytorch-image"}
		condition := s.programFacetConditions[next][image]
		condition.Disabled = true
		s.programFacetConditions[next] = withFacetKey(s.programFacetConditions[next], image, condition)
		s.keepProgramShape(next, record, spec)
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	}); out.Outcome != registration.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	if off, _ := programRegistrationNow(f.run.d, next); off.State != registration.StateDisabled {
		t.Fatalf("the Turn off did not apply: %s", off.State)
	}
	f.declareBoth(t)
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the second name did not move")
	}
	row, ok := programRegistrationNow(f.run.d, next)
	if !ok || len(row.Spec.Providers) != 2 {
		t.Fatalf("the second name did not join: %+v", row)
	}
	if row.State != registration.StateDisabled {
		t.Fatalf("the person's Turn off became %s when the second name joined", row.State)
	}
	if r := policy.ReadRule(subject(f.program), use, "*"); r.Record != nil {
		t.Fatalf("the permit the person deleted came back: %+v", r)
	}
}
