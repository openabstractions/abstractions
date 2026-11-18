package setup

import (
	"context"
	"os"
	"path/filepath"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

type catalogPictureRecipe struct {
	packageProof         func(context.Context, Journal, State, fwire.DeclarationWithExtensions, ModelPlan) (catalogPicturePackage, error)
	installedDeclaration bool
	pictureStore         bool
}

func catalogPictureRecipeFor(engine AppID) (catalogPictureRecipe, bool) {
	recipe, ok := pictureRecipeFor(engine)
	return recipe.catalog, ok && recipe.catalog.packageProof != nil
}

// CatalogPictureObservation is the Panel's read-only diagnosis. It is not a
// staging receipt or authorization to change the model or its registration.
type CatalogPictureObservation struct {
	State  string
	Reason string
	route  *catalogPictureRoute
}

// Applies reports whether the engine has a Catalog readiness recipe.
func (o CatalogPictureObservation) Applies() bool {
	return o.State != "" || o.route != nil
}

func catalogPictureUnknown(reason string) CatalogPictureObservation {
	return CatalogPictureObservation{State: "could_not_check", Reason: reason}
}

// ReadCatalogPicture observes the current installed adapter and its approved
// registry rows. The Catalog uses one observation for all of its model rows.
// In particular, this path never runs an engine check or opens a model store.
func ReadCatalogPicture(ctx context.Context, journal Journal, engine AppID, feature FeatureStatus) CatalogPictureObservation {
	if _, ok := catalogPictureRecipeFor(engine); !ok {
		return CatalogPictureObservation{}
	}
	if !feature.Installed {
		reason := adapterRestoreSentence(engineFeatureTitle(engine))
		if feature.Reason == reason {
			return CatalogPictureObservation{State: "program_missing", Reason: reason}
		}
		return catalogPictureUnknown("The installed picture engine program could not be checked.")
	}
	state, err := journal.Load(ctx)
	if err != nil {
		return catalogPictureUnknown("The picture Setup record could not be read.")
	}
	page, err := readPictureSetupDeclarations(ctx)
	if err != nil {
		return catalogPictureUnknown("The current picture registrations could not be read.")
	}
	panel, err := os.Executable()
	if err != nil {
		return catalogPictureUnknown("The installed picture engine program could not be checked.")
	}
	tools := filepath.Dir(panel)
	observation := catalogPictureRegistrations(engine, state, page, tools)
	if observation.State == "" {
		observation.route = &catalogPictureRoute{journal: journal, state: state, page: page, tools: tools}
	}
	return observation
}

func catalogPictureRegistrations(engine AppID, state State, page fwire.DeclarationListV2, tools string) CatalogPictureObservation {
	recipe, ok := catalogPictureRecipeFor(engine)
	if !ok {
		return CatalogPictureObservation{}
	}
	row, err := pictureRegistryRow(page, PictureHost(engine))
	if err != nil {
		return catalogPictureUnknown("The picture engine has ambiguous registry rows.")
	}
	var observed CatalogPictureObservation
	expected, recorded := state.EngineDeclarations[engine]
	if row == nil {
		if recipe.installedDeclaration || recorded {
			return CatalogPictureObservation{State: "registration_missing", Reason: "Can't make pictures: a registration is missing."}
		}
	} else {
		if row.State.DeclaredBy == "installation" && row.State.Declaration.Program == "" {
			if row.State.Why == "registration:preparing" || row.State.Readiness == fwire.DeclarationReadinessDisabled && row.State.Why == "operator" {
				return catalogPictureRow(engine, row)
			}
		}
		program := filepath.Join(tools, engineProgram(engine))
		if !samePrivatePath(row.State.Declaration.Program, program) {
			return catalogPictureUnknown("The picture engine registration names a different program.")
		}
		if recipe.installedDeclaration {
			if row.State.DeclaredBy != "installation" {
				return catalogPictureUnknown("The picture engine registration does not belong to this installation.")
			}
			observed = catalogPictureRow(engine, row)
		} else if recorded {
			if !filepath.IsAbs(row.State.DeclaredBy) || !catalogPictureDeclarationMatches(row, expected) {
				return catalogPictureUnknown("The picture engine registration does not match the saved Setup record.")
			}
			observed = catalogPictureRow(engine, row)
		}
		// A lost first Configure reply can leave a row without a completed
		// journal entry. Configure owns that recovery.
	}
	if recipe.pictureStore && state.PictureStore != nil {
		row, err := pictureRegistryRow(page, pictureStoreProvider)
		if err != nil {
			return firstCatalogPictureObservation(observed, catalogPictureUnknown("The picture store has ambiguous registry rows."))
		}
		if row == nil && state.PictureStore.Confirmed {
			return firstCatalogPictureObservation(observed, CatalogPictureObservation{State: "registration_missing", Reason: "Can't make pictures: a registration is missing."})
		}
		if row != nil {
			if !filepath.IsAbs(row.State.DeclaredBy) || !catalogPictureDeclarationMatches(row, state.PictureStore.Declaration) {
				return firstCatalogPictureObservation(observed, catalogPictureUnknown("The picture store registration does not match the saved Setup record."))
			}
			return firstCatalogPictureObservation(observed, catalogPictureRow(engine, row))
		}
	}
	return observed
}

// An actionable state takes precedence over a temporary wait or unreadable
// fact from the other registration.
func firstCatalogPictureObservation(engine, store CatalogPictureObservation) CatalogPictureObservation {
	for _, state := range []string{"program_missing", "turned_off", "program_question", "registration_missing", "could_not_check", "preparing", "starting"} {
		if engine.State == state {
			return engine
		}
		if store.State == state {
			return store
		}
	}
	return CatalogPictureObservation{}
}

func catalogPictureDeclarationMatches(row *fwire.DeclarationStateV2, expected fwire.DeclarationWithExtensions) bool {
	actual := fwire.DeclarationWithExtensions{Declaration: row.State.Declaration, SupportedExtensions: row.SupportedExtensions}
	return sameEngineDeclaration(actual, expected)
}

func catalogPictureRow(engine AppID, row *fwire.DeclarationStateV2) CatalogPictureObservation {
	switch row.State.Why {
	case "program:missing":
		if row.State.Declaration.Name != pictureStoreProvider {
			return CatalogPictureObservation{State: "program_missing", Reason: adapterRestoreSentence(engineFeatureTitle(engine))}
		}
	case "operator", "registration:disabled":
		if row.State.Readiness == fwire.DeclarationReadinessDisabled {
			return CatalogPictureObservation{State: "turned_off", Reason: "Turned off"}
		}
	case "program:changed", "approval:pending":
		return CatalogPictureObservation{State: "program_question", Reason: "Waiting for your answer"}
	case "registration:preparing":
		return CatalogPictureObservation{State: "preparing", Reason: "Preparing"}
	case "program:unverified":
		return catalogPictureUnknown("The runtime has not verified the picture program.")
	}
	switch row.State.Readiness {
	case fwire.DeclarationReadinessStarting, fwire.DeclarationReadinessRestarting:
		return CatalogPictureObservation{State: "starting", Reason: "Waiting for the picture provider to become ready."}
	case fwire.DeclarationReadinessIdle, fwire.DeclarationReadinessReady:
		if row.State.Why == "" {
			return CatalogPictureObservation{}
		}
	}
	return catalogPictureUnknown("The picture registration's current readiness could not be confirmed.")
}

// ForModel projects the observation without changing the model controller's
// preparation or recovery. A quiet registry proves only the registration.
// The Catalog cannot claim the chosen model is ready until Storage custody,
// a current engine check, and the same model on the normal route are bound.
func (o CatalogPictureObservation) ForModel(ctx context.Context, engine AppID, status ModelStatus) ModelStatus {
	if _, ok := catalogPictureRecipeFor(engine); !ok || status.Plan.ID == "" {
		return status
	}
	status.Ready = false
	// A provider starting does not take over a first or interrupted
	// preparation. Its existing Configure owner still resolves that plan.
	if o.State == "starting" && !status.ProviderConfigured {
		return status
	}
	if o.State == "" && status.ProviderConfigured && !status.ProviderConfiguring {
		o = o.route.observeModel(ctx, engine, status.Plan)
	}
	if o.State != "" {
		status.ReadinessState, status.ReadinessReason = o.State, o.Reason
	}
	return status
}
