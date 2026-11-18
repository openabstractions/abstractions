package main

import (
	"context"
	"errors"
	"slices"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

type registryProviderTurnOn struct {
	Name     string `json:"name"`
	Revision string `json:"revision"`
}

func registryProviderOff(state fwire.DeclarationState) bool {
	return state.Role == fwire.DeclarationRoleProvider && state.Readiness == fwire.DeclarationReadinessDisabled &&
		(state.Why == "operator" || state.Why == "registration:disabled")
}

func registryTurnOnRows(list fwire.DeclarationList) map[string]registryProviderTurnOn {
	rows := make(map[string]registryProviderTurnOn)
	if list.Outcome != fwire.DeclarationListOutcomePage || list.Revision == "" {
		return rows
	}
	for _, row := range list.Declarations {
		if registryProviderOff(row) {
			name := row.Declaration.Name
			rows[name] = registryProviderTurnOn{Name: name, Revision: list.Revision}
		}
	}
	return rows
}

func turnOnRegistryProvider(ctx context.Context, registry *fwire.RegistryClient, name, revision string) (fwire.DeclarationChange, error) {
	return setRegistryProvider(ctx, registry, name, revision, true)
}

// turnOffRegistryProvider is the person's Turn off of a provider that is on:
// its program registration is disabled through SetEnabled, which takes back
// what its Allow gave. A provider with no program registration is refused.
func turnOffRegistryProvider(ctx context.Context, registry *fwire.RegistryClient, name, revision string) (fwire.DeclarationChange, error) {
	return setRegistryProvider(ctx, registry, name, revision, false)
}

func setRegistryProvider(ctx context.Context, registry *fwire.RegistryClient, name, revision string, enabled bool) (fwire.DeclarationChange, error) {
	legacy := registry.WithContext(ctx)
	current, err := panelMachine().ResolveRegistryV3(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return fwire.DeclarationChange{}, err
	}
	rows, err := programRegistrationList(ctx, contextProgramRegistry{current})
	if err != nil {
		return fwire.DeclarationChange{}, err
	}
	var selected string
	for _, record := range rows {
		if slices.ContainsFunc(record.Spec.Providers, func(facet registration.ProviderFacet) bool { return facet.Name == name }) {
			if record.Revision == "" || selected != "" {
				return fwire.DeclarationChange{}, errors.New("ambiguous registration")
			}
			selected = record.Revision
		}
	}
	page, err := legacy.Declarations()
	if err != nil {
		return fwire.DeclarationChange{}, err
	}
	if page.Outcome != fwire.DeclarationListOutcomePage {
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeUnavailable}, nil
	}
	if page.Revision != revision || !slices.ContainsFunc(page.Declarations, func(row fwire.DeclarationState) bool {
		return row.Declaration.Name == name && registryProviderOff(row) == enabled
	}) {
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeConflict, Reason: "revision", Revision: page.Revision}, nil
	}
	if selected == "" && enabled {
		return legacy.TurnOnDeclaration(name, revision)
	}
	if selected == "" {
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeUnavailable, Reason: "registration_review"}, nil
	}
	change, err := current.WithContext(ctx).SetEnabled(selected, registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}, enabled)
	if err != nil {
		return fwire.DeclarationChange{}, err
	}
	out := fwire.DeclarationChange{Reason: change.Reason, Revision: change.Revision}
	switch change.Outcome {
	case registration.OutcomeApplied:
		out.Outcome = fwire.DeclarationEditOutcomeApplied
	case registration.OutcomeConflict:
		out.Outcome = fwire.DeclarationEditOutcomeConflict
	case registration.OutcomeNotFound:
		out.Outcome = fwire.DeclarationEditOutcomeUnknown
	case registration.OutcomeForbidden:
		out.Outcome = fwire.DeclarationEditOutcomeForbidden
	case registration.OutcomeInvalid:
		out.Outcome = fwire.DeclarationEditOutcomeInvalid
	default:
		out.Outcome = fwire.DeclarationEditOutcomeUnavailable
	}
	return out, nil
}
