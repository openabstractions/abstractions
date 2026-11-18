package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

var errConnectRevision = errors.New("applications: Connect registration changed")

func (r *runtimeRights) writeConnectActivityKeys(origin string, rules []rwire.PolicyRule) string {
	keys := make([]rwire.SelectorRuleKey, 0, len(rules))
	for _, rule := range rules {
		resource, err := json.Marshal(rule.Resource)
		if err != nil {
			return ""
		}
		keys = append(keys, rwire.SelectorRuleKey{
			Subject: rule.Subject, Origin: origin,
			Selection: rwire.PermissionSelection{
				Permission: rwire.PermissionKey{Action: rule.Action, ResourceProfile: rights.LegacyExactResourceProfile},
				Selector:   rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: resource},
			},
		})
	}
	digest, pieces, err := grants.ConnectActivityPieces(keys)
	if err != nil {
		return ""
	}
	for _, piece := range pieces {
		if !r.writeActivityLine(logstore.LevelInfo, grants.ConnectActivityPieceEvent, "Connect rule keys", piece) {
			return ""
		}
	}
	return digest
}

// absentRules counts the rules of rules that the policy holds no live answer
// for: the ones a Connect write adds. A rule whose answer cannot be read
// counts as absent.
func (r *runtimeRights) absentRules(ctx context.Context, rules []rwire.PolicyRule) int {
	n := 0
	for _, rule := range rules {
		if r.policy.ReadRuleContext(ctx, rule.Subject, rule.Action, rule.Resource).Outcome != rwire.RuleReadOutcomeFound {
			n++
		}
	}
	return n
}

func (r *runtimeRights) retireAppConnectRules(ctx context.Context, name, program string) error {
	removed, err := r.policy.RemoveConnectRules(ctx, name, "", r.self(), ctx.Err)
	if err != nil {
		return err
	}
	if len(removed) != 0 {
		r.writeActivity("application.connect.rules.removed", "Removed the permissions granted by Connect", map[string]string{
			"app": name, "program": program, "count": strconv.Itoa(len(removed)),
		})
	}
	return nil
}

// connectLegacyRequest uses the registered action's owning definition and the
// runtime's knowledge of local model servers. Two named Asks actions are
// eligible because they create the app's own questions and notifications.
// A receiver name is eligible only as the Connecting app's own name, name.
func connectLegacyRequest(catalog *rights.DefinitionCatalog, name string, request registration.RequestedPermission, facts grants.TierFacts) (string, bool) {
	action := request.Action
	var resource string
	if json.Unmarshal([]byte(request.Resource), &resource) != nil || !catalog.ValidResource(action, resource) {
		return "", false
	}
	definition, ok := catalog.Lookup(action)
	if !ok || !definition.Served || definition.ResourceProfile != rights.LegacyExactResourceProfile {
		return "", false
	}
	switch action {
	case rights.ActionQuestionAsk, grants.NotificationPostAction:
		return resource, resource == rights.ResourceAccount
	case grants.ApplicationReceiveAction:
		return resource, name != "" && resource == "app:"+name
	case ActionApplicationManage, grants.ApplicationMessageFullToolsAction, grants.ApplicationMessageInterruptAction,
		"abstraction.facade/provider.manage", "abstraction.facade/remote.serve",
		"abstraction.credentials/holder.manage", "abstraction.config/user.replace":
		return "", false
	}
	if strings.Contains(definition.OwnerContract, "operator@") {
		return "", false
	}
	if class, command := strings.CutPrefix(action, "abstraction.facade/command."); command {
		_, valid := grants.ApplicationCommandAction(class, resource)
		name, _ := strings.CutPrefix(resource, "app:")
		return resource, valid && providerName.MatchString(name) && class != "destroy" && class != "send"
	}
	return resource, grants.FirstUseTier(action, resource, facts) != asks.TierAdministrative
}

// withOwnName adds the app's receiver name to the requests of a Connect the
// person made for own, the subject the Connect writes the app's program's
// rules for, when no permit holds the name or own's permit holds it. The name
// permit is then written in the same rights edit as the requests and under
// the same image pin, and the edit's receipt holds it: a Connect that
// replaces an earlier receipt carries the name with it, and a standing
// permit of own's is kept as it is. A name another subject holds is left to
// that permit.
func (g *applicationV3Gateway) withOwnName(ctx context.Context, name string, requests []registration.RequestedPermission, own rwire.Subject) []registration.RequestedPermission {
	resource := "app:" + name
	for _, r := range requests {
		var declared string
		if r.Action == grants.ApplicationReceiveAction && json.Unmarshal([]byte(r.Resource), &declared) == nil && declared == resource {
			return requests
		}
	}
	// A policy that does not know the receiver right holds no name, and the
	// requests go ahead without it.
	known, err := g.policy.policy.Catalogue()
	if err != nil || !slices.Contains(known, grants.ApplicationReceiveAction) {
		slog.Warn("applications: Connect writes no name: the rights catalogue does not hold the receiver right", "app", name, "error", err)
		return requests
	}
	holder, held, err := g.policy.policy.ExclusiveHolder(ctx, g.directory.owner, grants.ApplicationReceiveAction, resource)
	if err != nil {
		slog.Warn("applications: Connect could not read the name's holder; the name waits for the next Connect", "app", name, "error", err)
		return requests
	}
	if held && (holder.Account != own.Account || !identity.SameSubjectProgram(holder.Program, own.Program)) {
		return requests
	}
	encoded, err := json.Marshal(resource)
	if err != nil {
		return requests
	}
	return append(slices.Clone(requests), registration.RequestedPermission{Action: grants.ApplicationReceiveAction, Resource: string(encoded)})
}

// connectRuleFor reports whether Connect writes a request's rule for p. A
// receiver name is exclusive and belongs to the registered program, so the
// declared agent host gets every rule except that one.
func connectRuleFor(action string, p appConnectProgram) bool {
	return !p.host || action != grants.ApplicationReceiveAction
}

type appConnectProgram struct {
	file *oasetup.HeldApplicationManifest
	src  applicationV3Source
	pin  rights.ConnectProgram
	host bool
}

// facts are the proven facts of the held program file.
func (p appConnectProgram) facts() identity.ProgramFacts {
	var f *os.File
	if p.file != nil {
		f = p.file.File
	}
	return identity.FactsOfHeldFile(f, p.src.Program, p.src.Code, p.src.Proof)
}

func (g *applicationV3Gateway) connectManifest(ctx context.Context, who rwire.Subject, request applications.ChangeRequest, authorize func() error) applications.ConnectResult {
	d := g.directory
	if who.Account != d.owner || authorize == nil || authorize() != nil ||
		d.authorized(ctx, who, ActionApplicationManage, "account") != fwire.ApplicationOutcomeApplied {
		return applications.ConnectResult{Outcome: applications.ConnectOutcomeForbidden, Reason: "caller"}
	}
	// Only the person's own Connect takes a removal back. An Allow carried
	// out later finds no registration and connects nothing.
	if _, answer := ctx.Value(connectAnswerKey{}).(connectAnswer); !answer {
		if cleared, ok := d.clearRemoval(ctx, request.Application, request.ExpectedRevision); ok {
			return cleared
		}
	}
	return g.applyManifestConnect(context.WithValue(ctx, connectPersonKey{}, true), request, authorize, nil)
}

// connectPersonKey marks a Connect the person started: the Panel's Connect
// or the person's Allow carried out by it. Only that act answers the
// changed-program question and moves an unsigned program's pin with every
// permit kept.
type connectPersonKey struct{}

func connectByPerson(ctx context.Context) bool {
	person, _ := ctx.Value(connectPersonKey{}).(bool)
	return person
}

func (g *applicationV3Gateway) applyManifestConnect(ctx context.Context, request applications.ChangeRequest, authorize func() error, previous *priorConnectRegistration) applications.ConnectResult {
	return g.applyManifestConnectFor(ctx, request, authorize, previous, nil)
}

// applyManifestConnectFor is applyManifestConnect. With deferred it writes
// only the chat rules a Connect deferred until their host was declared, into
// that Connect's receipt; a receipt the person took back answers conflict.
func (g *applicationV3Gateway) applyManifestConnectFor(ctx context.Context, request applications.ChangeRequest, authorize func() error, previous *priorConnectRegistration, deferred *pendingConnect) applications.ConnectResult {
	out := func(outcome applications.ConnectOutcome, reason string) applications.ConnectResult {
		return applications.ConnectResult{Outcome: outcome, Revision: request.ExpectedRevision, Reason: reason}
	}
	d := g.directory
	if !providerName.MatchString(request.Application) || !oasetup.AgentHex(request.ExpectedRevision, 24) {
		return out(applications.ConnectOutcomeInvalid, "registration")
	}
	name, revision := request.Application, request.ExpectedRevision
	answer, answered := ctx.Value(connectAnswerKey{}).(connectAnswer)
	answered = answered && previous == nil && deferred == nil
	var bindings *runtimeHostBindings
	var epoch uint64
	if recovery := g.policy.rightsRecovery; recovery != nil && recovery.bindings != nil {
		bindings = recovery.bindings
		epoch = bindings.damageEpoch.Load()
	}
	holdRevision := func(apply func() error) error {
		if !d.lock(ctx) {
			return ctx.Err()
		}
		defer d.unlock()
		if previous != nil {
			if _, done := g.connectUpgraded.Load(name); done {
				return errConnectRevision
			}
		}
		// The hold reads the registration and writes none. A writing
		// transaction would withdraw the host binding view that apply's
		// host rule pins to (recordDirectHostWrite).
		return d.withRegistrationReadLocked(ctx, func(map[string]fwire.ApplicationDescriptor) error {
			if d.v3 == nil {
				return errConnectRevision
			}
			e, ok := d.v3.entries[name]
			if !ok || e.Revision != revision || e.State != "enabled" || !e.servesApplication(name) {
				return errConnectRevision
			}
			// An answer counts for the manifest its question showed, read
			// again right before the rights are written.
			if answered && answer.digest != "" && d.v3.files[name].Digest != answer.digest {
				return errConnectRevision
			}
			// An answer the person's Remove came after connects nothing.
			if answered {
				all, err := d.v3.readRemovals(ctx)
				if err != nil {
					return err
				}
				if slices.ContainsFunc(all.Removals, func(r applicationRemoval) bool { return r.Application == name }) {
					return errConnectRevision
				}
			}
			if bindings != nil {
				bindings.connectMu.RLock()
				defer bindings.connectMu.RUnlock()
				if epoch != bindings.damageEpoch.Load() {
					return errors.New("applications: host damage during Connect")
				}
			}
			if deferred != nil && !g.pending.current(name, deferred) {
				return rights.ErrConnectWithdrawn
			}
			return apply()
		})
	}
	if err := holdRevision(func() error { return nil }); err != nil {
		if errors.Is(err, errConnectRevision) {
			return out(applications.ConnectOutcomeConflict, "revision")
		}
		return out(applications.ConnectOutcomeUnavailable, "registration")
	}
	held, err := d.revalidateApplicationV3(ctx, fileid.Self, name, revision)
	if err != nil {
		if errors.Is(holdRevision(func() error { return nil }), errConnectRevision) {
			return out(applications.ConnectOutcomeConflict, "revision")
		}
		return out(applications.ConnectOutcomeUnavailable, "image")
	}
	defer held.Close()
	raw, _ := oasetup.ApplicationV3RetainedManifest(held.Bytes)
	manifest, err := registration.DecodeManifest(raw)
	if err != nil {
		return out(applications.ConnectOutcomeUnavailable, "manifest")
	}
	if previous != nil && len(manifest.Requests) == 0 {
		return out(applications.ConnectOutcomeUnchanged, "no_requests")
	}
	damaged := func() bool {
		if bindings != nil {
			for _, r := range manifest.Requests {
				var resource string
				if json.Unmarshal([]byte(r.Resource), &resource) == nil {
					if host, ok := strings.CutPrefix(resource, "host:"); ok && bindings.damagePending(host) {
						return true
					}
				}
			}
		}
		return false
	}
	if damaged() {
		return out(applications.ConnectOutcomeUnavailable, "host")
	}
	requests := manifest.Requests
	if deferred != nil {
		requests = slices.DeleteFunc(slices.Clone(requests), func(r registration.RequestedPermission) bool {
			var resource string
			return json.Unmarshal([]byte(r.Resource), &resource) != nil ||
				!slices.Contains(deferred.Rules, deferredRequest{Action: r.Action, Resource: resource})
		})
	}
	program := identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))
	src := applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
	// Every Connect pins the held image's digest; a signed one also records
	// who signed it, read from the verification of the same held bytes.
	native := appConnectProgram{file: held, src: src, pin: rights.ConnectProgram{Path: program}}
	native.pin.SHA256, native.pin.Size, err = d.heldPin(ctx, held)
	if err != nil {
		return out(applications.ConnectOutcomeUnavailable, "image")
	}
	if oasetup.HeldSigned(held) {
		native.pin.Code, native.pin.Proof = held.Code, held.Proof
	} else if previous == nil && deferred == nil {
		// An unsigned image over a pin that records its maker waits for the
		// person's answer in the changed-program question, which shows who
		// made the earlier version. The Connect changes no rights state.
		// A pin whose record cannot be read now is not taken for one without
		// a maker: the Connect waits.
		pin, err := g.policy.policy.ReadPin(ctx, rwire.Subject{Account: d.owner, Program: program}, native.pin.SHA256)
		if err != nil {
			slog.Warn("applications: Connect waits until the app's pin can be read", "app", name, "program", program, "error", err)
			return out(applications.ConnectOutcomeUnavailable, "image")
		}
		if pin.Maker != "" && !strings.EqualFold(pin.Digest, native.pin.SHA256) {
			slog.Info("applications: Connect leaves the changed program's question to its window", "app", name, "program", program)
			return out(applications.ConnectOutcomeUnavailable, "question")
		}
		// While a changed-program question stands for this image, the
		// person's Connect is that question's Allow.
		// The Connect edits no rule until the pin names that image, so the
		// person's permits stay when the pin could not move.
		if connectByPerson(ctx) && g.asks.allowStandingChangedProgram(ctx, program, native.pin.SHA256, authorize) {
			if pinned, err := d.programPinImage(ctx, program); err != nil || !strings.EqualFold(pinned, native.pin.SHA256) {
				slog.Warn("applications: Connect waits until the changed program's pin moves", "app", name, "program", program, "error", err)
				return out(applications.ConnectOutcomeUnavailable, "image")
			}
		}
	}
	programs := []appConnectProgram{native}
	panel, err := oasetup.ParseApplicationPanel(held.Panel, name, held.Bytes)
	if err != nil {
		return out(applications.ConnectOutcomeUnavailable, "panel_manifest")
	}
	var declaredHost *registration.AgentHost
	if panel != nil && panelHasAgentSection(panel) {
		declaredHost = panel.AgentHost
	}
	if declaredHost != nil && (previous == nil || pathAgentHost(declaredHost)) {
		host, source, err := holdManifestConnectHost(ctx, declaredHost)
		if err != nil {
			// The app connects without its host: answering waits under
			// "Not allowed yet" until the host is there and connects.
			slog.Warn("applications: Connect could not hold the declared host; the app connects without it", "app", name, "host", declaredHost.Program, "error", err.Error())
		} else {
			defer host.Close()
			programs = append(programs, appConnectProgram{file: host, src: source, pin: rights.ConnectProgram{Path: source.Program}, host: true})
		}
	}
	if previous != nil {
		programs = slices.DeleteFunc(programs, func(p appConnectProgram) bool { return !previous.sameProgram(p, declaredHost) })
		if len(programs) == 0 {
			return out(applications.ConnectOutcomeUnchanged, "no_prior_program")
		}
	}
	policy := g.policy.policy
	facts := grants.TierFacts{}
	if g.asks != nil {
		facts = g.asks.tierFacts
	}
	// Permits saved under a former version path of an installed package
	// follow the package to its address before the Connect writes its own.
	if carry := d.carryPackagePermits; carry != nil {
		carry(ctx)
	}
	if previous == nil && deferred == nil && connectByPerson(ctx) {
		var own rwire.Subject
		err := whilePackageUnknown(ctx, func() (err error) {
			own, err = policy.ConnectSubject(d.owner, native.facts())
			return err
		})
		if err == nil {
			requests = g.withOwnName(ctx, name, requests, own)
		}
	}
	var rules []rwire.PolicyRule
	var pins []rights.ConnectProgram
	for _, request := range requests {
		resource, ok := connectLegacyRequest(policy.Definitions, name, request, facts)
		if !ok {
			continue
		}
		for _, p := range programs {
			if !connectRuleFor(request.Action, p) {
				continue
			}
			var subject rwire.Subject
			err := whilePackageUnknown(ctx, func() (err error) {
				subject, err = policy.ConnectSubject(d.owner, p.facts())
				return err
			})
			if err != nil {
				// The program's address is not known now: this Connect
				// writes nothing and the next one reads again.
				slog.Warn("applications: Connect could not read the program's package; nothing was written", "app", name, "program", p.src.Program, "error", err)
				return out(applications.ConnectOutcomeUnavailable, "package")
			}
			rules = append(rules, rwire.PolicyRule{Subject: subject, Action: request.Action, Resource: resource, Permit: true})
			pins = append(pins, p.pin)
		}
	}
	// Policy observers may read the directory, and must run after its lock
	// releases. The exact registration and native images fence the save only.
	// Each act of the person is its own receipt, so its rules replace the
	// app's earlier ones and its Undo takes back exactly this act. A carry
	// keeps the receipt it carries; deferred rules join the act that
	// deferred them.
	var receipt string
	switch {
	case previous != nil:
		receipt = previous.Receipt
	case deferred != nil:
		receipt = deferred.Receipt
	default:
		var raw [24]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return out(applications.ConnectOutcomeUnavailable, "receipt")
		}
		receipt = hex.EncodeToString(raw[:])
	}
	// A host rule is pinned to the host's published binding. A host edit
	// in flight, such as the model host gaining its first model, holds that
	// binding back; Connect decides again after the next publication, as an
	// inference decision does, within the caller's budget.
	var added []rwire.PolicyRule
	var settled error
	// Rules that join an earlier Connect join its Undo before they are
	// written: their keys and the joining line are in the activity history
	// first, so an Undo at any moment after the write takes them back. Each
	// key names this receipt and removes only a rule that carries it.
	joined := false
	if deferred != nil && deferred.Held > 0 && len(rules) != 0 {
		origin := name + "/" + receipt
		digest := g.policy.writeConnectActivityKeys(origin, rules)
		if digest == "" {
			slog.Warn("applications: the keys of the rules that join Connect were not written; its Undo takes back only the rules it recorded", "app", name)
		} else {
			title := d.displayTitleOf(fwire.ApplicationDescriptor{Name: name, Title: manifest.Title, Program: program})
			if title == "" {
				title = name
			}
			g.policy.writeActivity(grants.ConnectActivityAddEvent, "Connected "+title+" to its model host", map[string]string{
				"app": name, "program": program, "line": receipt, "count": strconv.Itoa(g.policy.absentRules(ctx, rules)),
				grants.ConnectActivityOrigin: origin, grants.ConnectActivityDigest: digest,
			})
		}
		joined = true
	}
	for first := true; ; first = false {
		var wait *inferenceRightsWait
		if recovery := g.policy.rightsRecovery; recovery != nil {
			wait = recovery.beforeDecision()
		}
		edit, report := policy.DeferOnChange(ctx)
		admit := func() error {
			if err := authorize(); err != nil {
				return err
			}
			for _, p := range programs {
				if err := p.file.Recheck(ctx); err != nil {
					return err
				}
			}
			if slices.ContainsFunc(rules, func(r rwire.PolicyRule) bool {
				return r.Action == grants.CompleteAction && grants.FirstUseTier(r.Action, r.Resource, facts) == asks.TierAdministrative
			}) {
				return errors.New("applications: model server changed before Connect")
			}
			return ctx.Err()
		}
		if deferred != nil {
			added, err = policy.ExtendConnectRules(edit, name, receipt, deferred.Held, rules, pins, g.policy.self(), admit, holdRevision)
		} else {
			if answered && len(rules) != 0 {
				added, err = policy.WriteAnsweredConnectRules(edit, name, receipt, rules, pins, g.policy.self(), answer.id, answer.retained, admit, holdRevision)
			} else {
				if previous == nil && !connectByPerson(ctx) {
					added, err = policy.WriteAdministratorConnectRules(edit, name, receipt, rules, pins, g.policy.self(), admit, holdRevision)
				} else {
					added, err = policy.WriteConnectRules(edit, name, receipt, rules, pins, g.policy.self(), previous != nil, admit, holdRevision)
				}
			}
		}
		settled = report()
		if wait == nil || !errors.Is(err, rights.ErrHostBindingUnavailable) || damaged() || !wait.AwaitRightsChange(ctx, first, nil) {
			break
		}
	}
	if errors.Is(err, errConnectRevision) {
		return out(applications.ConnectOutcomeConflict, "revision")
	}
	if errors.Is(err, rights.ErrAnswerApplied) {
		return out(applications.ConnectOutcomeConflict, "answered")
	}
	if errors.Is(err, rights.ErrConnectWithdrawn) {
		return out(applications.ConnectOutcomeConflict, "withdrawn")
	}
	if err == nil && len(added) != 0 && !joined {
		origin := name + "/" + receipt
		title := d.displayTitleOf(fwire.ApplicationDescriptor{Name: name, Title: manifest.Title, Program: program})
		if title == "" {
			title = name
		}
		event, message := grants.ConnectActivityEvent, "Connected "+title
		attrs := map[string]string{
			"app": name, "program": program, "line": receipt, "count": strconv.Itoa(len(added)),
			grants.ConnectActivityOrigin: origin,
			grants.ConnectActivityDigest: g.policy.writeConnectActivityKeys(origin, added),
		}
		switch {
		case previous != nil:
			attrs["migration"] = "true"
			message = "Kept what " + title + " could do before the update"
		}
		g.policy.writeActivity(event, message, attrs)
	}
	if err != nil || settled != nil {
		if g.report != nil {
			g.report(errors.Join(err, settled))
		}
		return out(applications.ConnectOutcomeUnavailable, "rights")
	}
	if previous == nil && deferred == nil && err == nil && len(added) == 0 {
		// An act that wrote nothing leaves the standing receipt in place, so
		// the rules it defers join that receipt and leave with its Undo.
		if standing, ok := policy.StandingConnectReceipt(ctx, name); ok {
			receipt = standing
		}
	}
	if previous == nil && deferred == nil {
		// The run the person started settles the open questions about this
		// program and image, once the pin names the held image. An
		// unsigned program's pin moves to the held image also when the act
		// wrote no rules. A background apply of deferred rules moves
		// nothing.
		if !oasetup.HeldSigned(held) && connectByPerson(ctx) {
			if _, err := policy.PinConnectedImage(ctx, native.pin, authorize); err != nil {
				if g.report != nil {
					g.report(fmt.Errorf("applications: pinning the connected image of %s: %w", name, err))
				}
				return out(applications.ConnectOutcomeUnavailable, "rights")
			}
		}
		if pinned := policy.PinOf(ctx, rwire.Subject{Account: d.owner, Program: program}); strings.EqualFold(pinned.Digest, native.pin.SHA256) {
			g.asks.retireChangedProgram(ctx, program, native.pin.SHA256)
		}
	}
	if previous == nil {
		// The person's Connect stands for the chat rules it deferred until
		// their host is declared (application_manifest_connect_pending.go).
		// The record changes under the registration hold, while revision is
		// the app's current registration.
		err := holdRevision(func() error {
			return g.notePendingConnect(ctx, name, revision, receipt, manifest.Requests, facts, deferred, len(added))
		})
		if err != nil && !errors.Is(err, errConnectRevision) && g.report != nil {
			g.report(fmt.Errorf("applications: recording the pending Connect of %s: %w", name, err))
		}
	}
	if len(added) == 0 {
		return out(applications.ConnectOutcomeUnchanged, "")
	}
	return out(applications.ConnectOutcomeApplied, "")
}
