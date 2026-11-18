//go:build windows

package main

import (
	"context"
	"os"
	"os/user"
	"strconv"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The Panel half of serve's TestSetupFindsHeldCopyWithoutDigestRule: run as
// the real runtime's operator program, Setup's lookup finds the held copy
// through operator@1 and its question says the model is already on this
// computer. inventory@1 hides the same record: the Panel holds content.read
// on no digest.
func TestSetupFindsHeldCopyWithoutDigestRuleFixture(t *testing.T) {
	endpoint := os.Getenv("OA_TEST_HELD_COPY_ENDPOINT")
	if endpoint == "" {
		t.Skip("runs as the Panel of the Serve test that starts the real runtime")
	}
	digest := os.Getenv("OA_TEST_HELD_COPY_DIGEST")
	size, err := strconv.ParseInt(os.Getenv("OA_TEST_HELD_COPY_SIZE"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	server := listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: account.Uid, UID: -1, GID: -1}, Program: os.Getenv("OA_TEST_HELD_COPY_PROGRAM")}
	previous := panelMachine
	panelMachine = func() *facade.Machine { return client.NewVerified(endpoint, server) }
	t.Cleanup(func() { panelMachine = previous })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	plan := setup.ModelPlan{Title: "Held fixture", Assets: []setup.ModelAsset{{ID: "weights", Path: "model.gguf",
		Download: setup.PinnedDownload{SHA256: strings.TrimPrefix(digest, "sha256:"), Bytes: size}}}}
	inventory, err := stepResolveInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lookup, err := stepFindPinned(ctx, plan, inventory)
	if err != nil || lookup.Local == nil || lookup.Local.Object != "held-1" {
		t.Fatalf("Setup's lookup through operator@1: %+v, %v", lookup, err)
	}

	apps, err := panelMachine().ResolveStorageInventory(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if page, err := apps.WithContext(ctx).Find(digest); err != nil || page.Outcome != content.InventoryOutcomePage || len(page.Manifests) != 0 {
		t.Fatalf("inventory@1 showed the Panel a record it may not read: %+v, %v", page, err)
	}

	facts := asks.SetupQuestionFacts{Code: &asks.SetupCodeFact{Title: plan.Title, License: "fixture", Source: "fixture", State: "local",
		DownloadBytes: size, Ref: asks.SetupModelFact{Family: "held-fixture", Digest: digest}}}
	slots, err := asks.SetupFactSlots(facts)
	if err != nil {
		t.Fatal(err)
	}
	body, err := asks.SetupQuestionPresentation(slots)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body.Details, "uses the copy already on this PC") || body.Instruction != "Nothing to download." {
		t.Fatalf("Setup's question: %+v", body)
	}
}
