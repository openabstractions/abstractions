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
	if pictureEngineMissing(folders, "") || pictureEngineMissing(folders, "lemonade-image") ||
		!pictureEngineMissing(folders, DiffusersModelsHost) {
		t.Fatal("the gateway did not distinguish an installed engine from a missing one")
	}
	// Diffusers Image is a package root under tools\engines whose
	// declaration declares both of its names.
	root := filepath.Join(tools, "engines", "pytorch")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if !pictureEngineMissing(folders, Diffusers) {
		t.Fatal("an engines folder with no declaration hid the missing Diffusers Image package")
	}
	if err := os.WriteFile(filepath.Join(root, "declaration.json"),
		[]byte(`{"program":"pytorchd.exe","providers":[{"name":"pytorch-image"},{"name":"pytorch"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if pictureEngineMissing(folders, Diffusers) || pictureEngineMissing(folders, DiffusersModelsHost) {
		t.Fatal("the gateway missed the installed Diffusers Image package root")
	}
	if err := os.WriteFile(filepath.Join(root, "declaration.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pictureEngineMissing(folders, Diffusers) {
		t.Fatal("an unreadable package declaration proved absence")
	}
}
