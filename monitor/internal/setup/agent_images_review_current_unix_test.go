//go:build darwin || linux

package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectReviewReplacesStaleHelperFromInstalledGateway(t *testing.T) {
	root, program, source, _ := darwinUpdateFixture(t)
	defer source.Close()
	stale, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile(source.Program())
	if err != nil {
		t.Fatal(err)
	}
	// A copy an interrupted Connect left at the stage name gives way.
	sum := sha256.Sum256(shipped)
	if err := os.WriteFile(filepath.Join(root, agentImageName(AgentClaude)+".connect-"+hex.EncodeToString(sum[:8])+".tmp"), []byte("interrupted copy"), 0600); err != nil {
		t.Fatal(err)
	}
	held, err := holdAgentImageForReview(t.Context(), root, AgentClaude)
	if err != nil {
		t.Fatal(err)
	}
	image, err := currentAgentImageForReview(t.Context(), root, AgentClaude, held, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameInstalledAgentImage(t.Context(), image, source); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	backups := 0
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".tmp") {
			t.Fatal("staged copy left behind", name)
		}
		if strings.HasPrefix(name, ".oa-helper-old-") {
			backups++
			if kept, _ := os.ReadFile(filepath.Join(root, name)); string(kept) != string(stale) {
				t.Fatal("backup does not hold the old helper")
			}
			if _, err := agentApplicationName(AgentClaude, name); err == nil {
				t.Fatal("backup is an admissible helper name")
			}
		}
	}
	if backups != 1 {
		t.Fatal("backups", backups)
	}
	again, err := currentAgentImageForReview(t.Context(), root, AgentClaude, image, source)
	if err != nil || again.FileKey() != image.FileKey() {
		t.Fatal("current helper was replaced again", err)
	}
	again.Close()
}
