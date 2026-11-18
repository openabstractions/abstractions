package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

func TestMovedHelperSignerNeedsAnAppleAnchoredTeamAndIdentifier(t *testing.T) {
	signed := identity.Code{Trusted: true, TeamAnchored: true, TeamID: "ABCDE12345", Product: "org.example.helper"}
	adHoc := signed
	adHoc.Trusted = false
	selfWritten := signed
	selfWritten.TeamAnchored = false
	noIdentifier := signed
	noIdentifier.Product = ""
	for _, row := range []struct {
		name   string
		code   identity.Code
		proven bool
		want   bool
	}{
		{"signed", signed, true, true},
		{"unsigned", identity.Code{}, true, false},
		{"ad hoc", adHoc, true, false},
		{"team not issued by Apple", selfWritten, true, false},
		{"no identifier", noIdentifier, true, false},
		{"not proven", signed, false, false},
	} {
		got, ok := runningHelperSigner(row.code, row.proven)
		if ok != row.want {
			t.Errorf("%s: ok = %v, want %v", row.name, ok, row.want)
		}
		if ok && (got.Team != signed.TeamID || got.Identifier != signed.Product) {
			t.Errorf("%s: signer = %+v", row.name, got)
		}
	}
}

// The placed file must carry the running helper's team and identifier.
func TestMovedHelperPlaceRefusesAPlacedFileOfAnotherSigner(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "oa-helper")
	if err := os.WriteFile(program, []byte("placed image"), 0o700); err != nil {
		t.Fatal(err)
	}
	placed := helperSigner{Team: "ABCDE12345", Identifier: "org.example.helper"}
	saved := placedHelperHasSigner
	t.Cleanup(func() { placedHelperHasSigner = saved })
	placedHelperHasSigner = func(_ *os.File, s helperSigner) error {
		if s != placed {
			return errors.New("another signer")
		}
		return nil
	}
	check := func(running helperSigner) func(*os.File) error {
		return func(f *os.File) error { return placedHelperHasSigner(f, running) }
	}
	d := &applicationDirectory{}
	if _, _, err := d.movedHelperPlace(ctx, program, check(placed)); err != nil {
		t.Fatalf("same team and Identifier: %v", err)
	}
	for _, running := range []helperSigner{
		{Team: "ZYXWV98765", Identifier: placed.Identifier},
		{Team: placed.Team, Identifier: "org.example.other"},
	} {
		if _, _, err := d.movedHelperPlace(ctx, program, check(running)); err == nil {
			t.Errorf("running %+v: the placed file of another signer was accepted", running)
		}
	}
}

// A recorded signer decides; a mark without one leaves it to the placed file.
func TestMovedHelperSignerFollowsTheRecordedSigner(t *testing.T) {
	running := helperSigner{Team: "ABCDE12345", Identifier: "org.example.helper"}
	if !movedHelperSignerRecorded(running, nil) {
		t.Error("a mark without a signer refused the helper")
	}
	if !movedHelperSignerRecorded(running, &helperSigner{Team: "ABCDE12345", Identifier: "org.example.helper"}) {
		t.Error("the recorded signer refused its own helper")
	}
	for _, recorded := range []helperSigner{
		{Team: "ZYXWV98765", Identifier: running.Identifier},
		{Team: running.Team, Identifier: "org.example.other"},
	} {
		if movedHelperSignerRecorded(running, &recorded) {
			t.Errorf("recorded %+v admitted running %+v", recorded, running)
		}
	}
}

// The enrollment record keeps the enrolled image's signer.
func TestEnrollmentRecordKeepsTheSigner(t *testing.T) {
	signer := &helperSigner{Team: "ABCDE12345", Identifier: "org.example.helper"}
	marks := map[string]selfMark{"agent": {Kind: "agent", Program: "/p", ProgramKey: "k",
		Agent: &applicationAgentMark{Account: "a", Binding: "b", State: "enrolled", Signer: signer}}}
	got := registrationEnrollmentsOf(marks)["agent"].mark().Agent.Signer
	if got == nil || *got != *signer {
		t.Fatalf("signer after the record = %+v, want %+v", got, signer)
	}
}

// A helper without a recorded image is admitted only from the file the mark
// moved, and only while the placed file meets the runtime's own team. Both
// record forms, with and without a recorded signer, follow that rule.
func TestMovedHelperBySignerNeedsTheMovedFileAndTheRuntimeTeam(t *testing.T) {
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "oa-helper-moved")
	if err := os.WriteFile(program, []byte("previous image"), 0o700); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(root, "oa-helper-copy")
	if err := os.WriteFile(copied, []byte("previous image"), 0o700); err != nil {
		t.Fatal(err)
	}
	h, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		t.Fatal(err)
	}
	movedKey := h.FileID().Key()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	code := identity.Code{Trusted: true, TeamAnchored: true, TeamID: "ABCDE12345", Product: "org.example.helper"}
	runtimeTeamOK := true
	savedSigner, savedTeam := placedHelperHasSigner, placedHelperRuntimeTeam
	t.Cleanup(func() { placedHelperHasSigner, placedHelperRuntimeTeam = savedSigner, savedTeam })
	placedHelperHasSigner = func(*os.File, helperSigner) error { return nil }
	placedHelperRuntimeTeam = func(*os.File) error {
		if !runtimeTeamOK {
			return errors.New("another team than the runtime's")
		}
		return nil
	}
	for _, recorded := range []*helperSigner{nil, {Team: code.TeamID, Identifier: code.Product}} {
		agent := &applicationAgentMark{MovedKey: movedKey, MovedSigner: recorded}
		form := "without a recorded signer"
		if recorded != nil {
			form = "with a recorded signer"
		}
		runtimeTeamOK = true
		key, check, cause, _ := movedHelperBySigner(ctx, code, nil, program, agent, "")
		if cause != "" || key != movedKey {
			t.Fatalf("%s: the moved file was refused: %q", form, cause)
		}
		f, err := os.Open(program)
		if err != nil {
			t.Fatal(err)
		}
		if err := check(f); err != nil {
			t.Errorf("%s: the placed file of the runtime's team was refused: %v", form, err)
		}
		runtimeTeamOK = false
		if err := check(f); err == nil {
			t.Errorf("%s: a placed file outside the runtime's team was accepted", form)
		}
		f.Close()
		if _, _, cause, _ := movedHelperBySigner(ctx, code, nil, copied, agent, ""); cause == "" {
			t.Errorf("%s: a copy of the previous image was admitted", form)
		}
	}
}
