package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// verifyOpenCodeComfyImage binds the actual attachment to the one saved output;
// equal host/model labels alone carry no causal output evidence.
func verifyOpenCodeComfyImage(saved, attached []byte, digest string) error {
	if !bytes.Equal(saved, attached) || digest != fmt.Sprintf("sha256:%x", sha256.Sum256(saved)) {
		return fmt.Errorf("Comfy saved output, delivery digest and OpenCode attachment differ")
	}
	return nil
}

func TestOpenCodeComfyImageCorrelationRefusesDifferentOutput(t *testing.T) {
	saved := []byte("saved PNG fixture")
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(saved))
	if err := verifyOpenCodeComfyImage(saved, saved, digest); err != nil {
		t.Fatal(err)
	}
	if err := verifyOpenCodeComfyImage(saved, []byte("another output from the same host/model"), digest); err == nil {
		t.Fatal("accepted independent output with matching route labels")
	}
	if err := verifyOpenCodeComfyImage(saved, saved, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("other")))); err == nil {
		t.Fatal("accepted a different terminal digest")
	}
}

func TestOpenCodeStagedImageToolControls(t *testing.T) {
	if _, err := findOpenCodeProviderSources(filepath.Clean("..")); err != nil {
		if openCodeProviderAbsent(err) {
			t.Skip(err)
		}
		if !privateWorkspace(t) && strings.Contains(err.Error(), "generated JavaScript packages absent") {
			t.Skip("OpenCode image integration requires the generated JavaScript package checkouts")
		}
		t.Fatal(err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is unavailable for the staged image-tool controls")
	}
	provider := stageOpenCodeProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, node, "--test", "--test-name-pattern", "interrupted operation|terminal refusal|not_granted refusal|edit inputs are refused|successful image attachment remains", filepath.Join(filepath.Dir(provider), "test", "image-tool.test.mjs"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("staged existing image controls: %v\n%s", err, output)
	} else {
		t.Log(string(output))
	}
}

func TestOpenCodeStagedImageToolPublicAbsenceSkips(t *testing.T) {
	charter := t.TempDir()
	provider := filepath.Join(charter, "adopters", "opencode")
	if err := os.MkdirAll(provider, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(provider, "index.js"), []byte("// public provider fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	serve := filepath.Join(charter, "serve")
	if err := os.Mkdir(serve, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(serve)
	skipped := false
	t.Run("without-generated-siblings", func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		TestOpenCodeStagedImageToolControls(t)
	})
	if !skipped {
		t.Fatal("public checkout without generated siblings did not skip the optional integration")
	}
}
