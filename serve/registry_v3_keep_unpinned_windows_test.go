//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A program record saved without its image pin, as an earlier runtime saved
// a self-registered unsigned program, waits for the person's Keep. The Keep
// holds only the image the registration captured: an image rewritten in
// place before the answer is refused, and the kept image is recorded with
// the program so its next start and observation read it as pinned.
func TestKeepOfAnUnpinnedProgramHoldsTheRegisteredImage(t *testing.T) {
	for _, rewritten := range []bool{false, true} {
		run := newUnsignedRun(t, "ComfyUI")
		run.register(t)
		pin := pinOf(t, run.program)
		key, ok := strings.CutPrefix(run.k.selfName("comfyui"), selfRegisteredProgramPrefix)
		if !ok {
			t.Fatal("the entry does not route to its program record")
		}
		saved := run.d.editProgramRegistration(run.ctx, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
			source := rows.programSources[key]
			source.ImageSHA256 = ""
			rows.programSources[key] = source
			approval := rows.programApprovals[key]
			approval.Pending = true
			rows.programApprovals[key] = approval
			return registration.Change{Outcome: registration.OutcomeApplied}, nil
		})
		if saved.Outcome != registration.OutcomeApplied {
			t.Fatal(saved)
		}
		record, _ := programRegistrationNow(run.d, key)
		if !run.d.setProgramQuestion(run.ctx, key, run.program, "keep-question", record.Revision) {
			t.Fatal("the Keep question was not bound")
		}
		if rewritten {
			writeUnsignedImage(t, run.program, "ComfyUI", true)
		}
		if got := run.d.keepProgramOwned(run.ctx, key, run.program, "keep-question"); got == rewritten {
			t.Fatalf("rewritten %v: Keep answered %v", rewritten, got)
		}
		image, _, err := run.d.programImage(run.ctx, key)
		if err != nil || image == nil {
			t.Fatal(err)
		}
		want := pin
		if rewritten {
			want = ""
		}
		if image.ImageSHA256 != want {
			t.Fatalf("rewritten %v: the program records image %q, want %q", rewritten, image.ImageSHA256, want)
		}
	}
}

func pinOf(t *testing.T, program string) string {
	t.Helper()
	image, _ := imagePin(t, program)
	return image
}

// Rights pins no image at a path without permits and answers same_image for
// any image there. A registered unsigned program rewritten in place then
// starts only as the image its registration captured.
func TestUnsignedStartRefusesARewriteAtAnUnpinnedPath(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	registered := run.register(t)
	writeUnsignedImage(t, run.program, "ComfyUI", true)
	held, err := run.d.revalidateApplicationV3(run.ctx, fileid.Self, "comfyui", registered.Revision)
	if !errors.Is(err, errApplicationV3ImageChanged) {
		if held != nil {
			held.Close()
		}
		t.Fatal("a rewritten image started at an unpinned path", err)
	}
}
