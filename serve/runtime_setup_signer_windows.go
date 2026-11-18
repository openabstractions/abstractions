package main

import (
	"context"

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
	panel, err := openHeldApplicationImage(ctx, peer, image.FileID().Path())
	if err != nil {
		return false
	}
	defer panel.Close()
	if panel.key != image.FileID().Key() {
		return false
	}
	runtimeImage, err := openHeldApplicationImage(ctx, fileid.Self, runtimeProgram)
	if err != nil {
		return false
	}
	defer runtimeImage.Close()
	panelCode, panelProof, panelErr := identity.VerifyHeldFile(panel.file, nil)
	runtimeCode, runtimeProof, runtimeErr := identity.VerifyHeldFile(runtimeImage.file, nil)
	return panelErr == nil && runtimeErr == nil && panelProof == identity.ProofBound && runtimeProof == identity.ProofBound &&
		sameShippedPublisher(panelCode, runtimeCode) && panel.Recheck(ctx) == nil && runtimeImage.Recheck(ctx) == nil
}
