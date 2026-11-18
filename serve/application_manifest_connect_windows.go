package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

// holdManifestConnectHost holds the host a panel manifest declares: a path
// host under the account's local application data, or a package host from
// the package the OS installed for this account.
func holdManifestConnectHost(ctx context.Context, host *registration.AgentHost) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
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
var openInstalledPackageImage = func(ctx context.Context, family, program string) (oasetup.PackageImage, error) {
	return packaged.OpenInstalledImage(ctx, family, program)
}

// packageHostSystem holds a host inside the package the OS installed for
// this account. It opens no path: a standard account may not open the
// folders above the package's own.
var packageHostSystem = installedHostSystem{hold: holdPackageHostFile, verify: func(h *oasetup.HeldApplicationManifest) (identity.Code, identity.Proof, string, error) {
	return identity.VerifyHeldFilePublisher(h.File, nil)
}}

// holdDeclaredPackageHost holds host.Program inside the package of
// host.PackageFamily and verifies it against host.Signer through the held
// handle.
func holdDeclaredPackageHost(ctx context.Context, host *registration.AgentHost) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	return holdDeclaredInstalledHost(ctx, packageHostSystem, host)
}

// holdPackageHostFile duplicates the handle of host.Program inside the
// installed package and checks it names an ordinary file with the key the
// package image read.
func holdPackageHostFile(ctx context.Context, host *registration.AgentHost) (_ *oasetup.HeldApplicationManifest, err error) {
	image, err := openInstalledPackageImage(ctx, host.PackageFamily, host.Program)
	if err != nil {
		return nil, err
	}
	f := image.File()
	if f == nil {
		return nil, errors.Join(errors.New("applications: package image closed"), image.Close())
	}
	var dup windows.Handle
	self := windows.CurrentProcess()
	if err := windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, errors.Join(err, image.Close())
	}
	h := &oasetup.HeldApplicationManifest{File: os.NewFile(uintptr(dup), image.Program()), Program: image.Program(), Pkg: image}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if err = windows.GetFileInformationByHandle(dup, &h.Stamp); err != nil {
		return nil, err
	}
	if h.Stamp.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return nil, errors.New("applications: declared package program is not an ordinary file")
	}
	if h.Key, err = fileid.FileKeyOf(h.File); err != nil {
		return nil, err
	}
	if h.Key != image.FileKey() {
		return nil, errors.New("applications: declared package program changed while held")
	}
	return h, nil
}
