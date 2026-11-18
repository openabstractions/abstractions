package startprofile

import "testing"

func TestFormerOfVersionedHelperOnlyWhereImagesAreVersioned(t *testing.T) {
	name := "oa-claude-integration-0123456789abcdef0123456789abcdef"
	for platform, want := range map[string]bool{"windows": false, "darwin": true, "linux": true} {
		if _, ok := formerOn(name, platform); ok != want {
			t.Errorf("%s: former profile for %s = %v, want %v", platform, name, ok, want)
		}
	}
	if _, ok := formerOn("oa-claude-integration", "windows"); !ok {
		t.Error("windows: helper name lost its former profile")
	}
}
