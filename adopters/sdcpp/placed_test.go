package sdcpp

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
)

// A picture set an earlier install placed in the model host's state folder
// is served where it lies: the places record (models-SET.places, one
// "file<TAB>path<TAB>owners" line per file, as `modelhostd models place`
// wrote it under <models root>\sd\<set>\) names each file, the files are
// proved against the record of the placing (models-SET.files) when there is
// one, and each part comes back under its engine part role.
func TestPlacedPictureSetIsServedWhereItLies(t *testing.T) {
	base := t.TempDir()
	state := filepath.Join(base, "providers", "modelhost")
	folder := filepath.Join(base, "OA-models", "sd", "user.Fixture-Image")
	for _, dir := range []string{state, folder} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	set := reviewed.ModelSet{Name: "user.Fixture-Image", Modality: router.ProfileImage, Review: "fixture"}
	var lines strings.Builder
	for i, role := range []string{reviewed.RoleDiffusionModel, reviewed.RoleLLM, reviewed.RoleVAE} {
		name := []string{"diffusion.safetensors", "encoder.safetensors", "ae.safetensors"}[i]
		data := []byte(strings.Repeat(name, 100))
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		set.Files = append(set.Files, reviewed.VideoModelFile{Name: name, Role: role, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		lines.WriteString(name + "\t" + path + "\tS-1-5-18,S-1-5-32-544;account\n")
	}
	saved := pictureSets
	pictureSets = func() []reviewed.ModelSet { return []reviewed.ModelSet{set} }
	t.Cleanup(func() { pictureSets = saved })

	if _, _, err := placedPictureSet(t.Context(), state, ""); err == nil {
		t.Fatal("a state folder with no places record served a set")
	}
	if err := os.WriteFile(reviewed.VideoModelPlaces(state, set), []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	name, parts, err := placedPictureSet(t.Context(), state, "")
	if err != nil {
		t.Fatal(err)
	}
	if name != set.Name {
		t.Fatalf("served %q, want %q", name, set.Name)
	}
	for _, f := range set.Files {
		if got := parts[reviewed.PackagePart(f.Role)]; got != filepath.Join(folder, f.Name) {
			t.Fatalf("part %s is %q", reviewed.PackagePart(f.Role), got)
		}
	}
	if _, _, err := placedPictureSet(t.Context(), state, set.Name); err != nil {
		t.Fatalf("the second start: %v", err)
	}
	if _, _, err := placedPictureSet(t.Context(), state, "user.Other"); err == nil {
		t.Fatal("a set never placed was served")
	}
	// A file whose bytes changed after the placing is not served.
	if err := os.WriteFile(filepath.Join(folder, set.Files[2].Name), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := placedPictureSet(t.Context(), state, ""); err == nil {
		t.Fatal("a changed file was served")
	}
}
