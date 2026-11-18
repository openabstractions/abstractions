package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// folderImages reads the sibling version folders of a program and the
// images in them for the folder-per-version carry.
var folderImages = rights.FolderImages{Siblings: folderSiblings, Image: folderImage, Hold: holdFolderImage}

// folderSiblings is the same file name as former in every other folder of
// former's parent folder.
func folderSiblings(_ context.Context, former string) ([]string, error) {
	folder := filepath.Dir(former)
	parent := filepath.Dir(folder)
	entries, err := os.ReadDir(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path := filepath.Join(parent, e.Name(), filepath.Base(former))
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && !identity.SamePathName(filepath.Dir(path), folder) {
			out = append(out, path)
		}
	}
	return out, nil
}

// maxRememberedFolderImages bounds the sibling images folderImage
// remembers.
const maxRememberedFolderImages = 256

// rememberedFolderImage is the facts folderImage read of a file, with the
// file's stamp (identity.ProgramStamp) when it read them.
type rememberedFolderImage struct {
	stamp string
	image rights.FolderImage
}

var folderImagesRead = struct {
	sync.Mutex
	byPath map[string]rememberedFolderImage
}{byPath: map[string]rememberedFolderImage{}}

// folderImage is the maker, foreign code and file version of the image at
// path, read without hashing it. The facts of a file whose stamp is
// unchanged since the last read are remembered: a sibling version folder's
// signature is read once per file.
func folderImage(ctx context.Context, path string) (rights.FolderImage, bool, error) {
	stamp := identity.ProgramStamp(path)
	key := identity.PathNameKey(filepath.Clean(path))
	if stamp != "" {
		folderImagesRead.Lock()
		remembered, ok := folderImagesRead.byPath[key]
		folderImagesRead.Unlock()
		if ok && remembered.stamp == stamp {
			return remembered.image, true, nil
		}
	}
	image, ok, err := readFolderImageAt(ctx, path)
	if ok && err == nil && stamp != "" && identity.ProgramStamp(path) == stamp {
		folderImagesRead.Lock()
		if len(folderImagesRead.byPath) >= maxRememberedFolderImages {
			clear(folderImagesRead.byPath)
		}
		folderImagesRead.byPath[key] = rememberedFolderImage{stamp: stamp, image: image}
		folderImagesRead.Unlock()
	}
	return image, ok, err
}

// readFolderImageAt reads the facts of the image at path.
func readFolderImageAt(ctx context.Context, path string) (rights.FolderImage, bool, error) {
	f, err := identity.OpenProgramFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rights.FolderImage{}, false, nil
	}
	if err != nil {
		return rights.FolderImage{}, false, err
	}
	defer f.Close()
	image, err := readFolderImage(ctx, f, path)
	return image, err == nil, err
}

// readFolderImage reads the facts of the held file at path. An image whose
// classification did not read within ctx is not read: the carry moves
// nothing and the next start reads again.
func readFolderImage(ctx context.Context, f *os.File, path string) (rights.FolderImage, error) {
	code, proof, err := identity.VerifyHeldFile(f, nil)
	if err != nil {
		return rights.FolderImage{}, err
	}
	if err := identity.ReadClassification(ctx, path); err != nil {
		return rights.FolderImage{}, err
	}
	var image rights.FolderImage
	if maker, ok := identity.MakerOfCode(code, proof); ok {
		image.Maker, _ = maker.String()
		image.Product, image.OriginalName = code.Product, code.OriginalName
	}
	classified := identity.ClassifyProgram(path, code)
	image.Interpreter = classified.SharedInterpreter || classified.ForeignCode == identity.ForeignCodeAppInterpreter
	if image.RunsScripts = classified.RunsForeignCode; image.RunsScripts {
		image.ScriptsSince = identity.ForeignCodeSince(path, code)
	}
	if image.Version, image.VersionKnown, err = identity.HeldFileVersion(f); err != nil && !errors.Is(err, identity.ErrUnimplemented) {
		return rights.FolderImage{}, err
	}
	return image, nil
}

// heldFolderImage is an image held open with its digest and size.
type heldFolderImage struct {
	file  *os.File
	image rights.FolderImage
}

func (h *heldFolderImage) Image() rights.FolderImage { return h.image }
func (h *heldFolderImage) Close() error              { return h.file.Close() }

// holdFolderImage opens the image at path with writers excluded and keeps
// it open, with its facts, digest and size read through the one handle.
func holdFolderImage(ctx context.Context, path string) (rights.HeldFolderImage, bool, error) {
	f, err := identity.OpenProgramFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	image, err := readFolderImage(ctx, f, path)
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	sum := sha256.New()
	if err == nil {
		image.Size, err = io.Copy(sum, f)
	}
	if err != nil {
		f.Close()
		return nil, false, err
	}
	image.Digest = hex.EncodeToString(sum.Sum(nil))
	return &heldFolderImage{file: f, image: image}, true, nil
}

// carryProgramPermits moves the permits of a program's former versions to
// its current address: a package's former version paths first, then a
// former version folder's path.
func (r *runtimeRights) carryProgramPermits(ctx context.Context) {
	r.carryPackagePermits(ctx)
	r.carryFolderPermits(ctx)
}

// carryFolderPermits moves the permits saved under a former version folder
// of a program that gets a new folder with every version to its current
// version's path. A rights file or image that cannot be read stays as it
// is, with a log line.
func (r *runtimeRights) carryFolderPermits(ctx context.Context) {
	if r == nil || r.policy == nil || r.policyOutage {
		return
	}
	if _, err := r.policy.CarryFolderRules(ctx, r.self(), folderImages); err != nil {
		slog.Warn("rights: permits saved for a former version folder of an app were left as they are", "error", err)
	}
}
