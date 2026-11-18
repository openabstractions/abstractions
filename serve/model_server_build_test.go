package main

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
)

// buildModelServer builds OpenAbstractions for llama.cpp's provider from this
// checkout: the model server library with llama-server's words, which serves
// any engine package through serve-package. args are added to go build, such
// as a test tag or a link-time engine pin.
func buildModelServer(t *testing.T, dir string, args ...string) string {
	t.Helper()
	name := "llamacpp-provider"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	target := filepath.Join(dir, name)
	provider, err := filepath.Abs(privateInput(t, "..", "adopters", "llamacpp"))
	if err != nil {
		t.Fatal(err)
	}
	argv := append(append([]string{"-C", provider, "build", "-buildvcs=false"}, args...), "-o", target, "./cmd/llamacpp-provider")
	if out, err := exec.CommandContext(t.Context(), "go", argv...).CombinedOutput(); err != nil {
		t.Fatalf("build the llama.cpp provider: %v\n%s", err, out)
	}
	signBuilt(t, target)
	return target
}

// replyText is the text of a completed reply, for the log.
func replyText(reply inferenceclient.Reply) string {
	var text strings.Builder
	for _, part := range reply.Message.Parts {
		text.WriteString(part.Text)
	}
	return strings.TrimSpace(text.String())
}

// buildModelhostd is buildModelServer in a fresh folder, for the engine check
// tests that name the program the runtime starts for a package.
func buildModelhostd(t *testing.T) string { return buildModelServer(t, t.TempDir()) }
