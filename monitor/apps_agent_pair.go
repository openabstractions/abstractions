package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
)

// agentPair is a helper's program and the program of the app the runtime
// names as its host.
type agentPair struct{ helper, host string }

// agentPairsOf lists the helper and host programs the runtime joins.
var agentPairsOf = func(ctx context.Context) []agentPair {
	hosts := agentHostsOf(ctx)
	if len(hosts) == 0 {
		return nil
	}
	applications, err := panelMachine().ResolveApplicationsV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		slog.Warn("the app pairs are not read: {cause}", "component", "apps", "cause", err)
		return nil
	}
	snapshot, err := applications.WithContext(ctx).Observe("", 0)
	if err != nil || snapshot.Outcome != fwire.ApplicationOutcomePage {
		slog.Warn("the app pairs are not read: {cause}", "component", "apps", "cause", fmt.Sprint(err, snapshot.Outcome))
		return nil
	}
	programs := map[string]string{}
	for _, entry := range snapshot.Applications {
		if entry.Scope == fwire.ScopeLocal {
			programs[entry.Descriptor.Name] = entry.Descriptor.Program
		}
	}
	var pairs []agentPair
	for helper, host := range hosts {
		if programs[helper] != "" && programs[host] != "" {
			pairs = append(pairs, agentPair{helper: programs[helper], host: programs[host]})
		}
	}
	return pairs
}

// programRules maps each rule of one account's programs to its answer, by
// program, leaving out the receive rule, which only a helper holds.
type programRules map[string]map[string]bool

// accountRulesOf reads every saved rule of account, plain and typed.
var accountRulesOf = func(ctx context.Context, account string) (programRules, error) {
	rules := programRules{}
	add := func(program, key string, permit bool) {
		if filepath.IsAbs(program) {
			program = identity.NormalizeSubjectProgram(program)
		}
		if rules[program] == nil {
			rules[program] = map[string]bool{}
		}
		rules[program][key] = permit
	}
	operator, err := panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	for cursor := ""; ; {
		page, err := operator.ListPolicyContext(ctx, cursor, 64)
		if err != nil {
			return nil, err
		}
		if page.Outcome.String() != "page" {
			return nil, fmt.Errorf("the saved rules answered %v", page.Outcome)
		}
		for _, rule := range page.Rules {
			if rule.Subject.Account == account && rule.Action != grants.ApplicationReceiveAction {
				add(rule.Subject.Program, rule.Action+"\x00"+rule.Resource, rule.Permit)
			}
		}
		if cursor = page.Next; cursor == "" {
			break
		}
	}
	selectors, err := panelMachine().ResolveRightsOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if selectorUnsupported(err) {
		return rules, nil
	}
	if err != nil {
		return nil, err
	}
	for cursor := ""; ; {
		page, err := selectors.ListSelectorRulesContext(ctx, cursor, 64)
		if err != nil {
			return nil, err
		}
		if page.Outcome.String() != "page" {
			return nil, fmt.Errorf("the saved typed rules answered %v", page.Outcome)
		}
		for _, record := range page.Records {
			rule := record.Rule
			if rule.Subject.Account == account && rule.Selection.Permission.Action != grants.ApplicationReceiveAction {
				add(rule.Subject.Program, fmt.Sprintf("typed\x00%+v", rule.Selection), rule.Permit)
			}
		}
		if cursor = page.Next; cursor == "" {
			break
		}
	}
	return rules, nil
}

// pairAgrees reports whether the helper and the host hold the same answers.
// A program's answers are those saved under its path and under the address
// the asking side decides it by. Rules that do not read, an address that is
// not known now, or one rule saved with two answers count as different.
func pairAgrees(ctx context.Context, account string, pair agentPair) bool {
	rules, err := accountRulesOf(ctx, account)
	if err != nil {
		slog.Warn("the saved rules of an app pair are not read: {cause}", "component", "apps", "cause", err)
		return false
	}
	helper, ok := rules.of(pair.helper)
	if !ok {
		return false
	}
	host, ok := rules.of(pair.host)
	return ok && maps.Equal(helper, host)
}

// of is the answers saved for the program at path, under its path and its
// address. ok is false when the address is not known now or the two hold
// different answers for one rule.
func (rules programRules) of(path string) (map[string]bool, bool) {
	address, known := programAddressOf(path)
	if !known {
		slog.Warn("the address of {program} is not known now", "component", "apps", "program", path)
		return nil, false
	}
	out := maps.Clone(rules[identity.NormalizeSubjectProgram(path)])
	if out == nil {
		out = map[string]bool{}
	}
	for key, permit := range rules[address] {
		if was, ok := out[key]; ok && was != permit {
			return nil, false
		}
		out[key] = permit
	}
	return out, true
}

// programAddressOf is the address the asking side decides the program at
// path by.
var programAddressOf = func(path string) (string, bool) {
	facts := identity.FactsOfPath(path)
	address, ok := identity.ProgramAddress(facts)
	return address, ok || facts.PackageUnknown == nil && address == ""
}

// pairedHelper is the helper program a permission picked on the host's row
// is also written for: the host is joined with a helper, the two hold the
// same answers, and the action is one a host may hold.
func pairedHelper(ctx context.Context, account, program, action string) (string, bool) {
	if action == grants.ApplicationReceiveAction {
		return "", false
	}
	program = identity.NormalizeSubjectProgram(program)
	for _, pair := range agentPairsOf(ctx) {
		if identity.NormalizeSubjectProgram(pair.host) == program && pairAgrees(ctx, account, pair) {
			return pair.helper, true
		}
	}
	return "", false
}
