package llamacpp

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The provider built as the release builds it, with no test tag, serves no
// engine from a package root whose oa-engine.json differs from the manifest
// it embeds, and names the file. With the same file it passes that check.
func TestReleaseBuildRefusesAChangedManifest(t *testing.T) {
	root := t.TempDir()
	program := filepath.Join(root, "llamacpp-provider")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-buildvcs=false", "-o", program, "./cmd/llamacpp-provider")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	reviewed := Manifest()
	file := filepath.Join(root, "oa-engine.json")
	serve := func() (int, string) {
		var stderr bytes.Buffer
		command := exec.CommandContext(t.Context(), program, "serve", "--endpoint", "manifest-check")
		command.Stderr = &stderr
		err := command.Run()
		code := 0
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return code, stderr.String()
	}
	if err := os.WriteFile(file, reviewed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr := serve(); strings.Contains(stderr, "differs from the manifest") {
		t.Fatalf("the reviewed manifest was refused: %s", stderr)
	}
	changed := bytes.Replace(reviewed, []byte(`"sha256"`), []byte(`"sha256" `), 1)
	if err := os.WriteFile(file, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	code, stderr := serve()
	if code == 0 || !strings.Contains(stderr, file) || !strings.Contains(stderr, "differs from the manifest") {
		t.Fatalf("a changed manifest: exit %d, %q", code, stderr)
	}
}
