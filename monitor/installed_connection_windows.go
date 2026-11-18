//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type installedConnectionHost struct {
	agentImage
	manifest   *os.File
	path       string
	descriptor fwire.ApplicationDescriptor
	title      string
}

func (h *installedConnectionHost) Check(ctx context.Context) error {
	if err := h.agentImage.Check(ctx); err != nil {
		return err
	}
	descriptor, err := readApplicationManifest(ctx, h.path)
	if err != nil {
		return err
	}
	if applicationDigest(&descriptor) != applicationDigest(&h.descriptor) {
		return fmt.Errorf("installed %s manifest changed", h.title)
	}
	return ctx.Err()
}
func (h *installedConnectionHost) Close() error {
	return errors.Join(h.manifest.Close(), h.agentImage.Close())
}

// holdInstalledConnectionHost holds the installed package's manifest and the
// host program it names. declared reports that the runtime's kept declaration
// of the integration names that host and that its file carries the declared
// signer.
func holdInstalledConnectionHost(ctx context.Context, connection installedAgentConnection) (_ fwire.ApplicationDescriptor, _ agentImage, declared bool, _ error) {
	var zero fwire.ApplicationDescriptor
	home, err := setup.CurrentHome()
	if err != nil {
		return zero, nil, false, err
	}
	if home.Isolated {
		return zero, nil, false, fmt.Errorf("%s connection requires the installed runtime", connection.title)
	}
	local, _, err := manifestAccountFolders()
	if err != nil {
		return zero, nil, false, err
	}
	// This is the existing MSI payload location, never a plugin-supplied path.
	path := filepath.Join(local, "Programs", "OpenAbstractions", "apps", string(connection.party), "openabstractions-application.json")
	manifest, err := nativecli.OpenSource(ctx, path)
	if err != nil {
		return zero, nil, false, err
	}
	descriptor, err := readApplicationManifest(ctx, path)
	if err != nil {
		return zero, nil, false, errors.Join(fmt.Errorf("the installed %s manifest could not be read; its package may be updating, try again: %w", connection.title, err), manifest.Close())
	}
	official, found := declaredHostOf(ctx, setup.AppID(connection.party))
	if why := installedHostRefusal(descriptor, string(connection.party), official, found, local); why != "" {
		return zero, nil, false, errors.Join(manifest.Close(), fmt.Errorf("the installed %s manifest %s", connection.title, why))
	}
	directory, err := programfiles.HoldDirectory(filepath.Dir(descriptor.Program))
	if err != nil {
		return zero, nil, false, errors.Join(err, manifest.Close())
	}
	input, err := nativecli.OpenSource(ctx, descriptor.Program)
	if err != nil {
		return zero, nil, false, errors.Join(err, manifest.Close(), directory.Release())
	}
	key, err := fileid.FileKeyOf(input)
	if err != nil {
		return zero, nil, false, errors.Join(err, input.Close(), manifest.Close(), directory.Release())
	}
	image := &installedConnectionHost{agentImage: nativecli.AdoptImage(input, directory, descriptor.Program, key),
		manifest: manifest, path: path, descriptor: descriptor, title: connection.title}
	declared = declaredHostSigned(official, found, descriptor.Program)
	// Check runs after the signer read: the held file is the one verified.
	if err := image.Check(ctx); err != nil {
		return zero, nil, false, errors.Join(err, image.Close())
	}
	return descriptor, image, declared, nil
}
