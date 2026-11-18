package product

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPictureEngineMissingUsesInstalledToolsAndKnownPrograms(t *testing.T) {
	tools := t.TempDir()
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(tools, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	folders := []string{tools}
	if pictureEngineMissing(folders, "") {
		t.Fatal("the gateway claimed no picture engine without a detected core")
	}
	write("openabstractions.exe")
	if !pictureEngineMissing(folders, "") || !pictureEngineMissing(folders, Diffusers) {
		t.Fatal("the gateway missed the absent installed picture engine programs")
	}
	if pictureEngineMissing(folders, ModelHost) || pictureEngineMissing(folders, "unknown") {
		t.Fatal("the gateway diagnosed a program outside the picture-engine roster")
	}
	write("lemonaded.exe")
	if pictureEngineMissing(folders, "") || pictureEngineMissing(folders, Lemonade) ||
		!pictureEngineMissing(folders, DiffusersModelsHost) {
		t.Fatal("the gateway did not distinguish an installed engine from a missing one")
	}
	if err := os.Mkdir(filepath.Join(tools, "pytorchd.exe"), 0o700); err != nil {
		t.Fatal(err)
	}
	if pictureEngineMissing(folders, Diffusers) {
		t.Fatal("the engine probe claimed absence when its path was occupied by a directory")
	}
}
