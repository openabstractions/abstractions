package main

import (
	"context"
	"errors"
	"log/slog"
	"os"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// agentHostSignature reads the signature of a held host file: its code, the
// proof and the Windows signer key, "" elsewhere. Tests replace it.
var agentHostSignature = func(f *os.File) (identity.Code, identity.Proof, string, error) {
	return identity.VerifyHeldFilePublisher(f, nil)
}

// proveAgentHost reports whether the file at path carries host's declared
// signer. The file is held without following links and read through its
// handle: the Windows key is compared with the file's key, every other form
// with the file's publisher subject. A file without a trusted signature,
// such as an unsigned program in a person's folder, proves nothing, and the
// host asks for its right to answer at its first answering attempt.
func proveAgentHost(ctx context.Context, path string, host *registrationwire.AgentHost) bool {
	if host == nil || !validDeclaredSigner(host.Signer) {
		return false
	}
	err := agentHostCarriesSigner(ctx, path, host.Signer)
	if err != nil {
		slog.Info("applications: the moved agent host's image is not proven; it asks for its right to answer", "host", path, "error", err)
		return false
	}
	return true
}

func agentHostCarriesSigner(ctx context.Context, path, signer string) (err error) {
	h, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	if h.FileID().IsDir() {
		return errors.New("the host is a folder")
	}
	code, proof, key, err := agentHostSignature(h.File())
	if err != nil {
		return err
	}
	if !code.Trusted || code.Catalog || !declaredHostCarriesSigner(signer, key, heldPublisherAddress(path, code, proof)) {
		return errors.New("the host file does not carry the declared signer")
	}
	return nil
}
