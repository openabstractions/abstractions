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
				return fwire.DeclarationChange{}, errors.New("ambiguous provider registration")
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
		return row.Declaration.Name == name && registryProviderOff(row)
	}) {
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeConflict, Reason: "revision", Revision: page.Revision}, nil
	}
	if selected == "" {
		return legacy.TurnOnDeclaration(name, revision)
	}
	change, err := current.WithContext(ctx).SetEnabled(selected, registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}, true)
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
