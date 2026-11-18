package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/budget"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// preparePermission is the capability-owned public request boundary. Native
// receiving proof binds the beneficiary; owning profile bindings resolve every
// public target before any Book or Rights lock is acquired.
func (a *runtimeAsks) preparePermission(ctx context.Context, peer *identity.Peer, intent askswire.PermissionIntent) (asksservice.PreparedPermission, error) {
	// Receiver startup consent is created by message progression from native
	// captures. Apps cannot manufacture a startup question through Asks.
	if intent.Selection != nil && intent.Selection.Permission.Action == grants.ApplicationMessageStartAction {
		return asksservice.PreparedPermission{Outcome: askswire.PermissionOutcomeForbidden}, nil
	}
	if intent.Selection != nil && intent.Selection.Permission.Action == ActionApplicationMessage {
		return a.prepareMessagePermission(ctx, peer, intent)
	}
	if intent.Selection != nil && intent.Selection.Permission.ResourceProfile == rights.LegacyExactResourceProfile {
		return a.prepareFirstUseJoin(ctx, peer, intent)
	}
	refuse := func(outcome askswire.PermissionOutcome) (asksservice.PreparedPermission, error) {
		return asksservice.PreparedPermission{Outcome: outcome}, nil
	}
	if a == nil || a.rights == nil || a.rights.policy == nil || a.rights.policy.Definitions == nil {
		return refuse(askswire.PermissionOutcomeUnavailable)
	}
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != a.rights.owner {
		return refuse(askswire.PermissionOutcomeForbidden)
	}
	var selections []rwire.PermissionSelection
	if intent.Selection != nil {
		selections = []rwire.PermissionSelection{*intent.Selection}
	}
	effect, err := a.rights.policy.Definitions.PreparePermissionEffect(subject, selections, intent.BundleRef, intent.BundleSelector)
	if err != nil {
		if errors.Is(err, rights.ErrBoxedFileTarget) {
			return refuse(askswire.PermissionOutcomeForbidden)
		}
		if errors.Is(err, rights.ErrPermissionUnavailable) {
			return refuse(askswire.PermissionOutcomeUnavailable)
		}
		return refuse(askswire.PermissionOutcomeInvalid)
	}
	p, err := a.permissionPresentation(effect, "application", intent.Purpose)
	if err != nil {
		return refuse(askswire.PermissionOutcomeUnavailable)
	}
	decision := a.rights.policy.CheckPermissionEffectContext(ctx, effect, "")
	outcome := permissionDisposition(decision, len(effect.Selections))
	prepared := asksservice.PreparedPermission{Permission: p, Outcome: outcome, Revision: decision.Revision}
	prepared.Recheck = func() error {
		current := a.rights.policy.CheckPermissionEffectContext(ctx, effect, decision.Revision)
		if current.Outcome != rwire.BatchCheckOutcomeChecked || permissionDisposition(current, len(effect.Selections)) != askswire.PermissionOutcomePending {
			return errors.New("asks: permission admission changed")
		}
		return ctx.Err()
	}
	return prepared, nil
}

func permissionDisposition(decision rwire.BatchDecision, count int) askswire.PermissionOutcome {
	if decision.Outcome != rwire.BatchCheckOutcomeChecked || len(decision.Outcomes) != count || decision.Revision == "" {
		return askswire.PermissionOutcomeUnavailable
	}
	missing := false
	for _, outcome := range decision.Outcomes {
		switch outcome {
		case rwire.DecisionOutcomePermitted:
		case rwire.DecisionOutcomeNotGranted:
			missing = true
		case rwire.DecisionOutcomeDenied:
			return askswire.PermissionOutcomeDenied
		default:
			return askswire.PermissionOutcomeUnavailable
		}
	}
	if missing {
		return askswire.PermissionOutcomePending
	}
	return askswire.PermissionOutcomePermitted
}

// permissionPresentation retains only compiled owner explanations. Purpose is
// a separate app annotation and supplies no operation, target or privilege.
func (a *runtimeAsks) permissionPresentation(effect rwire.PermissionEffect, origin, purpose string) (asks.TypedPermission, error) {
	if _, _, ok := grants.ApplicationPermissionRules(effect); ok {
		return asks.TypedPermission{}, errors.New("asks: captured native application title required")
	}
	catalog := a.rights.policy.Definitions
	p := asks.TypedPermission{Effect: effect, Digest: asks.PermissionEffectDigest(effect), Origin: origin, Purpose: purpose, Display: askswire.PermissionDisplay{Selections: []askswire.PermissionDisplaySelection{}}}
	for _, selection := range effect.Selections {
		definition, ok := catalog.SelectorDefinition(selection.Permission)
		if !ok || !definition.Definition.Served || !slices.Contains(definition.FirstUseSelectors, selection.Selector.Kind) {
			return asks.TypedPermission{}, errors.New("asks: unsupported first-use selector")
		}
		target, err := catalog.DescribeSelection(selection)
		if err != nil {
			return asks.TypedPermission{}, err
		}
		p.Display.Selections = append(p.Display.Selections, askswire.PermissionDisplaySelection{Operation: definition.Label, Target: target, Collection: definition.Collection, AllEffect: definition.AllEffect, Disclosure: definition.Definition.Disclosure})
	}
	if effect.Bundle != nil {
		bundle, ok := catalog.PermissionBundle(effect.Bundle.BundleRef)
		if !ok || bundle.DefinitionDigest != effect.Bundle.DefinitionDigest {
			return asks.TypedPermission{}, errors.New("asks: bundle definition changed")
		}
		p.Display.BundleLabel, p.Display.BundleDisclosure = bundle.Label, bundle.Disclosure
	}
	if !validTypedPermissionDisplay(p) {
		return asks.TypedPermission{}, errors.New("asks: permission presentation exceeds retained bounds")
	}
	return asks.CloneTypedPermission(p)
}

func (a *runtimeAsks) permissionDecision(ctx context.Context, effect rwire.PermissionEffect, expected string) rwire.BatchDecision {
	ctx, _ = a.rights.bindCaller(ctx, effect.Subject)
	if projected, _, ok := grants.AgentMessageLegacyEffect(effect); ok {
		return a.rights.policy.CheckLegacyPermissionEffectContext(ctx, projected, expected)
	}
	if _, _, ok := grants.ApplicationPermissionRules(effect); ok {
		return a.rights.policy.CheckLegacyPermissionEffectContext(ctx, effect, expected)
	}
	return a.rights.policy.CheckPermissionEffectContext(ctx, effect, expected)
}

// observePermission binds a retained question to its actual native caller and
// reads one current policy snapshot. It admits no request and writes no effect.
func (a *runtimeAsks) observePermission(ctx context.Context, peer *identity.Peer, record asks.Record) (askswire.PermissionObservation, error) {
	unavailable := askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeUnavailable}
	if a == nil || a.rights == nil || a.rights.policy == nil {
		return unavailable, nil
	}
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != a.rights.owner {
		return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeForbidden}, nil
	}
	var decision rwire.BatchDecision
	count := 0
	if record.TypedPermission != nil {
		effect := record.TypedPermission.Effect
		if effect.Subject.Account != subject.Account || !identity.SameSubjectProgram(effect.Subject.Program, subject.Program) || record.TypedPermission.Digest != asks.PermissionEffectDigest(effect) {
			return unavailable, nil
		}
		count = len(effect.Selections)
		decision = a.permissionDecision(ctx, effect, "")
	} else {
		permission, ok := asks.PermissionForRecord(a.rights.owner, record)
		if !ok {
			return unavailable, nil
		}
		// Apply the same binding check to older answering-rights questions.
		if len(permission.Targets) == 1 && permission.Targets[0].Action == rights.MetaAnswerAction {
			who, err := a.answererOf(ctx, peer)
			if err != nil || refuseConnectorAnswerer(who) != nil {
				return askswire.PermissionObservation{Outcome: askswire.PermissionOutcomeForbidden}, nil
			}
			subject = who.subject
		}
		effect := rwire.PermissionEffect{Subject: subject}
		for _, target := range permission.Targets {
			if target.Account != subject.Account || !identity.SameSubjectProgram(target.Program, subject.Program) {
				return unavailable, nil
			}
			raw, err := json.Marshal(target.Resource)
			if err != nil {
				return unavailable, err
			}
			effect.Selections = append(effect.Selections, rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: target.Action, ResourceProfile: rights.LegacyExactResourceProfile}, Selector: rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: raw}})
		}
		count = len(effect.Selections)
		if count == 1 {
			target := permission.Targets[0]
			current := a.rights.decide(ctx, subject, target.Action, target.Resource)
			decision = rwire.BatchDecision{Outcome: rwire.BatchCheckOutcomeChecked, Revision: current.PolicyRevision, Outcomes: []rwire.DecisionOutcome{current.Outcome}}
		} else {
			slices.SortFunc(effect.Selections, func(x, y rwire.PermissionSelection) int {
				return strings.Compare(x.Permission.Action, y.Permission.Action)
			})
			decision = a.rights.policy.CheckLegacyPermissionEffectContext(ctx, effect, "")
		}
	}
	return askswire.PermissionObservation{Outcome: permissionDisposition(decision, count), PolicyRevision: decision.Revision}, nil
}

// decideTypedAsking uses the concrete target already captured by its receiving
// capability. It keeps that evidence intact; it does not run public preparation
// or ask while holding a provider lock. Quiet final checks use CheckBatch alone.
func (r *runtimeRights) decideTypedAsking(ctx context.Context, subject rwire.Subject, operation rwire.ConcreteResource) rwire.BatchDecision {
	if r == nil || r.policy == nil {
		return rwire.BatchDecision{Outcome: rwire.BatchCheckOutcomeUnavailable, Outcomes: []rwire.DecisionOutcome{}}
	}
	if r.owner != "" && subject.Account != r.owner {
		return rwire.BatchDecision{Outcome: rwire.BatchCheckOutcomeForbidden, Outcomes: []rwire.DecisionOutcome{}}
	}
	bound, note := r.bindCaller(ctx, subject)
	decision := r.policy.CheckBatchContext(bound, subject, rwire.CheckBatchRequest{Resources: []rwire.ConcreteResource{operation}})
	r.admitted(note, decision.Outcome == rwire.BatchCheckOutcomeChecked && len(decision.Outcomes) == 1 && decision.Outcomes[0] == rwire.DecisionOutcomePermitted, subject, operation.Permission.Action, "typed")
	if decision.Outcome == rwire.BatchCheckOutcomeChecked && len(decision.Outcomes) == 1 && decision.Outcomes[0] == rwire.DecisionOutcomeNotGranted && r.typedFirstUse != nil {
		if r.awaitBook != nil && r.awaitBook(ctx) != nil {
			// A closed Book asks nothing: the request reads unavailable,
			// to be tried again, in place of a refusal.
			decision.Outcomes = []rwire.DecisionOutcome{rwire.DecisionOutcomeUnavailable}
			return decision
		}
		effect := rwire.PermissionEffect{Subject: subject, Selections: []rwire.PermissionSelection{{Permission: operation.Permission, Selector: rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: slices.Clone(operation.Target)}}}}
		// The refusing boundary names the question it raised or joined
		// (INF-W11, RIGHTS-FLOW ruling 2).
		inference.AskedFrom(ctx).Add(r.typedFirstUse(ctx, effect))
	}
	return decision
}

func (a *runtimeAsks) admitTypedService(ctx context.Context, effect rwire.PermissionEffect) string {
	return a.admitTypedPermission(ctx, effect)
}

func (a *runtimeAsks) admitTypedPermission(ctx context.Context, effect rwire.PermissionEffect) string {
	if a == nil || a.rights == nil || a.rights.policy == nil || effect.Subject.Account != a.rights.owner || !a.rights.policy.Definitions.ValidPermissionEffect(effect) {
		return ""
	}
	if a.rights.silencedTurnedOff(ctx, effect.Subject.Program) {
		// Turn off is the person's answer: no question, and the refusal
		// names it.
		return ""
	}
	p, err := a.permissionPresentation(effect, "service", "")
	if err != nil {
		a.reportPermission(err)
		return ""
	}
	decision := a.permissionDecision(ctx, effect, "")
	if permissionDisposition(decision, len(effect.Selections)) != askswire.PermissionOutcomePending {
		return ""
	}
	sum := sha256.Sum256([]byte(p.Digest))
	base := "typed-first-use:" + hex.EncodeToString(sum[:20])
	for generation := 0; generation < maxFirstUseGenerations; generation++ {
		key := base + ":" + strconv.Itoa(generation)
		record, outcome, err := a.book.ObserveApplication(a.scope, key)
		if err != nil {
			a.reportPermission(err)
			return ""
		}
		if outcome == "answered" {
			if record.Option == "refuse" && !record.Answered.IsZero() && !time.Now().Before(record.Answered.Add(firstUseRefuseInterval)) {
				continue
			}
			if record.Option == "allow" {
				applied, err := a.rights.policy.AppliedPermissionEffect(record.ID)
				if err != nil {
					a.reportPermission(err)
					return ""
				}
				if applied {
					continue
				}
			}
			return ""
		}
		if outcome == "pending" {
			return record.ID
		}
		if outcome != "unknown" {
			continue
		}
		record, outcome, err = a.book.AskTypedPermissionAuthorizedFrom(a.scope, effect.Subject.Program, key, p, listen.Seen{Why: "admitted by the runtime after a typed not_granted decision"}, keepPathImage(ctx, effect.Subject, requesterPublisher(boundPeer(ctx, effect.Subject))()), func() error {
			current := a.permissionDecision(ctx, effect, decision.Revision)
			if permissionDisposition(current, len(effect.Selections)) != askswire.PermissionOutcomePending {
				return errors.New("asks: typed first-use admission changed")
			}
			return ctx.Err()
		})
		a.reportPermission(err)
		if err == nil && outcome == "pending" {
			return record.ID
		}
		return ""
	}
	return ""
}

// applicationPermissionConsent is the native gateway composition seam. key is
// its complete scoped receipt key; recheck binds the held declaration, native
// peer/session and call. Replay only checks authority and never asks or edits.
func (a *runtimeAsks) applicationPermissionConsent(ctx context.Context, peer *identity.Peer, resource, title, class, key string, replay bool, recheck func(context.Context) error) (string, string, func(context.Context) error) {
	if a == nil || a.rights == nil || a.rights.policy == nil || peer == nil || recheck == nil || !asks.ValidRequestKey(key) {
		return "unavailable", "consent", nil
	}
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil || subject.Account != a.rights.owner {
		return "not_permitted", "caller", nil
	}
	// One wording per effect: the routine question shares its digest with
	// every other question on the same effect, so it never claims a start.
	p, err := grants.ApplicationPermission(subject, resource, title, class)
	if err != nil {
		return "unavailable", "consent", nil
	}
	action, _ := grants.ApplicationCommandAction(class, resource)
	quiet := func(checkCtx context.Context) error {
		if err := checkCtx.Err(); err != nil {
			return err
		}
		if err := recheck(checkCtx); err != nil {
			return err
		}
		bound, err := enforce.SubjectFromPeer(peer)
		if err != nil || bound != subject {
			return asksservice.ErrResponderForbidden
		}
		decision := a.rights.decide(checkCtx, subject, action, resource)
		if decision.Outcome != rwire.DecisionOutcomePermitted {
			return &enforce.DecisionError{Outcome: decision.Outcome.String(), PolicyRevision: decision.PolicyRevision}
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return "unavailable", "caller", nil
	}
	if err := recheck(ctx); err != nil {
		return "unavailable", "caller", nil
	}
	decision := a.rights.decide(ctx, subject, action, resource)
	if decision.Outcome == rwire.DecisionOutcomeDenied {
		return "not_permitted", "rights", nil
	}
	if decision.Outcome == rwire.DecisionOutcomePermitted {
		if quiet(ctx) != nil {
			return "unavailable", "rights", nil
		}
		return "permitted", "", quiet
	}
	if decision.Outcome != rwire.DecisionOutcomeNotGranted {
		return "unavailable", "rights", nil
	}
	if replay {
		return "not_permitted", "rights", nil
	}
	batch := a.permissionDecision(ctx, p.Effect, "")
	if permissionDisposition(batch, 3) == askswire.PermissionOutcomeDenied {
		return "not_permitted", "rights", nil
	}
	if permissionDisposition(batch, 3) != askswire.PermissionOutcomePending {
		return "unavailable", "rights", nil
	}
	raw, _ := json.Marshal([]string{subject.Account, subject.Program, key})
	sum := sha256.Sum256(raw)
	requestKey := "native-app:" + hex.EncodeToString(sum[:])
	via := listen.Seen{Why: "admitted by the native application gateway"}
	if seen, proof := peer.Path.Get(); proof > identity.ProofNone {
		via.Path, via.Bound = seen, true
	}
	record, outcome, err := a.book.AskTypedPermissionOccurrenceAuthorizedFrom(a.scope, subject.Program, requestKey, p, via, keepPathImage(ctx, subject, requesterPublisher(peer)()), func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := recheck(ctx); err != nil {
			return err
		}
		current := a.permissionDecision(ctx, p.Effect, batch.Revision)
		if permissionDisposition(current, 3) != askswire.PermissionOutcomePending {
			return errors.New("asks: application permission admission changed")
		}
		return nil
	})
	if err != nil {
		return "unavailable", "consent", nil
	}
	if outcome != "pending" && outcome != "answered" {
		return "refused", "consent", nil
	}
	if !record.Pending() && record.Option != "allow" {
		return "refused", "consent", nil
	}
	a.awaitQuestionsChecking(ctx, subject, []string{record.ID}, func(retained asks.TypedPermission) (bool, bool) {
		if retained.Digest != p.Digest || retained.Origin != "service" || retained.Purpose != "" || recheck(ctx) != nil {
			return false, true
		}
		current := a.rights.decide(ctx, subject, action, resource)
		return current.Outcome == rwire.DecisionOutcomePermitted, current.Outcome == rwire.DecisionOutcomeDenied
	})
	if err := quiet(ctx); err == nil {
		return "permitted", "", quiet
	}
	if ctx.Err() != nil {
		return "unavailable", "caller", nil
	}
	if recheck(ctx) != nil {
		return "unavailable", "caller", nil
	}
	current := a.rights.decide(ctx, subject, action, resource)
	if current.Outcome == rwire.DecisionOutcomeDenied {
		return "not_permitted", "rights", nil
	}
	if current.Outcome != rwire.DecisionOutcomeNotGranted {
		return "unavailable", "rights", nil
	}
	return "refused", "consent", nil
}

func (a *runtimeAsks) reportPermission(err error) {
	if err != nil && a.report != nil {
		a.report(fmt.Errorf("asks: typed permission: %w", err))
	}
}

// answerSaveStep is the context of one step saving a person's answer. A
// dated caller gives the step at least decisionBudget; an undated caller's
// own context bounds it.
func answerSaveStep(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, dated := ctx.Deadline(); dated {
		return budget.Within(ctx, decisionBudget, decisionBudget)
	}
	return context.WithCancel(ctx)
}

func (a *runtimeAsks) applyPermissionAllow(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error) (rwire.SelectorEdit, error) {
	flight, err := a.joinOperatorAllow(ctx, by, id, authorize, true)
	unavailable := rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}
	if flight == nil {
		return unavailable, err
	}
	switch flight.outcome {
	case allowNotRecorded:
		return rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeInvalid, Current: []rwire.SelectorRuleRecord{}}, err
	case allowSaved, allowRefused:
		return flight.selector, flight.err
	}
	edit := flight.selector
	if edit.Outcome == rwire.PolicyEditOutcomeApplied || edit.Outcome == 0 {
		edit = unavailable
	}
	return edit, flight.err
}
func (a *runtimeAsks) undoPermissionEffect(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error) (rwire.SelectorEdit, error) {
	edit, err := a.changePermissionEffect(ctx, by, expected, id, authorize, true)
	if edit.Outcome == rwire.PolicyEditOutcomeApplied && err != nil {
		a.reportPermission(fmt.Errorf("permission Undo %s: outcome=%s: %v", id, edit.Outcome, err))
	}
	return edit, err
}
func (a *runtimeAsks) changePermissionEffect(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error, undo bool) (rwire.SelectorEdit, error) {
	edit, _, err := a.savePermissionEffect(ctx, by, expected, id, authorize, undo)
	return edit, err
}

// savePermissionEffect also reports whether it attempted the save of an
// operator's Allow it owns: the pinned record reached Rights, or a native
// message Allow's preparation for that save ran. A record it never saves,
// such as another owner's consent, is not attempted.
func (a *runtimeAsks) savePermissionEffect(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error, undo bool) (_ rwire.SelectorEdit, attempted bool, _ error) {
	edit, attempted, _, err := a.savePermissionEffectFor(ctx, by, expected, id, authorize, undo, false)
	return edit, attempted, err
}

func (a *runtimeAsks) savePermissionEffectFor(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error, undo, direct bool) (_ rwire.SelectorEdit, attempted, directMessage bool, _ error) {
	return a.savePermissionEffectForCaller(ctx, by, expected, id, authorize, undo, direct, false)
}

// saveRecheckedMessagePermissionEffect saves a recorded message Allow again.
// The rule names the subject that answered: the answering program for a
// responder's answer, and the Panel for the person's.
func (a *runtimeAsks) saveRecheckedMessagePermissionEffect(ctx context.Context, expected, id string, record asks.Record) (rwire.SelectorEdit, bool, error) {
	edit, releaseCandidate, _, err := a.savePermissionEffectForCaller(ctx, a.answeringSubject(record), expected, id, func() error { return ctx.Err() }, false, false, true)
	return edit, releaseCandidate, err
}

// answeringSubject is the subject a recorded answer names as its setter.
func (a *runtimeAsks) answeringSubject(record asks.Record) rwire.Subject {
	if record.AnsweredBy == asks.AnsweredByResponder && record.Answerer != "" {
		return rwire.Subject{Account: a.rights.owner, Program: record.Answerer}
	}
	if record.AnsweredBy == asks.AnsweredByOperator && len(a.rights.panels.imagePaths) > 0 {
		return rwire.Subject{Account: a.rights.owner, Program: a.rights.panels.imagePaths[0]}
	}
	return a.rights.self()
}

// For a deferred Allow, an attempt is a release candidate
// only after its report has completed and proved that it wrote nothing.
func (a *runtimeAsks) savePermissionEffectForCaller(ctx context.Context, by rwire.Subject, expected, id string, authorize func() error, undo, direct, messageRecheck bool) (_ rwire.SelectorEdit, attempted, directMessage bool, _ error) {
	// The save waits for its own completion within the answering call's
	// lifetime; it sets no deadline of its own.
	caller := ctx
	result := rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeInvalid, Current: []rwire.SelectorRuleRecord{}}
	if a == nil || a.rights == nil || a.rights.policy == nil || by.Account != a.rights.owner || authorize == nil {
		return result, false, false, nil
	}
	prepare := false
	var messageEffect *rwire.PermissionEffect
	var keptEffect *rwire.PermissionEffect
	var keptTarget grants.KeptApplicationClassTarget
	var subjects []rwire.Subject
	_, err := a.book.WithApplicationRecordContext(ctx, id, func(record asks.Record, _ string, _ []string) error {
		if record.TypedPermission != nil {
			if !undo {
				subjects = []rwire.Subject{record.TypedPermission.Effect.Subject}
			}
			if target, ok := grants.KeptGraphEditTarget(record.TypedPermission.Effect); ok && !undo && !record.Pending() && record.Option == "allow" &&
				record.AnsweredBy == asks.AnsweredByOperator && record.TypedPermission.Origin == "service" && record.TypedPermission.Purpose == "" {
				effect := record.TypedPermission.Effect
				keptEffect, keptTarget = &effect, target
			}
			if _, _, ok := grants.AgentMessageLegacyEffect(record.TypedPermission.Effect); ok {
				copy := record.TypedPermission.Effect
				messageEffect = &copy
				// The same qualification the pinned save below applies.
				attempted = !undo && record.Key == asks.TypedPermissionKey && !record.Pending() && record.Option == "allow" &&
					record.AnsweredBy == asks.AnsweredByOperator && record.TypedPermission.Origin == "application" && record.TypedPermission.Purpose == ""
			}
		}
		if !undo && record.TypedPermission != nil {
			for _, selection := range record.TypedPermission.Effect.Selections {
				prepare = prepare || selection.Permission.Action == ActionApplicationMessage
			}
		}
		return nil
	})
	if err != nil {
		return result, false, false, err
	}
	nativeMessage := messageEffect != nil && !undo
	if messageRecheck && !nativeMessage {
		return result, false, false, nil
	}
	directMessage = direct && nativeMessage
	deferredMessage := directMessage || messageRecheck
	if nativeMessage {
		// Native preparation runs before the policy decision and its locks,
		// within the existing authenticated operator call's deadline.
		ctx = caller
	}
	if prepare && !deferredMessage {
		ctx, err = a.rights.policy.PrepareMetaHolderContext(ctx)
		if err != nil {
			return rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}, attempted, false, err
		}
	}
	var messageGuard func(context.Context) error
	var keptGuard func(context.Context) error
	var releaseKept func()
	if keptEffect != nil {
		if a.rights.applications == nil {
			return result, false, false, errors.New("application kept edit: directory unavailable")
		}
		ctx = caller
		var closePrepared func()
		keptGuard, closePrepared, err = a.rights.applications.prepareKeptClassAllow(ctx, *keptEffect, keptTarget)
		if err != nil {
			return result, false, false, err
		}
		releaseKept = sync.OnceFunc(closePrepared)
		defer releaseKept()
	}
	if nativeMessage && !deferredMessage {
		messageGuard, err = a.messagePermissionGuard(ctx, *messageEffect)
		if err != nil {
			return rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}, attempted, false, err
		}
		// The permit admission runs under the Book and policy locks and must
		// not prepare facts there. Carry the facts prepared here, so a
		// concurrent registration write that clears the published roles does
		// not refuse the person's Allow (owner R13, 2026-11-08).
		facts, err := a.rights.applications.currentMessagingFacts(ctx)
		if err != nil {
			return rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}, attempted, false, err
		}
		ctx = withMessagingFacts(ctx, facts)
		var finish context.CancelFunc
		ctx, finish = answerSaveStep(ctx)
		defer finish()
		// Check the same complete projected effect at the caller's expected
		// revision. The existing policy CAS fences changes after this check.
		decision := a.permissionDecision(ctx, *messageEffect, expected)
		pairs := len(messageEffect.Selections)
		if decision.Outcome == rwire.BatchCheckOutcomeConflict || permissionDisposition(decision, pairs) == askswire.PermissionOutcomeDenied {
			return rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeConflict, Revision: decision.Revision, Current: []rwire.SelectorRuleRecord{}}, attempted, false, nil
		}
		state := permissionDisposition(decision, pairs)
		if decision.Outcome != rwire.BatchCheckOutcomeChecked || state != askswire.PermissionOutcomePending && state != askswire.PermissionOutcomePermitted {
			return rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}, attempted, false, nil
		}
	}
	save := func(ctx context.Context, record asks.Record, scope string, retained []string) error {
		// The pinned save decides afresh which record it saves. A pin that
		// never ran keeps the message Allow's attempt from its preparation.
		attempted = false
		if record.Key != asks.TypedPermissionKey || record.TypedPermission == nil || record.Pending() || record.Option != "allow" || record.TypedPermission.Effect.Subject.Account != a.rights.owner {
			return nil
		}
		p, cloneErr := asks.CloneTypedPermission(*record.TypedPermission)
		if cloneErr != nil {
			return cloneErr
		}
		if !validTypedPermissionDisplay(p) {
			return nil
		}
		if _, graph := grants.KeptGraphEditTarget(p.Effect); !graph && slices.ContainsFunc(p.Effect.Selections, func(s rwire.PermissionSelection) bool {
			return s.Permission.ResourceProfile == grants.KeptApplicationClassProfile
		}) {
			return nil
		}
		check := func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if messageGuard != nil {
				if err := messageGuard(ctx); err != nil {
					return err
				}
			}
			return authorize()
		}
		var err error
		if projected, _, message := grants.AgentMessageLegacyEffect(p.Effect); message {
			if p.Origin != "application" || p.Purpose != "" || record.AnsweredBy != asks.AnsweredByOperator {
				return nil
			}
			if undo {
				result, err = a.rights.policy.UndoLegacyPermissionEffectBy(ctx, expected, projected, nil, by, record.ID, check)
			} else {
				if messageGuard == nil {
					return nil
				}
				attempted = true
				result, err = a.rights.policy.ApplyLegacyPermissionEffect(ctx, expected, projected, rights.RuleEdit{By: by, Why: "allowed native agent messaging", Exact: true, Asker: record.AskerImage, AskerRequired: record.AuditMarked()}, record.ID, retained, check)
				a.rights.noteAllowNotApplied(projected.Subject.Program, record.ID, err)
			}
		} else if deferredMessage {
			return nil
		} else if _, graph := grants.KeptGraphEditTarget(p.Effect); graph {
			if scope != a.scope || p.Origin != "service" || p.Purpose != "" || record.AnsweredBy != asks.AnsweredByOperator {
				return nil
			}
			if undo {
				result, err = a.rights.policy.UndoPermissionEffect(ctx, expected, p.Effect, by, record.ID, check)
			} else if keptGuard != nil && asks.PermissionEffectDigest(*keptEffect) == p.Digest {
				attempted = true
				permit := true
				result, err = a.rights.policy.ApplyPermissionEffect(ctx, expected, p.Effect, rights.RuleEdit{Permit: &permit, By: by, Why: "allowed exact kept-class command", Exact: true, Asker: record.AskerImage, AskerRequired: record.AuditMarked()}, record.ID, retained, func() error {
					if err := keptGuard(ctx); err != nil {
						return err
					}
					return check()
				})
			}
		} else if _, kind, application := grants.ApplicationPermissionRules(p.Effect); application {
			if scope != a.scope || p.Origin != "service" || p.Purpose != "" {
				return nil
			}
			if undo {
				var answerer *rwire.Subject
				if record.AnsweredBy == asks.AnsweredByResponder && kind == "routine" && record.Answerer != "" {
					actor := rwire.Subject{Account: a.rights.owner, Program: record.Answerer}
					answerer = &actor
				} else if record.AnsweredBy != asks.AnsweredByOperator {
					return nil
				}
				result, err = a.rights.policy.UndoLegacyPermissionEffectBy(ctx, expected, p.Effect, answerer, by, record.ID, check)
			} else if record.AnsweredBy == asks.AnsweredByOperator {
				attempted = true
				result, err = a.rights.policy.ApplyLegacyPermissionEffect(ctx, expected, p.Effect, rights.RuleEdit{By: by, Why: "allowed application permission", Exact: true, Asker: record.AskerImage, AskerRequired: record.AuditMarked()}, record.ID, retained, check)
				a.rights.noteAllowNotApplied(p.Effect.Subject.Program, record.ID, err)
			}
		} else if record.AnsweredBy != asks.AnsweredByOperator {
			return nil
		} else if undo {
			result, err = a.rights.policy.UndoPermissionEffect(ctx, expected, p.Effect, by, record.ID, check)
		} else {
			permit := true
			attempted = true
			result, err = a.rights.policy.ApplyPermissionEffect(ctx, expected, p.Effect, rights.RuleEdit{Permit: &permit, By: by, Why: "allowed typed permission", Exact: true, Asker: record.AskerImage, AskerRequired: record.AuditMarked()}, record.ID, retained, check)
		}
		return err
	}
	if deferredMessage {
		// Native preparation keeps the receiving call's deadline. The full
		// decision and the save then share one step: at least
		// decisionBudget for a dated caller, the caller's own context for
		// an undated one.
		attempted = false
		ctx, messageGuard, err = a.prepareMessagePermissionSave(ctx, *messageEffect, false)
		unavailable := rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}
		if err != nil {
			return unavailable, false, directMessage, err
		}
		ctx, finish := answerSaveStep(ctx)
		defer finish()
		check := func(ctx context.Context) bool {
			// Check every member at the caller's expected revision before the
			// pin. The policy CAS checks that revision again inside the save.
			decision := a.permissionDecision(ctx, *messageEffect, expected)
			state := permissionDisposition(decision, len(messageEffect.Selections))
			if decision.Outcome == rwire.BatchCheckOutcomeConflict || state == askswire.PermissionOutcomeDenied {
				result = rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeConflict, Revision: decision.Revision, Current: []rwire.SelectorRuleRecord{}}
				return false
			}
			if decision.Outcome != rwire.BatchCheckOutcomeChecked || state != askswire.PermissionOutcomePending && state != askswire.PermissionOutcomePermitted {
				result = unavailable
				return false
			}
			return true
		}
		if !check(ctx) {
			return result, false, directMessage, nil
		}
		unsaved, err := a.pinPermissionEdit(ctx, id, subjects, save)
		if attempted && unsaved && ctx.Err() == nil &&
			result.Outcome != rwire.PolicyEditOutcomeApplied && result.Outcome != rwire.PolicyEditOutcomeConflict && errors.Is(err, errOldMessageFacts) {
			ctx, messageGuard, err = a.prepareMessagePermissionSave(ctx, *messageEffect, true)
			if err != nil {
				return unavailable, false, directMessage, err
			}
			if !check(ctx) {
				return result, false, directMessage, nil
			}
			result = unavailable
			attempted = false
			unsaved, err = a.pinPermissionEdit(ctx, id, subjects, save)
		}
		if !unsaved && err == nil && result.Outcome != rwire.PolicyEditOutcomeApplied {
			result = unavailable
		}
		return result, attempted && unsaved && result.Outcome != rwire.PolicyEditOutcomeConflict, directMessage, err
	}
	if !nativeMessage {
		unsaved, err := a.pinPreparedPermissionEdit(ctx, id, subjects, releaseKept, save)
		if !unsaved && err == nil && result.Outcome != rwire.PolicyEditOutcomeApplied {
			result = rwire.SelectorEdit{Outcome: rwire.PolicyEditOutcomeUnavailable, Current: []rwire.SelectorRuleRecord{}}
		}
		return result, !undo && attempted && unsaved && result.Outcome != rwire.PolicyEditOutcomeConflict, false, err
	}
	_, err = a.book.WithApplicationRecordContext(ctx, id, func(record asks.Record, scope string, retained []string) error {
		return save(ctx, record, scope, retained)
	})
	return result, attempted, false, err
}

func (a *runtimeAsks) prepareMessagePermissionSave(ctx context.Context, effect rwire.PermissionEffect, refresh bool) (context.Context, func(context.Context) error, error) {
	ctx, err := a.rights.policy.PrepareMetaHolderContext(ctx)
	if err != nil {
		return ctx, nil, err
	}
	if refresh {
		if _, err := a.rights.applications.refreshMessagePartyFacts(ctx); err != nil {
			return ctx, nil, err
		}
	}
	guard, err := a.messagePermissionGuard(ctx, effect)
	if err != nil {
		return ctx, nil, err
	}
	// Carry the prepared facts into the permit admission so it can check
	// them even if a concurrent registration write clears the roles index.
	facts, err := a.rights.applications.currentMessagingFacts(ctx)
	if err != nil {
		return ctx, nil, err
	}
	return withMessagingFacts(ctx, facts), guard, nil
}
