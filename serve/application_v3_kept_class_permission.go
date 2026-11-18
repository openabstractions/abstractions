package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// A kept application asks for the kept-class permission
// (grants.KeptApplicationClassProfile) for one of its declared commands
// with a RequestedPermission in its signed manifest (ruling 49.4):
//
//	{"action": "abstraction.facade/command.edit", "resource": {"command": "<kind>.<verb>"}, "purpose": "..."}
//
// The declaration grants nothing. It moves that command from the class's
// combined grant to the person's exact lasting Allow for one requester
// enrollment and one Keep, or to the person's Allow once.
type keptClassResource struct {
	Command string `json:"command"`
}

// decodeKeptClassResource reads the request's resource: one JSON object with
// the one member command, spelled exactly so. Whitespace aside, the resource
// must equal its own encoding, so a member in another case, a repeated member
// or trailing bytes refuse it and every reader of the signed manifest reads
// the same command.
func decodeKeptClassResource(raw string) (string, bool) {
	var compact bytes.Buffer
	if json.Compact(&compact, []byte(raw)) != nil {
		return "", false
	}
	var r keptClassResource
	if json.Unmarshal(compact.Bytes(), &r) != nil || r.Command == "" || len(r.Command) > 128 {
		return "", false
	}
	canonical, err := json.Marshal(r)
	if err != nil || !bytes.Equal(canonical, compact.Bytes()) {
		return "", false
	}
	return r.Command, true
}

// keptClassCommand reports whether m asks for the kept-class permission for
// tool in class: its offers declare tool in that class, and one of its
// requests names the class's command action with tool as its resource.
func keptClassCommand(m *registrationwire.Manifest, tool string, class appmodel.CommandClass) bool {
	if m == nil || !class.Known() || applicationV3BindingTool(tool) {
		return false
	}
	if !slices.ContainsFunc(m.Offers.Commands, func(c appmodel.DeclaredCommand) bool { return c.Name == tool && c.Class == class }) {
		return false
	}
	action := "abstraction.facade/command." + class.String()
	return slices.ContainsFunc(m.Requests, func(r registrationwire.RequestedPermission) bool {
		command, ok := decodeKeptClassResource(r.Resource)
		return ok && r.Action == action && command == tool
	})
}

// keptClassRequestsOffered reports whether every kept-class request of m names
// a command m offers in the request's class. Registration refuses a manifest
// that asks for a command it does not offer.
func keptClassRequestsOffered(m *registrationwire.Manifest) bool {
	for _, r := range m.Requests {
		command, ok := decodeKeptClassResource(r.Resource)
		if !ok {
			continue
		}
		word, cut := strings.CutPrefix(r.Action, "abstraction.facade/command.")
		class, known := appmodel.ParseCommandClass(word)
		if !cut || !known || !keptClassCommand(m, command, class) {
			return false
		}
	}
	return true
}

// keptClassDeclaredRaw decodes a stored manifest and reports whether it asks
// for the kept-class permission for command in class.
func keptClassDeclaredRaw(raw []byte, command, class string) bool {
	current, _ := oasetup.ApplicationV3RetainedManifest(raw)
	m, err := registrationwire.DecodeManifest(current)
	parsed, known := appmodel.ParseCommandClass(class)
	return err == nil && known && keptClassCommand(m, command, parsed)
}

type keptClassEnrollment struct {
	agent         applicationAgentAdmission
	host          catalogueHostRecord
	image, helper *oasetup.HeldApplicationManifest
	binding       *catalogueBindingHold
}

// keptClassHost reads the exact host relation and target lineage together.
// It reads no Asks state and can also recheck underneath a pinned answer.
func (d *applicationDirectory) keptClassHost(ctx context.Context, agent applicationAgentAdmission, target grants.KeptApplicationClassTarget, revision string) (catalogueHostRecord, error) {
	if !d.lock(ctx) {
		return catalogueHostRecord{}, ctx.Err()
	}
	defer d.unlock()
	var host catalogueHostRecord
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		name := agent.Enrollment.Application
		mark := marks[name]
		entry, binding, ok := d.agentEntryLocked(legacy, name)
		if !ok || name != catalogueAgentApplication || target.Enrollment != agent.Enrollment.Revision ||
			agentEnrollmentView(name, entry.Program, binding, d.owner, mark) != agent.Enrollment || mark.ProgramKey != agent.Image.Key || agent.Image.Binding != binding {
			return errors.New("application kept edit: enrollment changed")
		}
		host, err = readCatalogueCompanion(ctx, d.dir, name, mark)
		if err != nil {
			return err
		}
		official, _, ok := d.agentEntryLocked(legacy, catalogueHostParty)
		if host.Reference == "" || !ok || !identity.SameSubjectProgram(official.Program, host.Image.Program) {
			return errors.New("application kept edit: official host registration unavailable")
		}
		if d.v3 == nil {
			return errors.New("application kept edit: target unavailable")
		}
		kept := d.v3.entries[target.Application]
		if kept.State != "enabled" || !kept.servesApplication(target.Application) || kept.KeepIdentity == "" || kept.KeepIdentity != target.Keep || kept.Revision != revision {
			return errors.New("application kept edit: target Keep changed")
		}
		if !keptClassDeclaredRaw(d.v3.files[target.Application].Raw, target.Command, target.Class) {
			return errors.New("application kept edit: target does not ask for this permission")
		}
		return nil
	})
	return host, err
}

func (d *applicationDirectory) holdKeptClassEnrollment(ctx context.Context, agent applicationAgentAdmission, target grants.KeptApplicationClassTarget, revision string) (keptClassEnrollment, error) {
	host, err := d.keptClassHost(ctx, agent, target, revision)
	if err != nil {
		return keptClassEnrollment{}, err
	}
	scope := keptClassEnrollment{agent: agent, host: host}
	if d.catalogueHostHold != nil {
		scope.image, err = d.catalogueHostHold(ctx, host)
		if err != nil {
			return keptClassEnrollment{}, err
		}
	} else {
		local, err := layout.AccountData()
		if err != nil {
			return keptClassEnrollment{}, err
		}
		scope.binding, err = d.holdCatalogueBinding(ctx, catalogueDeclarationName(), agent.Image, local, host)
		if err != nil {
			return keptClassEnrollment{}, err
		}
		scope.image = scope.binding.vendor
	}
	scope.helper, err = oasetup.OpenHeldApplicationImage(ctx, fileid.Self, agent.Image.Program)
	if err != nil {
		return keptClassEnrollment{}, errors.Join(err, scope.close())
	}
	if applicationV3HeldKey(scope.helper) != agent.Image.Key || !identity.SameSubjectProgram(applicationV3HeldProgram(scope.helper), agent.Image.Program) {
		return keptClassEnrollment{}, errors.Join(errors.New("application kept edit: connector image changed"), scope.close())
	}
	return scope, nil
}

func (s keptClassEnrollment) close() error {
	if s.binding != nil {
		return errors.Join(s.binding.close(), s.helper.Close())
	}
	return errors.Join(s.image.Close(), s.helper.Close())
}

func (s keptClassEnrollment) recheck(ctx context.Context, d *applicationDirectory, target grants.KeptApplicationClassTarget, revision string) error {
	snapshot := func(ctx context.Context) (keptCatalogueEffectIdentity, error) {
		host, err := d.keptClassHost(ctx, s.agent, target, revision)
		if err != nil || host != s.host {
			return keptCatalogueEffectIdentity{}, errors.Join(err, errors.New("application kept edit: official host changed"))
		}
		return keptCatalogueEffectIdentity{host: host.Reference, enrollment: s.agent.Enrollment.Revision, target: target.Keep}, nil
	}
	return withKeptCatalogueEffect(ctx, s.image, keptCatalogueEffectIdentity{host: s.host.Reference, enrollment: target.Enrollment, target: target.Keep}, snapshot, func() error {
		if s.binding != nil {
			if !d.lockRead(ctx) {
				return ctx.Err()
			}
			defer d.mu.RUnlock()
			if err := s.binding.recheckLocked(ctx, d, catalogueDeclarationName()); err != nil {
				return err
			}
		}
		return s.helper.Recheck(ctx)
	})
}

// prepareKeptClassAllow is the save side of the same scope. An operator can
// answer only a retained typed occurrence, whose parties are re-proved before
// Rights sees the Allow. Undo can remove the old exact rule even after rebind.
// The requester's image is verified in full, as a message permission's Allow
// verifies its parties.
func (d *applicationDirectory) prepareKeptClassAllow(ctx context.Context, effect rights.PermissionEffect, target grants.KeptApplicationClassTarget) (func(context.Context) error, func(), error) {
	var image applicationAgentImage
	current := d.currentAgentEnrollmentVerified(ctx, catalogueAgentApplication, &image)
	if current.Outcome != applications.OutcomePage || current.Enrollment == nil || current.Enrollment.State != applications.AgentEnrollmentStateEnrolled || current.Enrollment.Revision != target.Enrollment {
		return nil, nil, errors.New("application kept edit: requester enrollment changed")
	}
	view, found, err := d.applicationV3Declaration(ctx, target.Application)
	if err != nil || !found || view.KeepIdentity != target.Keep {
		return nil, nil, errors.Join(err, errors.New("application kept edit: target Keep changed"))
	}
	scope, err := d.holdKeptClassEnrollment(ctx, applicationAgentAdmission{Enrollment: *current.Enrollment, Image: image}, target, view.Revision)
	if err != nil {
		return nil, nil, err
	}
	if effect.Subject.Account != d.owner || !identity.SameSubjectProgram(effect.Subject.Program, scope.host.Image.Program) {
		scope.close()
		return nil, nil, errors.New("application kept edit: permission host changed")
	}
	app, err := d.revalidateApplicationV3(ctx, fileid.Self, view.Name, view.Revision)
	if err != nil {
		scope.close()
		return nil, nil, err
	}
	return func(ctx context.Context) error {
		return errors.Join(scope.recheck(ctx, d, target, view.Revision), app.Recheck(ctx))
	}, func() { _ = app.Close(); scope.close() }, nil
}

func (g *applicationV3Gateway) keptClassAuthorization(ctx context.Context, c applicationV3Caller, k *applicationV3Kept, v applicationV3Invocation, call appmodel.GatewayCall, key string, body []byte, replay bool) applicationV3ConsentResult {
	locked := func(ctx context.Context) error {
		if !c.valid(g.directory.owner) {
			return errors.New("application kept edit: caller changed")
		}
		if err := k.recheck(ctx); err != nil {
			return err
		}
		if !enforce.PermittedOrNotGranted(g.commandRule(ctx, c, k, v.class, call.Tool)) {
			return errors.New("application kept edit: class blocked")
		}
		return ctx.Err()
	}
	r := applicationV3ConsentRequest{caller: c, application: k.manifest.Name, title: g.targetTitle(ctx, k), program: k.program, revision: k.revision, instance: call.Instance, tool: call.Tool, key: key, bodyDigest: applicationV3BodyDigest(body), method: "Call", class: v.class, context: v.context, replay: replay, recheck: locked, manifestRestricted: true}
	if k.keepIdentity == "" || v.class != appmodel.CommandClassEdit {
		return g.asks.applicationV3OneCall(ctx, r)
	}
	agent, ok, err := g.directory.captureApplicationAgent(ctx, c.peer, catalogueAgentApplication)
	if err != nil || !ok || !oasetup.SamePrograms(agent.Image.Program, c.subject.Program) {
		return g.asks.applicationV3OneCall(ctx, r)
	}
	target := grants.KeptApplicationClassTarget{Application: k.manifest.Name, Keep: k.keepIdentity, Command: call.Tool, Class: v.class.String(), Enrollment: agent.Enrollment.Revision}
	scope, err := g.directory.holdKeptClassEnrollment(ctx, agent, target, k.revision)
	if err != nil {
		return g.asks.applicationV3OneCall(ctx, r)
	}
	r.recheck = func(ctx context.Context) error {
		if err := locked(ctx); err != nil {
			return err
		}
		return scope.recheck(ctx, g.directory, target, k.revision)
	}
	code := scope.host.Image.Code
	publisher := asks.Publisher{Subject: code.Subject, Trusted: code.Trusted, Description: code.Description, OriginalName: code.OriginalName}
	subject := rights.Subject{Account: c.subject.Account, Program: scope.host.Image.Program}
	result := g.asks.keptClassConsent(ctx, r, subject, publisher, target)
	if quiet := result.recheck; quiet != nil {
		result.recheck = func(ctx context.Context) error {
			current, ok, err := g.directory.captureApplicationAgent(ctx, c.peer, catalogueAgentApplication)
			if err != nil || !ok || current.Enrollment != agent.Enrollment || current.Image.Key != agent.Image.Key || !oasetup.SamePrograms(current.Image.Program, c.subject.Program) {
				return errors.Join(err, errors.New("application kept edit: requester enrollment changed"))
			}
			return quiet(ctx)
		}
	}
	result.close = func() { _ = scope.close() }
	return result
}

func (a *runtimeAsks) keptClassConsent(ctx context.Context, r applicationV3ConsentRequest, subject rights.Subject, publisher asks.Publisher, target grants.KeptApplicationClassTarget) applicationV3ConsentResult {
	refuse := func(out, why string) applicationV3ConsentResult {
		return applicationV3ConsentResult{outcome: out, reason: why}
	}
	if a == nil || a.book == nil || a.rights == nil || a.rights.policy == nil || a.rights.policy.Definitions == nil {
		return refuse("unsupported", "presenter")
	}
	p, err := grants.KeptGraphEditPermission(subject, target, r.title)
	if err != nil || !a.rights.policy.Definitions.ValidPermissionEffect(p.Effect) || r.recheck(ctx) != nil {
		return refuse("unavailable", "rights")
	}
	decision := a.permissionDecision(ctx, p.Effect, "")
	requestKey, _ := applicationV3OnceRequestKey(r)
	quiet := func(ctx context.Context) error {
		if err := r.recheck(ctx); err != nil {
			return err
		}
		if permissionDisposition(a.permissionDecision(ctx, p.Effect, ""), 1) != askswire.PermissionOutcomePermitted {
			return errors.New("application kept edit: permission changed")
		}
		return nil
	}
	once := func(id string) applicationV3ConsentResult {
		check := func(ctx context.Context) error {
			if err := r.recheck(ctx); err != nil {
				return err
			}
			found, err := a.book.WithApplicationRecordContext(ctx, id, func(record asks.Record, scope string, _ []string) error {
				if scope != a.scope || record.Key != asks.TypedPermissionKey || record.TypedPermission == nil || record.TypedPermission.Origin != "service" ||
					record.TypedPermission.Digest != p.Digest || record.About != subject.Program || !slices.Contains(record.Options, "once") ||
					record.Pending() || record.Option != "once" || !record.Yes || record.AnsweredBy != asks.AnsweredByOperator {
					return errors.New("application kept edit: exact once answer required")
				}
				state := permissionDisposition(a.permissionDecision(ctx, p.Effect, ""), 1)
				if state != askswire.PermissionOutcomePending && state != askswire.PermissionOutcomePermitted {
					return errors.New("application kept edit: permission changed")
				}
				return r.recheck(ctx)
			})
			if !found || err != nil {
				return errors.Join(err, errors.New("application kept edit: once answer unavailable"))
			}
			return nil
		}
		if id == "" || check(ctx) != nil {
			return refuse("refused", "consent")
		}
		return applicationV3ConsentResult{recheck: check, asked: true}
	}
	switch permissionDisposition(decision, 1) {
	case askswire.PermissionOutcomePermitted:
		return applicationV3ConsentResult{recheck: quiet}
	case askswire.PermissionOutcomeDenied:
		return refuse("not_permitted", "rights")
	case askswire.PermissionOutcomePending:
		if r.replay {
			retained, status, err := a.book.ReplayTypedPermission(a.scope, requestKey, p)
			if err != nil || status != "answered" || retained.Option != "once" {
				return refuse("not_permitted", "rights")
			}
			return once(retained.ID)
		}
	default:
		return refuse("unavailable", "rights")
	}
	record, outcome, err := a.book.AskTypedPermissionWithOnceAuthorizedFrom(a.scope, subject.Program, requestKey, p,
		listen.Seen{Path: subject.Program, Bound: true, Why: "verified enrolled connector and its official host"}, publisher, func() error {
			if err := r.recheck(ctx); err != nil {
				return err
			}
			if permissionDisposition(a.permissionDecision(ctx, p.Effect, decision.Revision), 1) != askswire.PermissionOutcomePending {
				return errors.New("application kept edit: decision changed")
			}
			return nil
		})
	if err != nil || (outcome != "pending" && outcome != "answered") {
		return refuse("unavailable", "consent")
	}
	defer func() {
		if _, _, err := a.book.RetirePendingApplicationAuthorized(record.ID, func() error { return nil }); err != nil {
			a.reportPermission(err)
		}
	}()
	a.awaitQuestionsChecking(ctx, subject, []string{record.ID}, func(retained asks.TypedPermission) (bool, bool) {
		if retained.Digest != p.Digest || retained.Origin != "service" || retained.Purpose != "" || r.recheck(ctx) != nil {
			return false, true
		}
		state := permissionDisposition(a.permissionDecision(ctx, p.Effect, ""), 1)
		return state == askswire.PermissionOutcomePermitted, state == askswire.PermissionOutcomeDenied
	})
	if quiet(ctx) != nil {
		return once(record.ID)
	}
	return applicationV3ConsentResult{recheck: quiet, asked: true}
}

// targetTitle names the app whose command a question is about by the rule of
// the app's own question title: its manifest title, or its program's file
// name when that title could be taken for another app.
func (g *applicationV3Gateway) targetTitle(ctx context.Context, k *applicationV3Kept) string {
	v := wire.ApplicationDescriptor{Name: k.manifest.Name, Title: k.manifest.Title, Program: k.program}
	if shown := g.directory.questionTitle(ctx, k.manifest.Name, v, k.program); shown != selfRegisteredTitle(v) {
		return shown
	}
	return k.manifest.Title
}
