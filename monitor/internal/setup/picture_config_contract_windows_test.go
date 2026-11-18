//go:build windows

package setup

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

func TestPictureConfigWriteFollowsSetupAccountJunction(t *testing.T) {
	root := t.TempDir()
	target := t.TempDir()
	link := filepath.Join(root, "setup-link")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("temporary Setup junction: %v %s", err, output)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil {
			t.Error(err)
		}
	})
	want := []byte("{\"extra_roots\":[]}\n")
	if err := writePictureStoreConfig(t.Context(), pictureStoreConfig(Home{Config: link}), want); err != nil {
		t.Fatalf("writing through the Setup junction: %v", err)
	}
	path := pictureStoreConfig(Home{Config: target})
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("configuration at the junction target got %q, error %v", got, err)
	}
}

// TestRepairPictureCatalogueForRuntimeRestart is invoked by the runtime
// test only after a real inventoryd refused the invalid catalogue.
func TestRepairPictureCatalogueForRuntimeRestart(t *testing.T) {
	want := os.Getenv("OA_TEST_REPAIR_PICTURE_CATALOGUE")
	if want == "" {
		t.Skip("run the isolated runtime restart test to exercise this child")
	}
	home, err := CurrentHome()
	if err != nil || testPerson == "" || !identity.Inside(home.Config, testPerson) || !identity.Inside(home.Data, testPerson) {
		t.Fatalf("the Setup repair child must use the test account folder: %v", err)
	}
	file := pictureStoreConfig(home)
	if file != want {
		t.Fatal("the runtime and the Setup child must select the same configuration file")
	}
	old, err := os.ReadFile(file)
	if err != nil || string(old) != "{" {
		t.Fatalf("the Setup repair child did not receive its invalid catalogue: %v", err)
	}
	root := pictureStoreRoot(home)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := refreshPictureStoreConfig(t.Context(), home)
	if err != nil || got != file {
		t.Fatalf("Setup did not repair its fixed catalogue: %v", err)
	}
	repaired, err := localsource.LoadConfig(got)
	if err != nil || len(repaired.ExtraRoots) != 1 || repaired.ExtraRoots[0].Store != localsource.SetupPictureStore || repaired.ExtraRoots[0].Path != resolved {
		t.Fatalf("Setup repair did not restore the picture root: %v", err)
	}
}
