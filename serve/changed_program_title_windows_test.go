//go:build oa_identitytest && windows

package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The changed-program popup names the app as DisplayTitle does: a title with
// the vendor's mark on a program the vendor did not sign reads as the file.
func TestChangedProgramPopupUsesDisplayTitle(t *testing.T) {
	r := testRights(t, t.TempDir())
	defer r.close()
	d, err := openTestApplications(t.TempDir(), r.owner, func(context.Context, rwire.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	r.applications = d
	program := filepath.Join(t.TempDir(), "winsec.exe")
	desc := fwire.ApplicationDescriptor{Name: "security", Title: "Windows Security", Program: program}
	d.mu.Lock()
	d.descriptors["security"] = desc
	shown := d.displayTitleLocked(desc)
	d.unlock()
	book, err := asks.LoadApplicationBook(filepath.Join(t.TempDir(), "application.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &runtimeAsks{book: book, rights: r, report: func(err error) { t.Log(err) }, scope: "asks-owner-program@1:runtime", display: "runtime"}
	a.askChangedProgram(context.Background(), rwire.Subject{Account: r.owner, Program: program}, strings.Repeat("a", 64), rights.AppImage{Digest: strings.Repeat("b", 64)})
	listed := book.List(true)
	if len(listed) == 0 {
		t.Fatal("the changed program raised no question")
	}
	title, _, _, err := asks.ProgramReviewPresentation(listed[0].Content.Slots)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(title, shown+" ") || strings.Contains(title, "Windows Security") {
		t.Fatalf("the popup reads %q; DisplayTitle reads %q", title, shown)
	}
}
