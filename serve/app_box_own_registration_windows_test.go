//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type provenOwnBox struct{}

func (provenOwnBox) Recheck(context.Context) error { return nil }
func (provenOwnBox) Close() error                  { return nil }

// An app outside the catalogue that registers a Panel manifest declaring a
// box keeps launcher chats while that registration is enabled and proven,
// and stops when the person turns it off.
func TestOwnRegisteredBoxFollowsTheRegistration(t *testing.T) {
	saved := ownBoxProof
	ownBoxProof = func(context.Context, applicationV3ManifestFile) (activationImageHold, error) {
		return provenOwnBox{}, nil
	}
	t.Cleanup(func() { ownBoxProof = saved })
	run, subject, program := newPanelRun(t)
	panel := fixturePanelManifest()
	panel.Box = &registrationwire.BoxDeclaration{Widenings: []registrationwire.BoxWidening{
		{Kind: "write-attributes", Reason: "The host writes module attributes"},
	}}
	writePanelImage(t, program, registrationwire.EncodePanelManifest(panel))
	store, err := openMessageStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	store.registeredBox = run.d.registersOwnBox
	proven, readable := true, true
	ownBoxProof = func(context.Context, applicationV3ManifestFile) (activationImageHold, error) {
		if !readable {
			return nil, errors.New("the proof did not read")
		}
		if !proven {
			return nil, errors.Join(oasetup.ErrImageUntrusted, errors.New("not the release signer"))
		}
		return provenOwnBox{}, nil
	}
	if store.launcherApp(run.ctx, fixturePanelApp) {
		t.Fatal("an app with no registration keeps launcher chats")
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	waitDirectory(t, run.d, func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		return run.d.v3.entries[fixturePanelApp].State == "enabled"
	})
	proven = false
	if store.launcherApp(run.ctx, fixturePanelApp) {
		t.Fatal("an unproven box declaration keeps launcher chats")
	}
	proven = true
	if !store.launcherApp(run.ctx, fixturePanelApp) || store.launcherApp(run.ctx, "another-app") {
		t.Fatal("the registered box does not decide launcher chats")
	}
	run.d.mu.Lock()
	locked, err := run.d.registersOwnBoxLocked(run.ctx, fixturePanelApp)
	run.d.mu.Unlock()
	if !locked || err != nil {
		t.Fatal("the locked read misses the registered box")
	}
	// A fresh view holds no remembered proof: a proof that does not read is
	// an error for the locked read, and a wrong proof is no box.
	run.d.ownBoxes.Store(&ownBoxView{declared: map[string]*panelAdopterSnapshot{}})
	readable = false
	run.d.mu.Lock()
	locked, err = run.d.registersOwnBoxLocked(run.ctx, fixturePanelApp)
	run.d.mu.Unlock()
	if locked || err == nil {
		t.Fatalf("an unreadable proof answered %v %v", locked, err)
	}
	readable, proven = true, false
	run.d.mu.Lock()
	locked, err = run.d.registersOwnBoxLocked(run.ctx, fixturePanelApp)
	run.d.mu.Unlock()
	if locked || err != nil {
		t.Fatalf("a wrong proof answered %v %v", locked, err)
	}
	proven = true

	// The Panel is the operator that turns the app off, as the person's door.
	run.d.operator = func(p string) bool { return identity.SameSubjectProgram(p, run.f.panel.Program) }
	run.d.mu.RLock()
	revision := run.d.v3.entries[fixturePanelApp].Revision
	run.d.mu.RUnlock()
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, fixturePanelApp, revision, "disabled"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	if store.launcherApp(run.ctx, fixturePanelApp) {
		t.Fatal("a turned-off app keeps launcher chats")
	}
	run.d.mu.Lock()
	locked, err = run.d.registersOwnBoxLocked(run.ctx, fixturePanelApp)
	run.d.mu.Unlock()
	if locked || err != nil {
		t.Fatal("the locked read keeps a turned-off box")
	}
	run.d.mu.RLock()
	revision = run.d.v3.entries[fixturePanelApp].Revision
	run.d.mu.RUnlock()
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, fixturePanelApp, revision, "enabled"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("turn on: %+v", out)
	}
	if !store.launcherApp(run.ctx, fixturePanelApp) {
		t.Fatal("a box turned on again does not keep launcher chats")
	}
	run.d.mu.RLock()
	revision = run.d.v3.entries[fixturePanelApp].Revision
	run.d.mu.RUnlock()
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, fixturePanelApp, revision, "remove"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("remove: %+v", out)
	}
	if store.launcherApp(run.ctx, fixturePanelApp) {
		t.Fatal("a removed registration keeps launcher chats")
	}
}
