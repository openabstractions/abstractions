package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// A download the Panel asked for reads as the Panel's product name; another
// program with the Panel's file name reads as itself.
func TestDownloadRowNamesThePanelByItsProductName(t *testing.T) {
	ctx := t.Context()
	folder := t.TempDir()
	panel := filepath.Join(folder, "Abstraction Panel.exe")
	other := filepath.Join(t.TempDir(), "Abstraction Panel.exe")
	for _, path := range []string{panel, other} {
		if err := os.WriteFile(path, []byte(path), 0600); err != nil {
			t.Fatal(err)
		}
	}
	held, err := openPanelImage(ctx, fileid.Self, panel, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	rights := &runtimeRights{panels: panelRoster{images: []fileid.Handle{held}, imagePaths: []string{panel}}}
	defer rights.close()
	previous := downloadPanels.Swap(rights)
	defer downloadPanels.Store(previous)
	downloadTitleCache.Clear()
	defer downloadTitleCache.Clear()
	if title, ok := downloadAppTitle(panel); !ok || title != "OpenAbstractions Panel" {
		t.Fatalf("the Panel reads %q, %v", title, ok)
	}
	if title, ok := downloadAppTitle(other); ok && title == "OpenAbstractions Panel" {
		t.Fatalf("another program named like the Panel reads %q", title)
	}
}
