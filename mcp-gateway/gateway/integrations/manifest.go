package integrations

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// manifestLimit bounds a manifest read beside a helper image.
const manifestLimit = 65536

// ManifestSuffix ends the name of the manifest an integration's package
// places beside its helper image: "<helper base>.panel-manifest.json".
const ManifestSuffix = ".panel-manifest.json"

// InstalledManifest reads the Panel manifest that the integration's package
// placed beside its helper image at program. Each integration ships its
// manifest in its own package; the core holds no copy.
func InstalledManifest(program string) ([]byte, error) {
	return installedManifest(program, runtime.GOOS)
}

// ManifestFile is the name of the manifest beside the helper whose base is
// base.
func ManifestFile(base string) string { return base + ManifestSuffix }

func installedManifest(program, platform string) ([]byte, error) {
	stem, _ := helperStem(filepath.Base(program), platform)
	if stem == "" {
		return nil, fmt.Errorf("integrations: %s is not a helper image name", filepath.Base(program))
	}
	return readBounded(filepath.Join(filepath.Dir(program), ManifestFile(stem)))
}

// HelperLabel is the routing label of the helper image at program on
// platform. The helper's name comes from the manifest beside its image;
// the image's file name only locates that manifest. The manifest names the
// catalogue entry or the entry's helper. A manifest whose entry's helper is a
// different file, or a name outside the catalogue, yields no label and one log
// line. On systems that publish versioned helper images,
// the label carries the image's version as the file name does.
//
// The label routes only. The runtime proves which app a helper is from its
// bound peer, its enrolled image and its registration, and refuses a label
// that differs from the proven app.
func HelperLabel(program, platform string) string {
	return helperLabel(program, platform, readBounded)
}

func helperLabel(program, platform string, read func(string) ([]byte, error)) string {
	dir, leaf := filepath.Dir(program), filepath.Base(program)
	stem, version := helperStem(leaf, platform)
	if stem == "" {
		return ""
	}
	// The label grants nothing, so a manifest OA cannot read or decode
	// degrades to the file-name rule with a log line, as a missing one does.
	// Only a manifest that names another integration yields no label.
	raw, err := read(filepath.Join(dir, ManifestFile(stem)))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("integrations: helper %s: manifest unreadable: %v", leaf, err)
		}
		return legacyHelperLabel(stem, version, platform)
	}
	manifest, err := registration.DecodePanelManifest(raw)
	if err != nil {
		log.Printf("integrations: helper %s: manifest unreadable: %v", leaf, err)
		return legacyHelperLabel(stem, version, platform)
	}
	e, ok := Named(manifest.Name)
	if !ok {
		// A helper from its app's own package is registered under the name
		// of its program.
		e, ok = forHelper(manifest.Name, platform)
	}
	base := HelperBase(e, platform)
	if !ok || base == "" || !sameHelperName(base, stem, platform) {
		log.Printf("integrations: helper %s: manifest names %q, another helper", leaf, manifest.Name)
		return ""
	}
	return base + version
}

// legacyHelperLabel serves a helper Setup published before it wrote
// manifests: the catalogue's helper file names classify it, with one log
// line, until Setup next publishes the helper with its manifest.
func legacyHelperLabel(stem, version, platform string) string {
	for _, e := range All() {
		if base := HelperBase(e, platform); base != "" && sameHelperName(base, stem, platform) {
			log.Printf("integrations: helper %s has no manifest beside it; its file name names it until Setup publishes the manifest", base)
			return base + version
		}
	}
	return ""
}

// helperStem splits a helper image file name into the name its manifest is
// filed under and the label's version suffix. Windows images end in .exe;
// macOS and Linux images may carry "-<64 hex digits>", of which the label
// keeps 32.
func helperStem(leaf, platform string) (string, string) {
	switch platform {
	case "windows":
		if len(leaf) > 4 && strings.EqualFold(leaf[len(leaf)-4:], ".exe") {
			return leaf[:len(leaf)-4], ""
		}
		return "", ""
	case "darwin", "linux":
		if i := strings.LastIndexByte(leaf, '-'); i > 0 {
			digest := leaf[i+1:]
			if raw, err := hex.DecodeString(digest); err == nil && len(raw) == 32 && hex.EncodeToString(raw) == digest {
				return leaf[:i], "-" + digest[:32]
			}
		}
		return leaf, ""
	}
	return "", ""
}

func sameHelperName(base, stem, platform string) bool {
	if platform == "windows" {
		return identity.SamePathName(base+".exe", stem+".exe")
	}
	return base == stem
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, manifestLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > manifestLimit {
		return nil, errors.New("manifest exceeds 64 KiB")
	}
	return raw, nil
}
