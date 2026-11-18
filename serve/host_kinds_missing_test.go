package main

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	router "github.com/openabstractions/abstraction-router/go"
)

// A runtime with no host-kinds.json beside it logs one line and routes no
// declared local host.
func TestAMissingHostKindsFileRoutesNoDeclaredHost(t *testing.T) {
	var logged bytes.Buffer
	saved, savedPath := slog.Default(), hostKindsPath
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	missing := filepath.Join(t.TempDir(), router.HostKindsFile)
	hostKindsPath = func() string { return missing }
	t.Cleanup(func() {
		slog.SetDefault(saved)
		hostKindsPath = savedPath
		if err := router.LoadHostKinds(hostKindsPath()); err != nil {
			t.Error(err)
		}
	})
	loadHostKinds()
	if n := strings.Count(logged.String(), "no host kinds"); n != 1 {
		t.Fatalf("log %q", logged.String())
	}
	env := router.ProbeEnv{GOOS: "linux", Getenv: func(name string) string {
		if name == "OLLAMA_HOST" {
			return "127.0.0.1:9999"
		}
		return ""
	}}
	if hosts := router.Declared(env); len(hosts) != 0 {
		t.Fatalf("declared hosts without a catalogue: %+v", hosts)
	}
	if _, err := router.NewLocal("ollama", "http://127.0.0.1:9999"); err == nil {
		t.Fatal("a kind was built without a catalogue")
	}
}
