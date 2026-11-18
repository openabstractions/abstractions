package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// enginePackageTakeoverWhy is the reason recorded on rules an engine
// package took over from the program it replaced.
const enginePackageTakeoverWhy = "Taken over by the installed engine package"

// movePackageRules moves every rule of the program from to the program to,
// or copies them when sourceStays: the program from still serves another
// facet, keeps its rules, its image pins and the rules it set, and its
// answering rights stay with it alone. It carries each other subject's rule whose target names from's path to
// the same target at to's path, in one rights edit. Where both programs
// hold a rule on one target the stricter stands (rights.SubjectMove
// Strict). On a copy, a rule of to set after from's rule on that target
// stands. A policy that cannot be read or written moves nothing.
func (r *runtimeRights) movePackageRules(ctx context.Context, from, to string, sourceStays bool) error {
	return r.movePackageRulesWith(ctx, from, to, rights.SubjectMove{Strict: true, Copy: sourceStays})
}

// movePackageBlocks copies the Blocks of the program from to the program
// to, and carries each other subject's Block
// whose target names from's path to the same target at to's path, in one
// rights edit. from's permits and answering rights stay with it: a permit
// the person deleted from to stays deleted.
// A copy keeps from's Blocks with its permits, so a registry edit that
// fails after it leaves from's rules whole; a rule the person set on to
// after from's Block stands.
func (r *runtimeRights) movePackageBlocks(ctx context.Context, from, to string, _ bool) error {
	return r.movePackageRulesWith(ctx, from, to, rights.SubjectMove{Strict: true, Copy: true, BlocksOnly: true})
}

func (r *runtimeRights) movePackageRulesWith(ctx context.Context, from, to string, move rights.SubjectMove) error {
	if r == nil || r.policy == nil {
		return errors.New("rights are not running")
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		return err
	}
	src := rwire.Subject{Account: r.owner, Program: from}
	dst := rwire.Subject{Account: r.owner, Program: to}
	var carries []rights.RuleCarry
	for _, rule := range snapshot.Rules {
		if rule.Subject.Account == src.Account && identity.SameSubjectProgram(rule.Subject.Program, from) {
			continue
		}
		next, ok := retargetProgramResource(rule.Resource, from, to)
		if !ok || rights.IsMetaRule(rule.Action, next) || !rights.ValidDecisionQuery(rule.Action, next) {
			continue
		}
		carry := rights.RuleCarry{Subject: rule.Subject, Action: rule.Action, To: next, Blocks: []string{rule.Resource}}
		if !move.BlocksOnly {
			carry.Permits = []string{rule.Resource}
		}
		carries = append(carries, carry)
	}
	// The rules arrive pinned to the image the caller checked, held open
	// from its check to this write.
	pin, release, err := checkedImagePin(ctx, to)
	if err != nil {
		return err
	}
	defer release()
	move.Pin = pin
	r.kept()
	moved, err := r.policy.MoveSubjectRulesWith(ctx, src, dst, carries, move,
		rights.RuleEdit{By: r.self(), Why: enginePackageTakeoverWhy}, ctx.Err)
	if err != nil {
		return err
	}
	slog.Info("engine packages: rules followed the taken-over registration", "from", from, "to", to, "source stays", move.Copy, "blocks only", move.BlocksOnly,
		"moved", moved.Moved, "carried", moved.Carried, "dropped", moved.Dropped, "answering right dropped", moved.Revoked)
	return nil
}

// retargetProgramResource is resource with its trailing program path from
// replaced by to: the whole resource, or the part after a ':' that ends a
// scheme word.
func retargetProgramResource(resource, from, to string) (string, bool) {
	if from == "" || len(resource) < len(from) {
		return "", false
	}
	cut := len(resource) - len(from)
	if !identity.SameSubjectProgram(resource[cut:], from) {
		return "", false
	}
	if cut > 0 && (resource[cut-1] != ':' || strings.ContainsAny(resource[:cut-1], `\/`)) {
		return "", false
	}
	return resource[:cut] + to, true
}
