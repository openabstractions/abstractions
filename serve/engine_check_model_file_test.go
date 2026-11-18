package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// A --model value that names a model file is hosted by the check for the
// provider's first profile: the provider gets --model NAME=STORE/OBJECT and
// the store configuration, and a value that names no file stays a name.
func TestEngineCheckHostsAModelFileItIsGiven(t *testing.T) {
	models := t.TempDir()
	file := filepath.Join(models, "fixture-chat.gguf")
	if err := os.WriteFile(file, append([]byte("GGUF"), make([]byte, 2044)...), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &rootCheck{engineCheck: &engineCheck{scratch: t.TempDir()}}
	held, words, rest, err := r.modelFiles([]string{"chat"}, []string{file, "named-model"})
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].Modality != "chat" || held[0].Model != "fixture-chat" {
		t.Fatalf("hosted %+v", held)
	}
	if !slices.Equal(rest, []string{"named-model"}) {
		t.Fatalf("names left: %v", rest)
	}
	if len(words) != 4 || words[0] != "--model" || !strings.HasPrefix(words[1], "fixture-chat=engine-check-1/") || words[2] != "--config" {
		t.Fatalf("provider words: %v", words)
	}
	if _, err := os.Stat(words[3]); err != nil {
		t.Fatalf("the store configuration: %v", err)
	}
	// The provider's store holds the one file, and nothing else of its
	// folder.
	if err := os.WriteFile(filepath.Join(models, "other.gguf"), []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, words, _, err = r.modelFiles([]string{"chat"}, []string{file}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(words[3])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), strings.ReplaceAll(models, `\`, `\\`)) {
		t.Fatalf("the provider's store is the file's own folder: %s", raw)
	}
	var stores struct {
		ExtraRoots []struct{ Path string } `json:"extra_roots"`
	}
	if err := json.Unmarshal(raw, &stores); err != nil || len(stores.ExtraRoots) != 1 {
		t.Fatalf("stores %s: %v", raw, err)
	}
	if entries, err := os.ReadDir(stores.ExtraRoots[0].Path); err != nil || len(entries) != 1 || entries[0].Name() != "fixture-chat.gguf" {
		t.Fatalf("the provider's store holds %v (%v)", entries, err)
	}
	// A path that names no file is a mistake on the command line.
	missing := filepath.Join(models, "missing.gguf")
	if _, err := parseEngineCheck("engine check", []string{t.TempDir(), "--model", missing}, io.Discard); err == nil {
		t.Fatalf("--model %s was taken as a model name", missing)
	}
}

// A model file the check cannot link is a mistake on the command line,
// with exit code 2, and nothing is copied.
func TestEngineCheckRefusesAModelFileItCannotLink(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fixture-chat.gguf")
	if err := os.WriteFile(file, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "no-such-folder", "fixture-chat.gguf")
	var usage *oasetup.ExitError
	err := hostModelFile(file, to, io.Discard)
	if !errors.As(err, &usage) || usage.Code != oasetup.ExitUsage {
		t.Fatalf("hostModelFile: %v", err)
	}
	// The answer gives the link's own cause: a missing folder is no other
	// drive.
	if strings.Contains(err.Error(), "another drive") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the link into a missing folder: %v", err)
	}
}
