package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

type panelAdopterImages struct {
	runtime   *runningImageHold
	declaring *heldApplicationManifest
}

func (p panelAdopterImages) Recheck(ctx context.Context) error {
	return errors.Join(p.runtime.Recheck(ctx), p.declaring.Recheck(ctx))
}

func (p panelAdopterImages) Close() error {
	return errors.Join(p.runtime.Close(), p.declaring.Close())
}

// runtimeUnsigned reports whether the running runtime image is an unsigned
// preview, which proves no adopter declaration (ruling 2026-11-30
// proofs-and-sources 4.1).
func runtimeUnsigned(ctx context.Context) (bool, error) {
	runtime, key, err := holdRunningImageSigner(ctx, currentImageName, true)
	if err != nil {
		return false, err
	}
	return key == "", runtime.Close()
}

func holdPanelAdopterImages(ctx context.Context, file applicationV3ManifestFile) (_ activationImageHold, err error) {
	if !file.Source.signed() || file.Source.Code.Catalog || file.Source.FileKey == "" {
		return nil, errors.New("applications: kept image lacks an embedded signature")
	}
	runtime, key, err := holdRunningImageSigner(ctx, currentImageName, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, runtime.Close())
		}
	}()
	declaring, err := holdPanelAdopterDeclaration(ctx, file, key)
	if err != nil {
		return nil, err
	}
	return panelAdopterImages{runtime: runtime, declaring: declaring}, nil
}

func holdPanelAdopterDeclaration(ctx context.Context, file applicationV3ManifestFile, key string) (*heldApplicationManifest, error) {
	declaring, err := openSignedApplicationManifest(ctx, fileid.Self, file.Source.Program)
	if err != nil {
		return nil, err
	}
	if !matchesPanelAdopterDeclaration(declaring, file, key) {
		return nil, errors.Join(errors.New("applications: declaring image differs from the kept OA declaration"), declaring.Close())
	}
	return declaring, nil
}

func matchesPanelAdopterDeclaration(declaring *heldApplicationManifest, file applicationV3ManifestFile, key string) bool {
	return key != "" && file.Source.signed() && !file.Source.Code.Catalog && declaring.Signed && !declaring.Code.Catalog &&
		declaring.publisherKey == key && declaring.key == file.Source.FileKey &&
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

	runtime, key, err := holdRunningImageSigner(ctx, currentImageName, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, runtime.Close())
		}
	}()
	if key == "" {
		// An unsigned runtime proves no adopter declaration (proofs-and-sources
		// 4.1); an owner preview keeps the compiled pin until step 10.
		log.Printf("applications: this runtime is unsigned, so %s binds its host through the compiled preview pin", name)
		if prior.Reference != "" {
			held, reopenErr := holdKeptCatalogueHost(ctx, fileid.Self, catalogueHostParty, localData, prior.Reference, prior, openRegistryProgramImage)
			if reopenErr != nil {
				return nil, reopenErr
			}
			return &catalogueBindingHold{host: prior, vendor: held, previewRuntime: runtime}, nil
		}
		held, source, openErr := holdCatalogueHost(ctx, fileid.Self, catalogueHostParty, localData, openRegistryProgramImage)
		if openErr != nil {
			return nil, openErr
		}
		return &catalogueBindingHold{host: catalogueHostRecord{Source: catalogueHostSource, Image: source}, vendor: held, previewRuntime: runtime}, nil
	}
	if snapshot == nil || snapshot.file.Source.FileKey != image.Key ||
		!identity.SameSubjectProgram(snapshot.file.Source.Program, image.Program) {
		return nil, errors.New("applications: no kept declaration for the enrolled helper")
	}
	panel, err := parseApplicationPanel(snapshot.file.Panel, name, snapshot.file.Raw)
	if err != nil || panel == nil || !pathAgentHost(panel.AgentHost) || !panelHasAgentSection(panel) {
		return nil, errors.Join(err, errors.New("applications: the enrolled helper declares no host"))
	}
	declaring, err := holdPanelAdopterDeclaration(ctx, snapshot.file, key)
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
	if prior.Reference != "" && (prior.Source != catalogueHostSource || !sameCatalogueHost(prior, host)) {
		return nil, errors.New("applications: kept declared host changed")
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

func holdDeclaredVendor(ctx context.Context, program, publisherPin string) (*heldApplicationManifest, applicationV3Source, error) {
	if !validCataloguePublisherKey(publisherPin) {
		return nil, applicationV3Source{}, errors.New("applications: invalid declared host publisher")
	}
	vendor, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	code, nativeProof, publisher, err := identity.VerifyFilePublisher(vendor.program, nil)
	source := applicationV3Source{Program: identity.NormalizeSubjectProgram(vendor.program), FileKey: vendor.key, Code: code, Proof: nativeProof}
	if err != nil || publisher != publisherPin || !source.valid() || !source.signed() || code.Catalog ||
		!identity.SameSubjectProgram(source.Program, program) {
		return nil, applicationV3Source{}, errors.Join(err, errors.New("applications: declared host publisher mismatch"), vendor.Close())
	}
	if err := vendor.Recheck(ctx); err != nil {
		return nil, applicationV3Source{}, errors.Join(err, vendor.Close())
	}
	return vendor, source, nil
}
