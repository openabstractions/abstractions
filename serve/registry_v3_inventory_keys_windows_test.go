//go:build windows

package main

import (
	"os"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// TestInventoryStoreProviderReadsExactlyItsKeys registers an inventoryd store
// facet with inventoryd's configuration keys and checks that its kept image
// reads those catalogue keys and no other.
func TestInventoryStoreProviderReadsExactlyItsKeys(t *testing.T) {
	call, _ := messages1608Call(t)
	peer, err := call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	subject, err := identity.SubjectOf(peer, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	held, err := openRegistryProgramImage(t.Context(), peer, program)
	if err != nil {
		t.Fatal(err)
	}
	source := applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
	held.Close()
	d := registration1459Directory(t, t.TempDir())
	d.owner = subject.Account
	r := testRights(t, t.TempDir())
	if err := r.policy.RegisterAction(host.ConfigKeyReadAction); err != nil {
		t.Fatal(err)
	}
	d.programConfigKeyKnown = func(key string) bool {
		return slices.ContainsFunc(wire.ConfigKeyDescriptors(), func(c wire.KeyDescriptor) bool { return c.Key == key })
	}
	d.programConfigKeep = r.keepProviderConfig
	d.programConfigRemove = r.removeProviderConfig
	d.programConfigReconcile = r.retireProviderConfigChecked
	d.askKeep = func(string) error {
		record, _, _, ok := d.programSelfEntry(program)
		if !ok || !d.setProgramQuestion(t.Context(), program, program, "kept-question", record.Revision) {
			t.Fatal("question bind")
		}
		return nil
	}
	stop := d.followProviderConfig(t.Context())
	defer stop()
	candidate := registry3Candidate(t, "oa-setup-picture")
	candidate.Key = program
	candidate.Spec.Program = program
	candidate.State = registration.StatePendingApproval
	candidate.Spec.Providers[0].Services = []string{"abstraction.storage/inventory-source@1"}
	candidate.Spec.Providers[0].Resources = []string{"store:" + localsource.SetupPictureStore}
	candidate.Spec.Providers[0].Models = []registration.ScopedModel{}
	candidate.Spec.Providers[0].ConfigKeys = localsource.ConfigKeys()
	if created := d.publishProgramRegistration(t.Context(), "", true, candidate, &source, "operator"); created.Outcome != registration.OutcomeApplied {
		t.Fatal(created)
	}
	if !d.keepProgramOwned(t.Context(), program, program, "kept-question") {
		t.Fatal("Keep refused")
	}
	for _, key := range localsource.ConfigKeys() {
		if err := d.providerConfigReadProof(t.Context(), peer, key); err != nil {
			t.Fatalf("%s refused: %v", key, err)
		}
	}
	for _, other := range wire.ConfigKeyDescriptors() {
		if slices.Contains(localsource.ConfigKeys(), other.Key) {
			continue
		}
		if d.providerConfigReadProof(t.Context(), peer, other.Key) == nil {
			t.Fatalf("%s authorized beyond inventoryd's keys", other.Key)
		}
	}
}
