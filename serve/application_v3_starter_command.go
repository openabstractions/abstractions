package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"strings"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A kept manifest restricts one of its commands to the instance's starter
// with a RequestedPermission (architect ruling 2026-11-26, starter command):
//
//	{"action": "abstraction.facade/command.<class>", "resource": {"command": "<kind>.<verb>", "caller": "starter"}, "purpose": "..."}
//
// The declaration grants nothing. It narrows who may call the command: the
// agent whose start receipt names the instance, and the person's operator
// (the Panel). The owner's P17 stop rule is this form.

// decodeStarterCommandResource reads the request's resource canonically, as
// decodeKeptClassResource reads the kept-class form.
func decodeStarterCommandResource(raw string) (string, bool) {
	return grants.DecodeStarterCommandResource([]byte(raw))
}

// starterCommand reports the class of tool when m's offers declare it and a
// request of m restricts it to the starter with that class's command action.
func starterCommand(m *registrationwire.Manifest, tool string) (appmodel.CommandClass, bool) {
	if m == nil || applicationV3BindingTool(tool) {
		return 0, false
	}
	i := slices.IndexFunc(m.Offers.Commands, func(c appmodel.DeclaredCommand) bool { return c.Name == tool })
	if i < 0 {
		return 0, false
	}
	class := m.Offers.Commands[i].Class
	action := "abstraction.facade/command." + class.String()
	declared := slices.ContainsFunc(m.Requests, func(r registrationwire.RequestedPermission) bool {
		command, ok := decodeStarterCommandResource(r.Resource)
		return ok && r.Action == action && command == tool
	})
	return class, declared
}

// starterRequestsOffered reports whether every starter-command request of m
// names a command m offers, in that command's class, that is no binding
// tool, and that no other starter-command request names. Registration
// refuses a manifest that fails it.
func starterRequestsOffered(m *registrationwire.Manifest) bool {
	seen := map[string]bool{}
	for _, r := range m.Requests {
		command, ok := decodeStarterCommandResource(r.Resource)
		if !ok {
			continue
		}
		word, cut := strings.CutPrefix(r.Action, "abstraction.facade/command.")
		requested, known := appmodel.ParseCommandClass(word)
		class, declared := starterCommand(m, command)
		if !cut || !known || seen[command] || !declared || class != requested {
			return false
		}
		seen[command] = true
	}
	return true
}

func applicationV3BindingTool(tool string) bool {
	return strings.HasPrefix(tool, "app_") || slices.Contains(appmodel.BindingTools, tool)
}

// starterOperator reports whether c is the person's operator for a
// starter-only command: the bound Panel at live ingress, which is no agent
// and holds a permitted application.manage. Another program holding
// application.manage, the command-line tool an agent can run included, is
// no operator here (security review 2026-11-26), and an agent never
// qualifies, whatever rules it holds.
func (g *applicationV3Gateway) starterOperator(ctx context.Context, c applicationV3Caller) bool {
	return g.boundPanel(ctx, c) && g.directory.authorized(ctx, c.subject, ActionApplicationManage, "account") == legacy.ApplicationOutcomeApplied
}

// boundPanel reports whether c is the person's bound Panel at live ingress
// and no agent.
func (g *applicationV3Gateway) boundPanel(ctx context.Context, c applicationV3Caller) bool {
	if !g.panelImage(ctx, c) {
		return false
	}
	agent, err := g.agentSubject(ctx, c)
	return err == nil && !agent
}

// panelImage reports whether c runs the person's bound Panel at live ingress.
// An agent may have started it.
func (g *applicationV3Gateway) panelImage(ctx context.Context, c applicationV3Caller) bool {
	return g.policy != nil && g.policy.isPanelPeer(ctx, c.peer) && g.policy.isPanel(c.subject.Program)
}

// panelReads reports whether c's reads of an app's page are decided by
// quietRead alone: the Panel draws the page and never asks for it.
func (g *applicationV3Gateway) panelReads(ctx context.Context, c applicationV3Caller, k *applicationV3Kept) bool {
	return g.policy.decide(ctx, c.subject, "abstraction.facade/command.read", "app:"+k.manifest.Name).Outcome != rights.DecisionOutcomePermitted &&
		g.panelImage(ctx, c)
}

// quietRead is the read decision of app_describe, app_contexts, app_read,
// app_changes, app_job and Commands without a question. A stored rule on
// command.read decides. Without one, the bound Panel's application.read on
// the app, which decides the Apps page, also covers the app's page.
func (g *applicationV3Gateway) quietRead(ctx context.Context, c applicationV3Caller, k *applicationV3Kept) error {
	err := g.quiet(ctx, c, k, "abstraction.facade/command.read")
	if !errors.Is(err, errQuietNotGranted) || !g.panelImage(ctx, c) {
		return err
	}
	switch agent, unread := g.agentSubject(ctx, c); {
	case unread != nil:
		return errQuietUnavailable
	case agent:
		return err
	}
	return g.quiet(ctx, c, k, ActionApplicationRead)
}

// quietReadRefusal is the outcome and reason of a read quietRead did not
// permit. Only a decision that was made answers not_permitted.
func quietReadRefusal(err error) (outcome, reason string) {
	if errors.Is(err, errQuietRefused) {
		return "not_permitted", "rights:not_granted"
	}
	return "unavailable", "rights"
}

// starterHidden reports whether discovery leaves tool out for c: a
// starter-only command is shown to its starter and to the person's operator
// alone (ruling 2026-11-26, point 2).
func (g *applicationV3Gateway) starterHidden(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, s *ownedApplicationSession, tool string) bool {
	_, starter := starterCommand(k.manifest, tool)
	return starter && !s.startedFor(c) && !g.starterOperator(ctx, c)
}

// describedFor is the served description as c reads it through
// app_describe: the starter-only commands c may not call are left out.
func (g *applicationV3Gateway) describedFor(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, s *ownedApplicationSession, d *appmodel.Description) *appmodel.Description {
	if d == nil || !slices.ContainsFunc(d.Commands, func(spec appmodel.CommandSpec) bool { return g.starterHidden(ctx, c, k, s, spec.Name) }) {
		return d
	}
	shown := *d
	shown.Commands = slices.DeleteFunc(slices.Clone(d.Commands), func(spec appmodel.CommandSpec) bool { return g.starterHidden(ctx, c, k, s, spec.Name) })
	return &shown
}

// commandRestrictionsDropped reports a restriction removed from a command
// the app still offers. The person reviews the new access before it applies.
func commandRestrictionsDropped(older, newer []byte) bool {
	decode := func(raw []byte) *registrationwire.Manifest {
		current, _ := oasetup.ApplicationV3RetainedManifest(raw)
		m, err := registrationwire.DecodeManifest(current)
		if err != nil {
			return nil
		}
		return m
	}
	before, after := decode(older), decode(newer)
	if before == nil {
		return false
	}
	for _, offered := range before.Offers.Commands {
		class, restricted := starterCommand(before, offered.Name)
		personOnly := keptClassCommand(before, offered.Name, offered.Class)
		if !restricted && !personOnly {
			continue
		}
		if after == nil {
			return true
		}
		still, ok := starterCommand(after, offered.Name)
		offeredAfter := slices.ContainsFunc(after.Offers.Commands, func(c appmodel.DeclaredCommand) bool { return c.Name == offered.Name })
		if offeredAfter && (restricted && (!ok || still != class) || personOnly && !keptClassCommand(after, offered.Name, offered.Class)) {
			return true
		}
	}
	return false
}

// authorizeStarterCommand decides a call of a command the kept manifest
// restricts to the starter. The person's operator calls it without a
// receipt; the Panel's press is the person's own act, as application.activate
// lets it open a verb. An agent calls it only on the instance its start
// receipt names, and then the class's ordinary decision applies: the receipt
// narrows the rights rule and never stands in for it. Every recheck at
// dispatch and at reply confirms the same session and instance binding.
func (g *applicationV3Gateway) authorizeStarterCommand(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, v applicationV3Invocation, call appmodel.GatewayCall, key string, body []byte, replay bool, class appmodel.CommandClass) applicationV3ConsentResult {
	refused := applicationV3ConsentResult{outcome: "not_permitted", reason: "start_receipt"}
	s := g.session(k.manifest.Name, call.Instance)
	if s == nil || v.class != class || v.mode != appmodel.InvokeModeApply {
		return refused
	}
	same := func(ctx context.Context) error {
		if !c.valid(g.directory.owner) || g.session(k.manifest.Name, call.Instance) != s || s.guard(ctx, s.bindingValue()) != nil {
			return errors.New("start receipt changed")
		}
		return nil
	}
	if g.starterOperator(ctx, c) {
		check := func(ctx context.Context) error {
			if err := same(ctx); err != nil {
				return err
			}
			if !g.starterOperator(ctx, c) {
				return errors.New("operator changed")
			}
			if !openClassMayProceed(g.commandRule(ctx, c, k, class, call.Tool)) {
				return errors.New("rights")
			}
			return k.recheck(ctx)
		}
		if check(ctx) != nil {
			return refused
		}
		return applicationV3ConsentResult{recheck: check, byPerson: true}
	}
	receipt := func(ctx context.Context) error {
		if err := same(ctx); err != nil {
			return err
		}
		agent, err := g.agentSubject(ctx, c)
		if err != nil || !agent || !s.startedFor(c) {
			return errors.New("start receipt changed")
		}
		return nil
	}
	if receipt(ctx) != nil {
		return refused
	}
	result := g.classAuthorization(ctx, c, k, v, call, key, body, replay)
	if ordinary := result.recheck; result.outcome == "" && ordinary != nil {
		result.recheck = func(ctx context.Context) error {
			if err := receipt(ctx); err != nil {
				return err
			}
			return ordinary(ctx)
		}
	}
	return result
}
