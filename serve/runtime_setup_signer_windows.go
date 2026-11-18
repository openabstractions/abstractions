package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// Verify the Panel through the readable, write-excluding native image hold.
// Match the file admitted from the live peer before comparing its publisher
// to the held runtime image. Recheck both names before retaining the record.
func signedSetupPanel(ctx context.Context, peer *identity.Peer, image fileid.Handle, runtimeProgram string) bool {
	return setupPublisherMatches(ctx, peer, image, runtimeProgram)
}

func setupPublisherMatches(ctx context.Context, peer fileid.Peer, image fileid.Handle, runtimeProgram string) bool {
	panel, err := oasetup.OpenHeldApplicationImage(ctx, peer, image.FileID().Path())
	if err != nil {
		return false
	}
	defer panel.Close()
	if panel.Key != image.FileID().Key() {
		return false
	}
	runtimeImage, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, runtimeProgram)
	if err != nil {
		return false
	}
	defer runtimeImage.Close()
	panelCode, panelProof, panelErr := identity.VerifyHeldFile(panel.File, nil)
	runtimeCode, runtimeProof, runtimeErr := identity.VerifyHeldFile(runtimeImage.File, nil)
	return panelErr == nil && runtimeErr == nil && panelProof == identity.ProofBound && runtimeProof == identity.ProofBound &&
		sameShippedPublisher(panelCode, runtimeCode) && panel.Recheck(ctx) == nil && runtimeImage.Recheck(ctx) == nil
}
