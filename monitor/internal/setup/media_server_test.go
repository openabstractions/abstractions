package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
)

// linkingTransfer completes every download at once and links its bytes at
// the destination, the job service's hard link.
type linkingTransfer struct {
	Transfer
	bytes map[string][]byte
}

func (linkingTransfer) Reserve(_ context.Context, _ PinnedDownload, key string) (WorkIdentity, error) {
	return WorkIdentity{Key: key}, nil
}

func (linkingTransfer) Observe(context.Context, WorkIdentity) (TransferObservation, error) {
	return TransferObservation{State: jobapi.WorkStateComplete.String()}, nil
}

func (linkingTransfer) Copy(context.Context, WorkIdentity, io.Writer) (int64, error) {
	return 0, errors.New("no copy")
}

func (t linkingTransfer) Link(_ context.Context, _ WorkIdentity, dest string) (jobapi.LinkOutcome, error) {
	return jobapi.LinkOutcomeLinked, os.WriteFile(dest, t.bytes[filepath.Base(dest)], 0o600)
}

// The picture server's Setup installs the bundled package, places the set's
// files in OA's picture store through download jobs and declares the server
// for the set's manifest id, each part's file beside it.
func TestMediaServerSetupDeclaresTheSetManifest(t *testing.T) {
	pin, err := modelhost.MediaPin(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	tools := t.TempDir()
	program := filepath.Join(tools, "modelhostd.exe")
	set := modelhost.ModelSet{Name: "test-picture", Modality: router.ProfileImage}
	contents := map[string][]byte{}
	for _, f := range []struct{ name, role string }{{"t.safetensors", modelhost.RoleDiffusionModel}, {"e.safetensors", modelhost.RoleLLM}, {"v.safetensors", modelhost.RoleVAE}} {
		data := []byte("bytes of " + f.name)
		sum := sha256.Sum256(data)
		contents[f.name] = data
		set.Files = append(set.Files, modelhost.VideoModelFile{Name: f.name, Role: f.role, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Source: "https://example.invalid/" + f.name})
	}
	var ran [][]string
	var registered []byte
	m := MediaServer{Set: set, ModelHost: program, State: t.TempDir(), Root: t.TempDir(), Transfer: linkingTransfer{bytes: contents},
		Run: func(_ context.Context, args ...string) ([]byte, error) {
			ran = append(ran, args)
			return []byte("spec"), nil
		},
		Register:  func(_ context.Context, spec []byte) error { registered = spec; return nil },
		Inventory: listedPictureStore{name: set.Name, id: "sha256:" + strings.Repeat("7", 64)}}
	if err := m.Setup(context.Background()); !errors.Is(err, ErrMediaBundleMissing) {
		t.Fatalf("without the bundle: %v", err)
	}
	bundle := modelhost.LocalCopy(tools, modelhost.OAMediaPackage, pin.Archive)
	if err := os.MkdirAll(filepath.Dir(bundle), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 2 || !slices.Equal(ran[0], []string{"engine", "install", "--media-package", "--archive", bundle, "--state", m.State}) {
		t.Fatalf("modelhostd ran %q", ran)
	}
	id := "sha256:" + strings.Repeat("7", 64)
	declare := strings.Join(ran[1], " ")
	if !strings.Contains(declare, "declare --media-package --endpoint modelhost-media --model test-picture") ||
		!strings.Contains(declare, "--set "+id) || !strings.Contains(declare, "--part diffusion_model="+filepath.Join(m.Root, "sd", "test-picture", "t.safetensors")) ||
		!strings.Contains(declare, "--part text_encoder=") || string(registered) != "spec" {
		t.Fatalf("declare %q, registered %q", declare, registered)
	}
	for _, f := range set.Files {
		got, err := os.ReadFile(filepath.Join(m.Root, "sd", set.Name, f.Name))
		if err != nil || string(got) != string(contents[f.Name]) {
			t.Fatalf("%s placed as %q: %v", f.Name, got, err)
		}
	}
	if files, _ := mediaCatalogue(set); files[0].Role != "weights" || files[1].Role != "text_encoder" || files[2].Role != "vae" {
		t.Fatalf("catalogue roles %+v", files)
	}
}

// noTransfer fails any download: an adopted set needs none.
type noTransfer struct{ Transfer }

func (noTransfer) Reserve(context.Context, PinnedDownload, string) (WorkIdentity, error) {
	return WorkIdentity{}, errors.New("a download was started")
}

// A set an earlier models install placed is adopted into OA's picture store
// by a second name for each proven file, with no download and no copy.
func TestMediaServerAdoptsASetPlacedEarlier(t *testing.T) {
	pin, err := modelhost.MediaPin(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	tools, placedDir, state := t.TempDir(), t.TempDir(), t.TempDir()
	set := modelhost.ModelSet{Name: "earlier-picture", Modality: router.ProfileImage}
	for _, f := range []struct{ name, role string }{{"t.safetensors", modelhost.RoleDiffusionModel}, {"e.safetensors", modelhost.RoleLLM}, {"v.safetensors", modelhost.RoleVAE}} {
		data := []byte("placed " + f.name)
		sum := sha256.Sum256(data)
		if err := os.WriteFile(filepath.Join(placedDir, f.name), data, 0o600); err != nil {
			t.Fatal(err)
		}
		set.Files = append(set.Files, modelhost.VideoModelFile{Name: f.name, Role: f.role, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Source: "https://example.invalid/" + f.name})
	}
	if _, err := modelhost.PlaceVideoModels(context.Background(), set, []modelhost.ModelSearch{modelhost.FolderSearch(placedDir)}, modelhost.VideoModelPlaces(state, set)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(modelhost.LocalCopy(tools, modelhost.OAMediaPackage, pin.Archive)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelhost.LocalCopy(tools, modelhost.OAMediaPackage, pin.Archive), []byte("zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := MediaServer{Set: set, ModelHost: filepath.Join(tools, "modelhostd.exe"), State: state, Root: t.TempDir(), Transfer: noTransfer{},
		Run:       func(context.Context, ...string) ([]byte, error) { return []byte("spec"), nil },
		Register:  func(context.Context, []byte) error { return nil },
		Held:      func(PinnedDownload) bool { return false },
		Inventory: listedPictureStore{name: set.Name, id: "sha256:" + strings.Repeat("7", 64)}}
	if err := m.Setup(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, f := range set.Files {
		stored, err := os.Stat(filepath.Join(m.Root, "sd", set.Name, f.Name))
		if err != nil {
			t.Fatal(err)
		}
		placed, _ := os.Stat(filepath.Join(placedDir, f.Name))
		if !os.SameFile(stored, placed) {
			t.Fatalf("%s was not adopted as a second name of the placed file", f.Name)
		}
	}
}

// listedPictureStore is a picture store whose listing holds one complete set.
type listedPictureStore struct{ name, id string }

func (s listedPictureStore) ListStore(_ context.Context, store, _ string, _ int64) (content.InventoryPage, error) {
	return content.InventoryPage{Outcome: content.InventoryOutcomePage, Complete: true, Cursor: "1",
		Stores: []content.Store{{Name: store, Present: true}},
		Manifests: []content.ManifestHolders{{Manifest: content.Manifest{ID: s.id,
			Names: []content.Name{{Scheme: storeconfig.SetupPictureStore, Name: s.name}}}}}}, nil
}
