package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	storage "github.com/openabstractions/abstraction-storage/go"
	modelpack "github.com/openabstractions/abstraction-storage/go/modelpack"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// OA's model store as the Storage page's Remove sees it (storage STO-W16;
// provider kit INF-MP16, "Removal"). Each model file is one catalogue
// entry: its plain file, counted once whatever its names, and its packages.
// A removal goes through the catalogue under the folder lock the settle
// pass takes, so the two never both delete one file. A model another app
// downloaded and reads by path is that app's and is not listed.
// A file whose digest a recipe names is a hosted model's and is not listed;
// it is listed again once no recipe names it.
type runtimeModelStore struct{ packing *runtimePacking }

// recipeNamed is every digest a recipe names; false when the recipes could
// not be read.
func (m runtimeModelStore) recipeNamed(ctx context.Context) (map[string]bool, bool) {
	if m.packing == nil || m.packing.recipes == nil {
		return nil, true
	}
	return m.packing.recipes(ctx)
}

func (p *runtimePacking) modelStore() storageservice.ModelStore {
	return runtimeModelStore{packing: p}
}

func (m runtimeModelStore) Name() string { return packageStoreName }

func (m runtimeModelStore) catalogue() *modelpack.Catalogue {
	if m.packing == nil {
		return nil
	}
	if s := m.packing.store.Load(); s != nil {
		return s.catalogue
	}
	return nil
}

// modelObject describes one entry as it is on disk now; false when nothing
// of it is on disk or another app owns it.
func modelObject(e modelpack.CatalogueEntry) (storageservice.StoredModel, bool) {
	if e.PathReaders {
		return storageservice.StoredModel{}, false
	}
	bytes := e.OnDisk()
	if bytes <= 0 {
		return storageservice.StoredModel{}, false
	}
	var newest time.Time
	name, plain := "", ""
	var parts []string
	for _, r := range e.Representations {
		info, err := os.Stat(r.Path)
		if err != nil {
			continue
		}
		if r.Kind == modelpack.KindPlain && name == "" {
			plain = r.Path
			name = filepath.Base(plain)
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		parts = append(parts, r.Kind+"\x00"+r.Path+"\x00"+r.Identity+"\x00"+strconv.FormatInt(r.Size, 10)+"\x00"+strconv.FormatBool(r.FillProven))
	}
	slices.Sort(parts)
	sum := sha256.New()
	fmt.Fprintf(sum, "%s\x00%d", e.Object, bytes)
	for _, p := range parts {
		sum.Write([]byte("\x01" + p))
	}
	return storageservice.StoredModel{Digest: e.Object, Bytes: bytes, Modified: newest.UTC(), Binding: hex.EncodeToString(sum.Sum(nil)), FileName: name, Plain: plain}, true
}

func (m runtimeModelStore) List(ctx context.Context) ([]storageservice.StoredModel, error) {
	c := m.catalogue()
	if c == nil {
		return nil, nil
	}
	entries, err := c.Entries()
	if err != nil {
		return nil, err
	}
	var out []storageservice.StoredModel
	for _, e := range entries {
		if o, ok := modelObject(e); ok {
			out = append(out, o)
		}
	}
	named, read := m.recipeNamed(ctx)
	if !read {
		m.packing.logf("runtime: model packing: the recipes could not be read; no model file is offered for cleanup")
	}
	return unnamed(out, named, read), nil
}

func (m runtimeModelStore) Observe(ctx context.Context, digest string) (storageservice.StoredModel, error) {
	if named, read := m.recipeNamed(ctx); !read || named[digest] {
		return storageservice.StoredModel{}, fs.ErrNotExist
	}
	c := m.catalogue()
	if c == nil {
		return storageservice.StoredModel{}, fs.ErrNotExist
	}
	e, ok := c.Lookup(digest)
	if !ok {
		return storageservice.StoredModel{}, fs.ErrNotExist
	}
	o, ok := modelObject(e)
	if !ok {
		return storageservice.StoredModel{}, fs.ErrNotExist
	}
	return o, nil
}

func (m runtimeModelStore) Remove(ctx context.Context, digest, binding string, ready func() error) (int64, error) {
	c := m.catalogue()
	if c == nil {
		return 0, fs.ErrNotExist
	}
	release, err := m.packing.prepareCatalogueReaders(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	done, err := c.Remove(ctx, digest, func(e modelpack.CatalogueEntry) bool {
		o, ok := modelObject(e)
		return ok && o.Binding == binding
	}, ready)
	switch {
	case err == nil:
		return done.Bytes, nil
	case errors.Is(err, modelpack.ErrChanged):
		return 0, storageservice.ErrModelChanged
	case errors.Is(err, modelpack.ErrReadByPath):
		return 0, fmt.Errorf("%w: %v", storageservice.ErrModelReadByPath, err)
	case errors.Is(err, modelpack.ErrHeldOpen):
		return done.Bytes, fmt.Errorf("%w: %v", storage.ErrRemovalBusy, err)
	}
	return done.Bytes, err
}
