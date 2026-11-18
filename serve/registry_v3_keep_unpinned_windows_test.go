//go:build windows

package main

import (
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The owner's ComfyUI on 0.9.0-preview.r9301: the unsigned connector
// registered itself through applications@3, its program record kept no image
// pin (the pin lives on the entry's file), and the runtime's start-up
// observer read the program as changed (identity:unpinned). The person opened
// ComfyUI in Apps (AskConfirmation) and answered Keep; the answer must keep
// the entry and pin the program to the image its registration captured.
func TestKeepAnswerConfirmsAnUnsignedProgramObservedUnpinned(t *testing.T) {
	run := newUnsignedRun(t, "ComfyUI")
	run.register(t)
	name := run.k.selfName("comfyui")
	key, ok := strings.CutPrefix(name, selfRegisteredProgramPrefix)
	if !ok {
		t.Fatalf("the entry routes to %q, want its program record", name)
	}
	if image, _, err := run.d.programImage(run.ctx, key); err != nil || image == nil || image.ImageSHA256 != pinOf(t, run.program) {
		t.Fatalf("a new registration's program source carries no pin: %+v %v", image, err)
	}

	// The program record as the r9301 build saved it: its source without
	// the image pin the entry's file holds.
	saved := run.d.editProgramRegistration(run.ctx, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		source := rows.programSources[key]
		source.ImageSHA256 = ""
		rows.programSources[key] = source
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if saved.Outcome != registration.OutcomeApplied {
		t.Fatal(saved)
	}

	// The runtime's start-up observation of retained programs.
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	p.registrationDirectory = func() *applicationDirectory { return run.d }
	if err := p.observeRetainedShippedPrograms(run.ctx, run.d, func(string) bool { return false }, func(string, string, string) {}, func() {}); err != nil {
		t.Fatal(err)
	}
	observed, found := programRegistrationNow(run.d, key)
	if !found || observed.Verification != registration.VerificationChanged || observed.VerificationReason != "identity:unpinned" {
		t.Fatalf("the observer did not read the program as unpinned: %+v", observed)
	}

	// Open in Apps raises the Keep question; the person answers Keep.
	if r := run.d.askConfirmation(run.ctx, run.f.panel, "comfyui"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("AskConfirmation %+v", r)
	}
	history, _, err := run.f.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	var question asks.Record
	for _, r := range history {
		if r.Pending() && r.Key == asks.SelfRegisteredKey {
			question = r
		}
	}
	if question.ID == "" {
		t.Fatal("Open in Apps raised no Keep question")
	}
	answer(t, run.f, question.ID, "keep")
	waitUnfollowed(t, run.k, question.ID)

	if e, _, _ := run.entry(); e.State != "enabled" {
		t.Fatalf("the person's Keep left the entry %q", e.State)
	}
	kept, _ := programRegistrationNow(run.d, key)
	if kept.State != registration.StateEnabled || kept.Verification != registration.VerificationUnverified {
		t.Fatalf("kept program %s %s %s", kept.State, kept.Verification, kept.VerificationReason)
	}
	image, _, err := run.d.programImage(run.ctx, key)
	if err != nil || image == nil || image.ImageSHA256 != pinOf(t, run.program) {
		t.Fatalf("the Keep did not pin the kept image: %+v %v", image, err)
	}
}

func pinOf(t *testing.T, program string) string {
	t.Helper()
	image, _ := imagePin(t, program)
	return image
}
