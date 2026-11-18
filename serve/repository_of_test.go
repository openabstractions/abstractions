package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repositoryOf is the checkout that holds module, as the Go workspace
// resolves it: the module's folder, or the folder above it for a module
// kept in a go folder. The private tree keeps sibling repositories under
// openabstractions-flat; a public run clones them beside this one.
func repositoryOf(t testing.TB, module string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", module).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("go list -m %s: %v\n%s", module, err, exit.Stderr)
		}
		t.Fatalf("go list -m %s: %v", module, err)
	}
	dir := strings.TrimSpace(string(out))
	if dir == "" {
		t.Fatalf("the workspace has no source folder for %s", module)
	}
	if filepath.Base(dir) == "go" {
		return filepath.Dir(dir)
	}
	return dir
}
