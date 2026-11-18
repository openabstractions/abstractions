package main

import (
	"context"
	"errors"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// installedHostSystem is the system call behind holding an installed host:
// hold opens host.Program inside the installed package or bundle the system
// registers and holds that file by its handle, and verify reads the held
// file's signature. key is the file's Windows signer key, "" elsewhere.
type installedHostSystem struct {
	hold   func(context.Context, *registration.AgentHost) (*oasetup.HeldApplicationManifest, error)
	verify func(*oasetup.HeldApplicationManifest) (code identity.Code, proof identity.Proof, key string, err error)
}

// holdDeclaredInstalledHost holds the program an installed host declares
// and checks the held file against host.Signer: the Windows key against the
// file's key, every other form against its publisher subject. After the
// hold no path is opened again; Recheck reads the held file.
func holdDeclaredInstalledHost(ctx context.Context, sys installedHostSystem, host *registration.AgentHost) (_ *oasetup.HeldApplicationManifest, _ applicationV3Source, err error) {
	if host == nil || !validDeclaredSigner(host.Signer) {
		return nil, applicationV3Source{}, errors.New("applications: invalid declared host publisher")
	}
	h, err := sys.hold(ctx, host)
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	code, proof, key, err := sys.verify(h)
	h.Code, h.Proof = code, proof
	source := applicationV3Source{Program: identity.NormalizeSubjectProgram(h.Program), FileKey: h.Key, Code: code, Proof: proof}
	if err != nil || !declaredHostCarriesSigner(host.Signer, key, heldPublisherAddress(h.Program, code, proof)) || !source.valid() || !source.signed() || code.Catalog {
		return nil, applicationV3Source{}, errors.Join(err, errors.New("applications: declared host publisher mismatch"))
	}
	if err = h.Recheck(ctx); err != nil {
		return nil, applicationV3Source{}, err
	}
	return h, source, nil
}
