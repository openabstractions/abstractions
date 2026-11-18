package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// testBoxSubject is the subject identity ID-O1 gives a process inside one OA
// box.
const testBoxSubject = "box:app/0123456789abcdef"

// A box declares no provider that names a local file, even when the person
// granted it provider.manage: the program would start outside the box and
// the remote trust files would be read with the runtime's access (box
// admission ruling §3 condition 3). The declarations file stays as it was.
// The operator's declaration of the same program applies as before
// (TestCardRulesHaveOneWriterForDeclareAndTheSweep).
func TestBoxedCallerDeclaresNoProviderFile(t *testing.T) {
	r, p, o := cardRulesFixture(t)
	box := inference.Subject{Account: r.owner, Program: testBoxSubject}
	if err := r.policy.Set(rwire.Subject{Account: box.Account, Program: box.Program}, ActionProviderManage, credentials.ResourceAccount, true); err != nil {
		t.Fatal(err)
	}
	registry := &runtimeRegistry{providers: p, operator: o}
	outside := t.TempDir()
	program := filepath.Join(outside, "card-holder")
	transport, ok := wire.ParseDeclarationTransport(transportRemote)
	if !ok {
		t.Fatal("no remote transport")
	}
	remote := wire.Declaration{Name: "remote-holder", Arguments: []string{}, Endpoint: "https://remote.invalid:7443", Transport: transport,
		Contracts: []string{inference.Contract}, Activation: wire.ActivationAttach,
		Remote: &wire.RemoteTrust{ServerName: "remote.invalid", Roots: filepath.Join(outside, "roots.pem"), Certificate: filepath.Join(outside, "client.pem"), Key: filepath.Join(outside, "client.key")}}
	for name, declare := range map[string]func(string) wire.DeclarationChange{
		"program": func(revision string) wire.DeclarationChange {
			return registry.Declare(context.Background(), box, revision, cardDeclaration(program))
		},
		"remote": func(revision string) wire.DeclarationChange {
			return registry.DeclarePinned(context.Background(), box, revision, wire.PinnedDeclaration{Declaration: remote, RemoteServerKeySHA256: "00"})
		},
	} {
		_, revision, err := p.read()
		if err != nil {
			t.Fatal(err)
		}
		if change := declare(revision); change.Outcome != wire.DeclarationEditOutcomeForbidden || change.Reason != "box" {
			t.Fatalf("boxed %s declaration = %+v", name, change)
		}
		if _, after, err := p.read(); err != nil || after != revision {
			t.Fatalf("boxed %s declaration changed the declarations: %s -> %s, %v", name, revision, after, err)
		}
	}
	if boxedDeclarationFiles(inference.Subject{Account: r.owner, Program: program}, cardDeclaration(program)) {
		t.Fatal("an unboxed caller's declaration was judged as a box's")
	}
}

// A box registers no applications@2 program, even when the person granted
// it application.manage: the runtime opens the program to pin it and starts
// it outside the box (box admission ruling §3 condition 3). The Panel's
// registration of the same program applies as before.
func TestBoxedCallerRegistersNoApplicationProgram(t *testing.T) {
	f, d, ctx := selfRegisteredFixture(t)
	box := rwire.Subject{Account: f.panel.Account, Program: testBoxSubject}
	if err := f.a.rights.policy.Set(box, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "editor.exe")
	if err := os.WriteFile(program, []byte("editor"), 0o755); err != nil {
		t.Fatal(err)
	}
	editor := wire.ApplicationDescriptor{Name: "editor", Program: program, Title: "Editor", StartGuidance: "Open"}
	if r := d.registerFrom(ctx, box, asks.Publisher{}, editor); r.Outcome != wire.ApplicationOutcomeForbidden {
		t.Fatalf("boxed registration = %+v", r)
	}
	if _, kept := d.descriptors["editor"]; kept {
		t.Fatal("a boxed registration was kept")
	}
	if r := d.registerFrom(ctx, f.panel, asks.Publisher{}, editor); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("Panel registration = %+v", r)
	}
}
