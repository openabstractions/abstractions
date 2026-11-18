//go:build windows

package main

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestRegistryTurnOnNativePanelBoundary(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	rights := testRights(t, t.TempDir())
	rights.operators = []string{program}
	if err := rights.install([]string{ActionProviderManage, ActionApplicationManage}, []installationRule{
		{ActionProviderManage, "account"}, {ActionApplicationManage, "account"},
	}); err != nil {
		t.Fatal(err)
	}
	held, err := openPanelImage(t.Context(), fileid.Self, program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	// This test image stands in for the Panel. The default fixture roster
	// reserves the same executable for the runtime instead.
	rights.panels = panelRoster{images: []fileid.Handle{held}, imagePaths: []string{program}}
	rights.applications = d
	d.owner = rights.owner
	d.operator = rights.isOperator
	var panel atomic.Bool
	d.connectPeer = func(ctx context.Context, peer *identity.Peer) bool {
		return panel.Load() && rights.isPanelPeer(ctx, peer)
	}
	endpoint := shortMediationEndpoint(t)
	operator := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: rights}, providers: p}
	host, err := listenRegistry(endpoint, &runtimeRegistry{providers: p, operator: operator}, rights.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	transport := (listen.FrameClient{Endpoint: endpoint, Timeout: time.Duration(runtimeTestBudgetMillis(t, time.Hour)) * time.Millisecond, MaxFrame: 1 << 20}).WithContext(ctx)
	client := wire.NewRegistryClient(transport)
	current := registration.NewRegistryV3Client(transport)
	maskOnly := "withdrawn-provider"
	if err := p.disable(maskOnly); err != nil {
		t.Fatal(err)
	}
	registry3WriteLegacy(t, p.dir, registry3LegacyFile("picture-engine", program))
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "picture-engine"}
	withdrawFollowDisable(t, d, facet)
	if err := p.disable(facet.Name); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		list, err := client.Declarations()
		if err != nil || list.Outcome != wire.DeclarationListOutcomePage || list.Revision == "" {
			t.Fatal("read native registry", list, err)
		}
		return list.Revision
	}
	if out, err := client.TurnOnDeclaration(maskOnly, read()); err != nil || out.Outcome != wire.DeclarationEditOutcomeForbidden {
		t.Fatal("provider manager without Panel proof cleared the off list", out, err)
	}
	registered := providerTurnOnRecord(t, d, facet)
	if out, err := current.SetEnabled(registered.Revision, facet, true); err != nil || out.Outcome != registration.OutcomeApplied {
		t.Fatal("provider manager could not enable its registration", out, err)
	}
	assertProviderTurnOnHeld(t, p, facet.Name, "")

	panel.Store(true)
	if out, err := client.TurnOnDeclaration(maskOnly, read()); err != nil || out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal("person could not clear an off-list-only name", out, err)
	}
	registered = providerTurnOnRecord(t, d, facet)
	if out, err := current.SetEnabled(registered.Revision, facet, true); err != nil || out.Outcome != registration.OutcomeApplied {
		t.Fatal("person could not clear the registered provider's hold", out, err)
	}
	if mask, _, err := p.disabledDeclarations(); err != nil || len(mask) != 0 {
		t.Fatal("person did not clear both off-list entries", mask, err)
	}

	legacyName := "legacy-held"
	legacyProgram := copyTestBinaryTo(t, t.TempDir(), legacyName)
	legacy := registry3LegacyFile(legacyName, legacyProgram)
	registry3WriteLegacy(t, p.installation, legacy)
	if err := p.disable(legacyName); err != nil {
		t.Fatal(err)
	}
	panel.Store(false)
	if out, err := client.Declare(read(), legacy.Declaration.wire()); err != nil || out.Outcome != wire.DeclarationEditOutcomeApplied || out.Reason != "disabled" {
		t.Fatal("ordinary native Declare did not preserve the installed hold", out, err)
	}
	assertProviderTurnOnHeld(t, p, legacyName, "")
	panel.Store(true)
	if out, err := client.Declare(read(), legacy.Declaration.wire()); err != nil || out.Outcome != wire.DeclarationEditOutcomeApplied || out.Reason == "disabled" {
		t.Fatal("the person's native Declare did not release the older hold", out, err)
	}
	if mask, _, err := p.disabledDeclarations(); err != nil || mask[legacyName] {
		t.Fatal("the person's legacy Declare kept its mask", mask, err)
	}

	if remoteOfferedMethod(RegistryContract, "TurnOnDeclaration") || remoteOfferedMethod(RegistryV3Contract, "SetEnabled") {
		t.Fatal("person-only operations advertised remotely")
	}
}

func TestRegistryTurnOnLegacyInstallationWaitsForNativeKeep(t *testing.T) {
	run := newSelfRegisteredRun(t)
	d := run.d
	if err := d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	p, _, self := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	p.registrationDirectory = func() *applicationDirectory { return d }
	d.hostBindingOwner.Store(p)
	rights := run.f.a.rights
	if err := rights.policy.RegisterAction(ActionProviderManage); err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: rights.owner, Program: identity.NormalizeSubjectProgram(self)}
	for _, action := range []string{ActionProviderManage, ActionApplicationManage} {
		if err := rights.policy.Set(panel, action, "account", true); err != nil {
			t.Fatal(err)
		}
	}
	held, err := openPanelImage(run.ctx, fileid.Self, self, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	rights.operators = append(rights.operators, self)
	rights.panels = panelRoster{images: []fileid.Handle{held}, imagePaths: []string{self}}
	rights.applications = d
	d.owner, d.operator, d.connectPeer = rights.owner, rights.isOperator, rights.isPanelPeer
	bindFixtureHostRights(t, p, rights)
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	program := copyContainedProgramReviewImage(t, self, raw)
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "legacy-engine"}
	registry3WriteLegacy(t, p.installation, registry3LegacyFile(facet.Name, program))
	if err := p.disable(facet.Name); err != nil {
		t.Fatal(err)
	}
	review := &shippedProgramReview{
		report: func(err error) { t.Error(err) }, lockProviderIntent: p.lockProgramReviewIntent,
	}
	review.attach(run.k)
	p.stopProgramReview = review.closeReview
	p.shippedImagesUnresolved = review.snapshot
	p.programReviewNeed = review.need
	p.programReviewChanged = review.requestRecheck
	p.followInstallationDiscovery(run.ctx)
	if err := p.adoptAtStartup(run.ctx); err != nil {
		t.Fatal(err)
	}

	call, _ := messages1608Call(t)
	host := &registryHost{owner: rights.owner, registry: &runtimeRegistry{
		providers: p, operator: &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: rights}, providers: p},
	}}
	receiver := &registryReceiver{host: host, call: call, ctx: run.ctx}

	func() {
		// Pause the discovery owner and prove the RPC changed only the mask.
		if !p.adoptMu.lock(t.Context()) {
			t.Fatal("the discovery pass did not pause")
		}
		defer p.adoptMu.Unlock()
		before, err := receiver.Declarations()
		if err != nil || len(before.Declarations) != 1 || before.Declarations[0].Why != "operator" || before.Declarations[0].Declaration.Program != "" {
			t.Fatal("off-listed installation projected a raw declaration", before, err)
		}
		if out, err := receiver.TurnOnDeclaration(facet.Name, before.Revision); err != nil || out.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatal("native Panel did not clear the mask", out, err)
		}
		if rows, _, _, _, _, err := d.programRegistrations(run.ctx); err != nil || len(rows) != 0 {
			t.Fatal("Turn on created a registry record", rows, err)
		}
		if mask, _, err := p.disabledDeclarations(); err != nil || mask[facet.Name] {
			t.Fatal("Turn on kept the legacy mask", mask, err)
		}
		preparing, err := receiver.Declarations()
		if err != nil || len(preparing.Declarations) != 1 || preparing.Declarations[0].Why != registrationPreparingReason ||
			preparing.Declarations[0].Declaration.Program != "" || preparing.Declarations[0].Declaration.Endpoint != "" || p.lookup(facet.Name) != nil {
			t.Fatal("raw installation became visible or eligible", preparing, err)
		}
	}()
	if err := p.installationDiscovery.Load().RequestAndWait(); err != nil {
		t.Fatal(err)
	}
	registered := providerTurnOnRecord(t, d, facet)
	if registered.State != registration.StatePendingApproval || registered.Source != registration.SourceInstallation {
		t.Fatal("discovery did not publish an installation pending Keep", registered)
	}
	if names, err := os.ReadDir(p.dir); err != nil || len(names) != 0 {
		t.Fatal("legacy discovery wrote an operator declaration", names, err)
	}
	assertProviderTurnOnHeld(t, p, facet.Name, approvalPendingReason)
	if p.lookup(facet.Name) != nil {
		t.Fatal("discovery made the pending engine eligible")
	}
	on := true
	if out := d.changeProgramFacet(run.ctx, registered.Revision, facet, &on); out.Outcome != registration.OutcomeForbidden || out.Reason != "approval" {
		t.Fatal("SetEnabled bypassed Keep", out)
	}
	question := review.providerQuestion(facet.Name)
	if question == "" {
		t.Fatal("no current native Keep question")
	}
	answer(t, run.f, question, "keep")
	waitDirectory(t, d, func() bool {
		record, found := programRegistrationNow(d, registered.Key)
		return found && record.State == registration.StateEnabled
	})
	reading, ok := d.programReviewReading(run.ctx, registered.Key)
	if !ok || reading.approval.OwnKeep.Question != question || reading.source.ImageSHA256 == "" || reading.record.Source != registration.SourceInstallation {
		t.Fatal("native Keep did not commit the exact installation image", reading)
	}
	files, _, err := p.readCached()
	i := slicesIndexProvider(files, facet.Name)
	if err != nil || i < 0 || files[i].Disabled || files[i].RegistrationKey != registered.Key {
		t.Fatal("kept engine did not become eligible through its registration", files, err)
	}
}

func TestRegistryTurnOnDiscoveryWaitsForOlderSiblingMask(t *testing.T) {
	p, d, program := registry3LegacyFixture(t)
	ctx := t.Context()
	masked := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "older-masked"}
	kept := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "older-kept"}
	incoming := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "new-installed"}
	for _, name := range []string{masked.Name, kept.Name} {
		registry3WriteLegacy(t, p.dir, registry3LegacyFile(name, program))
	}
	if err := p.adoptProgramRegistrations(ctx); err != nil {
		t.Fatal(err)
	}
	registry3KeptLegacyFixtureImage(t, d, program)
	row := providerTurnOnRecord(t, d, kept)
	if err := p.disable(masked.Name); err != nil {
		t.Fatal(err)
	}
	registry3WriteLegacy(t, p.installation, registry3LegacyFile(incoming.Name, program))
	if err := p.discoverProviderRegistrations(ctx, d, true); err != nil {
		t.Fatal(err)
	}
	if after := providerTurnOnRecord(t, d, kept); after.Revision != row.Revision || after.State != registration.StateEnabled ||
		registrationHasFacet(after.Spec, incoming) {
		t.Fatal("discovery displaced the kept registration before the older Turn on", after)
	}
	assertProviderTurnOnHeld(t, p, incoming.Name, registrationPreparingReason)
	assertProviderTurnOnUnheld(t, p, kept.Name)

	release, open := p.lockRegistrationEdit(ctx)
	if !open {
		t.Fatal("registration fence unavailable")
	}
	on := true
	if out := d.changeProgramFacetWithRetirement(ctx, p, release, row.Revision, masked, &on, nil, "", func() error { return nil }); out.Outcome != registration.OutcomeApplied {
		t.Fatal("person could not turn on the older facet", out)
	}
	if err := p.discoverProviderRegistrations(ctx, d, true); err != nil {
		t.Fatal(err)
	}
	if after := providerTurnOnRecord(t, d, incoming); after.State != registration.StatePendingApproval {
		t.Fatal("new installation did not reach Keep after the older mask cleared", after)
	}
	files, _, err := p.readCached()
	serving := servingView(files)
	keptIndex, newIndex := slicesIndexProvider(serving, kept.Name), slicesIndexProvider(serving, incoming.Name)
	if err != nil || keptIndex < 0 || serving[keptIndex].Disabled || newIndex < 0 || !serving[newIndex].Disabled {
		t.Fatal("new preparation displaced the already-kept sibling or acquired its Keep", serving, err)
	}
}
