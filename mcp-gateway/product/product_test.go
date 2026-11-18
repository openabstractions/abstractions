package product

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSetupInstallPinsReturnsACopy(t *testing.T) {
	pins := SetupInstallPins()
	if len(pins) == 0 {
		t.Fatal("Setup install pin history is empty")
	}
	first := pins[0]
	pins[0] ^= 0xff
	if SetupInstallPins()[0] != first {
		t.Fatal("Setup install pins share the embedded backing array")
	}
}

// Engine titles and captions come from the engine packages' declarations:
// the catalogue's default chat package and each catalog engine's installer
// title and manifest. A 0.9.0 registration named without "-image" keeps its
// picture engine's standing.
func TestEngineTitlesComeFromPackageDeclarations(t *testing.T) {
	want := map[string]string{ModelHost: "llama.cpp"}
	for id, installer := range engineInstallers {
		if manifest, ok := enginePackagesCatalog[id]; ok {
			want[manifest.Name] = installer.Title
		}
	}
	for provider, title := range want {
		if got, ok := EngineTitle(provider); !ok || got != title {
			t.Errorf("EngineTitle(%q) = %q, %v; want %q", provider, got, ok, title)
		}
	}
	if got, ok := EngineTitle("my-provider"); ok || got != "" {
		t.Errorf("EngineTitle(my-provider) = %q, %v", got, ok)
	}
	if got, ok := EngineTitle("pytorch", "", "Diffusers"); !ok || got != "Diffusers" {
		t.Errorf("EngineTitle(pytorch, Diffusers) = %q, %v", got, ok)
	}
	if _, caption, _ := EnginePresentation(Diffusers); caption != "Pictures" {
		t.Errorf("the picture engine's caption is %q", caption)
	}
	if !isPictureEngine(DiffusersModelsHost) || EngineRank(DiffusersModelsHost) == EngineRank("my-provider") {
		t.Error("a 0.9.0 pytorch registration lost its picture engine standing")
	}
	titles := EngineTitles()
	titles[ModelHost] = "changed"
	if got, _ := EngineTitle(ModelHost); got != "llama.cpp" {
		t.Fatal("EngineTitles returned the package's own map")
	}
}

func TestModelTitlesKeepsSeparatePresentationAudiences(t *testing.T) {
	engines, resources := ModelTitles()
	if engines["pytorchd"] != "Diffusers Image" || engines["hf"] != "" || resources["hf"] != "Hugging Face" ||
		resources["modelhost"] != "llama.cpp" || resources["lm-studio"] != "" {
		t.Fatalf("unexpected model titles: engines %v, resources %v", engines, resources)
	}
	engines["pytorchd"], resources["hf"] = "changed", "changed"
	againEngines, againResources := ModelTitles()
	if againEngines["pytorchd"] != "Diffusers Image" || againResources["hf"] != "Hugging Face" {
		t.Fatal("ModelTitles returned shared maps")
	}
}

func TestEnginePresentationUsesSpecificCaptionsOnlyWhereDeclared(t *testing.T) {
	for provider, want := range map[string]string{
		ModelHost:        "Chat and embeddings",
		Diffusers:        "Pictures",
		"lemonade-image": "Pictures, transcription and speech",
	} {
		title, caption, ok := EnginePresentation(provider)
		expectedTitle, _ := EngineTitle(provider)
		if !ok || title != expectedTitle || caption != want {
			t.Errorf("EnginePresentation(%q) = %q, %q, %v; want %q, %q, true", provider, title, caption, ok, expectedTitle, want)
		}
	}
	if _, _, ok := EnginePresentation(DiffusersModelsHost); ok {
		t.Errorf("EnginePresentation(%q) has a row of its own", DiffusersModelsHost)
	}
	if title, caption, ok := EnginePresentation("my-provider"); title != "" || caption != "" || ok {
		t.Errorf("unknown provider got %q, %q, %v", title, caption, ok)
	}
}

// Setup lists llama.cpp first, then the picture engines by their installed
// package's build for this system, the rank serve asks them in: the
// Diffusers build names this PC's graphics family, a processor build of the
// same package comes after it, an engine with no installed package after
// that, and any other provider last.
func TestEngineRankListsChatThenPicturesByBuild(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the package builds name windows x64")
	}
	if runtime.GOARCH != "amd64" {
		t.Skip("the package builds name windows x64")
	}
	tools := t.TempDir()
	stage := func(dir, provider, backend string) {
		root := filepath.Join(tools, "engines", dir)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		source := filepath.Join("testdata", "picture-package")
		raw, err := os.ReadFile(filepath.Join(source, "oa-engine.json"))
		if err != nil {
			t.Fatal(err)
		}
		if backend != "hip" {
			raw = bytes.Replace(raw, []byte(`"hip"`), []byte(`"`+backend+`"`), 1)
			raw = bytes.Replace(raw, []byte(`"gfx1151"`), []byte(`"x86-64"`), 1)
		}
		if err := os.WriteFile(filepath.Join(root, "oa-engine.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		declaration, err := os.ReadFile(filepath.Join(source, "declaration.json"))
		if err != nil {
			t.Fatal(err)
		}
		declaration = bytes.ReplaceAll(declaration, []byte(`"pytorch-image"`), []byte(`"`+provider+`"`))
		if err := os.WriteFile(filepath.Join(root, "declaration.json"), declaration, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stage("pt", Diffusers, "hip")
	// A second picture engine with a processor build, known by its installed package.
	stage("cpu", "cpu-pictures", "cpu")
	savedFolders, savedFamilies := packageTitleFolders, machineFamilies
	packageTitleFolders = func() []string { return []string{tools} }
	machineFamilies = func() []string { return []string{"gfx1151"} }
	t.Cleanup(func() { packageTitleFolders, machineFamilies = savedFolders, savedFamilies })

	order := []string{ModelHost, Diffusers, "cpu-pictures", "lemonade-image", "my-provider"}
	for i := 1; i < len(order); i++ {
		if EngineRank(order[i-1]) >= EngineRank(order[i]) {
			t.Fatalf("EngineRank(%q) = %d is not before EngineRank(%q) = %d", order[i-1], EngineRank(order[i-1]), order[i], EngineRank(order[i]))
		}
	}
	if EngineRank("my-provider") != EngineRank("another") {
		t.Fatal("unknown providers rank alike")
	}
}
