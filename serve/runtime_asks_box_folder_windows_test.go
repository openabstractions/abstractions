//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// TestBoxFolderPinsAreBoundedPerBoxAndReleasedWithTheirQuestion runs the
// runtime's box.folder.change owner on the real application Book and box
// records (step 10b ruling S3): one box pins at most 16 folders and its next
// question reads unavailable while another box still asks; a question the
// Book does not record pins nothing; a pin stays while any pending question
// for its box and folder remains; and the person's Allow then gives the
// folder and releases the pin.
func TestBoxFolderPinsAreBoundedPerBoxAndReleasedWithTheirQuestion(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "state", "boxes")
	bin, ws, otherWS := filepath.Join(base, "bin"), filepath.Join(base, "site"), filepath.Join(base, "other-site")
	var folders []string
	for i := range boxFolderPerBox + 1 {
		folders = append(folders, filepath.Join(base, fmt.Sprintf("folder-%02d", i)))
	}
	for _, dir := range append([]string{bin, ws, otherWS}, folders...) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	program := copyTestBinaryTo(t, bin, "opencode")
	var subjects []string
	for _, w := range []string{ws, otherWS} {
		opened, err := box.Open(box.Options{Root: root, App: "opencode", Workspace: w, Program: program, Protected: boxProtected(root)})
		if err != nil {
			t.Fatal(err)
		}
		profile := opened.Box().Profile
		t.Cleanup(func() {
			if err := sandbox.DeleteProfile(profile); err != nil {
				t.Error(err)
			}
		})
		subjects = append(subjects, opened.Box().Subject)
		if _, err := opened.Close(); err != nil {
			t.Fatal(err)
		}
	}
	book, err := asks.LoadApplicationBook(filepath.Join(base, "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, boxes: root, rights: &runtimeRights{owner: owner.Uid}, report: func(err error) { t.Log(err) }}
	a.logQuestions(nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// askAs is the asks host's path for a question about a box: resolve,
	// admit, then the Book. The asker is the box itself, or OA's launcher
	// for a 0.8.x plugin.
	askAs := func(asker, subject, requestKey, folder string) (asks.Record, string) {
		t.Helper()
		display, err := a.resolveBox(ctx, nil, subject)
		if err != nil {
			t.Fatal(err)
		}
		slots := map[string]string{"box": subject, "folder": folder}
		if err := a.admitBoxQuestion(ctx, nil, asks.BoxFolderChangeKey, slots, display); errors.Is(err, asksservice.ErrAskPolicyUnavailable) {
			return asks.Record{}, "unavailable"
		} else if err != nil {
			t.Fatalf("%s: %v", folder, err)
		}
		view, err := book.BindNativeSubject(identity.Subject{AccountKind: "windows", Account: owner.Uid, Program: asker}, asker)
		if err != nil {
			t.Fatal(err)
		}
		r, outcome, err := view.AskBoxApplicationAs(asker, requestKey, asks.BoxFolderChangeKey, slots, listen.Seen{}, asks.Publisher{}, display)
		if err != nil {
			t.Fatal(err)
		}
		return r, outcome
	}
	ask := func(subject, requestKey, folder string) (asks.Record, string) {
		t.Helper()
		return askAs(subject, subject, requestKey, folder)
	}
	pins := func(subject string) int {
		a.boxFolders.mu.Lock()
		defer a.boxFolders.mu.Unlock()
		return len(a.boxFolders.asked[subject])
	}

	first, outcome := ask(subjects[0], "folder-0", folders[0])
	if outcome != "pending" {
		t.Fatalf("the first question read %s", outcome)
	}
	// The same request again: the Book records no new question and the
	// folder keeps one pin.
	if _, outcome := ask(subjects[0], "folder-0", folders[0]); outcome != "pending" || pins(subjects[0]) != 1 {
		t.Fatalf("the repeated question read %s with %d pins", outcome, pins(subjects[0]))
	}
	for i := 1; i < boxFolderPerBox; i++ {
		if _, outcome := ask(subjects[0], fmt.Sprintf("folder-%d", i), folders[i]); outcome != "pending" {
			t.Fatalf("question %d read %s", i, outcome)
		}
	}
	if _, outcome := ask(subjects[0], "one-too-many", folders[boxFolderPerBox]); outcome != "unavailable" {
		t.Fatalf("the box's 17th folder read %s, want unavailable", outcome)
	}
	if _, outcome := ask(subjects[1], "other-box", folders[boxFolderPerBox]); outcome != "pending" {
		t.Fatalf("another box's question read %s", outcome)
	}
	// The launcher's question for the first folder shares its pin, which
	// stays after the box's own question is answered.
	second, outcome := askAs(program, subjects[0], "folder-0-launcher", folders[0])
	if outcome != "pending" || second.ID == first.ID {
		t.Fatalf("the second question for one folder read %s (%s)", outcome, second.ID)
	}
	if _, _, err := book.AnswerApplication(first.ID, "refuse"); err != nil {
		t.Fatal(err)
	}
	if pins(subjects[0]) != boxFolderPerBox {
		t.Fatalf("the refused question released its folder's pin while another question for it is pending: %d pins", pins(subjects[0]))
	}
	allowed, _, err := book.AnswerApplication(second.ID, "allow")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.awaitBoxAnswer(ctx, allowed); err != nil {
		t.Fatalf("the allowed folder: %v", err)
	}
	if pins(subjects[0]) != boxFolderPerBox-1 {
		t.Fatalf("the answered folder keeps its pin: %d pins", pins(subjects[0]))
	}
	boxes, _, err := box.AppBoxes(root, "opencode")
	if err != nil {
		t.Fatal(err)
	}
	given := 0
	for _, b := range boxes {
		for _, g := range b.Grants {
			if identity.CanonicalProgramPath(g.Path) == identity.CanonicalProgramPath(folders[0]) {
				if b.Workspace != identity.CanonicalProgramPath(ws) {
					t.Fatalf("the folder went to %s", b.Workspace)
				}
				given++
			}
		}
	}
	if given != 1 {
		t.Fatalf("the allowed folder was given %d times: %+v", given, boxes)
	}
	// The released slot admits the box's next folder.
	if _, outcome := ask(subjects[0], "after-release", folders[boxFolderPerBox]); outcome != "pending" {
		t.Fatalf("the box's next folder read %s", outcome)
	}
}
