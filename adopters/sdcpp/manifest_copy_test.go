package sdcpp

import (
	"bytes"
	"testing"

	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// TestTheBuiltManifestIsTheReviewedOne compares manifest/oa-engine.json,
// which this provider builds in, with the core's reviewed copy, which the
// core still reads.
func TestTheBuiltManifestIsTheReviewedOne(t *testing.T) {
	core, err := reviewed.BundledPackages.ReadFile("packages/" + reviewed.OAMediaPackage + "/oa-engine.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(core, builtManifest) {
		t.Fatal("manifest/oa-engine.json differs from the core's reviewed copy")
	}
}
