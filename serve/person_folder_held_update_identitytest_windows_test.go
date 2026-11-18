//go:build oa_identitytest && windows

package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// A connected app in the person's folder replaces its program while the
// runtime holds the checked image, and the new build registers connected.
// The held image then names the moved file, and a start by the path refuses.
func TestPersonFolderUpdateWhileTheRuntimeHoldsTheImage(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "n1": personFolderMaker})
	held, err := oasetup.OpenSignedApplicationManifest(u.run.ctx, fileid.Self, u.program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if entry := u.place(t, "n1"); entry.State != "enabled" {
		t.Fatalf("the update while held: %+v", entry)
	}
	if !u.enrolled() {
		t.Fatal("the update while held lost the enrollment")
	}
	if err := held.Recheck(u.run.ctx); err == nil {
		t.Fatal("recheck accepted a program whose name moved")
	}
	if err := held.OwnedImage().Recheck(u.run.ctx); err == nil {
		t.Fatal("the start check accepted a program whose name moved")
	}
}

// A program swapped while its signature is read is refused: the check holds
// the file strictly.
func TestPersonFolderSwapDuringTheSignatureCheckIsRefused(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker, "n1": personFolderMaker})
	verify := oasetup.ApplicationImagePublisher
	var swap error
	oasetup.ApplicationImagePublisher = func(f *os.File, program string) (identity.Code, identity.Proof, string, error) {
		swap = os.Rename(program, program+".swapped")
		return verify(f, program)
	}
	t.Cleanup(func() { oasetup.ApplicationImagePublisher = verify })
	held, err := oasetup.OpenSignedApplicationManifest(u.run.ctx, fileid.Self, u.program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if !errors.Is(swap, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("rename during the signature check = %v; want a sharing violation", swap)
	}
	// The start takes the strict hold back: the name stays until it closes.
	if err := held.OwnedImage().Recheck(u.run.ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(u.program, u.program+".swapped"); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("rename while a start holds the image = %v; want a sharing violation", err)
	}
}

// A running app instance in the person's folder answers a first and a
// second call, each checked by its session's guard, and then its own update
// moves the program aside: each check holds the file strictly only for its
// own moment.
func TestPersonFolderInstanceUpdatesAfterItsCalls(t *testing.T) {
	u := newPersonFolderUpdate(t, map[string]identity.Code{"n": personFolderMaker})
	held, err := oasetup.OpenSignedApplicationManifest(u.run.ctx, fileid.Self, u.program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	image := held.OwnedImage()
	if err := image.Admit(u.run.ctx); err != nil {
		t.Fatalf("the start check: %v", err)
	}
	pin := &ownedApplicationProcess{image: image, handle: windows.CurrentProcess(), running: true}
	image.Started()
	for call := range 2 {
		// The stand-in process is this test, whose token and image differ
		// from the held program's: the check answers an error after admit.
		_ = pin.check(u.run.ctx, pin.binding)
		if !held.Shared {
			t.Fatalf("after call %d the hold refuses the update", call+1)
		}
	}
	if err := os.Rename(u.program, u.program+".previous"); err != nil {
		t.Fatalf("the update moving the program aside after two calls: %v", err)
	}
}
