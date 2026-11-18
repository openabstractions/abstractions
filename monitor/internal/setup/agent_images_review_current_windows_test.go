package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConnectReviewReplacesStaleHelperWithSignedInstalledCopy(t *testing.T) {
	stage := batchImageFixtureAt(t, "", AgentCodex)
	root := filepath.Dir(stage.Old.Program())
	target := stage.Old.Program()
	stale, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile(stage.Source.Program())
	if err != nil || string(shipped) == string(stale) {
		t.Fatal("fixture helper is not stale", err)
	}
	stage.Old.Close()
	stage.Image.Close()
	connectCopies := func() []string {
		matches, err := filepath.Glob(filepath.Join(root, "*.connect-*.tmp"))
		if err != nil {
			t.Fatal(err)
		}
		return matches
	}
	signed, stagesChecked := false, 0
	previous := agentImageSigner
	agentImageSigner = func(held *os.File) (string, bool) {
		if strings.Contains(filepath.Base(held.Name()), ".connect-") {
			stagesChecked++
			// The signature is read while no handle can write the stage.
			if w, err := os.OpenFile(filepath.Join(root, filepath.Base(held.Name())), os.O_WRONLY, 0); err == nil {
				w.Close()
				t.Error("stage writable during its signature check")
			}
			return "OA", signed
		}
		return "OA", true
	}
	t.Cleanup(func() { agentImageSigner = previous })

	held, err := holdAgentImageForReview(t.Context(), root, AgentCodex)
	if err != nil {
		t.Fatal(err)
	}
	if image, err := currentAgentImageForReview(t.Context(), root, AgentCodex, held, stage.Source); err == nil || image != nil {
		t.Fatal("unsigned replacement reached review")
	}
	if now, _ := os.ReadFile(target); string(now) != string(stale) {
		t.Fatal("refused replacement changed the helper")
	}
	if left := connectCopies(); len(left) != 0 {
		t.Fatal("refused copy left behind", left)
	}

	// A copy an interrupted Connect left at the stage name gives way.
	sum := sha256.Sum256(shipped)
	leftover := filepath.Join(root, agentImageName(AgentCodex)+".connect-"+hex.EncodeToString(sum[:8])+".tmp")
	if err := os.WriteFile(leftover, []byte("interrupted copy"), 0600); err != nil {
		t.Fatal(err)
	}
	signed = true
	held, err = holdAgentImageForReview(t.Context(), root, AgentCodex)
	if err != nil {
		t.Fatal(err)
	}
	image, err := currentAgentImageForReview(t.Context(), root, AgentCodex, held, stage.Source)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameInstalledAgentImage(t.Context(), image, stage.Source); err != nil {
		t.Fatal(err)
	}
	if left := connectCopies(); len(left) != 0 || stagesChecked != 2 {
		t.Fatal("copies left", left, "stage checks", stagesChecked)
	}
	again, err := currentAgentImageForReview(t.Context(), root, AgentCodex, image, stage.Source)
	if err != nil || again.FileKey() != image.FileKey() {
		t.Fatal("current helper was replaced again", err)
	}
	again.Close()
}

func TestConnectReviewKeepsUpdateBackupsAndAnotherConnectsStage(t *testing.T) {
	stage := batchImageFixtureAt(t, "", AgentClaude)
	root := filepath.Dir(stage.Old.Program())
	stage.Old.Close()
	stage.Image.Close()
	previous := agentImageSigner
	agentImageSigner = func(*os.File) (string, bool) { return "OA", true }
	t.Cleanup(func() { agentImageSigner = previous })

	// An earlier update's resumable stage and the backup its Undo restores.
	kept := map[string]string{}
	for _, suffix := range []string{".0123.tmp", ".0123.tmp.previous"} {
		path := filepath.Join(root, agentImageName(AgentClaude)+suffix)
		kept[path] = "update copy " + suffix
		if err := os.WriteFile(path, []byte(kept[path]), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Another Connect holds the lock and its copy sits at the stage name.
	shipped, err := os.ReadFile(stage.Source.Program())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(shipped)
	other := filepath.Join(root, agentImageName(AgentClaude)+".connect-"+hex.EncodeToString(sum[:8])+".tmp")
	if err := os.WriteFile(other, []byte("another Connect's copy"), 0600); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockConnectStage(t.Context(), root, AgentClaude)
	if err != nil {
		t.Fatal(err)
	}
	held, err := holdAgentImageForReview(t.Context(), root, AgentClaude)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		image *AgentImage
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		image, err := currentAgentImageForReview(t.Context(), root, AgentClaude, held, stage.Source)
		done <- outcome{image, err}
	}()
	time.Sleep(50 * time.Millisecond)
	if now, err := os.ReadFile(other); err != nil || string(now) != "another Connect's copy" {
		t.Fatal("Connect touched another Connect's copy while it held the lock", err)
	}
	select {
	case got := <-done:
		t.Fatal("Connect ran while another Connect held the lock", got.err)
	default:
	}
	unlock()
	var got outcome
	select {
	case got = <-done:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.image.Close()
	if err := sameInstalledAgentImage(t.Context(), got.image, stage.Source); err != nil {
		t.Fatal(err)
	}
	for path, want := range kept {
		if now, err := os.ReadFile(path); err != nil || string(now) != want {
			t.Fatal("Connect removed an update copy", path, err)
		}
	}
	if backups, _ := filepath.Glob(filepath.Join(root, ".oa-helper-old-*")); len(backups) != 1 {
		t.Fatal("old helper backup", backups)
	}
}
