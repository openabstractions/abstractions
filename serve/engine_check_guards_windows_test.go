//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
)

// Architect ruling 48a.1: on engine check's runtime neither the Panel
// window nor the Asks presenter, each matched by its image's file identity
// over a real named-pipe peer, edits or answers: the launcher is the one
// editor. The same peer is the Panel and the presenter on another runtime.
func TestEngineCheckRuntimeAdmitsNoPanelOrPresenter(t *testing.T) {
	c, r := changeGateUnit(t, true)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	held, err := openPanelImage(context.Background(), fileid.Self, exe, fileid.FollowLocalLinks)
	if err != nil {
		t.Fatal(err)
	}
	// This test binary is the runtime's own image, which the roster
	// reserves from the Panel role; here it stands in for the Panel.
	r.panels.reserved = nil
	r.panels.images = append(r.panels.images, held)
	r.panels.imagePaths = append(r.panels.imagePaths, exe)
	r.panels.presenters = append(r.panels.presenters, held)
	r.panels.presenterPaths = append(r.panels.presenterPaths, exe)
	peer, _ := applicationV3NativePeer(t)
	by, err := rightsSubjectOf(peer)
	if err != nil {
		t.Fatal(err)
	}
	if !r.isPanelPeer(context.Background(), peer) || !r.isPresenterPeer(context.Background(), peer) {
		t.Fatal("the Panel and presenter image was not matched")
	}
	if err := c.Admit(context.Background(), peer, by); err != nil {
		t.Fatalf("the Panel window on another runtime: %v", err)
	}
	if err := c.authorizeAnswer(context.Background(), peer); err != nil {
		t.Fatalf("the presenter on another runtime: %v", err)
	}

	r.engineCheck = true
	if err := c.Admit(context.Background(), peer, by); !errors.Is(err, rightsservice.ErrOperatorForbidden) {
		t.Errorf("the Panel window edited on engine check's runtime: %v", err)
	}
	if err := c.AdmitCompletion(context.Background(), peer, by); err == nil {
		t.Error("the presenter completed an effect on engine check's runtime")
	}
	if err := c.authorizeAnswer(context.Background(), peer); err == nil {
		t.Error("the presenter answered on engine check's runtime")
	}
}
