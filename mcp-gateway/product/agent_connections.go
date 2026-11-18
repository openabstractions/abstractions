package product

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

// AgentConnectionTitle is the Catalog display title for an assistant
// connection: the title of its integration catalogue entry, or empty for a
// name outside the catalogue. Routing and update participation have their
// own owners.
func AgentConnectionTitle(party string) string {
	e, ok := integrations.Named(party)
	if !ok || e.Application == "" {
		return ""
	}
	return e.Title
}

// AgentConnectionParties lists every assistant connection with a title, in
// integration catalogue order.
func AgentConnectionParties() []string {
	var out []string
	for _, e := range integrations.All() {
		if e.Application != "" && e.Title != "" {
			out = append(out, e.Name)
		}
	}
	return out
}

// AgentHelperServed reports whether an integration installer placed a helper
// image named base in an integrations folder, as <root>/<base>/<file>, where
// file is base with the platform's program suffix. The helper update batch
// serves a staged helper copy only while that image is there. An image that
// cannot be read counts as there.
func AgentHelperServed(base string) bool {
	if base == "" || base != filepath.Base(base) || base == "." || base == ".." {
		return false
	}
	file := base
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	for _, root := range plug.IntegrationRoots() {
		if root == "" {
			continue
		}
		info, err := os.Lstat(filepath.Join(root, base, file))
		if err != nil && !errors.Is(err, fs.ErrNotExist) || err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// The catalogue tests a helper image by the running program's own signer.
func init() { integrations.SameSigner = SameSigner }
