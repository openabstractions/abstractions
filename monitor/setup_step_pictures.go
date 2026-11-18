package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	routerclient "github.com/openabstractions/abstraction-router/go/client"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The setup step's picture part (research/first-run/DECISION.md §4, slice
// 2): the reviewed picture model, made the account's default picture model.
// An app's RequestSetup("image") brings the picture engine this computer
// fits (Runner.StepPictureEngine); the person's own run uses an engine
// already installed. It names no app and writes no app's rules; an app's
// first use raises the first-use question (ruling 2026-11-28
// adopters-declared-only 1.2). Every effect reuses the owner One Install
// drives: Setup's runner for the engine package and its feature, the
// picture-model controller for the reviewed plan and selection-operator@2
// for the account default.

// stepPictureTitle names the reviewed starter picture model in sentences.
const stepPictureTitle = "FLUX.2 Klein 4B"

// stepPictureOwners is what the picture part reads and changes; tests
// replace each.
type stepPictureOwners struct {
	model stepPictureModel
	// live is the runtime's own reading of the prepared picture model: the
	// engine's check and the router's route for the model by its name. A
	// Setup tick reads done only when the runtime observes it (architect,
	// 2026-11-09). nil observes nothing beyond the controller (tests).
	live func(ctx context.Context, engine setup.AppID, model string) error
	// routeWait paces configure's polls of live after a preparation: the
	// router counts a new model only once the runtime inventory has hashed
	// it. It answers an error once the overall deadline has passed. nil
	// polls once.
	routeWait func(context.Context) func(context.Context) error
	// check is the engine's own deep check, run once by prepare after
	// preparation and never by an offer. nil checks nothing.
	check func(context.Context, setup.AppID) error
}

// stepPictureModel is the part of the picture-model controller the step
// reads and prepares.
type stepPictureModel interface {
	setup.StepModel
	Configure(context.Context, bool, func(int64, int64) error) (setup.ModelStatus, error)
	ReconcileProvider(context.Context) (setup.ModelStatus, error)
}

// stepPictureModel is the picture-model controller of engine's reviewed
// plan: the starter plan for the fallback engine, the engine's own plan for
// an optimized one.
func (p *servicePanel) stepPictureModel(ctx context.Context, engine setup.AppID) (setup.ModelController, error) {
	if engine == setup.PyTorch {
		journal, err := p.setupJournalForPanel()
		if err != nil {
			return setup.ModelController{}, err
		}
		// A prepared full-precision Klein is the engine's model; the step
		// prepares the compact starter only for an engine with neither.
		return setup.PyTorchServedController(ctx, journal)
	}
	return setup.DefaultStepBF16Controller(ctx)
}

// stepPictureLive is the runtime's reading of engine's prepared picture
// model: the PyTorch engine's registration, then the router's route for the
// model by the name apps ask for it with. The engine's own check runs once,
// in prepare (stepPictureCheck).
func (p *servicePanel) stepPictureLive(ctx context.Context, engine setup.AppID, model string) error {
	if engine == setup.PyTorch {
		journal, err := p.setupJournalForPanel()
		if err != nil {
			return err
		}
		registered, err := setup.PyTorchEngineRegistered(ctx, journal)
		if err != nil {
			return err
		}
		if !registered {
			return errors.New("the picture engine is not registered")
		}
		if served, err := setup.PyTorchServedModel(ctx, journal); err == nil && served != "" {
			model = served
		}
	}
	return stepPictureRouted(ctx, model)
}

// stepPictureCheck is the PyTorch engine's own check of its registration,
// run once after preparation. The fallback controller probes in Configure.
func (p *servicePanel) stepPictureCheck(ctx context.Context, engine setup.AppID) error {
	if engine != setup.PyTorch {
		return nil
	}
	journal, err := p.setupJournalForPanel()
	if err != nil {
		return err
	}
	checked, err := setup.PyTorchEngineChecked(ctx, journal)
	if err != nil {
		return fmt.Errorf("the picture engine's check failed: %w", err)
	}
	if !checked {
		return errors.New("the picture engine's check did not pass")
	}
	return nil
}

// stepPictureRouted asks the runtime's router to route model for pictures
// on this computer, as an app's picture request is routed.
func stepPictureRouted(ctx context.Context, model string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	router, err := panelMachine().ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return fmt.Errorf("the model router cannot be reached: %w", err)
	}
	pick, err := router.PickContext(ctx, routerclient.PickRequest{Model: model, Profile: "image", Fresh: true})
	if err != nil {
		return fmt.Errorf("the model router cannot be reached: %w", err)
	}
	// The router's wire verdicts for a host on this computer that holds the
	// model or has it installed; hosted and every refusal are not this
	// computer's pictures.
	if !slices.Contains([]string{"resident", "would-load"}, pick.Decision.Verdict) {
		return fmt.Errorf("the runtime cannot route the picture model yet: %s", pick.Decision.Why)
	}
	return nil
}

// stepRequestedPictures is the picture part of an app's RequestSetup("image"):
// the engine this computer fits, its package plan and feature through
// Setup's runner, then the reviewed model in it.
func (p *servicePanel) stepRequestedPictures(ctx context.Context) (*setup.StepPictures, error) {
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		return nil, err
	}
	engine, fallback, err := runner.StepPictureEngine(ctx, p.engineFeatureState)
	if err != nil {
		return nil, err
	}
	model, err := p.stepPictureModelInTime(ctx, engine)
	if err != nil {
		return nil, err
	}
	o := stepPictureOwners{model: model, live: p.stepPictureLive, check: p.stepPictureCheck, routeWait: stepRouteWait}
	pictures := p.stepPictureDefault(model)
	pictures.Installed = func(ctx context.Context) (string, error) {
		return p.stepInstalledPicture(ctx, journal)
	}
	pictures.Offer = func(ctx context.Context) (setup.StepPictureOffer, error) {
		feature, err := p.engineFeatureState(engine)
		if err != nil {
			return setup.StepPictureOffer{}, err
		}
		offer, err := runner.StepEngineOffer(ctx, feature, engine)
		if err != nil || offer.Reason != "" {
			return offer, err
		}
		offer.Fallback = fallback
		return o.offerModelInTime(ctx, offer)
	}
	pictures.Engine = func(ctx context.Context, offer setup.StepPictureOffer) (bool, error) {
		read := func() (setup.FeatureStatus, error) { return p.engineFeatureState(offer.Engine) }
		add := func(ctx context.Context) (setup.FeatureStatus, error) {
			return runner.AddEngineFeature(ctx, offer.Engine)
		}
		return runner.StepEngine(ctx, offer, read, add)
	}
	pictures.Configure = func(ctx context.Context) error {
		if err := o.prepare(ctx); err != nil {
			return err
		}
		// Recorded in Setup's plan journal, as the Setup page's Prepare does.
		state, err := journal.Load(ctx)
		if err != nil {
			return err
		}
		_, err = journal.ConfirmConfiguration(ctx, state.Plan.ID, setup.ModelRequirement(engine))
		return err
	}
	return pictures, nil
}

// stepInstalledPicture is a picture model the router routes on this
// computer now: the account's picture default, or, when the account has no
// picture default, the model the PyTorch engine serves. It answers "" when
// neither is routed.
func (p *servicePanel) stepInstalledPicture(ctx context.Context, journal setup.Journal) (string, error) {
	var defaults []string
	if _, read, err := stepAccountDefault(ctx, imagePolicy); err == nil && read.Policy != nil {
		for _, c := range read.Policy.Candidates {
			defaults = append(defaults, c.Model)
		}
	}
	served, _ := setup.PyTorchServedModel(ctx, journal)
	return installedPictureChoice(defaults, served, func(model string) error { return stepPictureRouted(ctx, model) }), nil
}

// installedPictureChoice picks the first routed model of the account's
// picture defaults. The served model is a choice only on an account with no
// picture default, so an app's request never replaces the person's default.
func installedPictureChoice(defaults []string, served string, routed func(string) error) string {
	candidates := slices.DeleteFunc(slices.Clone(defaults), func(model string) bool { return model == "" })
	if len(candidates) == 0 && served != "" {
		candidates = []string{served}
	}
	for _, model := range candidates {
		if routed(model) == nil {
			return model
		}
	}
	return ""
}

// stepPictureDefault reads and writes the account's picture default for
// the reviewed model.
func (p *servicePanel) stepPictureDefault(model setup.StepModel) *setup.StepPictures {
	return &setup.StepPictures{
		Model: model,
		Selected: func(ctx context.Context, model string) (bool, error) {
			_, read, err := stepAccountDefault(ctx, imagePolicy)
			return stepSelects(read, model), err
		},
		Select: func(ctx context.Context, model string) error {
			if err := stepPictureRouted(ctx, model); err != nil {
				return err
			}
			return setupImageDefault(ctx, model)
		},
	}
}

// stepPictures uses a reviewed engine the person already installed. It
// advances no package plan.
func (p *servicePanel) stepPictures(ctx context.Context) (*setup.StepPictures, error) {
	var failures []error
	for _, engine := range setup.NewCatalog().PictureEngines {
		feature, err := p.engineFeatureState(engine)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !feature.Installed {
			continue
		}
		if engine == setup.PyTorch {
			journal, err := p.setupJournalForPanel()
			if err != nil {
				return nil, err
			}
			if !setup.PyTorchEngineInstalled(ctx, journal) {
				continue
			}
		}
		model, err := p.stepPictureModelInTime(ctx, engine)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		o := stepPictureOwners{model: model, live: p.stepPictureLive, check: p.stepPictureCheck, routeWait: stepRouteWait}
		pictures := p.stepPictureDefault(model)
		pictures.Offer = func(ctx context.Context) (setup.StepPictureOffer, error) {
			feature, err := p.engineFeatureState(engine)
			if err != nil || !feature.Installed {
				return setup.StepPictureOffer{Reason: "the reviewed picture engine is no longer installed"}, err
			}
			return o.offerModelInTime(ctx, setup.StepPictureOffer{Engine: engine, EngineReady: true})
		}
		pictures.Configure = o.prepare
		return pictures, nil
	}
	return nil, errors.Join(failures...)
}

// engineFeatureState is the core MSI's feature for engine; the Setup page's
// check stands in for it in tests.
func (p *servicePanel) engineFeatureState(engine setup.AppID) (setup.FeatureStatus, error) {
	if p.setupFeatureCheck != nil {
		return p.setupFeatureCheck()
	}
	return setup.EngineFeatureStatus(engine)
}

// The setup step's reads of the picture provider: its folders while the
// step opens the model controller, its setup-info while the step reads the
// offer. The installer's Finish and the sign-in give the step no end, so
// each read takes these limits from the step's context, a fresh one per
// call.
var (
	stepProviderFoldersWait = 5 * time.Second
	stepProviderInfoWait    = 10 * time.Second
)

// errProviderLate is a provider read that ran out of its limit. It says
// nothing about whether the engine is installed.
var errProviderLate = errors.New(setup.PictureProviderLate)

// stepOpenPictureModel opens the step's picture-model controller.
var stepOpenPictureModel = (*servicePanel).stepPictureModel

// stepPictureModelInTime opens the controller within the folders limit. A
// read that runs out leaves pictures unoffered for this step; the Panel
// offers them later.
func (p *servicePanel) stepPictureModelInTime(ctx context.Context, engine setup.AppID) (setup.ModelController, error) {
	limited, cancel := context.WithTimeout(ctx, stepProviderFoldersWait)
	defer cancel()
	model, err := stepOpenPictureModel(p, limited, engine)
	if err != nil && ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
		return setup.ModelController{}, fmt.Errorf("%w: %w", errProviderLate, err)
	}
	return model, err
}

// stepOfferModel reads the offer; tests replace it.
var stepOfferModel = stepPictureOwners.offerModel

// offerModelInTime reads the offer within the setup-info limit. A read that
// runs out offers no pictures in this step, with a log line.
func (o stepPictureOwners) offerModelInTime(ctx context.Context, offer setup.StepPictureOffer) (setup.StepPictureOffer, error) {
	limited, cancel := context.WithTimeout(ctx, stepProviderInfoWait)
	defer cancel()
	read, err := stepOfferModel(o, limited, offer)
	if err != nil && ctx.Err() == nil && errors.Is(limited.Err(), context.DeadlineExceeded) {
		log.Printf("setup step: pictures are not offered: %v: %v", errProviderLate, err)
		return setup.StepPictureOffer{Reason: errProviderLate.Error()}, nil
	}
	return read, err
}

func (o stepPictureOwners) offerModel(ctx context.Context, offer setup.StepPictureOffer) (setup.StepPictureOffer, error) {
	status, err := o.model.Status(ctx)
	if err != nil {
		return setup.StepPictureOffer{}, err
	}
	// Prepared means the runtime serves it now; the journal's record of an
	// earlier preparation decides nothing.
	offer.Configured = status.Approved && status.ProviderConfigured && status.Ready && o.served(ctx) == nil
	offer.Title = stepPictureTitle
	return offer, nil
}

func (o stepPictureOwners) prepare(ctx context.Context) error {
	status, err := o.model.Status(ctx)
	if err != nil {
		return err
	}
	// Configure resolves a preparing marker under the provider operation
	// lock: a finished preparation is recorded, an ended one runs again.
	// A prepared PyTorch model whose registration serves fewer prepared
	// models than it should is registered again (ModelController.Refresh).
	if !status.ProviderConfigured || !status.Ready && o.model.ReviewedPlan().PictureEngine() == setup.PyTorch {
		status, err = o.model.Configure(ctx, false, nil)
	}
	if err != nil {
		return err
	}
	if !status.ProviderConfigured {
		return errors.New("the picture engine has not prepared the model yet")
	}
	if !status.Ready {
		return errors.New("the picture engine does not serve " + stepPictureTitle + "; its own check did not pass")
	}
	if o.check != nil {
		if err := o.check(ctx, o.model.ReviewedPlan().PictureEngine()); err != nil {
			return err
		}
	}
	return o.routed(ctx)
}

// served is the runtime's live reading of the prepared model (live).
func (o stepPictureOwners) served(ctx context.Context) error {
	if o.live == nil {
		return nil
	}
	plan := o.model.ReviewedPlan()
	return o.live(ctx, plan.PictureEngine(), plan.Model)
}

// routed polls served until the router routes the prepared model or the
// wait's deadline passes; the last answer is the failure.
func (o stepPictureOwners) routed(ctx context.Context) error {
	var wait func(context.Context) error
	if o.routeWait != nil {
		wait = o.routeWait(ctx)
	}
	for {
		err := o.served(ctx)
		if err == nil || wait == nil {
			return err
		}
		if wait(ctx) != nil {
			return err
		}
	}
}

// stepRouteWait waits the step's 5-second cadence until about 10 minutes
// after the first poll.
func stepRouteWait(context.Context) func(context.Context) error {
	deadline := time.Now().Add(10 * time.Minute)
	return func(ctx context.Context) error {
		if time.Now().After(deadline) {
			return errors.New("the route deadline passed")
		}
		t := time.NewTimer(5 * time.Second)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			return nil
		}
	}
}
