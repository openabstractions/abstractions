package main

import (
	"context"
	"errors"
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

// packageImage is a held program inside an installed package, with its
// package folder and every folder down to it held.
type packageImage interface {
	Program() string
	FileKey() string
	File() *os.File
	Check(context.Context) error
	Close() error
}

// openInstalledPackageImage opens a program inside an OS-installed package;
// tests replace it.
var openInstalledPackageImage = func(ctx context.Context, family, program string) (packageImage, error) {
	return packaged.OpenInstalledImage(ctx, family, program)
}

// holdDeclaredPackageHost holds host.Program inside the package of
// host.PackageFamily installed under the OS package root, and verifies it
// against host.Signer through the held handle. It opens no path: a standard
// account may not open the folders above the package's own.
func holdDeclaredPackageHost(ctx context.Context, host *registration.AgentHost) (_ *heldApplicationManifest, _ applicationV3Source, err error) {
	if !validCataloguePublisherKey(host.Signer) {
		return nil, applicationV3Source{}, errors.New("applications: invalid declared host publisher")
	}
	image, err := openInstalledPackageImage(ctx, host.PackageFamily, host.Program)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	f := image.File()
	if f == nil {
		return nil, applicationV3Source{}, errors.Join(errors.New("applications: package image closed"), image.Close())
	}
	var dup windows.Handle
	self := windows.CurrentProcess()
	if err := windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, applicationV3Source{}, errors.Join(err, image.Close())
	}
	h := &heldApplicationManifest{file: os.NewFile(uintptr(dup), image.Program()), program: image.Program(), pkg: image}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if err = windows.GetFileInformationByHandle(dup, &h.stamp); err != nil {
		return nil, applicationV3Source{}, err
	}
	if h.stamp.FileAttributes&(windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return nil, applicationV3Source{}, errors.New("applications: declared package program is not an ordinary file")
	}
	if h.key, err = fileid.FileKeyOf(h.file); err != nil {
		return nil, applicationV3Source{}, err
	}
	if h.key != image.FileKey() {
		return nil, applicationV3Source{}, errors.New("applications: declared package program changed while held")
	}
	code, proof, publisher, err := identity.VerifyHeldFilePublisher(h.file, nil)
	h.Code, h.Proof = code, proof
	source := applicationV3Source{Program: identity.NormalizeSubjectProgram(h.program), FileKey: h.key, Code: code, Proof: proof}
	if err != nil || publisher != host.Signer || !source.valid() || !source.signed() || code.Catalog {
		return nil, applicationV3Source{}, errors.Join(err, errors.New("applications: declared host publisher mismatch"))
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, applicationV3Source{}, err
	}
	return h, source, nil
}
