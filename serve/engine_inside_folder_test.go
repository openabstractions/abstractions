package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// An engine folder named in a second spelling of the host's folder lies inside
// it; the folder itself, a sibling and a parent step do not.
func TestEngineInsideFolderByFileIdentity(t *testing.T) {
	host := filepath.Join(t.TempDir(), "Host")
	engine := filepath.Join(host, "engines", "e")
	if err := os.MkdirAll(engine, 0o700); err != nil {
		t.Fatal(err)
	}
	if !engineInsideFolder(host, engine) {
		t.Fatalf("%s is not inside %s", engine, host)
	}
	other := filepath.Join(filepath.Dir(host), "engines", "..", "Host", "engines", "e")
	if !engineInsideFolder(host, other) {
		t.Fatalf("%s is not inside %s", other, host)
	}
	if runtime.GOOS == "windows" {
		folded := strings.ToUpper(host[:len(host)-len("Host")]) + "hOST"
		if !engineInsideFolder(folded, engine) {
			t.Fatalf("%s is not inside %s", engine, folded)
		}
	}
	for _, outside := range []string{host, filepath.Dir(host), filepath.Join(host, "..", "Other"), filepath.Join(engine, "..", "..", "..")} {
		if engineInsideFolder(host, outside) {
			t.Fatalf("%s counted inside %s", outside, host)
		}
	}
}
