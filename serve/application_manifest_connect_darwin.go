//go:build darwin && cgo

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"syscall"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	identity "github.com/openabstractions/abstraction-identity"
)

// holdManifestConnectHost holds the bundle host a panel manifest declares.
func holdManifestConnectHost(ctx context.Context, host *registration.AgentHost) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	if host == nil || host.BundleID == "" {
		return nil, applicationV3Source{}, oasetup.ErrApplicationManifestUnsupported
	}
	return holdDeclaredInstalledHost(ctx, bundleHostSystem, host)
}

var bundleHostSystem = installedHostSystem{hold: holdBundleHostFile, verify: func(h *oasetup.HeldApplicationManifest) (identity.Code, identity.Proof, string, error) {
	code, proof, err := identity.VerifyHeldFile(h.File, nil)
	return code, proof, "", err
}}

// openInstalledBundleImage holds program inside the first bundle Launch
// Services registers for bundleID that carries the signer; tests replace it.
var openInstalledBundleImage = packaged.OpenInstalledBundleImage

// holdBundleHostFile holds host.Program inside the first registered bundle
// of host.BundleID whose file meets the team and signing identifier of
// host.Signer, by a duplicate of its descriptor, and closes the bundle
// lookup's own hold.
func holdBundleHostFile(ctx context.Context, host *registration.AgentHost) (*oasetup.HeldApplicationManifest, error) {
	p, ok := identity.ParsePublisherSubject(host.Signer)
	if !ok || p.Team == "" || p.Product == "" {
		return nil, errors.New("applications: a bundle host's signer is publisher:<team>/<signing identifier>")
	}
	image, err := openInstalledBundleImage(ctx, host.BundleID, host.Program, func(f *os.File) error {
		return identity.HeldFileHasTeamIdentifier(f, p.Team, p.Product)
	})
	if err != nil {
		return nil, err
	}
	program, key := image.Program(), image.FileKey()
	fd, err := syscall.Dup(int(image.File().Fd()))
	if err = errors.Join(err, image.Close()); err != nil {
		if fd > 0 {
			_ = syscall.Close(fd)
		}
		return nil, err
	}
	syscall.CloseOnExec(fd)
	h := &oasetup.HeldApplicationManifest{File: os.NewFile(uintptr(fd), program), Program: program, Key: key, Stamp: new(syscall.Stat_t)}
	if err := syscall.Fstat(fd, h.Stamp); err != nil {
		return nil, errors.Join(err, h.Close())
	}
	return h, nil
}
