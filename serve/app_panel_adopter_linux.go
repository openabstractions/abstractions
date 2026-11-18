package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"github.com/openabstractions/abstraction-identity/fileid"
)

type panelAdopterImages struct {
	runtime   *oasetup.HeldApplicationManifest
	declaring *oasetup.HeldApplicationManifest
}

func (p panelAdopterImages) Recheck(ctx context.Context) error {
	return errors.Join(p.runtime.Recheck(ctx), p.declaring.Recheck(ctx))
}

func (p panelAdopterImages) Close() error {
	return errors.Join(p.runtime.Close(), p.declaring.Close())
}

// holdPanelAdopterImages holds the runtime's image and the kept declaring
// image, and admits the declaration when the declaring image has the
// runtime's authority and is the kept one: the same file, signature standing
// and both documents' bytes.
func holdPanelAdopterImages(ctx context.Context, file applicationV3ManifestFile) (_ activationImageHold, err error) {
	if file.Source.FileKey == "" || !file.Source.signed() {
		return nil, errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: kept image lacks a signature"))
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
	declaring, err := oasetup.OpenSignedApplicationManifest(ctx, fileid.Self, file.Source.Program)
	if err != nil {
		return nil, err
	}
	if err := authority.Trusts(ctx, declaring); err != nil {
		return nil, errors.Join(err, declaring.Close())
	}
	if !declaring.Signed || declaring.Key != file.Source.FileKey || !bytes.Equal(declaring.Bytes, file.Raw) || !bytes.Equal(declaring.Panel, file.Panel) {
		return nil, errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: declaring image differs from the kept OA declaration"), declaring.Close())
	}
	return panelAdopterImages{runtime: runtime, declaring: declaring}, nil
}

func holdDeclarationJoinHost(context.Context, string, string) (activationImageHold, applicationV3Source, error) {
	return nil, applicationV3Source{}, oasetup.ErrApplicationManifestUnsupported
}

func (*applicationDirectory) holdCatalogueBinding(context.Context, string, applicationAgentImage, string, catalogueHostRecord) (*catalogueBindingHold, error) {
	return nil, oasetup.ErrApplicationManifestUnsupported
}
