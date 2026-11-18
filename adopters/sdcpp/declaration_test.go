package sdcpp

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	"github.com/openabstractions/abstraction-provider-modelhost/go/host"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
)

// packageDeclaration is the package's declaration.json: the picture server
// facet modelhost-media as `declare --media-package` writes it, and the video
// facet modelhost-video, each with the program relative to the package root,
// the leading words alone and no model. The person's words follow these in
// the registration.
func packageDeclaration(t *testing.T) []byte {
	t.Helper()
	pictures := registration.ProviderFacet{Name: "modelhost-media", Endpoint: "modelhost-media",
		Arguments:  []string{"serve", "--media-package", "--endpoint", "modelhost-media"},
		Activation: registration.ActivationOnDemand, Resources: []string{host.DefaultResource},
		Services: []string{"abstraction.inference/image@1", "abstraction.storage/content-reader@1"}}
	video := registration.ProviderFacet{Name: "modelhost-video", Endpoint: "modelhost-video",
		Arguments:  []string{"serve", "--endpoint", "{endpoint}"},
		Activation: registration.ActivationOnDemand, Resources: []string{host.DefaultResource},
		Services: []string{"abstraction.inference/video@1"}}
	var spec registration.RegistrationSpec
	for _, facet := range []registration.ProviderFacet{pictures, video} {
		one, err := declaration.Build("sdcpp-provider.exe", facet, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		spec.Program = one.Program
		spec.Providers = append(spec.Providers, one.Providers...)
	}
	return registration.EncodeRegistrationSpec(&spec)
}

// packageOffers are the reviewed sd.cpp sets as offers, the picture set
// first and the recommended video set first among the video sets, each with
// its title, files, sources, licence and measured times.
func packageOffers() []byte {
	var offers registration.ModelOffers
	sets := slices.Clone(ModelSets)
	slices.SortStableFunc(sets, func(a, b reviewed.ModelSet) int {
		return cmp.Or(strings.Compare(a.Modality, b.Modality), cmp.Compare(videoRank(a), videoRank(b)))
	})
	for _, set := range sets {
		offer := registration.ModelOffer{Model: set.Name, Title: set.DisplayTitle(), Engine: "sdcpp", Modalities: []string{set.Modality}}
		if set.PeakBytes > 0 {
			peak := set.PeakBytes
			offer.Resources = &registration.OfferResources{Peak: &peak}
		}
		for _, run := range set.Timings {
			offer.Timings = append(offer.Timings, registration.OfferTiming{Size: fmt.Sprintf("%dx%d", run.Width, run.Height),
				Frames: int32(run.Frames), Seconds: run.Seconds})
		}
		// A picture set's preset reaches its engine as the offer's
		// options, {option:steps} and {option:cfg-scale} of the manifest.
		if set.Modality == router.ProfileImage && set.Preset.Steps > 0 {
			offer.Options = append(offer.Options, registration.OfferOption{Name: "steps", Values: []string{fmt.Sprint(set.Preset.Steps)}},
				registration.OfferOption{Name: "cfg-scale", Values: []string{strconv.FormatFloat(set.Preset.TxtCfg, 'g', -1, 64)}})
		}
		if set.UsePolicy.Name != "" {
			offer.Terms, offer.LicenseURL = set.UsePolicy.Name, set.UsePolicy.URL
		}
		for _, f := range set.Files {
			// The offer fetches the encoder the package converts its own from.
			if f.Name == LTXGemmaQ8.Name {
				f = LTXGemmaBF16
			}
			if offer.License == "" {
				offer.License = f.License
			}
			file := registration.OfferFile{Role: reviewed.PackagePart(f.Role), Name: f.Name, Path: f.Name,
				Artifact: request.Artifact{Digest: "sha256:" + f.SHA256, Size: f.Size}}
			if f.Source != "" {
				file.Sources = []request.Source{{Scheme: "https", Locator: f.Source}}
			}
			offer.Files = append(offer.Files, file)
		}
		offers.Offers = append(offers.Offers, offer)
	}
	return registration.EncodeModelOffers(&offers)
}

// videoRank puts LTX-2.5, the recommended video set, before the others.
func videoRank(set reviewed.ModelSet) int {
	if set.Name == LTX25.Name {
		return 0
	}
	return 1
}

// golden compares a package file with want; OA_WRITE_DECLARATION=1 writes it.
func golden(t *testing.T, name string, want []byte) []byte {
	t.Helper()
	path := filepath.Join("manifest", name)
	if os.Getenv("OA_WRITE_DECLARATION") == "1" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the reviewed data; run with OA_WRITE_DECLARATION=1:\n%s", path, want)
	}
	return got
}

// The package's declaration.json is the picture server facet modelhostd
// declares under modelhost-media, so the package takes that registration
// over with the person's words after its own line, and modelhost-video,
// which takes the video words of an earlier model host line.
func TestPackageDeclarationIsThePictureServerFacet(t *testing.T) {
	spec, err := registration.DecodeRegistrationSpec(golden(t, "declaration.json", packageDeclaration(t)))
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Providers) != 2 || spec.Providers[0].Name != "modelhost-media" || spec.Providers[1].Name != "modelhost-video" {
		t.Fatalf("declaration: %+v", spec)
	}
}

// models.json offers every reviewed set by its name, title and licence:
// the earlier video sets and the picture set. A lease adds the files itself,
// and no offer states them as its base.
func TestPackageOffersEverySet(t *testing.T) {
	offers, err := registration.DecodeModelOffers(golden(t, "models.json", packageOffers()))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fastwan2.2-ti2v-5b", "hummingbird-xt-i2v", "ltx-2.5", "user.Z-Image-Turbo"} {
		i := slices.IndexFunc(offers.Offers, func(o registration.ModelOffer) bool { return o.Model == name })
		if i < 0 {
			t.Fatalf("models.json does not offer %s", name)
		}
		set, _ := ModelSetNamed(name)
		if o := offers.Offers[i]; o.Title != set.DisplayTitle() || o.Resources != nil && o.Resources.Base != nil || o.License == "" {
			t.Fatalf("offer %s: %+v", name, o)
		}
	}
	if offers.Offers[0].Modalities[0] != "image" {
		t.Fatalf("the picture set is not the first offer: %s", offers.Offers[0].Model)
	}
}

// Z-Image-Turbo's offer carries its preset, nine steps at guidance 1, as
// options the manifest's {option:steps} and {option:cfg-scale} words give
// the engine: without them sd.cpp runs its defaults, twenty steps at
// guidance 7 with an unconditioned pass each step.
func TestPictureOfferCarriesItsPreset(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("manifest", "models.json"))
	if err != nil {
		t.Fatal(err)
	}
	offers, err := registration.DecodeModelOffers(raw)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(offers.Offers, func(o registration.ModelOffer) bool { return o.Model == zImageTurbo.Name })
	if i < 0 {
		t.Fatal("models.json offers no Z-Image-Turbo")
	}
	got := map[string]string{}
	for _, o := range offers.Offers[i].Options {
		got[o.Name] = strings.Join(o.Values, ",")
	}
	if got["steps"] != "9" || got["cfg-scale"] != "1" {
		t.Fatalf("Z-Image-Turbo's options: %v", got)
	}
	manifest := string(Manifest())
	for _, word := range []string{`"{option:steps}"`, `"{option:cfg-scale}"`} {
		if !strings.Contains(manifest, word) {
			t.Errorf("the manifest gives the engine no %s", word)
		}
	}
}
