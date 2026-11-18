//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-identity/listen"
	torch "github.com/openabstractions/abstraction-provider-pytorch/go/torch"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// Characterize the current receiving paths before removing the Presenter's
// startup calls. Only the registry listener serves. The provider fixture never
// starts its supervisors and the provider files contain no executable code.
func TestPresenterPictureRegistryCompatibility(t *testing.T) {
	private := filepath.Join(t.TempDir(), "owned")
	if err := privatedir.Make(private); err != nil {
		t.Fatal(err)
	}
	// A fresh subtest gives the existing fixtures a new TempDir parent. All
	// of the tools, rights, Asks and registry directories inherit its ACL.
	for _, name := range []string{"TMP", "TEMP", "GOTMPDIR"} {
		t.Setenv(name, private)
	}
	t.Run("native", testPresenterPictureRegistryCompatibility)
}

func testPresenterPictureRegistryCompatibility(t *testing.T) {
	tools := t.TempDir()
	installRuntime := filepath.Join(tools, "openabstractions.exe")
	installPresenter := filepath.Join(tools, "OpenAbstractions Presenter.exe")
	inventory := filepath.Join(tools, "inventoryd.exe")
	pytorch := filepath.Join(tools, "pytorchd.exe")
	for _, path := range []string{installRuntime, installPresenter, inventory, pytorch} {
		writeStateFile(t, path, "MZ")
	}
	operators, roster := operatorSiblings(installRuntime, "")
	defer roster.close()
	if !slices.ContainsFunc(operators, func(path string) bool { return samePrograms(path, installPresenter) }) {
		t.Fatal("the installed Presenter is absent from the installation's operator programs")
	}

	// Model the per-machine tools directory using the same standing seam as
	// TestProductStandingDeclarationIsExempt, bounded to this test directory.
	saved := standingInstallFolders
	standingInstallFolders = func() []string { return []string{tools} }
	t.Cleanup(func() { standingInstallFolders = saved })
	changes, rights := changeGateUnit(t, true)
	rights.peerElevated = func(*identity.Peer) bool { return false }
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	held, err := openPanelImage(t.Context(), fileid.Self, program, fileid.FollowLocalLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	rights.panels.presenters = append(rights.panels.presenters, held)
	rights.panels.presenterPaths = append(rights.panels.presenterPaths, program)
	peer, _ := applicationV3NativePeer(t)
	if !rights.isPresenterPeer(t.Context(), peer) || changes.direct(t.Context(), peer) {
		t.Fatal("the native peer must match Presenter without Panel edit authority")
	}

	providers, _, _ := registry3LegacyFixture(t)
	t.Cleanup(func() { providers.Close() })
	operator := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: rights}, providers: providers}
	endpoint := shortMediationEndpoint(t)
	registry, err := listenRegistry(endpoint, &runtimeRegistry{providers: providers, operator: operator}, rights.owner,
		func(err error) { t.Logf("registry: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { registry.Close() })
	if err := rights.installContext(t.Context(), []string{ActionProviderManage, ActionInventoryProvide, resourceservice.ActionHold},
		installationRules(host.Options{Registry: registry}, nil)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	done := make(chan error, 1)
	go func() { done <- registry.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	calls, endCalls := testWaitContext(t, ctx)
	t.Cleanup(endCalls)
	transport := (listen.FrameClient{Endpoint: endpoint, MaxFrame: 1 << 20}).WithContext(calls)
	client := wire.NewRegistryV2Client(transport)
	read := func() wire.DeclarationListV2 {
		t.Helper()
		page, err := client.Declarations()
		if err != nil || page.Outcome != wire.DeclarationListOutcomePage || page.Revision == "" {
			t.Fatalf("Presenter registry read: %+v %v", page, err)
		}
		return page
	}
	observe := func(name string) *wire.DeclarationState {
		for _, row := range read().Declarations {
			if row.State.Declaration.Name == name {
				return &row.State
			}
		}
		return nil
	}
	assertApplied := func(operation string, change wire.DeclarationChange, err error) {
		t.Helper()
		if err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatalf("%s: %+v %v", operation, change, err)
		}
	}
	assertPending := func(operation string, change wire.DeclarationChange, err error) {
		t.Helper()
		id, hasID := strings.CutPrefix(change.Reason, "pending:")
		if err != nil || change.Outcome != wire.DeclarationEditOutcomeForbidden || !hasID || id == "" {
			t.Fatalf("%s did not await a person: %+v %v", operation, change, err)
		}
	}

	// registerPictureStoreAt declares for an absent first/unconfirmed store.
	// A listed prior store with an old configuration takes Withdraw + Declare.
	store := wire.DeclarationWithExtensions{Declaration: wire.Declaration{
		Name: "oa-setup-picture", Program: inventory, Endpoint: "oa_setup_picture",
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--config", filepath.Join(tools, "store-old.json"), "--config-roots-only"},
		Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.storage/inventory-source@1"},
		Resources: []string{"store:oa-picture"}, Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider,
	}}
	change, err := client.Declare(read().Revision, store)
	assertApplied("picture store Declare", change, err)
	if row := observe(store.Declaration.Name); row == nil || !samePrograms(row.DeclaredBy, program) {
		t.Fatalf("picture store was not persisted as declared by the Presenter peer: %+v", row)
	}
	change, err = client.Withdraw(read().Revision, store.Declaration.Name)
	assertApplied("old picture store Withdraw", change, err)
	if row := observe(store.Declaration.Name); row != nil {
		t.Fatalf("withdrawn picture store is still listed: %+v", row)
	}
	store.Declaration.Arguments[4] = filepath.Join(tools, "store-current.json")
	change, err = client.Declare(read().Revision, store)
	assertApplied("picture store Declare after configuration change", change, err)
	if row := observe(store.Declaration.Name); row == nil || !slices.Equal(row.Declaration.Arguments, store.Declaration.Arguments) {
		t.Fatalf("updated picture store was not persisted: %+v", row)
	}

	// PyTorch's provider component permits Panel product standing. Presenter
	// uses the normal consent path for both declare and a listed set update.
	engine := wire.DeclarationWithExtensions{Declaration: wire.Declaration{
		Name: "pytorch-image", Program: pytorch, Endpoint: "pytorch-image",
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--runtime-program", installRuntime,
			"--root", tools, "--source", filepath.Join(tools, "source", "infer"), "--state", tools,
			"--image-model", torch.Flux2Klein4BTorch.Name, "--resource", torch.DefaultResource},
		Transport: wire.DeclarationTransportNative, Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider,
		Contracts: []string{"abstraction.inference/image@1", "abstraction.storage/content-reader@1", "abstraction.storage/content-writer@1"},
		Resources: []string{torch.DefaultResource, "profile:image"}, Models: []string{"image:" + torch.Flux2Klein4BTorch.Name},
	}}
	before := read().Revision
	change, err = client.Declare(before, engine)
	assertPending("PyTorch Declare", change, err)
	if read().Revision != before || observe(engine.Declaration.Name) != nil {
		t.Fatal("unanswered PyTorch Declare changed the registration")
	}

	// The test seeds an older declaration through the existing registry owner.
	// The pending requests stay unanswered throughout this test.
	seed := providerFile{Version: providerFileVersion, Declaration: declarationOf(engine.Declaration), DeclaredBy: "fixture"}
	assertApplied("seed earlier PyTorch declaration", providers.add(read().Revision, seed), nil)
	pinned := wire.PinnedDeclaration{Declaration: engine.Declaration}
	pinned.Declaration.Arguments = slices.Clone(engine.Declaration.Arguments)
	modelArgument := slices.Index(pinned.Declaration.Arguments, "--image-model") + 1
	pinned.Declaration.Arguments[modelArgument] = torch.Flux2Klein4BCompactTorch.Name
	pinned.Declaration.Models = []string{"image:" + torch.Flux2Klein4BCompactTorch.Name}
	before = read().Revision
	change, err = client.ReplacePinned(before, pinned)
	assertPending("PyTorch ReplacePinned", change, err)
	if row := observe(engine.Declaration.Name); row == nil || !slices.Equal(row.Declaration.Models, engine.Declaration.Models) || read().Revision != before {
		t.Fatalf("unanswered PyTorch ReplacePinned changed the registration: %+v", row)
	}
	change, err = client.Withdraw(before, engine.Declaration.Name)
	assertApplied("PyTorch Withdraw", change, err)
	if observe(engine.Declaration.Name) != nil || read().Revision == before {
		t.Fatal("withdrawn PyTorch declaration is still in the registry")
	}
}
