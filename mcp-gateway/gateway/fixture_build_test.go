package gateway_test

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// buildGateway builds this module's native fixture program
// (internal/nativefixture) into dir as name plus the platform's executable
// suffix, and returns its path. Each distinct path is a distinct native
// Program principal.
func buildGateway(t testing.TB, dir, name string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the fixture source")
	}
	suffix, err := exec.Command("go", "env", "GOEXE").Output()
	if err != nil {
		t.Fatalf("go env GOEXE: %v", err)
	}
	path := filepath.Join(dir, name+strings.TrimSpace(string(suffix)))
	// A build with -trimpath records a module path here; go test runs in the
	// package folder, which then stands in for it.
	source := filepath.Dir(thisFile)
	if !filepath.IsAbs(source) {
		source = "."
	}
	cmd := exec.Command("go", "build", "-C", source, "-buildvcs=false", "-o", path, "./internal/nativefixture")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build gateway fixture: %v\n%s", err, out)
	}
	return path
}
