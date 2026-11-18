package main

import (
	"context"
	"errors"
	"slices"

	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
)

type providerBudgetOperator interface {
	ProgramBudgets(string) (iwire.ProgramBudgetPage, error)
	SetProgramBudget(iwire.ProgramBudgetChange) (iwire.ProgramBudgetResult, error)
}

func providerBudgetChoice(provider string, amount int64) (*iwire.ProgramBudget, error) {
	preset, ok := hostedcatalogue.Lookup(provider)
	binding, err := hostedcatalogue.Select(provider)
	if !ok || err != nil || amount < 0 {
		return nil, errProviderBudget
	}
	units := hostedcatalogue.Observations(binding.Name, binding.Base, binding.Kind, binding.Credential)
	budget := &iwire.ProgramBudget{}
	switch {
	case preset.Budget == "money" && units.Micros:
		budget.MicrosPerDay = amount
	case preset.Budget == "tokens" && units.Tokens:
		budget.TokensPerDay = amount
	default:
		return nil, errProviderBudget
	}
	// A present zero record is the person's explicit No limit choice.
	return budget, nil
}

func readProviderBudgetPage(ctx context.Context, operator providerBudgetOperator, credential string) (iwire.ProgramBudgetPage, error) {
	page, err := operator.ProgramBudgets(credential)
	// An earlier operator@1 answers unknown_method as the generated
	// ServiceError: it keeps no program budget, like an unsupported page.
	if failure := (*iwire.ServiceError)(nil); errors.As(err, &failure) && failure.Code == iwire.ServiceErrorCodeUnknownMethod {
		return iwire.ProgramBudgetPage{}, errProviderBudget
	}
	if err != nil || page.Outcome != iwire.ProgramBudgetReadOutcomePage || page.Revision == "" || !slices.Contains(page.Profiles, "chat") {
		return iwire.ProgramBudgetPage{}, errProviderBudget
	}
	return page, nil
}

func setProviderProgramBudget(ctx context.Context, operator providerBudgetOperator, provider, program string, amount int64) error {
	budget, err := providerBudgetChoice(provider, amount)
	binding, bindingErr := hostedcatalogue.Select(provider)
	if err != nil || bindingErr != nil || program == "" {
		return errProviderBudget
	}
	for range 2 {
		page, err := readProviderBudgetPage(ctx, operator, binding.Credential)
		if err != nil {
			return err
		}
		for _, entry := range page.Entries {
			if entry.Program == program && entry.Budget != nil && *entry.Budget == *budget {
				return nil
			}
		}
		result, err := operator.SetProgramBudget(iwire.ProgramBudgetChange{ExpectedRevision: page.Revision, Credential: binding.Credential, Program: program, Budget: budget})
		if err != nil {
			return errProviderBudget
		}
		if result.Outcome == iwire.ProgramBudgetEditOutcomeApplied {
			return checkProviderProgramBudget(ctx, operator, provider, program, amount)
		}
		if result.Outcome != iwire.ProgramBudgetEditOutcomeConflict {
			return errProviderBudget
		}
	}
	return errProviderBudget
}

func providerConfiguredBudgetChoice(page iwire.ProgramBudgetPage, provider, program string) (*int64, error) {
	preset, ok := hostedcatalogue.Lookup(provider)
	if !ok {
		return nil, errProviderBudget
	}
	for _, entry := range page.Entries {
		if entry.Program != program || entry.Budget == nil {
			continue
		}
		amount := entry.Budget.TokensPerDay
		if preset.Budget == "money" {
			amount = entry.Budget.MicrosPerDay
		}
		expected, err := providerBudgetChoice(provider, amount)
		if err != nil || amount > maxPresetBudget || *expected != *entry.Budget {
			return nil, errProviderBudget
		}
		return &amount, nil
	}
	return nil, nil
}

func checkProviderProgramBudget(ctx context.Context, operator providerBudgetOperator, provider, program string, amount int64) error {
	return checkProviderBudgetConfiguration(ctx, operator, provider, program, amount, true)
}

func checkProviderBudgetConfiguration(ctx context.Context, operator providerBudgetOperator, provider, program string, amount int64, costPreflight bool) error {
	budget, err := providerBudgetChoice(provider, amount)
	binding, bindingErr := hostedcatalogue.Select(provider)
	if err != nil || bindingErr != nil || program == "" {
		return errProviderBudget
	}
	page, err := readProviderBudgetPage(ctx, operator, binding.Credential)
	if err != nil {
		return err
	}
	for _, entry := range page.Entries {
		if costPreflight && entry.Program == program && entry.CostUnreported && budget.MicrosPerDay > 0 {
			return errProviderCostUnreported
		}
		if entry.Program == program && entry.Budget != nil && *entry.Budget == *budget {
			return nil
		}
	}
	return errProviderBudget
}
