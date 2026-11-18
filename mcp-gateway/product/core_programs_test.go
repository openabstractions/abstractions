package product

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// The core program list is the core installer's: every program it places
// in the tools folder.
func TestCoreToolProgramsMatchInstaller(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "..", "installer", "abstraction.wxs"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, m := range regexp.MustCompile(`Source="payload/tools/([^"/]+\.exe)"`).FindAllSubmatch(raw, -1) {
		if name := string(m[1]); !slices.Contains(want, name) {
			want = append(want, name)
		}
	}
	slices.Sort(want)
	got := CoreToolPrograms()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("CoreToolPrograms %q, installer %q", got, want)
	}
}
