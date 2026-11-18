package main

import (
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// connectorImageVouched reports a connector image that reads as its agent:
// a file Windows verifies with this Panel's own signer, or, on a machine in
// Windows Developer Mode, a file with the same bytes as the helper its
// integration installed in the per-machine integrations folder, which only an
// administrator changes (the developer-machine rule for unsigned builds).
func connectorImageVouched(program, base string) bool {
	if oaSameSigner(program) {
		return true
	}
	if !oaDeveloperMode() {
		return false
	}
	installed := oaInstalledHelper(base)
	return installed != "" && oaMachineOwned(installed) && sameFileContent(program, installed)
}

// oaDeveloperMode, oaInstalledHelper and oaMachineOwned are the developer
// machine facts connectorImageVouched reads. A test replaces them.
var (
	oaDeveloperMode   = identity.DeveloperModeOn
	oaInstalledHelper = func(base string) string {
		root := product.IntegrationsFolder()
		if root == "" || base == "" {
			return ""
		}
		file := base
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		return filepath.Join(root, base, file)
	}
	oaMachineOwned = func(path string) bool {
		return trustedpath.CheckExecutable(path, trustedpath.MachineOwners()) == nil
	}
)

var contentDigests sync.Map

// sameFileContent compares two files by digest; each digest is kept under
// the file's path and identity.
func sameFileContent(a, b string) bool {
	da, ok := fileContentDigest(a)
	if !ok {
		return false
	}
	db, ok := fileContentDigest(b)
	return ok && da == db
}

func fileContentDigest(path string) ([sha256.Size]byte, bool) {
	key := programCacheKey(path)
	if known, ok := contentDigests.Load(key); ok {
		return known.([sha256.Size]byte), true
	}
	f, err := os.Open(path)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [sha256.Size]byte{}, false
	}
	var sum [sha256.Size]byte
	copy(sum[:], h.Sum(nil))
	contentDigests.Store(key, sum)
	return sum, true
}
