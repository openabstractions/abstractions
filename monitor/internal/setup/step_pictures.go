package setup

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	asks "github.com/openabstractions/abstraction-asks/go"
)

// The picture part's engine owner (research/first-run/DECISION.md §4, slice
// 2): One Install's package and feature steps, driven by Setup's runner
// instead of the Setup page's script. The step calls StepEngineOffer before
// the question and StepEngine after the answer.

// stepEngineChoices is the package plan the picture part approves: the
// journal's current choices with the picture engine added, so the
// packages of an earlier One Install plan stay in it and keep their effects.
func (r Runner) stepEngineChoices(state State, engine AppID) []AppID {
	selected := []AppID{engine}
	if state.Plan.ID != "" && r.Journal.Authorize(state.Plan) == nil {
		for _, id := range state.Plan.Selected {
			if !slices.Contains(selected, id) {
				selected = append(selected, id)
			}
		}
	}
	slices.Sort(selected)
	return selected
}

// The sentences Show details gives when this computer's graphics card fits
// a faster picture engine that the step cannot use yet.
const (
	stepNoEnginePackage = "the picture engine has no reviewed package for this computer"
	fallbackNoPackage   = asks.SetupFallbackNoPackage
	fallbackNoFeature   = asks.SetupFallbackNoFeature
)

// StepPictureEngine is the picture engine the setup step uses on this
// computer, from Setup's ranked picture engines (Catalog.PictureEngines):
// the first whose packages fit this computer's graphics card, whose package
// plan is preparable here and whose provider feature this core has or can
// add; the last, the fallback, otherwise. No app names it (ruling
// 2026-11-28 adopters-declared-only 1.7). feature reads an engine's core
// feature (EngineFeatureStatus). An engine that cannot be read is passed
// over for the next. Fallback is one sentence for Show details when the card
// fits an engine the step passed over, and "" when none fits it.
func (r Runner) StepPictureEngine(ctx context.Context, feature func(AppID) (FeatureStatus, error)) (engine AppID, fallback string, err error) {
	catalog := r.Journal.catalog()
	engines := catalog.PictureEngines
	if len(engines) == 0 {
		return "", "", errors.New("this Setup names no picture engine")
	}
	hardware, err := machineGraphics()
	if err != nil {
		hardware = nil // an unreadable card fits no graphics-specific package
	}
	families := graphicsOf(hardware)
	for _, candidate := range engines[:len(engines)-1] {
		if !catalog.engineFits(candidate, families) {
			continue
		}
		status, err := feature(candidate)
		if err != nil {
			fallback = firstSentence(fallback, fallbackNoFeature)
			continue
		}
		offer, err := r.StepEngineOffer(ctx, status, candidate)
		switch {
		case err == nil && offer.Reason == "":
			return candidate, "", nil
		case err == nil && offer.Reason == stepNoEnginePackage:
			fallback = firstSentence(fallback, fallbackNoPackage)
		default:
			fallback = firstSentence(fallback, fallbackNoFeature)
		}
	}
	return engines[len(engines)-1], fallback, nil
}

// firstSentence keeps the reason of the strongest engine passed over.
func firstSentence(kept, next string) string {
	if kept != "" {
		return kept
	}
	return next
}

// PictureHost is the inference host a picture engine choice's provider
// registers (Choice.Host): the host a picture app's rules name. It is ""
// for a choice that is no engine.
func PictureHost(engine AppID) string {
	for _, choice := range compiledCatalog().Choices {
		if choice.ID == engine {
			return choice.Host
		}
	}
	return ""
}

// PictureHosts are the hosts of every picture engine choice.
func PictureHosts() []string {
	var hosts []string
	for _, choice := range NewCatalog().Choices {
		if choice.Host != "" {
			hosts = append(hosts, choice.Host)
		}
	}
	return hosts
}

// StepEngineOffer reads the engine part of the picture offer for engine
// (StepPictureEngine): the package plan,
// what it still downloads and whether the packages and the provider feature
// are installed. Reason is set when this Setup cannot prepare the engine
// here, such as a package with no reviewed pin for this computer.
func (r Runner) StepEngineOffer(ctx context.Context, feature FeatureStatus, engine AppID) (StepPictureOffer, error) {
	state, err := r.Journal.Load(ctx)
	if err != nil {
		return StepPictureOffer{}, err
	}
	selected := r.stepEngineChoices(state, engine)
	plan, err := r.Journal.catalog().Plan(selected)
	if err != nil {
		return StepPictureOffer{}, err
	}
	offer := StepPictureOffer{Engine: engine, PlanID: plan.ID, Packages: selected, PackageLicenses: slices.Clone(plan.Licenses)}
	if engine == checkedEngineApp && !r.checkedEngineStepReady(ctx, state) {
		offer.Reason = errCheckedEngineOff.Error()
		return offer, nil
	}
	if title := ownedComponentChanged(state, plan); title != "" {
		// The step never replaces a package another plan installed.
		offer.Reason = "this Setup's picture engine packages would replace the installed " + title
		return offer, nil
	}
	switch {
	case !plan.Preparable:
		offer.Reason = stepNoEnginePackage
		return offer, nil
	case !feature.Installed && !feature.Available:
		offer.Reason = "the local picture engine feature cannot be added here"
		if feature.Reason != "" {
			offer.Reason = feature.Reason
		}
		return offer, nil
	}
	installed := true
	for _, component := range plan.Components {
		if isCheckedEngine(component.ID) {
			continue
		}
		effect := state.Effects[component.ID]
		prior, had := planComponent(state.Plan, component.ID)
		if !had || !sameArtifact(prior.Artifact, component.Artifact) || effect.Phase != Installed || r.installedTreeMissing(state, component.ID) != "" {
			installed = false
		}
	}
	if !installed {
		// The plan's totals: a partly installed plan states the whole need.
		offer.PackageBytes, offer.PackagePeakBytes = plan.DownloadBytes, plan.PeakBytes
	}
	offer.EngineReady = installed && feature.Installed
	return offer, nil
}

func (r Runner) checkedEngineStepReady(ctx context.Context, state State) bool {
	if r.installedTreeMissing(state, checkedEngineComponent) != "" {
		return false
	}
	ready, err := checkedEngineReadyAt(ctx, r.Journal, state)
	return err == nil && ready
}

// StepEngine makes one transition toward the picture engine: it records the
// package plan the answer approved, adds the provider feature through
// addFeature, then advances the next automatic package. It answers true once
// the feature and every package are installed.
func (r Runner) StepEngine(ctx context.Context, offer StepPictureOffer, feature func() (FeatureStatus, error), addFeature func(context.Context) (FeatureStatus, error)) (bool, error) {
	state, err := r.Journal.Load(ctx)
	if err != nil {
		return false, err
	}
	if offer.Engine == checkedEngineApp {
		if state.Plan.ID != offer.PlanID || state.ApprovedPlanID != offer.PlanID || !r.checkedEngineStepReady(ctx, state) {
			return false, errCheckedEnginePreEffectOff
		}
	}
	if state.Plan.ID != offer.PlanID || state.ApprovedPlanID != state.Plan.ID {
		// The answer approved exactly this plan; a different one is not
		// recorded.
		plan, err := r.Journal.catalog().Plan(offer.Packages)
		if err != nil {
			return false, err
		}
		if plan.ID != offer.PlanID {
			return false, errors.New("the reviewed picture engine packages changed; set up again")
		}
		// An unrelated engine's offer can keep an exact failed checked-engine
		// package already carried by this plan. The save keeps it inert.
		carried := offer.Engine != checkedEngineApp && slices.Contains(plan.Selected, checkedEngineApp) &&
			state.Effects[checkedEngineComponent].Phase == Failed &&
			slices.Equal(plan.Selected, r.stepEngineChoices(state, offer.Engine))
		if carried {
			_, err = r.Journal.savePlan(ctx, plan, &state)
		} else {
			_, err = r.Start(ctx, offer.Packages)
		}
		if err != nil {
			return false, err
		}
	}
	status, err := feature()
	if err != nil {
		return false, err
	}
	if !status.Installed {
		if status, err = addFeature(ctx); err != nil {
			return false, err
		}
		if !status.Installed {
			if status.Reason != "" {
				return false, errors.New(status.Reason)
			}
			return false, errors.New("the local picture engine feature was not added")
		}
	}
	if offer.Engine != checkedEngineApp {
		return r.AdvanceAutomatic(ctx)
	}
	// The feature read can finish after a different plan or effect was
	// saved. Keep the approved target bound to this step through readback.
	current, err := r.Journal.Load(ctx)
	if err != nil {
		return false, err
	}
	id := checkedEngineComponent
	if current.ApprovedPlanID != offer.PlanID || !reflect.DeepEqual(current.Plan, state.Plan) ||
		!reflect.DeepEqual(current.Effects[id], state.Effects[id]) ||
		!reflect.DeepEqual(current.EngineDeclarations[checkedEngineApp], state.EngineDeclarations[checkedEngineApp]) {
		return false, errCheckedEngineOff
	}
	if !r.checkedEngineStepReady(ctx, current) {
		return false, errCheckedEngineOff
	}
	latest, err := r.Journal.Load(ctx)
	if err != nil {
		return false, err
	}
	if latest.ApprovedPlanID != offer.PlanID || !reflect.DeepEqual(latest.Plan, current.Plan) ||
		!reflect.DeepEqual(latest.Effects[id], current.Effects[id]) ||
		!reflect.DeepEqual(latest.EngineDeclarations[checkedEngineApp], current.EngineDeclarations[checkedEngineApp]) {
		return false, errCheckedEngineOff
	}
	// This engine is already installed. Reading its readiness starts no
	// package transition. Other engines advance from their own steps.
	return true, nil
}

// NextAutomatic names the component of the approved plan that advances next
// with no person's action, or "" when none does now. It is the one package
// driver: the setup step advances through AdvanceAutomatic and the Setup
// page through /setup/advance-next. A component advances automatically
// while it is pending, requested with a finished transfer, verified, staged
// or checked. Every dependency must be installed first.
func (s Status) NextAutomatic() string {
	if !s.CurrentCatalog || !s.Plan.Preparable {
		return ""
	}
	rows := make(map[string]ComponentStatus, len(s.Components))
	for _, row := range s.Components {
		rows[row.ID] = row
	}
	for _, component := range s.Plan.Components {
		row, ok := rows[component.ID]
		if !ok || row.Effect.Removing || isCheckedEngine(component.ID) {
			continue
		}
		phase := row.Effect.Phase
		if !slices.Contains([]Phase{Pending, Requested, Verified, Staged, Checked}, phase) {
			continue
		}
		ready := true
		for _, dependency := range component.Dependencies {
			if rows[dependency].Effect.Phase != Installed {
				ready = false
			}
		}
		if !ready {
			continue
		}
		if phase == Requested && (row.Transfer == nil || !slices.Contains([]string{"complete", "failed", "cancelled"}, row.Transfer.State)) {
			continue
		}
		return component.ID
	}
	return ""
}

// AdvanceAutomaticComponent advances the driver-selected component. A
// refused staged copy has already recorded Failed; the drivers report its
// reason once independent eligible packages have finished.
func (r Runner) AdvanceAutomaticComponent(ctx context.Context, componentID string) (Status, error) {
	status, err := r.Advance(ctx, componentID)
	var refused *UnhealthyError
	if errors.As(err, &refused) {
		for _, row := range status.Components {
			if row.ID == componentID && row.Effect.Phase == Failed && len(row.Effect.Retired) > 0 {
				return status, nil
			}
		}
	}
	return status, err
}

// AdvanceAutomatic makes the next automatic transition of the approved
// plan's packages (NextAutomatic) and answers true once every enabled
// package is installed. A failed or uncertain enabled package stops it with
// its reason; a running transfer or install leaves it waiting.
func (r Runner) AdvanceAutomatic(ctx context.Context) (bool, error) {
	status, err := r.Status(ctx)
	if err != nil {
		return false, err
	}
	if !status.CurrentCatalog || !status.Plan.Preparable {
		return false, errors.New("the approved packages cannot be prepared on this computer")
	}
	if next := status.NextAutomatic(); next != "" {
		_, err := r.AdvanceAutomaticComponent(ctx, next)
		return false, err
	}
	rows := make(map[string]ComponentStatus, len(status.Components))
	for _, row := range status.Components {
		rows[row.ID] = row
	}
	done := true
	for _, component := range status.Plan.Components {
		if isCheckedEngine(component.ID) {
			continue
		}
		row, ok := rows[component.ID]
		if !ok {
			return false, fmt.Errorf("%s has no setup record", component.Title)
		}
		switch {
		case row.Effect.Phase == Failed || row.Effect.Phase == Uncertain:
			return false, fmt.Errorf("%s stopped: %s", component.Title, row.Effect.Reason)
		case row.Effect.Phase != Installed || row.Effect.Removing:
			done = false
		}
	}
	return done, nil
}
