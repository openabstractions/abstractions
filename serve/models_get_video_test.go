package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// sdcppPackageRoots is an engines folder holding the stable-diffusion.cpp
// package root as its installer places it: oa-engine.json and models.json.
func sdcppPackageRoots(t *testing.T) []product.InstalledPackage {
	t.Helper()
	engines := t.TempDir()
	root := filepath.Join(engines, "sdcpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"oa-engine.json", "models.json"} {
		raw, err := os.ReadFile(filepath.Join("..", "adopters", "sdcpp", "manifest", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	roots := product.PackageRootsIn(engines)
	if len(roots) != 1 {
		t.Fatalf("package roots %+v", roots)
	}
	return roots
}

// sdcppOffer is the stable-diffusion.cpp package's offer of model, and
// installedVideoOffer reads that package as the installed one until the
// test ends.
func sdcppOffer(t *testing.T, model string) registration.ModelOffer {
	t.Helper()
	roots := sdcppPackageRoots(t)
	prior := installedVideoOffer
	t.Cleanup(func() { installedVideoOffer = prior })
	installedVideoOffer = func(name string) (registration.ModelOffer, string, bool) {
		for _, offer := range roots[0].Models.Offers {
			if offer.Model == name {
				return offer, roots[0].Name, true
			}
		}
		return registration.ModelOffer{}, "", false
	}
	offer, _, ok := installedVideoOffer(model)
	if !ok {
		t.Fatalf("the package offers no %q", model)
	}
	return offer
}

// --get downloads every file of the installed package's video offer by its
// SHA-256 from its publisher's https source and no engine; a source carries
// the named credential when its host is one of the credential's scope
// hosts, and the flags are refused outside --get.
func TestGetVideoDownloadsEveryFileOfTheInstalledOffer(t *testing.T) {
	var ltx registration.ModelOffer
	for _, offer := range sdcppPackageRoots(t)[0].Models.Offers {
		if offer.Model == "ltx-2.5" {
			ltx = offer
		}
	}
	files := offerFiles(ltx)
	if len(files) == 0 || len(files) != len(ltx.Files) {
		t.Fatalf("files %+v", files)
	}
	for _, f := range files {
		if !strings.HasPrefix(f.url, "https://") || len(f.sha256) != 64 || f.size <= 0 || f.name == "" {
			t.Fatalf("%+v is not a pinned https download", f)
		}
	}
	// The offer lists the publisher's BF16 encoder; the Q8_0 copy is the
	// provider's own and no download.
	encoders := 0
	for _, f := range files {
		if f.name == "gemma4-12b-with-proj-ltx-2.5-Q8_0.gguf" {
			t.Fatal("--get fetches the provider's own Q8_0 copy")
		}
		if f.name == "gemma4-12b-with-proj-ltx-2.5-bf16.safetensors" && f.sha256 == "ef7243612fdae7a75cb4d5cee9433e81380675fb6c213bd98ae74a9cd16561d1" && f.size == 26263858182 {
			encoders++
		}
	}
	if encoders != 1 {
		t.Fatalf("--get fetches the BF16 encoder %d times", encoders)
	}
	rides := credentialRides("hf", []string{"HuggingFace.co."})
	for _, f := range ltx.Files {
		if got := rides(f.Sources[0].Locator); got != "hf" {
			t.Fatalf("the credential scoped to huggingface.co does not ride %s: %q", f.Sources[0].Locator, got)
		}
	}
	for _, other := range []string{"https://github.com/leejet/stable-diffusion.cpp/releases/x.zip", "https://huggingface.co.example.net/a", "http://huggingface.co/a", "https://cdn-lfs.huggingface.co/a"} {
		if got := rides(other); got != "" {
			t.Fatalf("the credential scoped to huggingface.co rides %s", other)
		}
	}
	for _, args := range [][]string{{"--get"}, {"--get", "--video-model", "ltx-2.5", "--video-engine", `C:\sd\sd-server.exe`}, {"--get", "--video-model", "ltx-2.5", "--video-kind", "sdcpp"},
		{"--video-model", "ltx-2.5", "--credential", "hf"}, {"--get", "--video-model", "ltx-2.5", "--credential", "bad name"}} {
		err := modelsHostCommand("models host", args, io.Discard, io.Discard)
		if runtime.GOOS == "windows" || nativeProviderLimit == "" {
			assertExit(t, err, oasetup.ExitUsage, strings.Join(args, " "))
		}
	}
}

func TestCredentialRidesNoHostWithAByteAboveASCII(t *testing.T) {
	rides := credentialRides("hf", []string{"huggingface.co"})
	for _, source := range []string{"https://hugg\u0130ngface.co/a", "https://huggingface.\u212Ao/a", "https://huggingfac\u00e9.co/a"} {
		if got := rides(source); got != "" {
			t.Fatalf("the credential scoped to huggingface.co rides %q", source)
		}
	}
	if got := rides("https://huggingface.co/a"); got != "hf" {
		t.Fatalf("the credential does not ride its own host: %q", got)
	}
	if got := rides("https://huggingface.co:443/a"); got != "hf" {
		t.Fatalf("the credential does not ride its own host on the https port: %q", got)
	}
	if got := rides("https://huggingface.co:8443/a"); got != "" {
		t.Fatalf("the credential saved without a port rides another port: %q", got)
	}
}

// A set the computer already serves fetches none of its missing files, and
// works with no network; a set not served fetches each missing file once.
func TestGetVideoFetchesNothingForASetAlreadyServed(t *testing.T) {
	folder := t.TempDir()
	files := []pinnedFile{{url: "https://huggingface.co/a/encoder-bf16.safetensors", sha256: strings.Repeat("e", 64), name: "encoder-bf16.safetensors", size: 26}}
	var fetched []string
	g := setGetter{fetch: func(f pinnedFile, _, _ string) error {
		fetched = append(fetched, f.name)
		return errors.New("offline")
	}, served: func() bool { return true }, command: "models host", output: io.Discard}
	got, err := g.getFiles(files, folder)
	if err != nil || got || len(fetched) != 0 {
		t.Fatalf("a served set: fetched %v, %v, %v", fetched, got, err)
	}
	g.served = func() bool { return false }
	if _, err := g.getFiles(files, folder); err == nil || len(fetched) != 1 {
		t.Fatalf("a set not served: fetched %v, %v", fetched, err)
	}
}
