package main

import (
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// The Device page names a card holder by its registration: a ComfyUI that
// holds the card through its venv's python.exe reads as comfyui, the name
// it registered, and never as Python (P-J3a; ruling 2026-11-24 item 44.3).
func TestDeviceHolderVenvPythonReadsAsItsRegistration(t *testing.T) {
	program := filepath.Join(t.TempDir(), "ComfyUI", "venv", "Scripts", "python.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("venv interpreter copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	comfyui := fwire.ApplicationEntry{Scope: fwire.ScopeLocal,
		Descriptor: fwire.ApplicationDescriptor{Name: "comfyui", Program: program}}
	resources := []cardResourceState{{Holders: []cardHolder{{Program: program, Lease: "card-1", Amount: 8 << 30}}}}
	if got := titleHolders(resources, newProgramTitler([]fwire.ApplicationEntry{comfyui}))[program]; got != "comfyui" {
		t.Fatalf("the venv python.exe holder reads %q, want its registration comfyui", got)
	}
}
