package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An app's kept program and a provider it registered read its server with no
// rule. A provider whose registrant is another app's program, or a program
// two apps keep, has no standing.
func TestObserveLocalHostOwnProviderReadsWithNoRule(t *testing.T) {
	dir := t.TempDir()
	program := func(name string) string { return identity.NormalizeSubjectProgram(filepath.Join(dir, name+".exe")) }
	kept := func(p string) applicationV3ManifestFile {
		return applicationV3ManifestFile{Source: applicationV3Source{Program: p, FileKey: "k-" + p, Proof: identity.ProofUnsigned},
			Image: strings.Repeat("a", 64), ImageSize: 1}
	}
	comfy, other, provider, foreign := program("comfy"), program("other"), program("provider"), program("foreign")
	v3 := &applicationV3Registrations{
		entries:          map[string]applicationV3Registration{"comfyui": {State: "enabled"}, "other": {State: "enabled"}},
		files:            map[string]applicationV3ManifestFile{"comfyui": kept(comfy), "other": kept(other)},
		programs:         map[string]registration.Registration{provider: {Key: provider}, foreign: {Key: foreign}},
		programDeclarers: map[string]string{provider: comfy, foreign: other},
	}
	if !v3.files["comfyui"].valid() {
		t.Fatal("the fixture registration is not valid")
	}
	for _, test := range []struct {
		program string
		own     bool
	}{{comfy, true}, {provider, true}, {foreign, false}, {other, false}} {
		if got := localHostStanding(v3, "comfyui", test.program); got != test.own {
			t.Fatalf("%s: standing %v, want %v", test.program, got, test.own)
		}
	}
	v3.files["other"] = kept(comfy)
	if localHostStanding(v3, "comfyui", provider) {
		t.Fatal("a provider whose registrant two apps keep kept its standing")
	}
}

// A declaration made under a package family's announce is withdrawn when
// that family loses announce, also while the program's path keeps it.
func TestLocalHostWithdrawsWhenTheDeclarersSubjectLosesAnnounce(t *testing.T) {
	run := newSelfRegisteredRun(t)
	r := run.f.a.rights
	if err := r.policy.RegisterAction(ActionApplicationAnnounce); err != nil {
		t.Fatal(err)
	}
	run.d.connectRules = r
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "fixture.exe"))
	family := rwire.Subject{Account: r.owner, Program: "msix:Fixture_pzs8sxrjxfjjc"}
	for _, subject := range []rwire.Subject{family, {Account: r.owner, Program: program}} {
		if err := r.policy.Set(subject, ActionApplicationAnnounce, "app:fixture", true); err != nil {
			t.Fatal(err)
		}
	}
	h := &applicationLocalHost{owner: keptEngineApplication{name: "fixture", source: applicationV3Source{Program: program}},
		account: r.owner, directory: run.d, connection: make(chan struct{}), retired: make(chan struct{}), declarer: family}
	run.d.localEngineHosts.replace(h)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		h.watch(ctx, make(chan struct{}), nil)
	}()
	eventuallyInTest(t, "withdraw the declaration once its family loses announce", func() bool {
		for _, allow := range []bool{true, false} {
			if err := r.policy.Set(family, ActionApplicationAnnounce, "app:fixture", allow); err != nil {
				t.Fatal(err)
			}
		}
		return run.d.localEngineHosts.current("fixture") == nil
	})
	<-watched
}
