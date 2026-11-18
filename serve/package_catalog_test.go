package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"testing"
)

// The build's own catalog and published.sha256 together, under the one
// floor, accept a published 0.9.0 helper and a preview .4 build's helper.
func TestBuildAndPublishedCatalogsAcceptReleasedAndPreviewHelpers(t *testing.T) {
	released, preview := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	published := oasetup.ParsePackageCatalog([]byte("floor 0.8.0\n" + released + " openabstractions-mcp.exe 0.9.0\n"))
	build := oasetup.ParsePackageCatalog([]byte("floor 0.8.0\n" + preview + " oa-claude-integration.exe 0.9.0.4\n"))
	joined := oasetup.JoinPackageCatalogs([]oasetup.PackageCatalog{published, build})
	if !published.Valid || !build.Valid || !joined.Vouches(released) || !joined.Vouches(preview) {
		t.Fatalf("a released or preview helper lost its vouch: %+v", joined)
	}
}
