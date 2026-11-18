//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The records under testdata/package-takeover are what the model host
// writer of 0.9.0 (cca2f3d2ef) and of 0.9.1 preview .23 (6d574c63aa) stored
// for a model host that waits for the person's Keep: `models host` with two
// models, one with content, an engine, an engine argument, a state folder
// and embeddings. Paths read {tools_json} and {runtime_json}; the image's
// file key is zeroed and the question is left out, and the question is asked again
// by this runtime.

// carriedTakeover is a waiting model host an earlier version registered
// for {tools}\modelhostd.exe, now removed, and an engine package beside it
// that declares modelhost with its own line and no models.
type carriedTakeover struct {
	run      *selfRegisteredRun
	p        *runtimeProviders
	tools    string
	old      string // the removed program, as registered
	program  string // the package's program
	question string
	before   registration.ProviderFacet
}

func newCarriedTakeover(t *testing.T, record string, signedPackage bool, adjust ...func(string) string) *carriedTakeover {
	t.Helper()
	self := testProgram(t)
	tools := t.TempDir()
	run := newSelfRegisteredRun(t)
	run.native = true
	raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", record))
	if err != nil {
		t.Fatal(err)
	}
	escape := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "{tools_json}", escape(tools)), "{runtime_json}", escape(self))
	for _, a := range adjust {
		text = a(text)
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
	c := &carriedTakeover{run: run, tools: tools, old: shape.Registration.Key}
	row, ok := programRegistrationNow(run.d, c.old)
	if !ok || row.State != registration.StatePendingApproval || len(row.Spec.Providers) == 0 || !slices.Contains([]string{modelHostName, "modelhost-media"}, row.Spec.Providers[0].Name) {
		t.Fatalf("the earlier version's record does not read as a waiting model host: %+v %v", row, ok)
	}
	c.before = row.Spec.Providers[0]
	c.question = programKeepQuestion(t, run, c.old).ID

	declarations := filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.Mkdir(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tools, enginePackagesDir, "llamacpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	c.program = filepath.Join(root, "llamacpp-provider.exe")
	copyProgram(t, self, c.program)
	facet := registration.ProviderFacet{Name: modelHostName, Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: c.before.Endpoint,
		Services: c.before.Services, Guarantees: c.before.Guarantees, Activation: c.before.Activation, Resources: c.before.Resources,
		Engines: c.before.Engines, ConfigKeys: c.before.ConfigKeys}
	spec := registration.RegistrationSpec{Program: "llamacpp-provider.exe", Providers: []registration.ProviderFacet{facet}}
	encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	c.p = &runtimeProviders{dir: t.TempDir(), installation: declarations, disabledPath: filepath.Join(run.state, oasetup.DisabledDeclarationsFile), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	c.p.registrationDirectory = func() *applicationDirectory { return run.d }
	c.p.takeoverRules = run.f.a.rights.movePackageRules
	c.p.takeoverBlocks = run.f.a.rights.movePackageBlocks
	// The runtime's own program is its first operator, as operatorSiblings
	// records it; the records name it as their declarer.
	c.p.operatorCaller = func(program string) bool {
		return identity.SameSubjectProgram(program, self) || run.f.a.rights.isOperator(program)
	}
	savedMachine, savedUser, savedImage, savedCheck := standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck = savedMachine, savedUser, savedImage, savedCheck
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, c.program) }
	if signedPackage {
		// The administrator-only check stands for a machine installation
		// that holds the unsigned test image.
		integrationMachineCheck = func(image string) error {
			if identity.SamePathName(image, c.program) {
				return nil
			}
			return errors.New("not the package")
		}
	}
	withoutComponentRows(t, "modelhostd", "pytorchd")
	return c
}

func (c *carriedTakeover) subject(program string) rwire.Subject {
	return rwire.Subject{Account: c.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
}

// Every word the person chose on a 0.9.0 or .23 model host line stays after
// the takeover, less the hosted-model words a recipe holds, after the package's own line, and the models and recipes
// stay with their profiles. The waiting Keep ends as enabled and its
// question is gone from Asks. A second pass and the registration upkeep
// change nothing.
func TestPackageTakeoverKeepsThePersonsModelHost(t *testing.T) {
	for _, record := range []string{"modelhost-waiting-0.9.0.json", "modelhost-waiting-0.9.1-23.json"} {
		t.Run(record, func(t *testing.T) {
			c := newCarriedTakeover(t, record, true)
			if !c.p.takePackageNamesOver(t.Context()) {
				t.Fatal("the package did not take the model host over")
			}
			next := identity.NormalizeSubjectProgram(c.program)
			row, ok := programRegistrationNow(c.run.d, next)
			if !ok || len(row.Spec.Providers) != 1 {
				t.Fatalf("no registration at the package's program: %+v", row)
			}
			if _, ok := programRegistrationNow(c.run.d, c.old); ok {
				t.Fatal("the removed program keeps its registration")
			}
			got := row.Spec.Providers[0]
			// gemma's --model word leaves: its recipe holds it. qwen's
			// content pin is no plain SHA-256, so qwen's words stay together.
			// The old host's engine, device and state words stay behind: the
			// package's program serves its own engine.
			want := append([]string{"serve", "--endpoint", "{endpoint}"}, withoutWordPairs(withoutWordValue(c.before.Arguments[3:], "--model", "gemma=models/obj-gemma"),
				"--engine", "--resource", "--residency", "--state")...)
			if !slices.Equal(got.Arguments, want) {
				t.Fatalf("arguments after the takeover:\n%q\nwant\n%q", got.Arguments, want)
			}
			for _, word := range []string{"--model", "--model-content", "--engine-arg", "--key-wrap", "--embeddings"} {
				if !slices.Contains(got.Arguments, word) {
					t.Fatalf("%s was lost: %q", word, got.Arguments)
				}
			}
			if !slices.Equal(got.Models, c.before.Models) || len(got.Recipes) != len(c.before.Recipes) {
				t.Fatalf("models or recipes were lost: %+v %+v", got.Models, got.Recipes)
			}
			for i := range got.Recipes {
				if got.Recipes[i].Model != c.before.Recipes[i].Model || !slices.Equal(got.Recipes[i].Modalities, c.before.Recipes[i].Modalities) ||
					!slices.Equal(got.Recipes[i].Objects, c.before.Recipes[i].Objects) {
					t.Fatalf("recipe %d changed: %+v want %+v", i, got.Recipes[i], c.before.Recipes[i])
				}
			}
			if row.State != registration.StateEnabled {
				t.Fatalf("the waiting Keep did not end as enabled: %s", row.State)
			}
			if q, found, err := c.run.f.a.book.ApplicationRecord(c.question); err != nil || found && q.Pending() {
				t.Fatalf("the Keep question still waits in Asks: %+v %v %v", q, found, err)
			}
			if c.p.takePackageNamesOver(t.Context()) {
				t.Fatal("a second pass changed the registry")
			}
			if err := c.p.discoverProviderRegistrations(t.Context(), c.run.d, false); err != nil {
				t.Fatal(err)
			}
			if after, _ := programRegistrationNow(c.run.d, next); after.Revision != row.Revision || !slices.Equal(after.Spec.Providers[0].Arguments, want) {
				t.Fatalf("the upkeep rewrote the person's words: %q", after.Spec.Providers[0].Arguments)
			}
		})
	}
}

// A Block of the removed program on a target where the package's program
// holds an Allow stays a Block, and another program's rule whose target is
// the removed program's path follows to the package's path.
func TestPackageTakeoverMovesRulesStrictly(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
	policy := c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	other := c.subject(filepath.Join(c.tools, "other-app.exe"))
	oldTarget, newTarget := "program:"+c.old, "program:"+identity.NormalizeSubjectProgram(c.program)
	for _, r := range []struct {
		s        rwire.Subject
		resource string
		permit   bool
	}{{c.subject(c.old), "*", false}, {c.subject(c.program), "*", true}, {other, oldTarget, true}} {
		if err := policy.Set(r.s, use, r.resource, r.permit); err != nil {
			t.Fatal(err)
		}
	}
	if !c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	if r := policy.ReadRule(c.subject(c.program), use, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the removed program's Block did not stand: %+v", r)
	}
	if r := policy.ReadRule(c.subject(c.old), use, "*"); r.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("the removed program keeps a rule: %+v", r)
	}
	if r := policy.ReadRule(other, use, newTarget); r.Record == nil || !r.Record.Rule.Permit {
		t.Fatalf("the rule on the removed program's path did not follow: %+v", r)
	}
}

// A rights store that cannot be written moves nothing: the registration
// stays with the removed program, and the next pass takes it over.
func TestPackageTakeoverWaitsForItsRules(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true)
	c.p.takeoverRules = func(context.Context, string, string, bool) error {
		return errors.New("the rights store cannot be written")
	}
	if c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("a registration moved without its rules")
	}
	if _, ok := programRegistrationNow(c.run.d, c.old); !ok {
		t.Fatal("the removed program lost its registration")
	}
	c.p.takeoverRules = c.run.f.a.rights.movePackageRules
	if !c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the next pass did not take the model host over")
	}
}

// A package whose program another maker made takes nothing over: the old
// registration, its waiting Keep and its rules stay, and the package waits
// for the person's Keep whatever its standing.
func TestPackageFromAnotherMakerWaitsForKeep(t *testing.T) {
	signed := func(text string) string {
		text = strings.Replace(text, `"proof": 3`, fmt.Sprintf(`"proof": %d`, identity.ProofBound), 1)
		text = strings.Replace(text, `"Issuer": ""`, `"Issuer": "CN=Earlier Authority"`, 1)
		text = strings.Replace(text, `"Trusted": false`, `"Trusted": true`, 1)
		text = strings.Replace(text, `"Status": "no signature"`, `"Status": "valid"`, 1)
		return strings.Replace(text, `"Subject": ""`, `"Subject": "CN=Earlier Maker"`, 1)
	}
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true, signed)
	policy := c.run.f.a.rights.policy
	const use = "example.service/use"
	if err := policy.RegisterAction(use); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(c.subject(c.old), use, "*", false); err != nil {
		t.Fatal(err)
	}
	if c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("another maker's package took the registration over")
	}
	row, ok := programRegistrationNow(c.run.d, c.old)
	if !ok || row.State != registration.StatePendingApproval {
		t.Fatalf("the old registration did not stay waiting: %+v", row)
	}
	if q, found, err := c.run.f.a.book.ApplicationRecord(c.question); err != nil || !found || !q.Pending() {
		t.Fatalf("the waiting question ended: %+v %v %v", q, found, err)
	}
	if r := policy.ReadRule(c.subject(c.program), use, "*"); r.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("a rule carried to another maker's program: %+v", r)
	}
	pkg, ok := c.p.installedPackageOf(c.program)
	if !ok || !c.p.awaitsApproval(pkg) {
		t.Fatal("another maker's package does not wait for the person's Keep")
	}
}

// An unsigned package in a tools tree the person's own programs can write
// takes nothing over.
func TestUnsignedPackageInAccountToolsTakesNothingOver(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", false)
	if c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("an unsigned package in the account's tools took the registration over")
	}
	if _, ok := programRegistrationNow(c.run.d, c.old); !ok {
		t.Fatal("the removed program lost its registration")
	}
}

// A waiting record whose pending revision no operator program declared, and
// whose arguments differ from the last revision that served, keeps its
// question: the package takes nothing over until the person answers.
func TestWaitingChangeOfAnotherDeclarerKeepsItsQuestion(t *testing.T) {
	other := func(text string) string {
		return regexp.MustCompile(`"declared_by": "[^"]*"`).ReplaceAllLiteralString(text, `"declared_by": "C:\\elsewhere\\other-app.exe"`)
	}
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true, other)
	if c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package ended a Keep for a change no person's command made")
	}
	row, ok := programRegistrationNow(c.run.d, c.old)
	if !ok || row.State != registration.StatePendingApproval {
		t.Fatalf("the old registration did not stay waiting: %+v", row)
	}
	if q, found, err := c.run.f.a.book.ApplicationRecord(c.question); err != nil || !found || !q.Pending() {
		t.Fatalf("the waiting question ended: %+v %v %v", q, found, err)
	}
}

// A 0.9.0 model host record declared by the runtime of an earlier
// installation folder, which the installation has since left, ends its
// waiting Keep with the takeover: the move maps the declarer to the running
// installation's own runtime. A declarer the move does not map keeps its
// question (TestWaitingChangeOfAnotherDeclarerKeepsItsQuestion).
func TestWaitingKeepOfAMovedInstallationEnds(t *testing.T) {
	earlier := filepath.Join(t.TempDir(), "Programs", "OpenAbstractions", "tools")
	declarer := func(text string) string {
		escaped := strings.ReplaceAll(filepath.Join(earlier, "openabstractions.exe"), `\`, `\\`)
		return regexp.MustCompile(`"declared_by": "[^"]*"`).ReplaceAllLiteralString(text, `"declared_by": "`+escaped+`"`)
	}
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true, declarer)
	runtimeProgram := filepath.Join(c.tools, "openabstractions.exe")
	copyProgram(t, testProgram(t), runtimeProgram)
	savedSigner := standingSameSigner
	t.Cleanup(func() { standingSameSigner = savedSigner })
	standingInstallFolders = func() []string { return []string{earlier} }
	standingSameSigner = func(program string) bool { return identity.SamePathName(program, runtimeProgram) }
	c.p.operatorCaller = func(program string) bool { return identity.SamePathName(program, runtimeProgram) }
	if !c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	row, ok := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(c.program))
	if !ok || row.State != registration.StateEnabled {
		t.Fatalf("the moved record: %+v", row)
	}
	if q, found, err := c.run.f.a.book.ApplicationRecord(c.question); err != nil || found && q.Pending() {
		t.Fatalf("the waiting question stayed: %+v %v %v", q, found, err)
	}
}

// A device the person chose, --card 1 written as --resource card:1, leaves
// the taken-over line, and one log line names the words left out.
func TestTakeoverNamesTheWordsItLeavesOut(t *testing.T) {
	c := newCarriedTakeover(t, "modelhost-waiting-0.9.0.json", true, func(text string) string {
		return strings.Replace(text, `"card:0"`, `"card:1"`, 1)
	})
	var lines []string
	saved := takeoverWarning
	takeoverWarning = func(line string) { lines = append(lines, line) }
	t.Cleanup(func() { takeoverWarning = saved })
	if !c.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	row, _ := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(c.program))
	if len(row.Spec.Providers) != 1 || slices.Contains(row.Spec.Providers[0].Arguments, "card:1") {
		t.Fatalf("the line kept the device: %+v", row.Spec.Providers)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "--resource card:1") {
		t.Fatalf("log lines: %q", lines)
	}
}
