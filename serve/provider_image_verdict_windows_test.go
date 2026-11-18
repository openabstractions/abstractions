//go:build windows

package main

import (
	"errors"
	"os"
	"testing"
	"unsafe"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	"golang.org/x/sys/windows"
)

// A kept provider image is verified once while it stays unchanged: each
// further launch of the same image answers from the retained verdict. A
// rewrite in place, whose writer suppresses every time update, moves the
// image's stamp, and the next launch verifies the image again and refuses it.
// A stamp without the change journal's sequence number keeps no verdict.
func TestSavedProviderImageVerdictFollowsTheImage(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	prepareSavedProviderFixture(t, r, run)
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	r.providers.principal = principal
	spec := registry3Candidate(t, "saved-image-verdict").Spec
	spec.Program = program
	spec.Providers[0].Services = []string{inference.ImageContract}
	spec.Providers[0].Models = []registration.ScopedModel{{Modality: "image", Model: "flux2-klein-4b-compact"}}
	if registered := r.registerProgram(run.ctx, caller, "", true, spec, fileid.Self); registered.Outcome != registration.OutcomeApplied {
		t.Fatal(registered)
	}
	rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	key := rows[0].Key
	question := programKeepQuestion(t, run, key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, key)
		return found && row.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	files, _, _, err := run.d.programProviderSnapshot(run.ctx)
	if err != nil || len(files) != 1 || files[0].Disabled {
		t.Fatalf("native Keep did not publish its provider: %+v %v", files, err)
	}
	if before, err := readApplicationAgentStamp(program); err != nil || before.Journal == 0 {
		t.Skip("the temporary folder's volume keeps no change journal", err)
	}
	s := &providerSupervisor{p: r.providers, file: files[0]}
	reached := errors.New("fixture reached the child start boundary")
	start := func() (providerChild, error) { return nil, reached }
	retained := func() bool {
		run.d.agentImages.mu.Lock()
		defer run.d.agentImages.mu.Unlock()
		_, ok := run.d.agentImages.entries[keptImageVerdictKey+program]
		return ok
	}
	// On a volume without a change journal every launch verifies in full.
	// Registration's own checks may already have kept a journaled verdict.
	run.d.agentImages.forget()
	run.d.agentStamp = func(program string) (applicationAgentStamp, error) {
		stamp, err := readApplicationAgentStamp(program)
		stamp.Journal = 0
		return stamp, err
	}
	for range 2 {
		if child, err, why := s.startWithSavedImage(run.ctx, start); child != nil || !errors.Is(err, reached) || why != "" {
			t.Fatalf("journal-less launch: %v %v %q", child, err, why)
		}
		if retained() {
			t.Fatal("a journal-less stamp kept a verdict")
		}
	}
	run.d.agentStamp = nil
	verdict := func() *applicationAgentWatch {
		run.d.agentImages.mu.Lock()
		defer run.d.agentImages.mu.Unlock()
		v, ok := run.d.agentImages.entries[keptImageVerdictKey+program]
		if !ok {
			t.Fatal("the verified kept image left no verdict")
		}
		return v.watch
	}
	if child, err, why := s.startWithSavedImage(run.ctx, start); child != nil || !errors.Is(err, reached) || why != "" {
		t.Fatalf("first launch: %v %v %q", child, err, why)
	}
	first := verdict()
	for range 3 {
		if child, err, why := s.startWithSavedImage(run.ctx, start); child != nil || !errors.Is(err, reached) || why != "" {
			t.Fatalf("launch under the retained verdict: %v %v %q", child, err, why)
		}
	}
	if verdict() != first || first.changed() {
		t.Fatal("an unchanged image was verified again")
	}

	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(h), program)
	suppress := fileBasicInfo{CreationTime: -1, LastAccessTime: -1, LastWriteTime: -1, ChangeTime: -1}
	if err := windows.SetFileInformationByHandle(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&suppress)), uint32(unsafe.Sizeof(suppress))); err != nil {
		f.Close()
		t.Fatal(err)
	}
	// Byte 64 lies in the DOS stub, so the image keeps its shape and size.
	if _, err := f.WriteAt([]byte{'X'}, 64); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if child, err, why := s.startWithSavedImage(run.ctx, func() (providerChild, error) {
		t.Fatal("a rewritten image launched under its old verdict")
		return nil, nil
	}); child != nil || err != nil || why != programChangedReason {
		t.Fatalf("rewritten image: %v %v %q", child, err, why)
	}
}
