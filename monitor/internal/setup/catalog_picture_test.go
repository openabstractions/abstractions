package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

func TestCatalogPictureRegistryObservation(t *testing.T) {
	tools := t.TempDir()
	engine := fwire.DeclarationWithExtensions{Declaration: fwire.Declaration{
		Name: pyTorchProviderID, Program: filepath.Join(tools, engineProgram(PyTorch)),
	}}
	store := pictureStoreDeclaration(filepath.Join(tools, "inventoryd.exe"), filepath.Join(tools, "inventoryd.json"))
	declarer := filepath.Join(tools, "Abstraction Panel.exe")
	for _, tt := range []struct {
		name string
		edit func(*State, *fwire.DeclarationListV2)
		want string
	}{
		{name: "both registrations idle"},
		{name: "first setup before registration", edit: func(s *State, p *fwire.DeclarationListV2) {
			s.EngineDeclarations, s.PictureStore, p.Declarations = nil, nil, nil
		}},
		{name: "lost reply from first setup", edit: func(s *State, p *fwire.DeclarationListV2) {
			s.EngineDeclarations, s.PictureStore, p.Declarations = nil, nil, p.Declarations[:1]
		}},
		{name: "confirmed engine missing", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations = p.Declarations[1:]
		}, want: "registration_missing"},
		{name: "confirmed store missing", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations = p.Declarations[:1]
		}, want: "registration_missing"},
		{name: "unconfirmed store missing", edit: func(s *State, p *fwire.DeclarationListV2) {
			s.PictureStore.Confirmed = false
			p.Declarations = p.Declarations[:1]
		}},
		{name: "turned off while engine starts", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations[0].State.Readiness, p.Declarations[0].State.Why = fwire.DeclarationReadinessStarting, "launched"
			p.Declarations[1].State.Readiness, p.Declarations[1].State.Why = fwire.DeclarationReadinessDisabled, "operator"
		}, want: "turned_off"},
		{name: "program changed", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations[0].State.Readiness, p.Declarations[0].State.Why = fwire.DeclarationReadinessDisabled, "program:changed"
		}, want: "program_question"},
		{name: "program could not be verified", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations[0].State.Readiness, p.Declarations[0].State.Why = fwire.DeclarationReadinessNotReady, "program:unverified"
		}, want: "could_not_check"},
		{name: "provider starting", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations[0].State.Readiness, p.Declarations[0].State.Why = fwire.DeclarationReadinessStarting, "launched"
		}, want: "starting"},
		{name: "ambiguous engine", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations = append(p.Declarations, p.Declarations[0])
		}, want: "could_not_check"},
		{name: "same name different engine", edit: func(_ *State, p *fwire.DeclarationListV2) {
			p.Declarations[0].State.Declaration.Program = filepath.Join(tools, "other.exe")
		}, want: "could_not_check"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := State{EngineDeclarations: map[AppID]fwire.DeclarationWithExtensions{PyTorch: engine},
				PictureStore: &pictureStoreRecord{Declaration: store, Confirmed: true}}
			page := fwire.DeclarationListV2{Outcome: fwire.DeclarationListOutcomePage, Revision: "current",
				Declarations: []fwire.DeclarationStateV2{presenterPictureRow(engine, declarer), presenterPictureRow(store, declarer)}}
			if tt.edit != nil {
				tt.edit(&state, &page)
			}
			if got := catalogPictureRegistrations(PyTorch, state, page, tools); got.State != tt.want || tt.want != "" && got.Reason == "" {
				t.Fatalf("observation = %+v, want %q", got, tt.want)
			}
		})
	}
}

func TestCatalogPicturePortableRegistrationUsesInstallationCustody(t *testing.T) {
	tools := t.TempDir()
	engine := fwire.DeclarationWithExtensions{Declaration: fwire.Declaration{
		Name: selectionProviderID, Program: filepath.Join(tools, engineProgram(SelectionEngine)),
	}}
	state := State{PictureStore: &pictureStoreRecord{Confirmed: true}}
	var page fwire.DeclarationListV2
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "registration_missing" {
		t.Fatalf("missing installation registration: %+v", got)
	}
	page.Declarations = []fwire.DeclarationStateV2{presenterPictureRow(engine, filepath.Join(tools, "other.exe"))}
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "could_not_check" {
		t.Fatalf("registration from another declarer: %+v", got)
	}
	page.Declarations[0].State.DeclaredBy = "installation"
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "" {
		t.Fatalf("installation registration should not require the shared store: %+v", got)
	}
	page.Declarations[0].State.Readiness = fwire.DeclarationReadinessDisabled
	page.Declarations[0].State.Why = "program:changed"
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "program_question" || got.Reason != "Waiting for your answer" {
		t.Fatalf("changed installation image should show review: %+v", got)
	}
	page.Declarations[0].State.Why = "operator"
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "turned_off" || got.Reason != "Turned off" {
		t.Fatalf("explicit installation Off should stay Off: %+v", got)
	}
	page.Declarations[0].State.Declaration.Program = ""
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "turned_off" {
		t.Fatalf("off-list status row should stay Off before discovery: %+v", got)
	}
	page.Declarations[0].State.Readiness = fwire.DeclarationReadinessNotReady
	page.Declarations[0].State.Why = "registration:preparing"
	if got := catalogPictureRegistrations(SelectionEngine, state, page, tools); got.State != "preparing" || got.Reason != "Preparing" {
		t.Fatalf("status row should read Preparing before discovery: %+v", got)
	}
}

func TestCatalogPictureLeavesAnEngineWithoutAReadinessRecipeAlone(t *testing.T) {
	feature := FeatureStatus{Installed: true}
	if got := ReadCatalogPicture(t.Context(), Journal{}, AppID("unconfigured"), feature); got.Applies() {
		t.Fatalf("unexpected Catalog readiness observation: %+v", got)
	}
}

func TestCatalogPictureKeepsPreparationSeparateFromReadiness(t *testing.T) {
	prepared := ModelStatus{Plan: testOfferPlan("flux2-klein-4b-compact"), ProviderConfigured: true, Ready: true}
	observed := (CatalogPictureObservation{}).ForModel(t.Context(), PyTorch, prepared)
	if !observed.ProviderConfigured || observed.Ready || observed.ReadinessState != "could_not_check" {
		t.Fatalf("registration substituted for the current model custody and route: %+v", observed)
	}
	interrupted := ModelStatus{Plan: testOfferPlan("flux2-klein-4b-compact"), Approved: true, ProviderConfiguring: true}
	starting := CatalogPictureObservation{State: "starting", Reason: "Waiting for the picture model to become ready."}
	if got := starting.ForModel(t.Context(), PyTorch, interrupted); !got.ProviderConfiguring || got.ReadinessState != "" {
		t.Fatalf("a starting provider took over the interrupted Configure: %+v", got)
	}
	if got := starting.ForModel(t.Context(), PyTorch, prepared); got.Ready || got.ReadinessState != "starting" {
		t.Fatalf("a prepared model must wait for its starting provider: %+v", got)
	}
}

func TestCatalogPictureNormalRouteDecision(t *testing.T) {
	model := testOfferPlan("flux2-klein-4b-compact").Model
	host := PictureHost(PyTorch)
	for _, tt := range []struct {
		name     string
		decision routerwire.Decision
		pickErr  error
		want     bool
	}{
		{name: "resident", decision: routerwire.Decision{Asked: model, Model: model, Host: host, Verdict: "resident"}, want: true},
		{name: "would load", decision: routerwire.Decision{Asked: model, Model: model, Host: host, Verdict: "would-load"}, want: true},
		{name: "sibling alias", decision: routerwire.Decision{Asked: model, Model: testOfferPlan("flux2-klein-4b").Model, Host: host, Verdict: "would-load"}},
		{name: "different request", decision: routerwire.Decision{Asked: "other", Model: model, Host: host, Verdict: "resident"}},
		{name: "different host", decision: routerwire.Decision{Asked: model, Model: model, Host: PictureHost(SelectionEngine), Verdict: "resident"}},
		{name: "hosted", decision: routerwire.Decision{Asked: model, Model: model, Host: host, Verdict: "hosted"}},
		{name: "refused", decision: routerwire.Decision{Asked: model, Host: host, Verdict: "unauthorised"}},
		{name: "unavailable", pickErr: errors.New("router unavailable")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			calls := 0
			pick := func(call context.Context, req routerclient.PickRequest) (routerclient.PickResult, error) {
				calls++
				if call != ctx || req.Model != model || req.Profile != "image" || req.Fresh || req.Allowed != nil {
					t.Fatalf("the check changed the normal picture route request: %+v", req)
				}
				return routerclient.PickResult{Decision: tt.decision}, tt.pickErr
			}
			if err := catalogNormalPictureRoute(ctx, pick, PyTorch, model); calls != 1 || (err == nil) != tt.want {
				t.Fatalf("route check called %d times and returned %v, want pass %t", calls, err, tt.want)
			}
		})
	}
}

func TestCatalogPictureSelectionRefusesSibling(t *testing.T) {
	model := testOfferPlan("flux2-klein-4b-compact")
	route := catalogPictureRoute{
		state: State{Plan: Plan{ID: "reviewed"}, ApprovedPlanID: "reviewed"},
		page: fwire.DeclarationListV2{Declarations: []fwire.DeclarationStateV2{{State: fwire.DeclarationState{
			Declaration: fwire.Declaration{Name: pyTorchProviderID, Models: []string{"image:" + testOfferPlan("flux2-klein-4b").Model}},
		}}}},
	}
	if _, err := route.selection(t.Context(), PyTorch, model); err == nil || err.Error() != "The exact picture model is not declared by this engine." {
		t.Fatalf("the selected model does not inherit proof from its sibling: %v", err)
	}
}

func TestCatalogPictureBindsTheExactInstalledProgram(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, engineProgram(PyTorch))
	if _, err := catalogPictureProgramKey(t.Context(), installed, installed); err == nil {
		t.Fatal("an absent program with the expected name produced a binding")
	}
	if err := os.WriteFile(installed, []byte("stand-in engine"), 0o600); err != nil {
		t.Fatal(err)
	}
	prior, err := catalogPictureProgramKey(t.Context(), installed, installed)
	if err != nil || prior == "" {
		t.Fatalf("installed program: %q, %v", prior, err)
	}
	retired := filepath.Join(root, "retired.exe")
	if err := os.Rename(installed, retired); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte("stand-in engine"), 0o600); err != nil {
		t.Fatal(err)
	}
	current, err := catalogPictureProgramKey(t.Context(), installed, installed)
	if err != nil || current == "" || current == prior {
		t.Fatalf("the installed path still represented the prior program: %q, %v", current, err)
	}
	if _, err := catalogPictureProgramKey(t.Context(), installed, retired); err == nil {
		t.Fatal("the prior declared program stood in for the current installed file")
	}
}
