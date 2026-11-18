package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// On macOS a protected name needs a valid signature anchored to Apple with
// the running runtime's own Team ID. A runtime without a Team ID admits as
// before and says so once.
func TestMacProtectedNameNeedsRuntimeTeam(t *testing.T) {
	saved := runtimeTeamID
	t.Cleanup(func() { runtimeTeamID = saved })
	fakeTeamCheck(t)
	held := func(team string, anchored bool) *heldApplicationManifest {
		return &heldApplicationManifest{Code: identity.Code{Trusted: true, TeamID: team, TeamAnchored: anchored}, Proof: identity.ProofBound}
	}
	ctx := context.Background()

	runtimeTeamID = func() (string, error) { return "OATEAM0001", nil }
	if err := protectedNameTrust(ctx, held("OATEAM0001", true)); err != nil {
		t.Fatalf("the runtime's own team was refused: %v", err)
	}
	for _, h := range []*heldApplicationManifest{held("OTHERTEAM1", true), held("OATEAM0001", false), nil,
		{Code: identity.Code{TeamID: "OATEAM0001", TeamAnchored: true}, Proof: identity.ProofBound}} {
		if err := protectedNameTrust(ctx, h); readingOf(err) != trustKnownUntrusted {
			t.Fatalf("%+v vouched for a protected name: %v", h, err)
		}
	}

	runtimeTeamID = func() (string, error) { return "", errors.New("the runtime's signature is being read") }
	if err := protectedNameTrust(ctx, held("OATEAM0001", true)); readingOf(err) != trustNotKnown {
		t.Fatalf("an unread runtime signature answered: %v", err)
	}

	var logged bytes.Buffer
	savedLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(savedLog) })
	runtimeTeamID = func() (string, error) { return "", nil }
	uncheckedOnce = sync.Once{}
	for range 2 {
		if err := protectedNameTrust(ctx, held("OTHERTEAM1", true)); err != nil {
			t.Fatalf("a runtime without a Team ID refused: %v", err)
		}
	}
	if n := strings.Count(logged.String(), "protected names are unchecked"); n != 1 {
		t.Fatalf("want one log line, got %d:\n%s", n, logged.String())
	}
}

// A per-user copy of the signed gateway keeps the runtime's Team ID on its
// own signature; a copy whose signature names another team, with bytes no
// install or catalog vouches for, is refused.
func TestMacPerUserCopyKeepsRuntimeTeam(t *testing.T) {
	savedTeam, savedFolders := runtimeTeamID, runtimeInstallFolders
	savedFile, savedFolder := machineOwnedFile, machineOwnedFolder
	t.Cleanup(func() {
		runtimeTeamID, runtimeInstallFolders = savedTeam, savedFolders
		machineOwnedFile, machineOwnedFolder = savedFile, savedFolder
	})
	install := t.TempDir()
	runtimeInstallFolders = func() (string, string) { return install, install + "/catalogs" }
	machineOwnedFile = func(string) error { return nil }
	machineOwnedFolder = func(string) error { return nil }
	fakeTeamCheck(t)
	runtimeTeamID = func() (string, error) { return "OATEAM0001", nil }
	copy := t.TempDir() + "/oa-claude-integration"
	if err := os.WriteFile(copy, []byte("a per-user copy"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	signed := func(team string) *heldApplicationManifest {
		return &heldApplicationManifest{Code: identity.Code{Trusted: true, TeamID: team, TeamAnchored: true}, Proof: identity.ProofBound, program: copy}
	}
	if err := protectedNameTrust(ctx, signed("OATEAM0001")); err != nil {
		t.Fatalf("a per-user copy with the runtime's team was refused: %v", err)
	}
	if err := protectedNameTrust(ctx, signed("OTHERTEAM1")); readingOf(err) != trustKnownUntrusted {
		t.Fatalf("a copy signed by another team was admitted: %v", err)
	}
}

// fakeTeamCheck judges a held image's team requirement by its fixture Code,
// which stands for the signature Security would read.
func fakeTeamCheck(t *testing.T) {
	saved := heldTeamCheck
	t.Cleanup(func() { heldTeamCheck = saved })
	heldTeamCheck = func(held *heldApplicationManifest, team string) error {
		if held.Code.Trusted && held.Proof == identity.ProofBound && held.Code.TeamAnchored && held.Code.TeamID == team {
			return nil
		}
		return errors.Join(errImageUntrusted, identity.ErrTeamRequirement)
	}
}
