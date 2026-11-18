//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// testdata/package-takeover/llamacpp-enabled-0.9.1-38.json is the registry
// record preview .38 kept for its llama.cpp engine package on a test machine
// before that package's update: the enabled model host with its epoch and
// accepted time. Paths read {tools_json} and {runtime_json}; the earlier
// takeover's fields are left out. The test puts the image record a runtime
// writes for the test's program in place of the zeroed one.

// previewHost is a PC with one engine package that declares the model host.
type previewHost struct {
	run     *selfRegisteredRun
	p       *runtimeProviders
	tools   string
	program string
	self    string
	facet   registration.ProviderFacet
	key     string
	code    identity.Code
	proof   identity.Proof
	// writable stands the package folder in a place the account can write.
	writable bool
}

// anotherMaker signs another maker's programs.
var anotherMaker = identity.Code{Trusted: true, Status: "valid", Subject: "CN=Another Maker", Issuer: "CN=Another CA", CommonName: "Another Maker"}

func newPreviewHost(t *testing.T, record string) *previewHost {
	t.Helper()
	// The tools folder lies beside the running image, as an installed
	// runtime's engine packages do.
	tools, err := os.MkdirTemp(filepath.Dir(testProgram(t)), "oa-allow-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tools) })
	return newPreviewHostIn(t, tools, record)
}

// previewImage is the image record a runtime writes for the package program
// in tools, as .38 wrote it for its own program.
func previewImage(t *testing.T, tools string) applicationV3Source {
	t.Helper()
	scratch := newPreviewHostIn(t, tools, "")
	scratch.discover(t)
	d := scratch.run.d
	if !d.lock(t.Context()) {
		t.Fatal("registry lock")
	}
	source := d.v3.programSources[scratch.key]
	d.releaseDirectoryLock()
	if source.FileKey == "" {
		t.Fatal("the package program has no image record")
	}
	return source
}

func newPreviewHostIn(t *testing.T, tools, record string) *previewHost {
	t.Helper()
	self := testProgram(t)
	run := newSelfRegisteredRun(t)
	run.native = true
	root := filepath.Join(tools, enginePackagesDir, "llamacpp")
	h := &previewHost{run: run, tools: tools, self: self, program: filepath.Join(root, "llamacpp-provider.exe")}
	h.key = identity.NormalizeSubjectProgram(h.program)
	h.facet = registration.ProviderFacet{Name: modelHostName, Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: modelHostName,
		Services:   []string{"abstraction.inference/chat@1", "abstraction.inference/preload@1", "abstraction.inference/embed@1"},
		Guarantees: []string{"abstraction.inference/local-only@1"}, Activation: registration.ActivationOnDemand, Resources: []string{"card:0"},
		Engines: []registration.EngineFact{{ID: "llamacpp", Name: "llama.cpp"}}, Models: []registration.ScopedModel{{Modality: "chat", Model: "smollm2-135m"}}}
	if record != "" {
		raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", record))
		if err != nil {
			t.Fatal(err)
		}
		escape := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
		text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "{tools_json}", escape(tools)), "{runtime_json}", escape(self))
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(text)); err != nil {
			t.Fatal(err)
		}
		var payload registrationProgramPayload
		if err := json.Unmarshal(compact.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		image := previewImage(t, tools)
		payload.Image.FileKey, payload.Image.ImageSHA256 = image.FileKey, image.ImageSHA256
		encoded, err := registrationJSON(payload)
		if err != nil {
			t.Fatal(err)
		}
		compact.Reset()
		compact.Write(encoded)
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
		row, ok := programRegistrationNow(run.d, h.key)
		if !ok || row.State != registration.StateEnabled || len(row.Spec.Providers) != 1 || row.Spec.Providers[0].Name != modelHostName {
			t.Fatalf("the .38 record does not read as the enabled model host: %+v %v", row, ok)
		}
	}
	if record == "" {
		run.start(t)
	}
	declarations := filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.MkdirAll(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	h.writePackage(t, root, h.program, h.facet, nil)
	h.p = &runtimeProviders{dir: t.TempDir(), installation: declarations, disabledPath: filepath.Join(run.state, oasetup.DisabledDeclarationsFile), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	h.p.registrationDirectory = func() *applicationDirectory { return run.d }
	h.p.takeoverRules = run.f.a.rights.movePackageRules
	h.p.takeoverBlocks = run.f.a.rights.movePackageBlocks
	h.p.operatorCaller = func(program string) bool {
		return identity.SameSubjectProgram(program, self) || run.f.a.rights.isOperator(program)
	}
	savedMachine, savedUser, savedImage, savedCheck := standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck
	savedVerify, savedSigner, savedOwned := verifyRegistryHeldImage, standingSameSigner, oasetup.HeldImageMachineOwned
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck = savedMachine, savedUser, savedImage, savedCheck
		verifyRegistryHeldImage, standingSameSigner, oasetup.HeldImageMachineOwned = savedVerify, savedSigner, savedOwned
	})
	// The package folder stands for the administrator-owned place in
	// Program Files.
	oasetup.HeldImageMachineOwned = func(held *os.File, path string) error {
		if identity.SamePathName(path, h.program) && !h.writable {
			return nil
		}
		return savedOwned(held, path)
	}
	// The runtime carries the release's signature. The package program
	// is signed by h.code with h.proof; .38's record holds an unsigned
	// package program.
	h.code, h.proof = continuityPublisher, identity.ProofBound
	if record != "" {
		h.code, h.proof = identity.Code{Status: "no signature"}, identity.ProofUnsigned
	}
	verifyRegistryHeldImage = func(file *os.File, _ *identity.Options) (identity.Code, identity.Proof, error) {
		if identity.SamePathName(file.Name(), h.program) {
			return h.code, h.proof, nil
		}
		if strings.Contains(file.Name(), "othermaker") {
			return anotherMaker, identity.ProofBound, nil
		}
		return continuityPublisher, identity.ProofBound, nil
	}
	standingSameSigner = func(program string) bool {
		return identity.SamePathName(program, h.program) && h.proof == identity.ProofBound && h.code == continuityPublisher
	}
	// The test's tools folder stands for the per-machine installation.
	standingInstallFolders = func() []string { return []string{tools} }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, h.program) }
	integrationMachineCheck = func(image string) error {
		if identity.SamePathName(image, h.program) && !h.writable {
			return nil
		}
		return errors.New("not the package")
	}
	withoutComponentRows(t, "modelhostd", "pytorchd")
	return h
}

// writePackage writes a package program and its declaration. tail, when
// given, is appended to the program so that its bytes differ.
func (h *previewHost) writePackage(t *testing.T, root, program string, facet registration.ProviderFacet, tail []byte) {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	copyProgram(t, h.self, program)
	if len(tail) != 0 {
		f, err := os.OpenFile(program, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write(tail)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	spec := registration.RegistrationSpec{Program: filepath.Base(program), Providers: []registration.ProviderFacet{facet}}
	encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

// discover runs a start's registration adoption, then its installation
// discovery.
func (h *previewHost) discover(t *testing.T) {
	t.Helper()
	if err := h.p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !h.p.discoverInstallation(t.Context()) {
		t.Fatal("the installation discovery did not run")
	}
}

func (h *previewHost) row(t *testing.T) registration.Registration {
	t.Helper()
	row, ok := programRegistrationNow(h.run.d, h.key)
	if !ok {
		t.Fatal("no registration at the package's program")
	}
	return row
}

func (h *previewHost) subject(name string) rwire.Subject {
	return rwire.Subject{Account: h.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(h.tools, "apps", name))}
}

// startRuntime reads the rights file from disk, as a runtime start does, and
// runs the first complete host reconcile.
func (h *previewHost) startRuntime(t *testing.T) {
	t.Helper()
	r := h.run.f.a.rights
	seed := []string{inference.ActionComplete, ActionLend}
	seed = append(append(seed, rwire.ResourceActions...), askswire.ResourceActions...)
	policy, err := rights.LoadDecisionPolicy(r.path, seed)
	closePolicyAtCleanup(t, policy)
	if err != nil {
		t.Fatal(err)
	}
	policy.Clock = r.policy.Clock
	policy.BeforeRemoval = r.recordAutomaticPermissionRemoval
	r.policy = policy
	bindFixtureHostRights(t, h.p, r)
}

// endRuntime leaves no host reconcile running.
func (h *previewHost) endRuntime() {
	h.p.hostBindings = nil
	h.run.f.a.rights.policy.CurrentHostBinding = nil
	h.run.f.a.rights.policy.HostDamaged = nil
}

// writePreviewRights writes .38's rows to the rights file through the
// runtime's rights: a first-use Allow bound to the model host's binding, a
// Block and a first-use Never allow.
func (h *previewHost) writePreviewRights(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	r := h.run.f.a.rights
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	const action = inference.ActionComplete
	resource := inference.ResourceHost(modelHostName)
	allow := rwire.PolicyRule{Subject: h.subject("chat-check.exe"), Action: action, Resource: resource, Permit: true}
	const question = "3e94826a78528b9d7d1bcf7e6c393730"
	reply, err := r.policy.ApplyFirstUseAllow(ctx, r.policy.ReadRule(allow.Subject, action, resource).Revision, []rwire.PolicyRule{allow},
		rights.RuleEdit{By: r.self(), Permit: &allow.Permit, Exact: true}, question, []string{question}, ctx.Err)
	if err != nil || reply.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the first-use Allow: %+v, %v", reply, err)
	}
	for _, name := range []string{"blocked.exe", "never.exe"} {
		if err := r.policy.Set(h.subject(name), action, resource, false); err != nil {
			t.Fatal(err)
		}
	}
}

func (h *previewHost) decide(name string) rwire.DecisionOutcome {
	r := h.run.f.a.rights
	return r.policy.Decide(h.subject(name), inference.ActionComplete, inference.ResourceHost(modelHostName)).Outcome
}

// expectBlocksStay checks that the Block and the Never allow refuse.
func (h *previewHost) expectBlocksStay(t *testing.T) {
	t.Helper()
	for _, name := range []string{"blocked.exe", "never.exe"} {
		if got := h.decide(name); got != rwire.DecisionOutcomeDenied {
			t.Fatalf("%s after the update: %v", name, got)
		}
	}
}

// installedPreview is .38's PC before the package update: the record is
// read, .38's runtime bound the host, and the rights file holds the Allow on
// that binding. It answers the binding.
func installedPreview(t *testing.T, record string) (*previewHost, string) {
	h := newPreviewHost(t, record)
	h.discover(t)
	bindFixtureHostRights(t, h.p, h.run.f.a.rights)
	binding, known := h.p.hostBindings.currentHostBinding(modelHostName)
	if !known || binding == "" {
		h.explain(t)
		t.Fatal("the package's model host has no binding")
	}
	h.writePreviewRights(t)
	h.startRuntime(t)
	if got := h.decide("chat-check.exe"); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("the Allow before the update: %v", got)
	}
	h.expectBlocksStay(t)
	return h, binding
}

// A package update from preview .38, with the earlier runtime ended before
// the files change: the person's Allow holds and nothing is asked, and the
// Block and the Never allow stay. An unchanged registration keeps its epoch
// and accepted time, and so does the same declaration with another build the
// same signer signed. A changed declaration takes a new epoch; the record on
// disk carries the replaced binding to the next runtime because the package of
// the same maker stands in its installation folder.
func TestPreviewPackageUpdateKeepsTheAllow(t *testing.T) {
	for _, c := range []struct {
		name     string
		record   string
		bytes    bool
		changed  bool
		sameKeep bool
	}{
		{"38 unchanged", "llamacpp-enabled-0.9.1-38.json", false, false, true},
		// .38's package program is unsigned: its bytes are its identity,
		// so another build takes a new epoch and the record carries the Allow.
		{"38 other program bytes", "llamacpp-enabled-0.9.1-38.json", true, false, false},
		{"38 changed declaration", "llamacpp-enabled-0.9.1-38.json", true, true, false},
		{"one package on a new PC", "", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, before := installedPreview(t, c.record)
			prior := h.row(t)
			h.endRuntime()
			facet := h.facet
			if c.changed {
				facet.Arguments = append(facet.Arguments, "--update", "a")
			}
			var tail []byte
			if c.bytes {
				tail = []byte("new build")
			}
			h.writePackage(t, filepath.Dir(h.program), h.program, facet, tail)
			h.discover(t)
			after := h.row(t)
			h.explain(t)
			if same := after.Epoch == prior.Epoch && after.Accepted == prior.Accepted; same != c.sameKeep {
				t.Fatalf("epoch and accepted kept = %t, want %t (%s %v -> %s %v)", same, c.sameKeep, prior.Epoch, prior.Accepted, after.Epoch, after.Accepted)
			}
			h.startRuntime(t)
			now, known := h.p.hostBindings.currentHostBinding(modelHostName)
			if !known || now == "" || (now == before) != c.sameKeep {
				t.Fatalf("binding %q after %q, known %t", now, before, known)
			}
			if got := h.decide("chat-check.exe"); got != rwire.DecisionOutcomePermitted {
				t.Fatalf("the Allow after the update: %v", got)
			}
			h.expectBlocksStay(t)
		})
	}
}

// Preview .38's unsigned package program in the administrator-owned
// package place is updated to the published release's program at the same
// path, signed by the runtime's own publisher: the person's Allow, Block and
// Never allow carry over. Another maker's signature, a place the account
// can write, and a signed program that becomes unsigned get no Allow.
func TestUnsignedPreviewToSignedReleaseKeepsTheAllow(t *testing.T) {
	for _, c := range []struct {
		name     string
		record   string
		code     identity.Code
		proof    identity.Proof
		writable bool
		allowed  bool
	}{
		{"release signed by the runtime's publisher", "llamacpp-enabled-0.9.1-38.json", continuityPublisher, identity.ProofBound, false, true},
		{"another maker's signature", "llamacpp-enabled-0.9.1-38.json", anotherMaker, identity.ProofBound, false, false},
		{"a place the account can write", "llamacpp-enabled-0.9.1-38.json", continuityPublisher, identity.ProofBound, true, false},
		{"signed before, unsigned after", "", identity.Code{Status: "no signature"}, identity.ProofUnsigned, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _ := installedPreview(t, c.record)
			h.endRuntime()
			h.code, h.proof, h.writable = c.code, c.proof, c.writable
			h.writePackage(t, filepath.Dir(h.program), h.program, h.facet, []byte("release build"))
			h.discover(t)
			h.startRuntime(t)
			if got := h.decide("chat-check.exe"); (got == rwire.DecisionOutcomePermitted) != c.allowed {
				t.Fatalf("the Allow after the update: %v, want kept %t", got, c.allowed)
			}
			h.expectBlocksStay(t)
		})
	}
}

// Another maker's provider declares the model host's name after the first
// package's folder is gone. The first package's row stays until its
// declaration is withdrawn, and the router skips its missing program. The
// other maker's program gets no binding, never serves, and has no Allow. The
// Block and the Never allow stay.
func TestAnotherMakersHostGetsNoCarriedAllow(t *testing.T) {
	h, _ := installedPreview(t, "llamacpp-enabled-0.9.1-38.json")
	h.endRuntime()
	if err := os.RemoveAll(filepath.Dir(h.program)); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(h.tools, enginePackagesDir, "othermaker")
	other := filepath.Join(root, "other-provider.exe")
	h.writePackage(t, root, other, h.facet, []byte("another maker"))
	h.discover(t)
	h.startRuntime(t)
	if program, serving := servingHostProgram(h.p, modelHostName); serving && identity.SamePathName(program, other) {
		t.Fatal("the other maker's program serves the model host")
	}
	for _, host := range h.p.hostBindings.current.Load().view {
		if identity.SamePathName(host.program, other) && host.binding != "" {
			t.Fatalf("the other maker's program holds the binding %q", host.binding)
		}
	}
	h.expectBlocksStay(t)
}

// The same package comes back in the same administrator-owned place after
// its folder was deleted: it keeps the Allow without a question. The Block
// and the Never allow stay.
func TestDeletedPackageBackKeepsTheAllow(t *testing.T) {
	t.Run("folder deleted and the package back", func(t *testing.T) {
		h, _ := installedPreview(t, "llamacpp-enabled-0.9.1-38.json")
		h.endRuntime()
		root := filepath.Dir(h.program)
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		h.discover(t)
		h.startRuntime(t)
		h.endRuntime()
		h.writePackage(t, root, h.program, h.facet, nil)
		h.discover(t)
		h.startRuntime(t)
		if got := h.decide("chat-check.exe"); got != rwire.DecisionOutcomePermitted {
			t.Fatalf("the package back in its place: %v, want the Allow kept", got)
		}
		h.expectBlocksStay(t)
	})
}

// servingHostProgram answers the program the published view serves name from.
func servingHostProgram(p *runtimeProviders, name string) (string, bool) {
	host := p.hostBindings.current.Load().view[name]
	return host.program, host.serving
}

// Maker M's program holds the Allow; another maker's program then stands at
// the same path with the same declaration and declarer. The next complete
// reconcile gives it nothing and the person is asked, whether the runtime
// saw the replacement or a later runtime finds it on disk. The Block and the
// Never allow stay.
func TestAnotherMakersProgramAtTheSamePathGetsNoAllow(t *testing.T) {
	for _, seen := range []bool{false, true} {
		t.Run(map[bool]string{false: "found on disk", true: "seen and refused"}[seen], func(t *testing.T) {
			h, before := installedPreview(t, "llamacpp-enabled-0.9.1-38.json")
			if !seen {
				h.endRuntime()
			}
			h.code, h.proof = anotherMaker, identity.ProofBound
			h.writePackage(t, filepath.Dir(h.program), h.program, h.facet, []byte("another maker"))
			h.discover(t)
			if seen {
				if err := h.p.reconcileHostBindings(t.Context(), false); err != nil {
					t.Fatal(err)
				}
				h.endRuntime()
			}
			h.startRuntime(t)
			if now, _ := h.p.hostBindings.currentHostBinding(modelHostName); now == before {
				t.Fatalf("another maker's program kept the binding %q", now)
			}
			if got := h.decide("chat-check.exe"); got == rwire.DecisionOutcomePermitted {
				t.Fatalf("another maker's program: %v, want the person asked", got)
			}
			h.expectBlocksStay(t)
		})
	}
}

func (h *previewHost) explain(t *testing.T) {
	row := h.row(t)
	t.Logf("DEBUG row state=%s verification=%s reason=%q %s epoch=%s args=%v", row.State, row.Verification, row.Reason, row.VerificationReason, row.Epoch, row.Spec.Providers[0].Arguments)
	files, _, _, err := h.p.readWithDisabledObservedContext(t.Context(), true, &providerReadEvidence{}, true)
	for _, f := range files {
		t.Logf("DEBUG file %s disabled=%t why=%s host=%t err=%v", f.Declaration.Name, f.Disabled, f.disabledWhy, hostRightsDeclaration(f), err)
	}
}

// A person on a signed release installs an unsigned preview and then the
// next signed release. The preview's unsigned package program gets no Allow;
// the record keeps the signed image, and the signed release of the same
// publisher takes the Allow back without a question. The Block and the
// Never allow stay through both updates.
func TestSignedReleaseToUnsignedPreviewAndBackKeepsTheAllow(t *testing.T) {
	h, _ := installedPreview(t, "")
	h.endRuntime()
	h.code, h.proof = identity.Code{Status: "no signature"}, identity.ProofUnsigned
	h.writePackage(t, filepath.Dir(h.program), h.program, h.facet, []byte("preview build"))
	h.discover(t)
	h.startRuntime(t)
	if got := h.decide("chat-check.exe"); got == rwire.DecisionOutcomePermitted {
		t.Fatal("the unsigned preview's program holds the signed release's Allow")
	}
	h.expectBlocksStay(t)
	h.endRuntime()
	h.code, h.proof = continuityPublisher, identity.ProofBound
	h.writePackage(t, filepath.Dir(h.program), h.program, h.facet, []byte("next release build"))
	h.discover(t)
	h.startRuntime(t)
	if got := h.decide("chat-check.exe"); got != rwire.DecisionOutcomePermitted {
		t.Fatalf("the Allow after the signed release: %v", got)
	}
	h.expectBlocksStay(t)
}
