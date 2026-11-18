package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type panelAdopterImages struct {
	runtime   *oasetup.RunningImageHold
	declaring *oasetup.HeldApplicationManifest
}

func (p panelAdopterImages) Recheck(ctx context.Context) error {
	return errors.Join(p.runtime.Recheck(ctx), p.declaring.Recheck(ctx))
}

func (p panelAdopterImages) Close() error {
	return errors.Join(p.runtime.Close(), p.declaring.Close())
}

func holdPanelAdopterImages(ctx context.Context, file applicationV3ManifestFile) (_ activationImageHold, err error) {
	if file.Source.FileKey == "" || file.Source.signed() && file.Source.Code.Catalog {
		return nil, errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: kept image lacks an embedded signature"))
	}
	runtime, authority, err := oasetup.HoldRuntimeAuthority(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, runtime.Close())
		}
	}()
	declaring, err := holdPanelAdopterDeclaration(ctx, file, authority)
	if err != nil {
		return nil, err
	}
	return panelAdopterImages{runtime: runtime, declaring: declaring}, nil
}

func holdPanelAdopterDeclaration(ctx context.Context, file applicationV3ManifestFile, authority oasetup.RuntimeAuthority) (*oasetup.HeldApplicationManifest, error) {
	declaring, err := oasetup.OpenSignedApplicationManifest(ctx, fileid.Self, file.Source.Program)
	if err != nil {
		return nil, err
	}
	if err := authority.Trusts(ctx, declaring); err != nil {
		log.Printf("applications: the declaration of %s is not trusted: %v", file.Source.Program, err)
		return nil, errors.Join(err, declaring.Close())
	}
	if !matchesPanelAdopterDeclaration(declaring, file) {
		return nil, errors.Join(errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: declaring image differs from the kept OA declaration")), declaring.Close())
	}
	return declaring, nil
}

// matchesPanelAdopterDeclaration reports whether the held declaring image
// is the kept one: the same file, bytes and Panel manifest, signed exactly
// when the kept image was, never through a catalog.
func matchesPanelAdopterDeclaration(declaring *oasetup.HeldApplicationManifest, file applicationV3ManifestFile) bool {
	return declaring.Signed == file.Source.signed() && !declaring.Code.Catalog && !file.Source.Code.Catalog &&
		declaring.Key == file.Source.FileKey &&
		bytes.Equal(declaring.Bytes, file.Raw) && bytes.Equal(declaring.Panel, file.Panel)
}

// Hold the helper actually selected for enrollment, the current OA signer,
// and the vendor image the kept helper declares. The caller retains them
// through its own commitment and rechecks the publication with its lock.
func (d *applicationDirectory) holdCatalogueBinding(ctx context.Context, name string, image applicationAgentImage, localData string, prior catalogueHostRecord) (_ *catalogueBindingHold, err error) {
	if !d.lockRead(ctx) {
		return nil, ctx.Err()
	}
	snapshot := d.panelAdopterSnapshotLocked(ctx, name)
	d.mu.RUnlock()

	runtime, authority, err := oasetup.HoldRuntimeAuthority(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, runtime.Close())
		}
	}()
	if !authority.TrustsDeclarations() {
		return nil, errors.New("applications: this runtime trusts no declaration, so " + name + " binds no host")
	}
	if snapshot == nil || snapshot.file.Source.FileKey != image.Key ||
		!identity.SameSubjectProgram(snapshot.file.Source.Program, image.Program) {
		return nil, errors.New("applications: no kept declaration for the enrolled helper")
	}
	panel, err := oasetup.ParseApplicationPanel(snapshot.file.Panel, name, snapshot.file.Raw)
	if err != nil || panel == nil || !pathAgentHost(panel.AgentHost) || !panelHasAgentSection(panel) {
		return nil, errors.Join(err, errors.New("applications: the enrolled helper declares no host"))
	}
	declaring, err := holdPanelAdopterDeclaration(ctx, snapshot.file, authority)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, declaring.Close())
		}
	}()

	if !filepath.IsAbs(localData) {
		return nil, errors.New("applications: invalid declared host pin")
	}
	program := filepath.Join(localData, filepath.FromSlash(panel.AgentHost.Program))
	vendor, source, err := holdDeclaredVendor(ctx, program, panel.AgentHost.Signer)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, vendor.Close())
		}
	}()
	host := catalogueHostRecord{Reference: prior.Reference, Source: catalogueHostSource, Image: source, PublisherKey: panel.AgentHost.Signer}
	if prior.Reference != "" && prior.Source != catalogueHostSource {
		return nil, errors.New("applications: kept catalogue host record has another source")
	}
	if prior.Reference != "" && !sameCatalogueHost(prior, host) {
		// The maker's update declares another host, or 0.9.0 built the record
		// in code: holdDeclaredVendor proved the declared signer above, and
		// that host takes the record's place.
		log.Printf("applications: %s's catalogue host record follows its declared host %s", name, source.Program)
	}
	proof := &catalogueBindingHold{host: host, vendor: vendor, adopter: panelAdopterImages{runtime: runtime, declaring: declaring}, snapshot: snapshot}
	if !d.lockRead(ctx) {
		return nil, ctx.Err()
	}
	defer d.mu.RUnlock()
	if err := proof.recheckLocked(ctx, d, name); err != nil {
		return nil, err
	}
	return proof, nil
}

func holdDeclarationJoinHost(ctx context.Context, program, signer string) (activationImageHold, applicationV3Source, error) {
	return holdDeclaredVendor(ctx, program, signer)
}

// errDeclaredHostSigner is holdDeclaredVendor's refusal of a program that
// does not carry the declared signer.
var errDeclaredHostSigner = errors.New("applications: declared host publisher mismatch")

func holdDeclaredVendor(ctx context.Context, program, publisherPin string) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	if !validCataloguePublisherKey(publisherPin) {
		return nil, applicationV3Source{}, errors.New("applications: invalid declared host publisher")
	}
	vendor, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	// The P-06 key is read from the held host image on each use and compared
	// with the trusted declaration's agent_host.signer; a key written into a
	// kept record never stands in for it.
	code, nativeProof, publisher, err := identity.VerifyHeldFilePublisher(vendor.File, nil)
	source := applicationV3Source{Program: identity.NormalizeSubjectProgram(vendor.Program), FileKey: vendor.Key, Code: code, Proof: nativeProof}
	if err != nil || !declaredHostCarriesSigner(publisherPin, publisher, heldPublisherAddress(vendor.Program, code, nativeProof)) || !source.valid() || !source.signed() || code.Catalog ||
		!identity.SameSubjectProgram(source.Program, program) {
		return nil, applicationV3Source{}, errors.Join(err, errDeclaredHostSigner, vendor.Close())
	}
	if err := vendor.Recheck(ctx); err != nil {
		return nil, applicationV3Source{}, errors.Join(err, vendor.Close())
	}
	return vendor, source, nil
}
