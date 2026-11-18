package setup

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/fileid"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

type catalogPictureRoute struct {
	journal Journal
	state   State
	page    fwire.DeclarationListV2
	tools   string
}

// catalogPictureSelection is the current selection custody. The package
// receipt and provider selection identify the engine and model to check.
// Neither provides a current pass for the model's actual file contents.
type catalogPictureSelection struct {
	declaration  fwire.DeclarationWithExtensions
	declaredBy   string
	programKey   string
	packageState catalogPicturePackage
}

type catalogPicturePackage struct {
	artifact Artifact
	rootKey  string
	// selection holds the provider's complete read-only selection, when it has one.
	selection any
}

func (r *catalogPictureRoute) observeModel(ctx context.Context, engine AppID, plan ModelPlan) CatalogPictureObservation {
	if r == nil {
		return catalogPictureUnknown("The current picture model and route could not be read.")
	}
	before, err := r.selection(ctx, engine, plan)
	if err != nil {
		return catalogPictureUnknown(err.Error())
	}
	router, err := discoverRuntime().ResolveRouter(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return catalogPictureUnknown("The normal picture route could not be read.")
	}
	if err := catalogNormalPictureRoute(ctx, func(ctx context.Context, request routerclient.PickRequest) (routerclient.PickResult, error) { return router.WithContext(ctx).Pick(request) }, engine, plan.Model); err != nil {
		return catalogPictureUnknown(err.Error())
	}
	state, err := r.journal.Load(ctx)
	if err != nil || state.Plan.ID != r.state.Plan.ID || state.ApprovedPlanID != r.state.ApprovedPlanID {
		return catalogPictureUnknown("The picture Setup record changed during the route read.")
	}
	page, err := readPictureSetupDeclarations(ctx)
	if err != nil || page.Revision != r.page.Revision {
		return catalogPictureUnknown("The picture registrations changed during the route read.")
	}
	if current := catalogPictureRegistrations(engine, state, page, r.tools); current.State != "" {
		return current
	}
	after := catalogPictureRoute{journal: r.journal, state: state, page: page, tools: r.tools}
	selected, err := after.selection(ctx, engine, plan)
	if err != nil || !reflect.DeepEqual(selected, before) {
		return catalogPictureUnknown("The picture engine or selected model changed during the route read.")
	}
	return catalogPictureUnknown("The normal picture route offers this model through its engine. Its current model files and engine check still need to be verified together.")
}

// catalogNormalPictureRoute uses the normal route's existing snapshot. It
// neither filters to the expected host nor requests a new provider survey.
func catalogNormalPictureRoute(ctx context.Context, pick func(context.Context, routerclient.PickRequest) (routerclient.PickResult, error), engine AppID, model string) error {
	host := PictureHost(engine)
	if host == "" || model == "" {
		return errors.New("The reviewed picture route names no engine or model.")
	}
	result, err := pick(ctx, routerclient.PickRequest{Model: model, Profile: "image"})
	if err != nil {
		return errors.New("The normal picture route could not be read.")
	}
	decision := result.Decision
	if decision.Asked != model || decision.Model != model || decision.Host != host ||
		decision.Verdict != "resident" && decision.Verdict != "would-load" {
		return errors.New("The normal picture route does not offer this exact model through its engine.")
	}
	return nil
}

func (r catalogPictureRoute) selection(ctx context.Context, engine AppID, plan ModelPlan) (catalogPictureSelection, error) {
	var out catalogPictureSelection
	recipe, ok := catalogPictureRecipeFor(engine)
	offer, offered := PictureOfferNamed(r.journal, engine, plan.ID)
	if !ok || !offered || offer.Plan.Model != plan.Model || r.state.Plan.ID == "" || r.state.ApprovedPlanID != r.state.Plan.ID {
		return out, errors.New("The current picture Setup record does not own this reviewed model plan.")
	}
	name := PictureHost(engine)
	row, err := registryRow(r.page, name)
	if err != nil || row == nil || !slices.Contains(row.State.Declaration.Models, "image:"+plan.Model) {
		return out, errors.New("The exact picture model is not declared by this engine.")
	}
	out.declaration = wireEmptyLists(fwire.DeclarationWithExtensions{
		Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions,
	})
	out.declaredBy = row.State.DeclaredBy
	out.programKey, err = catalogPictureProgramKey(ctx, filepath.Join(r.tools, engineProgram(engine)), row.State.Declaration.Program)
	if err != nil {
		return out, err
	}
	out.packageState, err = recipe.packageProof(ctx, r.journal, r.state, out.declaration, plan)
	return out, err
}

func catalogPictureProgramKey(ctx context.Context, installed, declared string) (string, error) {
	options := fileid.Options{Links: fileid.RefuseLinks}
	wanted, err := fileid.Resolve(ctx, fileid.Self, installed, options)
	if err != nil || wanted.IsDir() {
		return "", errors.New("The installed picture engine program could not be checked.")
	}
	observed, err := fileid.Resolve(ctx, fileid.Self, declared, options)
	if err != nil || !observed.Equal(wanted) {
		return "", errors.New("The picture engine registration names a different or unavailable program.")
	}
	return observed.Key(), nil
}
