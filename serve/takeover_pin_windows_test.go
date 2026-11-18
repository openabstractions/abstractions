//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pinnedTo fails unless the rules of subject are pinned to the bytes of
// the file at path: another file put there holds nothing, and the person
// is asked.
func pinnedTo(t *testing.T, run *selfRegisteredRun, subject rwire.Subject, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if pin := run.f.a.rights.policy.PinOf(t.Context(), subject); pin.Digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("%s is pinned to %+v, want the image the move checked", subject.Program, pin)
	}
}

// The installed integration's takeover pins its path to the image it
// checked, in the edit that moves the rules; the installed image itself
// is asked nothing.
func TestIntegrationTakeoverPinsTheImageItChecked(t *testing.T) {
	run, root := newIntegrationRun(t)
	run.wireNamePending(t)
	run.d.takeOverName = run.f.a.rights.takeOverName
	if err := run.f.a.rights.policy.Set(run.subject, grants.ApplicationReceiveAction, "app:comfyui", true); err != nil {
		t.Fatal(err)
	}
	run.register(t)
	folder := filepath.Join(root, "comfyui")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(folder, "comfyui.exe")
	writeUnsignedImage(t, installed, "ComfyUI", true)
	run.discover(t)
	now := rwire.Subject{Account: run.subject.Account, Program: identity.NormalizeSubjectProgram(installed)}
	pinnedTo(t, run.selfRegisteredRun, now, installed)
	if asked := receiveQuestions(run.selfRegisteredRun, now.Program, "comfyui"); len(asked) != 0 {
		t.Fatalf("the installed image was asked %d questions", len(asked))
	}
}

// An engine package that takes a registration over pins its program's path
// to the image the takeover checked, in the edit that moves the rules.
func TestPackageTakeoverPinsTheImageItChecked(t *testing.T) {
	k, program := takeoverFixture(t)
	old := rwire.Subject{Account: k.run.f.a.rights.owner, Program: k.key}
	if err := k.run.f.a.rights.policy.RegisterAction("example.service/use"); err != nil {
		t.Fatal(err)
	}
	if err := k.run.f.a.rights.policy.Set(old, "example.service/use", "*", true); err != nil {
		t.Fatal(err)
	}
	if !k.registry.providers.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	pinnedTo(t, k.run, rwire.Subject{Account: old.Account, Program: identity.NormalizeSubjectProgram(program)}, program)
}
