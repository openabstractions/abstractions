package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A server an earlier release saved with kind swarmui, a kind this runtime
// does not know, stays declared as a reason-only host that serves nothing.
// The read reports it once in the log, and every other saved server routes.
func TestASavedSwarmUIServerStopsNothing(t *testing.T) {
	var logged bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	state := t.TempDir()
	hostsPath := filepath.Join(state, "inference", inferenceHostsFile)
	if err := os.MkdirAll(filepath.Dir(hostsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{
  "local": [{"kind":"ollama","base":"http://127.0.0.1:11434","declared_by":"ollama"},
            {"kind":"swarmui","base":"http://127.0.0.1:7801","profiles":["image"],"declared_by":"operator"}]
}
`
	if err := os.WriteFile(hostsPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	report := func(err error) { t.Errorf("reported %v", err) }
	if err := migrateProviderState(state, report); err != nil {
		t.Fatal(err)
	}
	p, err := openFixtureProviders(t, state, false, report)
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, f := range p.hostFiles() {
		declared[f.Declaration.Name] = true
	}
	if !declared["swarmui"] || !declared["ollama"] {
		t.Fatalf("declarations %v", declared)
	}
	for range 2 {
		var routed []string
		for _, h := range p.hostRouterHosts() {
			routed = append(routed, h.Name+"/"+h.DeclaredBy)
		}
		slices.Sort(routed)
		if strings.Join(routed, " ") != "ollama/ollama swarmui/" {
			t.Fatalf("routed hosts %v", routed)
		}
	}
	if n := strings.Count(logged.String(), "kind is gone from this runtime"); n != 1 {
		t.Fatalf("%d log lines for the saved swarmui server:\n%s", n, logged.String())
	}
}
