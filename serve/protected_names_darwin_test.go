package main

import (
	"context"
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// On macOS a protected name needs the running runtime's own signer. A
// runtime without a signer and without an admin-owned install vouches for
// nothing.
func TestMacProtectedNameNeedsRuntimeTeam(t *testing.T) {
	savedFolders := runtimeInstallFolders
	t.Cleanup(func() { runtimeInstallFolders = savedFolders })
	runtimeInstallFolders = func() (string, string) { return "", "" }
	held := func(team string, anchored bool) *oasetup.HeldApplicationManifest {
		return &oasetup.HeldApplicationManifest{Code: identity.Code{Trusted: true, TeamID: team, TeamAnchored: anchored}, Proof: identity.ProofBound, Program: "/Users/someone/oa-claude-integration"}
	}
	ctx := context.Background()

	fakeRuntimeSigner(t, "OATEAM0001")
	if err := protectedNameTrust(ctx, held("OATEAM0001", true)); err != nil {
		t.Fatalf("the runtime's own team was refused: %v", err)
	}
	for _, h := range []*oasetup.HeldApplicationManifest{held("OTHERTEAM1", true), held("OATEAM0001", false), nil,
		{Code: identity.Code{TeamID: "OATEAM0001", TeamAnchored: true}, Proof: identity.ProofBound}} {
		if err := protectedNameTrust(ctx, h); readingOf(err) != trustKnownUntrusted {
			t.Fatalf("%+v vouched for a protected name: %v", h, err)
		}
	}

	fakeRuntimeSigner(t, "")
	if err := protectedNameTrust(ctx, held("OTHERTEAM1", true)); readingOf(err) != trustKnownUntrusted {
		t.Fatalf("a runtime without a signer or an admin-owned install vouched: %v", err)
	}
}

// A per-user copy of the signed gateway keeps the runtime's Team ID on its
// own signature; a copy whose signature names another team, with bytes no
// install or catalog vouches for, is refused.
func TestMacPerUserCopyKeepsRuntimeTeam(t *testing.T) {
	savedFolders := runtimeInstallFolders
	savedFile, savedFolder := machineOwnedFile, machineOwnedFolder
	t.Cleanup(func() {
		runtimeInstallFolders = savedFolders
		machineOwnedFile, machineOwnedFolder = savedFile, savedFolder
	})
	install := t.TempDir()
	runtimeInstallFolders = func() (string, string) { return install, install + "/catalogs" }
	machineOwnedFile = func(string) error { return nil }
	machineOwnedFolder = func(string) error { return nil }
	fakeRuntimeSigner(t, "OATEAM0001")
	copy := t.TempDir() + "/oa-claude-integration"
	if err := os.WriteFile(copy, []byte("a per-user copy"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	signed := func(team string) *oasetup.HeldApplicationManifest {
		return &oasetup.HeldApplicationManifest{Code: identity.Code{Trusted: true, TeamID: team, TeamAnchored: true}, Proof: identity.ProofBound, Program: copy}
	}
	if err := protectedNameTrust(ctx, signed("OATEAM0001")); err != nil {
		t.Fatalf("a per-user copy with the runtime's team was refused: %v", err)
	}
	if err := protectedNameTrust(ctx, signed("OTHERTEAM1")); readingOf(err) != trustKnownUntrusted {
		t.Fatalf("a copy signed by another team was admitted: %v", err)
	}
}

// fakeRuntimeSigner makes team the runtime's signer and judges a held
// image by its fixture Code, which stands for the signature Security would
// read.
func fakeRuntimeSigner(t *testing.T, team string) {
	saved := heldSameSigner
	t.Cleanup(func() { heldSameSigner = saved })
	heldSameSigner = func(held *oasetup.HeldApplicationManifest) bool {
		return team != "" && held.Code.Trusted && held.Proof == identity.ProofBound && held.Code.TeamAnchored && held.Code.TeamID == team
	}
}
