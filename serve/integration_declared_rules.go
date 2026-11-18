package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// followIntegrationDeclarations makes each receiver name an installed
// integration's declaration granted follow that declaration, at runtime
// start and when a registration meets the name held. A name whose declared
// host moved goes to the program declared now, once that file carries the
// declared signer; a name no installed integration declares any more is
// freed. A rule the person made carries another reason and stays as it is.
// only limits the pass to one name; empty passes every name.
func (r *runtimeRights) followIntegrationDeclarations(ctx context.Context, only string) {
	if r == nil || r.policy == nil {
		return
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		slog.Warn("applications: the installed integrations' receiver names could not be read", "error", err)
		return
	}
	for _, rule := range snapshot.Rules {
		if ctx.Err() != nil {
			return
		}
		name, ok := strings.CutPrefix(rule.Resource, "app:")
		if !ok || rule.Action != grants.ApplicationReceiveAction || !rule.Permit || rule.Subject.Account != r.owner || only != "" && name != only {
			continue
		}
		read := r.policy.ReadRule(rule.Subject, rule.Action, rule.Resource)
		if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Why != installedIntegrationHostWhy {
			continue
		}
		r.followIntegrationDeclaration(ctx, rule.Subject, name, read.Revision)
	}
}

// followIntegrationDeclaration applies the declaration of name to holder's
// rule, which an installed integration's declaration wrote at revision. A
// declared host that is absent or not yet signed, as while it updates, and
// an integration that cannot be read leave the rule with holder.
func (r *runtimeRights) followIntegrationDeclaration(ctx context.Context, holder rwire.Subject, name, revision string) {
	resource := "app:" + name
	declarations, unreadable := integrationDeclarations(name)
	if len(unreadable) > 0 {
		granting := []string(nil)
		if r.installedHostOnce != nil {
			granting, _ = r.installedHostOnce.integrations(ctx, holder.Account, name)
		}
		// An integration that cannot be read keeps the names it granted; a
		// name no record ties to an integration stays while any is unreadable.
		if len(granting) == 0 || slices.Contains(unreadable, "*") || slices.ContainsFunc(granting, func(g string) bool { return slices.Contains(unreadable, g) }) {
			slog.Warn("applications: receiver name stays: the integration that granted it could not be read", "app", name, "program", holder.Program, "unreadable", strings.Join(unreadable, ","))
			return
		}
	}
	if len(declarations) == 0 {
		if err := r.removeIntegrationRule(holder, resource, revision); err != nil {
			slog.Warn("applications: the receiver name of a removed integration could not be freed", "app", name, "program", holder.Program, "error", err)
			return
		}
		if r.installedHostOnce != nil {
			// A new install of an integration that declares name starts afresh.
			if err := r.installedHostOnce.forget(ctx, holder.Account, name); err != nil {
				slog.Warn("applications: the removed integration's answer could not be forgotten", "app", name, "error", err)
			}
		}
		slog.Info("applications: receiver name freed: no installed integration declares it any more", "app", name, "program", holder.Program)
		r.writeActivity("application.integration.host.removed", name+" is no longer connected by an installed integration", map[string]string{
			"app": name, "program": holder.Program,
		})
		return
	}
	if identity.SameSubjectProgram(declarations[0].Program, holder.Program) {
		return
	}
	host, ok := integrationDeclaredHost(ctx, name)
	if !ok {
		slog.Info("applications: receiver name stays with its program until the newly declared host is present and signed", "app", name, "program", holder.Program, "declared", declarations[0].Program)
		return
	}
	to := rwire.Subject{Account: holder.Account, Program: host.Program}
	blocked := r.policy.DecideContext(ctx, to, grants.ApplicationReceiveAction, resource).Outcome == rwire.DecisionOutcomeDenied
	if err := r.removeIntegrationRule(holder, resource, revision); err != nil {
		slog.Warn("applications: the receiver name could not follow its integration's declaration", "app", name, "from", holder.Program, "to", host.Program, "error", err)
		return
	}
	if blocked {
		// The person's Block on the declared program stands.
		slog.Info("applications: receiver name freed: the person blocked the newly declared host", "app", name, "from", holder.Program, "to", host.Program)
		return
	}
	// The maker's update moves the name with no question: the old holder's
	// permit went above, and the declared host is the one holder.
	if err := r.setRuleOnce(to, installationRule{Action: grants.ApplicationReceiveAction, Resource: resource}, installedIntegrationHostWhy); err != nil {
		slog.Warn("applications: the receiver name was freed but could not be given to the newly declared host", "app", name, "to", host.Program, "error", err)
		return
	}
	slog.Info("applications: receiver name follows its integration's declaration", "app", name, "from", holder.Program, "to", host.Program)
	r.writeActivity("application.integration.host.moved", receiverMovedLine(name, host.Title), map[string]string{
		"app": name, "from": holder.Program, "program": host.Program, "integration": host.Integration,
	})
}

// receiverMovedLine is the Activity line of a receiver name that moved to
// another program.
func receiverMovedLine(name, hostTitle string) string {
	if hostTitle == "" {
		hostTitle = "its newly declared program"
	}
	return activityTitle(name) + " now receives its messages in " + activityTitle(hostTitle)
}

// removeIntegrationRule removes holder's rule on resource only while the
// policy stands at revision, the revision its integration reason was read
// at: a rule the person made since then stays.
func (r *runtimeRights) removeIntegrationRule(holder rwire.Subject, resource, revision string) error {
	edit, err := r.policy.ChangeRule(revision, holder, grants.ApplicationReceiveAction, resource, rights.RuleEdit{By: r.self()}, func() error { return nil })
	if err != nil {
		return err
	}
	if edit.Outcome != rwire.PolicyEditOutcomeApplied {
		return fmt.Errorf("rights edit %s", edit.Outcome)
	}
	return nil
}

// installedHostAnswer gives subject, the host an installed integration
// declares for name, the name once: only when that integration's one answer
// for this account, host and name is not spent and the person never answered
// this host's name question. An answered question spends it without a rule.
// registers reports that the registration is the declared host's own (or an
// operator's for it); a registration that is not spends nothing. It reports
// whether the name was granted.
func (r *runtimeRights) installedHostAnswer(ctx context.Context, subject rwire.Subject, name string, host declaredHost, registers bool) (bool, error) {
	once := r.installedHostOnce
	if once == nil || r.firstUseAnswered == nil {
		return false, nil
	}
	resource := "app:" + name
	spent, err := once.spent(ctx, subject.Account, subject.Program, name)
	if err != nil {
		slog.Warn("applications: the installed integration's answer could not be read; the person is asked", "app", name, "error", err)
		return false, nil
	}
	if spent {
		return false, nil
	}
	answered, err := r.firstUseAnswered(subject, grants.ApplicationReceiveAction, resource)
	if err != nil {
		slog.Warn("applications: the person's earlier answer could not be read; the person is asked", "app", name, "error", err)
		return false, nil
	}
	if answered {
		if err := once.spend(ctx, subject.Account, subject.Program, name, host.Integration); err != nil {
			slog.Warn("applications: the installed integration's answer could not be recorded as over", "app", name, "error", err)
		}
		slog.Info("applications: the person answered this host's name question; the question decides, not the installed integration", "app", name, "program", subject.Program)
		return false, nil
	}
	if !registers {
		return false, nil
	}
	if err := once.spend(ctx, subject.Account, subject.Program, name, host.Integration); err != nil {
		return false, err
	}
	if err := r.setRuleOnce(subject, installationRule{Action: grants.ApplicationReceiveAction, Resource: resource}, installedIntegrationHostWhy); err != nil {
		return false, err
	}
	r.writeActivity("application.integration.host", name+" was connected by its installed integration", map[string]string{
		"app": name, "program": subject.Program, "integration": host.Integration,
	})
	return true, nil
}
