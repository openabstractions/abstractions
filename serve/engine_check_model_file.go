package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/snapshot"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// engineCheckModelStores is the store configuration a package root check
// writes in its scratch folder for the model files --model names.
const engineCheckModelStores = "model-stores.json"

// modelFiles takes the --model values that name a model file, PATH or
// PROFILE=PATH, out of values. Each file is linked into a folder of its own
// in the check's scratch folder, or copied read-only where no link can be
// made, and that folder is read as a store of the check's own, as the
// runtime reads a person's model folder. The provider sees that one file.
// Each file is hosted under its
// file name without extension for PROFILE, or the first of profiles. words
// are the provider's words for those models: --model NAME=STORE/OBJECT for
// each, and --config with the store configuration. rest are the other
// values, which name models.
func (r *rootCheck) modelFiles(profiles, values []string) (models []registration.ScopedModel, words, rest []string, err error) {
	type file struct{ profile, path string }
	var files []file
	for _, value := range values {
		profile, path := "", value
		if p, v, scoped := strings.Cut(value, "="); scoped && slices.Contains(profiles, p) {
			profile, path = p, v
		}
		info, statErr := os.Stat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			rest = append(rest, value)
			continue
		}
		abs, absErr := filepath.Abs(path)
		if absErr != nil {
			return nil, nil, nil, absErr
		}
		if profile == "" && len(profiles) > 0 {
			profile = profiles[0]
		}
		files = append(files, file{profile, abs})
	}
	if len(files) == 0 {
		return nil, nil, rest, nil
	}
	var config source.Config
	stores := make([]string, len(files))
	bases := make([]string, len(files))
	for i, f := range files {
		stores[i] = fmt.Sprintf("engine-check-%d", i+1)
		bases[i] = filepath.Base(f.path)
		parent := filepath.Join(r.scratch, "model-files")
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return nil, nil, nil, err
		}
		dir, err := os.MkdirTemp(parent, stores[i]+"-")
		if err != nil {
			return nil, nil, nil, err
		}
		if err := hostModelFile(f.path, filepath.Join(dir, bases[i]), r.diagnostics); err != nil {
			return nil, nil, nil, err
		}
		config.ExtraRoots = append(config.ExtraRoots, source.ExtraRoot{Store: stores[i], Path: dir})
	}
	raw, err := json.Marshal(config)
	if err != nil {
		return nil, nil, nil, err
	}
	storesFile := filepath.Join(r.scratch, engineCheckModelStores)
	if err := os.WriteFile(storesFile, raw, 0o600); err != nil {
		return nil, nil, nil, err
	}
	taken := snapshot.Take(source.Env{GOOS: runtime.GOOS, Home: r.scratch, Getenv: func(string) string { return "" }, Config: config}, snapshot.Adapters())
	for i, f := range files {
		store, base := stores[i], bases[i]
		object := ""
		for _, held := range taken.Page.Manifests {
			m := held.Manifest
			for _, e := range m.Entries {
				if m.Store == store && filepath.Base(e.Locator) == base {
					object = m.ID
				}
			}
		}
		if object == "" {
			return nil, nil, nil, fmt.Errorf("%s is no model file the runtime reads", f.path)
		}
		name := strings.TrimSuffix(base, filepath.Ext(base))
		models = append(models, registration.ScopedModel{Modality: f.profile, Model: name})
		words = append(words, "--model", name+"="+store+"/"+object)
	}
	return models, append(words, "--config", storesFile), rest, nil
}

// hostModelFile makes to a hard link to from. A file the link cannot reach
// is a mistake on the command line, and the answer says why: a file on
// another drive than the check's scratch folder, which a link cannot reach
// and a copy of a model would fill, or the link's own error.
func hostModelFile(from, to string, diagnostics io.Writer) error {
	err := os.Link(from, to)
	if err == nil {
		return nil
	}
	scratch := filepath.Dir(filepath.Dir(to))
	if errors.Is(err, syscall.EXDEV) || linkCrossesDrives(err) {
		return &oasetup.ExitError{Code: oasetup.ExitUsage, Err: fmt.Errorf("the model file %s is on another drive than the check's scratch folder %s, and a hard link cannot reach it; move the file or the temporary folder to one drive", from, scratch)}
	}
	return &oasetup.ExitError{Code: oasetup.ExitUsage, Err: fmt.Errorf("the model file %s cannot be linked into the check's scratch folder %s: %w", from, scratch, err)}
}

// modelPathLike reports whether a --model value reads as a file path: it
// holds a folder separator or ends in a model file's extension.
func modelPathLike(value string) bool {
	if p, v, scoped := strings.Cut(value, "="); scoped && !strings.ContainsAny(p, `/\`) {
		value = v
	}
	if strings.ContainsAny(value, `/\`) {
		return true
	}
	switch strings.ToLower(filepath.Ext(value)) {
	case ".gguf", ".safetensors", ".ckpt", ".pt", ".pth", ".bin", ".onnx":
		return true
	}
	return false
}
