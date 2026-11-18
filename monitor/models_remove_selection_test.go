package main

import (
	"context"
	"testing"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

type fakeAccountDefaults map[string]iwire.SelectionPolicyV2

func (f fakeAccountDefaults) ReadAccountDefault(name string) (iwire.SelectionReadV2, error) {
	policy, ok := f[name]
	if !ok {
		return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeUnknown}, nil
	}
	return iwire.SelectionReadV2{Outcome: iwire.SelectionReadOutcomeFound, Revision: "r-" + name, Policy: &policy}, nil
}

func (f fakeAccountDefaults) PutAccountDefault(revision string, policy iwire.SelectionPolicyV2) (iwire.SelectionChange, error) {
	if revision != "r-"+policy.Name {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeConflict}, nil
	}
	f[policy.Name] = policy
	return iwire.SelectionChange{Outcome: iwire.EditOutcomeApplied}, nil
}

func (f fakeAccountDefaults) DeleteAccountDefault(revision, name string) (iwire.SelectionChange, error) {
	if revision != "r-"+name {
		return iwire.SelectionChange{Outcome: iwire.EditOutcomeConflict}, nil
	}
	delete(f, name)
	return iwire.SelectionChange{Outcome: iwire.EditOutcomeApplied}, nil
}

// Remove drops the model from the saved account defaults in the same
// action: a default left empty goes, another keeps its other candidates.
func TestRemoveDropsTheModelFromSavedDefaults(t *testing.T) {
	local := func(model string) iwire.SelectionCandidateV2 {
		return iwire.SelectionCandidateV2{Model: model, Placement: iwire.CandidatePlacementLocal}
	}
	store := fakeAccountDefaults{
		"oa-image-default": {Name: "oa-image-default", Candidates: []iwire.SelectionCandidateV2{local("removed-picture")}},
		"chat":             {Name: "chat", Candidates: []iwire.SelectionCandidateV2{local("removed-alias"), local("kept-chat")}},
		"video":            {Name: "video", Candidates: []iwire.SelectionCandidateV2{local("other-video")}},
	}
	previous := removeSelectionStore
	removeSelectionStore = func(context.Context) (accountDefaultStore, error) { return store, nil }
	t.Cleanup(func() { removeSelectionStore = previous })
	if err := forgetRemovedModel(t.Context(), []string{"removed-picture", "removed-alias"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := store["oa-image-default"]; ok {
		t.Fatal("a default naming only the removed model stays")
	}
	if got := store["chat"].Candidates; len(got) != 1 || got[0].Model != "kept-chat" {
		t.Fatalf("chat default: %+v", got)
	}
	if got := store["video"].Candidates; len(got) != 1 {
		t.Fatalf("another default changed: %+v", got)
	}
}

// Remove drops a name from the saved defaults once, after its last copy:
// a second copy on the model host or a second host serving the name keeps
// it.
func TestRemoveKeepsANameTheRuntimeStillLists(t *testing.T) {
	local := iwire.SelectionCandidateV2{Model: "shared-chat", Placement: iwire.CandidatePlacementLocal}
	for _, state := range []struct {
		name    string
		hosted  []modelHostHostedEntry
		catalog []rclient.Family
		kept    bool
	}{
		{"second copy", []modelHostHostedEntry{{Name: "shared-chat", Store: "other", Object: "copy-2"}}, nil, true},
		{"second host", nil, []rclient.Family{{Family: "shared", Names: []rclient.Alias{{Host: "other-host", Name: "shared-chat"}}}}, true},
		{"last copy", nil, []rclient.Family{{Family: "shared", Names: []rclient.Alias{{Host: product.ModelHost, Name: "shared-chat"}}}}, false},
	} {
		t.Run(state.name, func(t *testing.T) {
			store := fakeAccountDefaults{"chat": {Name: "chat", Candidates: []iwire.SelectionCandidateV2{local}}}
			previousStore, previousCatalog := removeSelectionStore, libraryReadCatalog
			removeSelectionStore = func(context.Context) (accountDefaultStore, error) { return store, nil }
			libraryReadCatalog = func(context.Context) (rclient.ModelsSnapshot, error) {
				return rclient.ModelsSnapshot{Models: state.catalog}, nil
			}
			t.Cleanup(func() { removeSelectionStore, libraryReadCatalog = previousStore, previousCatalog })
			p := &servicePanel{}
			if err := forgetRemovedModel(t.Context(), p.modelsNoLongerListed(t.Context(), []string{"shared-chat"}, state.hosted)); err != nil {
				t.Fatal(err)
			}
			if _, ok := store["chat"]; ok != state.kept {
				t.Fatalf("chat default kept=%v, want %v", ok, state.kept)
			}
		})
	}
}
