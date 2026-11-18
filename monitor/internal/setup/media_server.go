package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"

	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// mediaStage is the folder of OA's picture store the model host's picture
// sets are staged in, one folder per set.
const mediaStage = "sd"

// ErrMediaBundleMissing is an installation that carries no picture package
// bundle beside the model host; pictures route as before.
var ErrMediaBundleMissing = errors.New("the model host's picture package is not installed beside it")

// mediaCatalogue is the picture store's catalogue of set: each file at its
// staged path below the store root with its manifest role, and the set as a
// model made of them.
func mediaCatalogue(set modelhost.ModelSet) ([]storeconfig.PinnedFile, storeconfig.PinnedModel) {
	model := storeconfig.PinnedModel{Name: set.Name}
	var files []storeconfig.PinnedFile
	for _, f := range set.Files {
		p := path.Join(mediaStage, set.Name, f.Name)
		model.Files = append(model.Files, p)
		files = append(files, storeconfig.PinnedFile{Path: p, Size: f.Size, SHA256: f.SHA256, Role: modelhost.ManifestRole(f.Role)})
	}
	return files, model
}

// MediaServer sets up the model host's picture server for one picture set:
// the bundled engine package, the set's files in OA's picture store through
// download jobs, and the server's declaration.
type MediaServer struct {
	Set modelhost.ModelSet
	// ModelHost is the installed modelhostd; its engines folder holds the
	// picture package's build ZIP.
	ModelHost string
	// State is the model host's state folder and Root OA's picture store.
	State, Root string
	Transfer    Transfer
	// Run runs modelhostd with its arguments and answers its output.
	Run func(ctx context.Context, args ...string) ([]byte, error)
	// Register writes the registration document declare wrote.
	Register func(ctx context.Context, spec []byte) error
	// Inventory and Changes read OA's picture store; nil binds the runtime's.
	Inventory pictureInventoryReader
	Changes   pictureChangeObserver
	// Held reports a file the download archive holds; with Held set, a set
	// with a file it does not hold is left for the person's own setup.
	Held func(PinnedDownload) bool
}

// ErrMediaSetNotHeld is a set whose files the download archive does not
// hold yet.
var ErrMediaSetNotHeld = errors.New("the download archive does not hold the picture set's files yet")

// MediaSets are the picture sets the model host's picture server serves.
func MediaSets() []modelhost.ModelSet { return modelhost.ModelSetsFor(router.ProfileImage) }

// Setup installs the package, fetches the set's files and declares the
// server for the set's manifest.
func (m MediaServer) Setup(ctx context.Context) error {
	pin, err := modelhost.MediaPin(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return err
	}
	bundle := modelhost.LocalCopy(filepath.Dir(m.ModelHost), modelhost.OAMediaPackage, pin.Archive)
	if info, err := os.Stat(bundle); err != nil || !info.Mode().IsRegular() {
		return ErrMediaBundleMissing
	}
	if _, err := m.Run(ctx, "engine", "install", "--media-package", "--archive", bundle, "--state", m.State); err != nil {
		return fmt.Errorf("installing the picture package: %w", err)
	}
	files, _ := mediaCatalogue(m.Set)
	placed, _ := modelhost.PlacedSetFiles(m.State, m.Set)
	for _, f := range m.Set.Files {
		dest := filepath.Join(m.Root, mediaStage, m.Set.Name, f.Name)
		if err := adoptPlaced(placed[f.Name], dest, f); err != nil {
			log.Printf("picture set %s: %s stays where it was placed: %v", m.Set.Name, f.Name, err)
		}
	}
	if m.Held != nil {
		for _, f := range m.Set.Files {
			dest := filepath.Join(m.Root, mediaStage, m.Set.Name, f.Name)
			if info, err := os.Stat(dest); err == nil && info.Size() == f.Size {
				continue
			}
			if !m.Held(PinnedDownload{URL: f.Source, SHA256: f.SHA256, Bytes: f.Size, Label: f.Name}) {
				return ErrMediaSetNotHeld
			}
		}
	}
	parts := []string{}
	for i, f := range m.Set.Files {
		dest := filepath.Join(m.Root, filepath.FromSlash(files[i].Path))
		parts = append(parts, "--part", modelhost.PackagePart(f.Role)+"="+dest)
		if info, err := os.Stat(dest); err == nil && info.Size() == f.Size {
			continue
		}
		pin := PinnedDownload{URL: f.Source, SHA256: f.SHA256, Bytes: f.Size, Label: f.Name}
		work, err := downloadPinnedIntegration(ctx, pin, m.Transfer, workKey("media-"+m.Set.Name, Artifact{SHA256: f.SHA256}))
		if err != nil {
			return fmt.Errorf("getting %s: %w", f.Name, err)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		linker, ok := m.Transfer.(ResultLinker)
		if !ok {
			return errors.New("the download service cannot link a model into OA's picture store")
		}
		outcome, err := linker.Link(ctx, work, dest)
		if err != nil {
			return fmt.Errorf("placing %s: %w", f.Name, err)
		}
		if outcome != jobapi.LinkOutcomeLinked {
			return fmt.Errorf("placing %s: the download service answered %v", f.Name, outcome)
		}
	}
	inventory, changes := m.Inventory, m.Changes
	if inventory == nil {
		var err error
		if inventory, changes, err = runtimePictureStore(ctx); err != nil {
			return fmt.Errorf("reading OA's picture store: %w", err)
		}
	}
	id, err := pictureStoreManifestID(ctx, inventory, changes, m.Set.Name)
	if err != nil {
		return fmt.Errorf("the picture set %s: %w", m.Set.Name, err)
	}
	args := append([]string{"declare", "--media-package", "--endpoint", "modelhost-media", "--model", m.Set.Name,
		"--state", m.State, "--set", id}, parts...)
	spec, err := m.Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("declaring the picture server: %w", err)
	}
	return m.Register(ctx, spec)
}

// adoptPlaced gives a file an earlier install placed at from a second name
// at dest in the picture store, after proving its size and SHA-256. It copies
// nothing; a store already holding dest, or no earlier place, does nothing.
// The new name is proven again after the link and removed when its bytes
// differ from the pin.
func adoptPlaced(from, dest string, f modelhost.VideoModelFile) error {
	if from == "" {
		return nil
	}
	if info, err := os.Stat(dest); err == nil && info.Size() == f.Size {
		return nil
	}
	if err := matchesPin(from, f); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if err := os.Link(from, dest); err != nil {
		return err
	}
	if err := matchesPin(dest, f); err != nil {
		return errors.Join(err, layout.Unlink(dest))
	}
	return nil
}

// matchesPin reads path whole and reports whether its size and SHA-256 are
// the pin's.
func matchesPin(path string, f modelhost.VideoModelFile) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	sum := sha256.New()
	n, err := io.Copy(sum, file)
	file.Close()
	if err != nil {
		return err
	}
	if n != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
		return errors.New("its bytes differ from the pin")
	}
	return nil
}
