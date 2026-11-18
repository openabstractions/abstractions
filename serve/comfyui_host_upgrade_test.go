package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A state directory from 0.9.0 whose hosts.json declared ComfyUI as a local
// host starts on this build: the ComfyUI declaration builds no route, the
// router read stays complete, and the other hosts keep their routes.
func TestFormerComfyUIHostDeclarationLeavesTheRouterComplete(t *testing.T) {
	state := t.TempDir()
	hostsPath := filepath.Join(state, "inference", inferenceHostsFile)
	if err := os.MkdirAll(filepath.Dir(hostsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"local": [{"kind":"ollama","base":"http://127.0.0.1:11434","declared_by":"ollama"},
  {"kind":"comfyui","base":"http://127.0.0.1:8188","profiles":["image"],"declared_by":"operator"}]}
`
	if err := os.WriteFile(hostsPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var reports []error
	report := func(err error) { reports = append(reports, err) }
	if err := migrateProviderState(state, report); err != nil {
		t.Fatal(err)
	}
	p, err := openFixtureProviders(t, state, false, report)
	if err != nil {
		t.Fatal(err)
	}
	var evidence providerReadEvidence
	hosts, err := routerHostsObserved(p, &evidence)
	if err != nil {
		t.Fatal(err)
	}
	if evidence.incomplete {
		t.Fatalf("a former ComfyUI declaration left the router read incomplete; reports %v", reports)
	}
	// The former ComfyUI row stays as a reason-only host beside ollama.
	var served, reasons []string
	for _, h := range hosts {
		if h.ReasonOnly {
			reasons = append(reasons, h.Name)
		} else {
			served = append(served, h.Name)
		}
	}
	if strings.Join(served, " ") != "ollama" || strings.Join(reasons, " ") != "comfyui" {
		t.Fatalf("routes %+v", hosts)
	}
}
