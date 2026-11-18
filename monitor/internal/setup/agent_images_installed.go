//go:build windows || darwin || linux

package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// ErrNoInstalledAgentImage reports that no integration installer placed
// party's helper in the per-machine integrations folder.
var ErrNoInstalledAgentImage = errors.New("no installed integration helper")

// installedIntegrationsFolder and installedUserIntegrationsFolder are the
// per-machine and per-user integrations folders; tests replace them.
var (
	installedIntegrationsFolder     = product.IntegrationsFolder
	installedUserIntegrationsFolder = product.UserIntegrationsFolder
)

// InstalledAgentImagePath is where party's integration installer places its
// helper: <root>\integrations\<helper name>\<helper>, in the per-machine
// folder when the helper is there, else in the per-user folder.
func InstalledAgentImagePath(party AgentParty) (string, bool) {
	base := integrations.HelperOf(string(party))
	if base == "" || invalidAgentImageParty(party) {
		return "", false
	}
	file := base
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	first := ""
	for _, root := range []string{installedIntegrationsFolder(), installedUserIntegrationsFolder()} {
		if root == "" {
			continue
		}
		path := filepath.Join(root, base, file)
		if _, err := os.Lstat(path); err == nil {
			return path, true
		}
		if first == "" {
			first = path
		}
	}
	return first, first != ""
}

// HoldInstalledAgentImage holds party's helper in the integrations folder,
// where its installer placed it. It copies nothing. When no installer placed
// the helper its error wraps ErrNoInstalledAgentImage. Every error names the
// path it looked at, or says this system has no per-machine integrations
// folder.
func HoldInstalledAgentImage(ctx context.Context, party AgentParty) (*AgentImage, error) {
	path, ok := InstalledAgentImagePath(party)
	if !ok {
		return nil, fmt.Errorf("%w: this system has no per-machine integrations folder for the %s helper", ErrNoInstalledAgentImage, party)
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w at %s; install the %s integration", ErrNoInstalledAgentImage, path, party)
	}
	fail := func(err error) (*AgentImage, error) {
		return nil, fmt.Errorf("the installed helper %s is unavailable: %w", path, err)
	}
	directory, err := programfiles.HoldDirectory(filepath.Dir(path))
	if err != nil {
		return fail(err)
	}
	input, key, err := openAgentImage(ctx, path)
	if err != nil {
		return fail(errors.Join(err, directory.Release()))
	}
	result := newAgentImage(input, directory, path, key)
	if err := result.Check(ctx); err != nil {
		return fail(errors.Join(err, result.Close()))
	}
	return result, nil
}
