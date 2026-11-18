package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	inference "github.com/openabstractions/abstraction-inference/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// One Install (hostile critic A1): the Setup page shows the packages, the
// picture model and the disk need on one screen, and one Install click
// approves them together. The page then runs every mechanical step itself;
// this file holds the approval record. An app's permissions are its first
// use's question. Native application startup is requested from Apps.

// picturePermissionRulesFor is the same rule set on another picture engine's
// host (setup.PictureHost), for the setup step's engine on this PC.
func picturePermissionRulesFor(host string) ([]setup.ApprovedRule, error) {
	if !isPictureEngineHost(host) {
		return nil, fmt.Errorf("%q is not a picture engine host", host)
	}
	rules, err := grants.FeatureRules(grants.Picture, grants.For{Hosts: []string{host}})
	if err != nil {
		return nil, err
	}
	approved := make([]setup.ApprovedRule, 0, len(rules))
	for _, rule := range rules {
		approved = append(approved, setup.ApprovedRule{Action: rule.Action, Resource: rule.Resource})
	}
	return approved, nil
}

// isPictureEngineHost is whether host is a picture engine choice's provider
// (setup.PictureHosts).
func isPictureEngineHost(host string) bool {
	return host != "" && slices.Contains(setup.PictureHosts(), host)
}

// pictureEngineResource is whether resource names a picture engine's host.
func pictureEngineResource(resource string) bool {
	return slices.ContainsFunc(setup.PictureHosts(), func(host string) bool { return resource == inference.ResourceHost(host) })
}

// permissionUse is the feature a rule serves: it words the rules whose
// sentence depends on the app's use of them.
type permissionUse int

const (
	// usePictures is an app the setup step serves for pictures, making them
	// through the local engine (grants.Picture).
	usePictures permissionUse = iota
	// useChat is an app the setup step serves for code chatting with the
	// coding model Setup included (setup.ChatHost).
	useChat
)

// permissionSentence words one rule for an approval: the one place a rule
// becomes page text, so no page shows a rule ID. A rule with no sentence is
// an error: nothing is granted that the screen did not state.
func permissionSentence(rule setup.ApprovedRule, use permissionUse) (string, error) {
	switch {
	case use == usePictures && rule.Action == inference.ActionComplete && pictureEngineResource(rule.Resource):
		return asks.SetupPermissionWords("make_pictures"), nil
	case use == usePictures && rule.Action == grants.ContentWriteAction && rule.Resource == "output:image":
		return asks.SetupPermissionWords("write_pictures"), nil
	case use == usePictures && rule.Action == grants.ContentReadAction && rule.Resource == "output:image":
		return asks.SetupPermissionWords("read_pictures"), nil
	case use == useChat && rule.Action == inference.ActionComplete && rule.Resource == inference.ResourceHost(setup.ChatHost):
		return "Chat with the coding model Setup set up on this PC.", nil
	}
	return "", fmt.Errorf("no sentence states %s on %s", rule.Action, rule.Resource)
}

// setupPictureOffer is one picture model toggle of a plan review: the
// reviewed plan with its sizes and licences, whether it is the engine's
// recommended model, preparation state and whether this review selects it.
type setupPictureOffer struct {
	setup.ModelPlan
	Recommended     bool   `json:"recommended"`
	Prepared        bool   `json:"prepared"`
	Selected        bool   `json:"selected"`
	ReadinessState  string `json:"readiness_state,omitempty"`
	ReadinessReason string `json:"readiness_reason,omitempty"`
	// Caption is the toggle's one caption: what the model is for, or the
	// trade it makes against the recommended one.
	Caption string `json:"caption"`
	// Archived is whether the download archive holds every file, so
	// preparing the model copies from it.
	Archived bool `json:"archived,omitempty"`
}

// setupPictureSelection is the picture models a plan's Install prepares, as
// separate toggles (setup.PictureModelOffers of the engine the plan runs
// pictures on). requested is the review's picture_model_plan_ids; nil is
// the default: the recommended model while the engine has no prepared
// model, the owner's rule that an app with no model arrives with its
// recommended model ticked. A prepared model is never selected again. The
// starter is the selected recommended plan, which the Install record keeps
// as its model plan; others are the other selected plans. An ID no offer
// has is refused. A model journal Setup cannot read selects nothing; the
// engine's own model controller reports it.
func setupPictureSelection(ctx context.Context, journal setup.Journal, plan setup.Plan, requested []string) (starter *setup.ModelPlan, others []string, offers []setupPictureOffer, err error) {
	engine, _ := setup.PictureEngineOf(plan)
	return setupPictureOffers(ctx, journal, engine, requested)
}

// setupPictureOffers is setupPictureSelection for engine's offers.
func setupPictureOffers(ctx context.Context, journal setup.Journal, engine setup.AppID, requested []string) (starter *setup.ModelPlan, others []string, offers []setupPictureOffer, err error) {
	all := setup.PictureModelOffers(journal, engine)
	for _, id := range requested {
		if id == "" || !slices.ContainsFunc(all, func(offer setup.PictureOffer) bool { return offer.Plan.ID == id }) {
			return nil, nil, nil, errors.New("the reviewed picture models changed; review them again")
		}
	}
	hasModel := false
	for _, offer := range all {
		prepared, err := setup.PictureModelConfigured(ctx, journal, offer.Plan)
		if err != nil {
			slog.Warn("{engine} picture model journal: {cause}", "component", "setup", "engine", engine, "cause", err)
			return nil, nil, nil, nil
		}
		hasModel = hasModel || prepared
		offers = append(offers, setupPictureOffer{
			ModelPlan: offer.Plan, Recommended: offer.Recommended,
			Prepared: prepared, Caption: offer.ReviewCaption(),
		})
	}
	_, free, diskErr := setupInstallDisk()
	for i := range offers {
		row := &offers[i]
		if requested == nil {
			// A model that does not fit the install drive is never ticked
			// by default (agent-ux 2026-11-22); its row says why.
			fits := diskErr != nil || row.PeakBytes <= 0 || uint64(row.PeakBytes) <= free
			row.Selected = row.Recommended && !hasModel && fits
		} else {
			row.Selected = slices.Contains(requested, row.ID) && !row.Prepared
		}
		if row.Selected && row.Recommended {
			model := row.ModelPlan
			starter = &model
		} else if row.Selected {
			others = append(others, row.ID)
		}
	}
	return starter, others, offers, nil
}

type setupInstallReply struct {
	setupPanelStatus
	Install setup.InstallRecord `json:"install"`
	// ModelEngine is the engine the approved picture model is prepared in,
	// so the page drives that engine's model steps.
	ModelEngine setup.AppID `json:"model_engine,omitempty"`
}

func newSetupInstallReply(journal setup.Journal, state setupPanelStatus, record setup.InstallRecord) setupInstallReply {
	engine := setup.StarterPictureEngine(journal, record.ModelPlanID)
	if engine == "" && (record.ModelPlanID != "" || len(record.PictureModelPlanIDs) > 0) {
		engine, _ = setup.PictureEngineOf(state.Plan)
		if record.ModelPlanID != "" {
			slog.Info("the Install record's picture plan {model_plan_i_d} matches no offered plan; Setup drives {engine}'s page", "component", "setup", "model_plan_i_d", record.ModelPlanID, "engine", engine)
		}
	}
	return setupInstallReply{setupPanelStatus: state, Install: record, ModelEngine: engine}
}

// setupInstall approves the reviewed plan and its picture model with one
// click, then records the approval for the steps.
func (p *servicePanel) setupInstall(w http.ResponseWriter, r *http.Request) {
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	request, ok := decodeSetupChoice(w, r)
	if !ok {
		return
	}
	if !request.Confirm {
		http.Error(w, "the Install click is the approval; it was not sent", http.StatusBadRequest)
		return
	}
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	if len(request.Selected) == 0 {
		review, reviewErr := codingOnlyReview(request.CodingModelPlanID)
		if reviewErr != nil || request.PlanID != review.ID || request.ModelPlanID != "" || len(request.PictureModelPlanIDs) != 0 {
			http.Error(w, "the reviewed model-only installation changed; review it again", http.StatusConflict)
			return
		}
		ctx, cancel := panelCall(r)
		defer cancel()
		record, saveErr := journal.ApproveInstall(ctx, review.ID, "", nil, time.Now(), request.CodingModelPlanID)
		if saveErr != nil {
			panelError(w, saveErr)
			return
		}
		if startErr := p.startInstallCoding(ctx, record); startErr != nil {
			http.Error(w, "Coding download acceptance is pending: "+startErr.Error()+". Reopen Setup to reconcile the saved approval.", http.StatusConflict)
			return
		}
		panelJSON(w, codingOnlyInstallReply(review, record))
		return
	}
	plan, err := journal.Catalog().Plan(request.Selected)
	if err != nil {
		panelFail(w, err, http.StatusBadRequest)
		return
	}
	if request.PlanID == "" || request.PlanID != plan.ID {
		http.Error(w, "reviewed setup plan changed; review it again", http.StatusConflict)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	wantModel := ""
	starter, pictures, _, err := setupPictureSelection(ctx, journal, plan, request.PictureModelPlanIDs)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	if starter != nil {
		wantModel = starter.ID
	}
	if request.ModelPlanID != wantModel {
		http.Error(w, "the reviewed picture model changed; review it again", http.StatusConflict)
		return
	}
	if request.CodingModelPlanID != "" && request.CodingModelPlanID != setup.CodingModelPlan().ID {
		http.Error(w, "the reviewed coding model changed; review it again", http.StatusConflict)
		return
	}
	status, err := runner.Start(ctx, request.Selected)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	if status.Plan.ID != plan.ID {
		http.Error(w, "setup catalog changed; review it again", http.StatusConflict)
		return
	}
	record, err := journal.ApproveInstallRecord(ctx, setup.InstallRecord{PlanID: plan.ID, ModelPlanID: wantModel, PictureModelPlanIDs: pictures,
		CodingModelPlanID: request.CodingModelPlanID}, time.Now())
	if err != nil {
		panelError(w, err)
		return
	}
	if record.CodingModelPlanID != "" {
		if err := p.startInstallCoding(ctx, record); err != nil {
			http.Error(w, "Coding download acceptance is pending: "+err.Error()+". Reopen Setup to reconcile the saved approval.", http.StatusConflict)
			return
		}
	}
	state, err := setupStatus(ctx, runner, journal)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, newSetupInstallReply(journal, state, record))
}

func codingOnlyInstallReply(review setupPlanReview, record setup.InstallRecord) setupInstallReply {
	return setupInstallReply{setupPanelStatus: setupPanelStatus{Status: setup.Status{Plan: review.Plan, CurrentCatalog: true}, Approved: true}, Install: record}
}

func currentCodingOnlyRecord(record setup.InstallRecord) (setupPlanReview, error) {
	review, err := codingOnlyReview(record.CodingModelPlanID)
	if err != nil || record.PlanID != review.ID || record.ModelPlanID != "" || len(record.Rules) != 0 || record.RulesDigest != "" {
		return setupPlanReview{}, errors.New("the approved coding model changed; review and install again")
	}
	return review, nil
}

// startInstallCoding reuses the coding controller's durable public work. The
// install record is written first, so a lost reply can reopen the same choice.
func (p *servicePanel) startInstallCoding(ctx context.Context, record setup.InstallRecord) error {
	plan := setup.CodingModelPlan()
	if record.CodingModelPlanID == "" || record.CodingModelPlanID != plan.ID {
		return errors.New("the installation has no current coding-model approval")
	}
	c, err := p.codingModelController()
	if err != nil {
		return err
	}
	_, err = c.StartAccepted(ctx, setup.ModelApproval{PlanID: plan.ID, DownloadBytes: plan.DownloadBytes, PeakBytes: plan.PeakBytes, Licenses: plan.Licenses})
	return err
}

// setupInstallState reports the approval record beside the plan state, so
// the page shows an unfinished install as stopped after a restart. A record
// another Panel build approved is marked interrupted by the update; nothing
// starts until the person presses Install (/setup/install/continue).
func (p *servicePanel) setupInstallState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	record, err := journal.NoteInstallUpdate(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	p.writeInstallState(w, ctx, runner, journal, record)
}

// setupInstallContinue is the person's Install on a stopped install: the
// same approval continues from each step's journal, with no new approval
// and no second download of a verified file.
func (p *servicePanel) setupInstallContinue(w http.ResponseWriter, r *http.Request) {
	if !p.setupTryStart(w) {
		return
	}
	defer p.setupActionMu.Unlock()
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	step, ok := decodeInstallStep(w, r)
	if !ok {
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	journal, _, err := p.approvedInstall(ctx, step.SetupPlanID)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	record, err := journal.ContinueInstall(ctx, step.SetupPlanID)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	p.writeInstallState(w, ctx, runner, journal, record)
}

// setupInstallFailed keeps a refused step's component and reason on the
// install record, so the page names them again after a reload.
func (p *servicePanel) setupInstallFailed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var request struct {
		SetupPlanID string `json:"setup_plan_id"`
		setup.InstallFailure
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil || request.SetupPlanID == "" {
		http.Error(w, "the approved setup plan is required", http.StatusBadRequest)
		return
	}
	_, journal, err := p.setupRunnerForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	record, err := journal.RecordInstallFailure(ctx, request.SetupPlanID, request.InstallFailure)
	if err != nil {
		panelFail(w, err, http.StatusConflict)
		return
	}
	panelJSON(w, record)
}

// writeInstallState answers record beside the plan state.
func (p *servicePanel) writeInstallState(w http.ResponseWriter, ctx context.Context, runner setup.Runner, journal setup.Journal, record setup.InstallRecord) {
	if strings.HasPrefix(record.PlanID, "coding-model-") {
		review, recordErr := currentCodingOnlyRecord(record)
		if recordErr != nil {
			http.Error(w, recordErr.Error(), http.StatusConflict)
			return
		}
		panelJSON(w, codingOnlyInstallReply(review, record))
		return
	}
	state, err := setupStatus(ctx, runner, journal)
	if err != nil {
		panelError(w, err)
		return
	}
	if record.PlanID == "" || record.PlanID != state.Plan.ID {
		record = setup.InstallRecord{}
	} else if !state.Approved {
		// An approval of an earlier release's plan (almost every update
		// changes the catalogue) stays readable: the page shows it stopped,
		// and Install plans the same choices against this release.
		prior, err := journal.Load(ctx)
		if err != nil {
			panelError(w, err)
			return
		}
		if state.CurrentCatalog || prior.ApprovedPlanID != record.PlanID {
			record = setup.InstallRecord{}
		}
	}
	state.Actions, state.Outcomes = p.setupActionsNow(), p.setupOutcomesNow()
	panelJSON(w, newSetupInstallReply(journal, state, record))
}

type setupInstallStep struct {
	SetupPlanID string `json:"setup_plan_id"`
}

func decodeInstallStep(w http.ResponseWriter, r *http.Request) (setupInstallStep, bool) {
	var step setupInstallStep
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&step); err != nil || step.SetupPlanID == "" {
		http.Error(w, "the approved setup plan is required", http.StatusBadRequest)
		return step, false
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "one install step request required", http.StatusBadRequest)
		return step, false
	}
	return step, true
}

// approvedInstall loads the record of the approved plan the step names.
func (p *servicePanel) approvedInstall(ctx context.Context, planID string) (setup.Journal, setup.InstallRecord, error) {
	runner, journal, err := p.setupRunnerForPanel()
	if err != nil {
		return journal, setup.InstallRecord{}, err
	}
	record, err := journal.LoadInstall(ctx)
	if err != nil {
		return journal, record, err
	}
	if strings.HasPrefix(record.PlanID, "coding-model-") {
		_, err = currentCodingOnlyRecord(record)
		if err == nil && record.PlanID != planID {
			err = errors.New("the approved installation changed; review and install again")
		}
		return journal, record, err
	}
	state, err := setupStatus(ctx, runner, journal)
	if err != nil {
		return journal, setup.InstallRecord{}, err
	}
	if !state.Approved || state.Plan.ID != planID || record.PlanID != planID {
		return journal, setup.InstallRecord{}, errors.New("the approved installation changed; review and install again")
	}
	return journal, record, nil
}

// grantWriter writes the approved rules for one program. Tests replace it.
var grantWriter = func(ctx context.Context, program string, approved []setup.ApprovedRule) error {
	caller, err := panelMachine().ObserveCaller(ctx)
	if err != nil || caller.Outcome.String() != "observed" || caller.Account == "" {
		return errors.New("the Panel's own account could not be verified")
	}
	operator, err := panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	_, err = writeApprovedPermissions(ctx, operator, rightsclient.Subject{Account: caller.Account, Program: program}, approved)
	return err
}

// approvedInSetup is the reason the permissions the setup step writes
// record.
const approvedInSetup = "approved in Catalog"

// writeApprovedPermissions writes the permissions the person approved in
// Setup as product grants (grants.WriteProduct): a rule the person already
// holds for the same program, action and resource stays as they set it.
func writeApprovedPermissions(ctx context.Context, operator grants.ProductOperator, subject rightsclient.Subject, approved []setup.ApprovedRule) (grants.ProductResult, error) {
	rules := make([]grants.Rule, 0, len(approved))
	for _, rule := range approved {
		rules = append(rules, grants.Rule{Action: rule.Action, Resource: rule.Resource})
	}
	return grants.WriteProduct(ctx, operator, subject, rules, 0, approvedInSetup)
}

// setupInstallOpen retains a finite refusal for the retired recipe URL action.
func (p *servicePanel) setupInstallOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	http.Error(w, "Use the registered application on Apps to request startup", http.StatusGone)
}
