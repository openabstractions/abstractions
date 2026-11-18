package main

import (
	"context"
	"errors"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// holdManifestConnectHost holds the host a panel manifest declares: a path
// host under the account's local application data, or a package host from
// the package the OS installed for this account.
func holdManifestConnectHost(ctx context.Context, host *registration.AgentHost) (*heldApplicationManifest, applicationV3Source, error) {
	if host != nil && host.PackageFamily != "" && host.BundleID == "" {
		return holdDeclaredPackageHost(ctx, host)
	}
	local, err := layout.AccountData()
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	return holdDeclaredBoxHostUnder(ctx, host, local)
}

// openInstalledPackageImage opens a program inside an OS-installed package;
// tests replace it.
var openInstalledPackageImage = func(ctx context.Context, family, program string) (packageImage, error) {
	return packaged.OpenInstalledImage(ctx, family, program)
}

// packageImage is a held program inside an installed package.
type packageImage interface {
	Program() string
	FileKey() string
	Close() error
}

// holdDeclaredPackageHost holds host.Program inside the package of
// host.PackageFamily installed under the OS package root, and verifies it
// against host.Signer as a path host is verified.
func holdDeclaredPackageHost(ctx context.Context, host *registration.AgentHost) (*heldApplicationManifest, applicationV3Source, error) {
	image, err := openInstalledPackageImage(ctx, host.PackageFamily, host.Program)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	defer image.Close()
	held, source, err := holdDeclaredVendor(ctx, image.Program(), host.Signer)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	if held.key != image.FileKey() {
		return nil, applicationV3Source{}, errors.Join(errors.New("applications: declared package program changed while held"), held.Close())
	}
	return held, source, nil
}
