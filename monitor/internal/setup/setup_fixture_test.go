package setup

import (
	"context"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// testSetupHome points Setup's home at a fresh temporary folder.
func testSetupHome(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	previous := chosenHome.Load()
	chosenHome.Store(&homeChoice{home: Home{Config: filepath.Join(root, "c"), Data: root}})
	t.Cleanup(func() { chosenHome.Store(previous) })
	return root
}

type engineRegistryFake struct {
	declaration     *fwire.DeclarationWithExtensions
	readiness       fwire.DeclarationReadiness
	why             string
	declaredBy      string
	accepted        []string
	pictureStore    *fwire.DeclarationStateV2
	withdrawOutcome fwire.DeclarationEditOutcome
	declareOutcome  fwire.DeclarationEditOutcome
	declareError    error
	declares        int
	events          *[]string
}

func (r *engineRegistryFake) Declarations(context.Context) (fwire.DeclarationListV2, error) {
	page := fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage, Revision: "revision"}
	if r.declaration != nil {
		page.Declarations = []fwire.DeclarationStateV2{{State: fwire.DeclarationState{Declaration: r.declaration.Declaration, Readiness: r.readiness, Why: r.why, DeclaredBy: r.declaredBy, Accepted: r.accepted}, SupportedExtensions: r.declaration.SupportedExtensions}}
	}
	if r.pictureStore != nil {
		page.Declarations = append(page.Declarations, *r.pictureStore)
	}
	return wirePage(page)
}

// wirePage is page as Setup reads it from the runtime: encoded and decoded
// by the registry codec, which drops empty optional lists.
func wirePage(page fwire.DeclarationListV2) (fwire.DeclarationListV2, error) {
	if page.Declarations == nil {
		page.Declarations = []fwire.DeclarationStateV2{}
	}
	for i := range page.Declarations {
		if page.Declarations[i].State.Readiness == 0 {
			page.Declarations[i].State.Readiness = fwire.DeclarationReadinessIdle
		}
		if page.Declarations[i].State.Described == nil {
			page.Declarations[i].State.Described = []fwire.ServiceState{}
		}
	}
	decoded, err := fwire.DecodeDeclarationListV2(fwire.EncodeDeclarationListV2(&page))
	if err != nil {
		return fwire.DeclarationListV2{}, err
	}
	return *decoded, nil
}
func (r *engineRegistryFake) Declare(_ context.Context, _ string, d fwire.DeclarationWithExtensions) (fwire.DeclarationChange, error) {
	r.declares++
	r.declaration = &d
	return fwire.DeclarationChange{Outcome: r.declareOutcome}, r.declareError
}

func (r *engineRegistryFake) ReplacePinned(_ context.Context, _ string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	*r.events = append(*r.events, "replace")
	if r.declaration == nil {
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeConflict, Reason: "name"}, nil
	}
	r.declaration = &fwire.DeclarationWithExtensions{Declaration: d.Declaration, SupportedExtensions: d.SupportedExtensions}
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeApplied}, nil
}
func (r *engineRegistryFake) Withdraw(context.Context, string, string) (fwire.DeclarationChange, error) {
	*r.events = append(*r.events, "withdraw/halt")
	if r.withdrawOutcome == fwire.DeclarationEditOutcomeApplied {
		r.declaration = nil
	}
	return fwire.DeclarationChange{Outcome: r.withdrawOutcome}, nil
}

// The fixture synthesizes only a tiny receipt/tree and journal; it invokes no
// installed adapter, native engine, MSI or security probe.
