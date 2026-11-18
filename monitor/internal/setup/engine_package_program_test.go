package setup

import (
	"os"
	"path/filepath"
	"testing"
)

// An engine package installs its provider program in its own root,
// tools\engines\<engine>. Setup reads it there, and runs it from there, so
// a fresh computer with the Diffusers Image package installed counts the
// picture engine as installed.
func TestSetupReadsTheEngineProgramInItsPackageRoot(t *testing.T) {
	tools := filepath.Join(t.TempDir(), "OpenAbstractions", "tools")
	root := filepath.Join(tools, "engines", "pytorch")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	panel := filepath.Join(tools, "Abstraction Panel.exe")
	program := filepath.Join(root, "pytorchd.exe")
	if err := os.WriteFile(program, []byte("inert"), 0o644); err != nil {
		t.Fatal(err)
	}
	if status := engineAdapterPresence(panel, "pytorch", "pytorchd.exe", "Diffusers Image"); !status.Installed || !status.Available {
		t.Fatalf("the package root's program reads as %+v", status)
	}
	if got := installedEngineProgram(tools, "pytorch", "pytorchd.exe"); got != program {
		t.Fatalf("Setup runs %s, want %s", got, program)
	}
	// The picture engine's staged install runs the package's program.
	if rt, ok := stagedRuntimeOf("pytorch-engine"); !ok || rt.pkg != "pytorch" || rt.program != "pytorchd.exe" {
		t.Fatalf("the PyTorch staged runtime reads as %+v %v", rt, ok)
	}
	// A core that carried the program in its tools folder keeps it there.
	if got := installedEngineProgram(tools, "example", "example-provider.exe"); got != filepath.Join(tools, "example-provider.exe") {
		t.Fatalf("Setup runs %s for a program beside the Panel", got)
	}
}
