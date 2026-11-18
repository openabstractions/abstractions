//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// Security review of RULING-2026-12-06-presenter-declarer: RefuseLinks
// refuses junctions and symbolic links, and a hard link to the held
// Presenter image from another folder is the same file under a second name.
// matchesPresenter binds the image to its installed name: the link fails,
// and the installed name keeps matching while the link exists, as a backup
// or deduplication tool's hard link leaves it.
func TestHardLinkToThePresenterIsNoPresenter(t *testing.T) {
	f := newPresenterFixture(t)
	link := filepath.Join(t.TempDir(), "OpenAbstractions Presenter.exe")
	if err := os.Link(f.presenter, link); err != nil {
		t.Fatal(err)
	}
	if f.r.matchesPresenter(context.Background(), fileid.Self, link, fileid.RefuseLinks) {
		t.Fatal("a hard link to the Presenter matches the Presenter")
	}
	if !f.r.matchesPresenter(context.Background(), fileid.Self, f.presenter, fileid.RefuseLinks) {
		t.Fatal("the installed Presenter no longer matches while a hard link exists")
	}
}
