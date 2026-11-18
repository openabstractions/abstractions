package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The setup step (research/first-run/DECISION.md §4): one native question,
// then work that reports through notifications and resumes from journals.
// The step sets up the account's models and names no app of its own choice
// (ruling 2026-11-28 adopters-declared-only 1.7). An app asks for a use
// through applications@3 RequestSetup, which the runtime admits from the
// app's kept ModelNeed declaration; the question and notices name that app
// by its registered title (StepRequester). Step owns the order and the
// per-account step journal; every effect goes through an existing owner
// bound in StepOwners.

// The uses the step sets up: a coding model as the chat default, or
// pictures through a local picture engine. They are the use words of
// applications@3 RequestSetup.
const (
	UseCode  = "code"
	UseImage = "image"
)

// ChatHost is the inference host the coding model Setup includes runs on:
// llama.cpp's model host, the declaration and router host product.ModelHost.
// The chat permission an answer grants names it.
const ChatHost = product.ModelHost

// stepPhase is where the step stands for this account.
type stepPhase = string

const (
	// stepNew: no question was answered yet.
	stepNew stepPhase = ""
	// stepDeclined: the person chose Not now. Nothing else was written.
	stepDeclined stepPhase = "declined"
	// stepApproved: the person chose Set up; the work resumes from here.
	stepApproved stepPhase = "approved"
	// stepReady: the model is in place and the chat default selects it.
	stepReady stepPhase = "ready"
)

// StepState is the per-account step journal, beside Setup's other journals.
// Progress is "", "declined", "approved" or "ready".
type StepState struct {
	Progress stepPhase `json:"phase"`
	Use      string    `json:"use,omitempty"`
	// ApprovalOccurrence is a locator for the runtime's answer. The local
	// journal cannot prove the answer or its scope.
	ApprovalOccurrence string `json:"approval_occurrence,omitempty"`
	// The approved pick, as the question showed it.
	Title          string `json:"title,omitempty"`
	Family         string `json:"family,omitempty"`
	Served         bool   `json:"served,omitempty"`
	CatalogVersion string `json:"catalog_version,omitempty"`
	// ModelPlanID is the reviewed download plan the answer approved; empty
	// when the pick was already served.
	ModelPlanID string `json:"model_plan_id,omitempty"`
	// DeclinedPlanID is the plan a Not now answered; that offer stays hidden.
	DeclinedPlanID string `json:"declined_plan_id,omitempty"`
	Hosted         bool   `json:"hosted,omitempty"`
	// Adopted is the copy already on this PC the answer adopted, in
	// place of the download; nil when the model was downloaded or served.
	Adopted  *StepLocal `json:"adopted,omitempty"`
	Selected bool       `json:"selected,omitempty"`
	// RemovedFromOA records the person's Remove from OA of this model (the
	// Models page writes it, RecordRemoval). Setup's Finish then leaves the
	// model removed; hosting it again clears the record.
	RemovedFromOA bool `json:"removed_from_oa,omitempty"`
	// Announced is the job operation the download's start notice named, so
	// a resumed job posts nothing new and a new download posts its own; a
	// notice posted before the job had an operation records "plan:" and the
	// plan. Its key is new: slice 1 journals hold "announced": true, a
	// boolean, which a reader of this field ignores.
	Announced string `json:"announced_operation,omitempty"`
	// Pictures records that the answer included the picture part, and for
	// exactly which offer: the picture-model plan and Setup's engine
	// package plan.
	Pictures        bool   `json:"pictures,omitempty"`
	PicturePlanID   string `json:"picture_plan_id,omitempty"`
	PicturePackages string `json:"picture_packages,omitempty"`
	// PicturesStopped records a picture part that stopped while the chat
	// part was set up: the step reads Ready for chat, and Settings offers to
	// try pictures again.
	PicturesStopped bool   `json:"pictures_stopped,omitempty"`
	At              string `json:"at,omitempty"`
	// RequestDeclinedAt retains an earlier Panel journal member for decoding.
	// The runtime owns the current request cooldown; this field decides nothing.
	RequestDeclinedAt string `json:"request_declined_at,omitempty"`
	// Stopped is why the last run stopped, kept until a later run asks or
	// finishes. It leaves the phase as it was.
	Stopped *StepStopped `json:"stopped,omitempty"`
	// Build is the Panel build (PanelBuild) whose run last worked on the
	// approved work. Sign-in resumes approved work only for that build: an
	// update stops it until the person's Set up.
	Build string `json:"build,omitempty"`
	// Kept is why the model an earlier release's plan set up stays the
	// chat default: the current plan's model does not fit this PC or
	// its disk. Settings shows it; empty otherwise.
	Kept string `json:"kept,omitempty"`
}

// StepStopped is one stopped run: the stage it stopped at, the sentence its
// notice gave and the error behind it. Detail is for diagnosis; no
// question, notice or page shows it.
type StepStopped struct {
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
	At     string `json:"at"`
}

// The stages a run stops at. Each has its own sentence (stoppedReason).
const (
	stageJournal  = "journal"
	stageFit      = "fit"
	stagePlan     = "plan"
	stageQuestion = "question"
	stageAnswer   = "answer"
	stageDownload = "download"
	stageHost     = "host"
	stageAdopt    = "adopt"
	stageSelect   = "select"
	stagePictures = "pictures"
	stageUpdate   = "update"
)

// stepStageError is an owner's error with the stage it stopped the run at.
type stepStageError struct {
	stage string
	err   error
}

func (e stepStageError) Error() string { return e.stage + ": " + e.err.Error() }
func (e stepStageError) Unwrap() error { return e.err }

// atStage marks err with stage, keeping a stage an inner call already set.
func atStage(stage string, err error) error {
	if err == nil {
		return nil
	}
	var marked stepStageError
	if errors.As(err, &marked) {
		return err
	}
	return stepStageError{stage: stage, err: err}
}

// stageOf is the stage err stopped the run at; "" when no owner marked it.
func stageOf(err error) string {
	var marked stepStageError
	switch {
	case errors.As(err, &marked):
		return marked.stage
	case errors.Is(err, errStepPictures):
		return stagePictures
	case errors.Is(err, errStepDownload):
		return stageDownload
	}
	return ""
}

// stoppedReason is the sentence a stopped stage gives the person.
func stoppedReason(stage string) string {
	switch stage {
	case stageJournal:
		return "Setup progress couldn't be read. Try again."
	case stageFit:
		return "OpenAbstractions cannot tell now which model fits this PC."
	case stagePlan:
		return "No download is available for the model that fits this PC."
	case stageQuestion:
		return "The setup question could not be shown."
	case stageAnswer:
		return "Your answer couldn't be saved. Try again."
	case stageDownload:
		return "The model download stopped before it finished."
	case stageHost:
		return "The downloaded model could not be prepared to run."
	case stageAdopt:
		return "The model already on this PC could not be used."
	case stageSelect:
		return "The model could not be made the default chat model."
	case stagePictures:
		return "Pictures could not be set up."
	case stageUpdate:
		return "Setup paused while OpenAbstractions updated. Choose Set up to continue."
	case stageVideo:
		return "Video with sound could not be set up."
	}
	return "Setup couldn't finish. Try again."
}

// openModels is the sentence a stopped-step notice ends with: the Models
// page holds Set up.
const openModels = "Open Models and choose Set up."

// noticeReason is a stopped reason in a notice, which says where to try
// again instead of "Try again." or "Choose Set up to continue."
func noticeReason(reason string) string {
	for _, tail := range []string{" Try again.", " Choose Set up to continue."} {
		reason = strings.TrimSuffix(reason, tail)
	}
	return reason + " " + openModels
}

// Ready reports a finished step; Approved approved work still running;
// Declined the person's Not now.
func (s StepState) Ready() bool    { return s.Progress == stepReady }
func (s StepState) Approved() bool { return s.Progress == stepApproved }
func (s StepState) Declined() bool { return s.Progress == stepDeclined }

// StepPick is the catalogue's first entry that fits this PC or is
// already served, as catalog@1 Fit answered it.
type StepPick struct {
	Title          string
	Family         string
	Machine        string
	Served         bool
	DownloadBytes  int64
	NeedBytes      int64
	License        string
	Digest         string
	CatalogVersion string
	// Context is the catalogue's context for the use, in tokens: the
	// window Fit sized the pick's memory for (MODEL-K12).
	Context int64
	// Local is the pinned file already on this PC (Owners.Local);
	// Setup adopts it and downloads nothing.
	Local *StepLocal
	// Hosted: Fit read the pick as served because ModelHost hosts the model
	// the journal's answer set up. It stays Setup's own model; the question
	// says nothing needs downloading.
	Hosted bool
}

// StepHosting is what ModelHost's declaration records for the pick: Name is
// the name apps ask for, the catalogue's family, so the router lists the
// model under it and the chat default Setup writes selects it; Context is
// the window the engine is started with, the catalogue's context for the
// use. A file's own name never names the model: Setup stores its download
// under the file's SHA-256, which is no name for a person.
type StepHosting struct {
	Name    string
	Context int64
}

// Hosting is the pick's hosting record.
func (p StepPick) Hosting() StepHosting {
	return StepHosting{Name: p.Family, Context: p.Context}
}

// StepFit is Fit's answer reduced to what the step decides on. Pick is nil
// when no entry fits; Smallest then names the least the use needs.
type StepFit struct {
	Pick          *StepPick
	PoolBytes     int64
	SmallestNeed  int64
	SmallestTitle string
}

// StepQuestion is the one native question.
type StepQuestion struct {
	Title       string
	Instruction string
	Details     string
	Facts       map[string]string
	renderErr   error
}

// StepNotice is one notification the step posts through notification@1.
type StepNotice struct {
	Title string
	Body  string
	// Tag replaces an earlier notice with the same tag.
	Tag string
	// Operation binds the notice to the public job operation it announces.
	Operation string
}

// StepPictures binds the picture part: the reviewed picture model on the
// picture engine this PC fits (Runner.StepPictureEngine), made the
// account's default picture model. Each function is the existing owner One
// Install drives. Every function honours ctx and is idempotent; only Offer
// and Selected run before the person's answer.
type StepPictures struct {
	// Offer reads the picture part on this PC.
	Offer func(ctx context.Context) (StepPictureOffer, error)
	// Engine makes one transition of the engine package and its feature
	// through Setup's runner and answers true once both are installed. nil
	// installs nothing: the part is offered only on an installed engine.
	Engine func(ctx context.Context, offer StepPictureOffer) (bool, error)
	// Selected and Select read and write the account's picture chooser.
	Selected func(ctx context.Context, model string) (bool, error)
	Select   func(ctx context.Context, model string) error
	// Model is the picture-model controller: download journal and public
	// jobs for the reviewed picture plan.
	Model StepModel
	// Configure prepares the verified picture model in the engine.
	Configure func(ctx context.Context) error
	// Installed answers a picture model this PC serves now, or ""
	// when it serves none. nil reads none.
	Installed func(ctx context.Context) (string, error)
}

// StepPictureOffer is the picture part on this PC, as Offer read it.
type StepPictureOffer struct {
	// Reason says why the part is not offered here; empty when it is.
	Reason string
	// Title names the picture model in sentences.
	Title string
	// Engine is the picture engine that makes the pictures.
	Engine AppID
	// PlanID is Setup's package plan for the engine, Packages its choices.
	PlanID   string
	Packages []AppID
	// PackageBytes and PackagePeakBytes are what the engine packages still
	// download and need on disk; PackageLicenses are their licences.
	PackageBytes     int64
	PackagePeakBytes int64
	PackageLicenses  []string
	// EngineReady: the packages and the feature are installed. Configured:
	// the engine holds the reviewed picture model.
	EngineReady bool
	Configured  bool
	// Fallback is the one sentence Show details gives when this PC's
	// card fits a faster engine the step cannot use yet
	// (Runner.StepPictureEngine).
	Fallback string
}

// stepPictureWork is the offered picture part with its reviewed plan.
type stepPictureWork struct {
	offer StepPictureOffer
	plan  ModelPlan
}

// StepOwners binds the step to the owners it reuses. Every function honours
// ctx. None is called before the person's answer except Fit, the picture
// offer and the already-set-up check.
type StepOwners struct {
	// Fit reads abstraction.model/catalog@1 Fit for the use.
	Fit func(ctx context.Context, use string) (StepFit, error)
	// Ask shows the one native question and answers true for Set up.
	Ask func(ctx context.Context, q StepQuestion) (bool, error)
	// ApprovalOccurrence is the runtime occurrence of the answer Ask read.
	// It is a continuation display and scheduling hint.
	ApprovalOccurrence func() string
	// Notify posts or replaces one notification.
	Notify func(ctx context.Context, n StepNotice) error
	// Model is the existing coding-model controller (download journal and
	// public jobs).
	Model StepModel
	// Local asks the model inventory for the reviewed plan's pinned file
	// already on this PC (storage inventory Find by its SHA-256, size
	// checked), and whether a file of the pinned size is still being hashed;
	// nil, or an answer with neither, plans the download.
	Local func(ctx context.Context, plan ModelPlan, prior *StepLocal) (StepLookup, error)
	// Adopt hosts that inventory object where it lies (ModelHost), in place
	// of the download and of Host, under hosting's name and context. It is
	// idempotent.
	Adopt func(ctx context.Context, local StepLocal, hosting StepHosting) error
	// Host stages the engine, registers the model folder and hosts the
	// downloaded model through the existing ModelHost operations, under
	// hosting's name and context. It is idempotent.
	Host func(ctx context.Context, hosting StepHosting) error
	// Hosting reports whether ModelHost hosts the step's model now: the
	// adopted copy, or the downloaded one. The person may have removed it
	// from OA since (the Models page's Remove from OA), so the journal's
	// own record of hosting proves nothing. Nil trusts the journal.
	Hosting func(ctx context.Context, state StepState) (bool, error)
	// Named reports whether ModelHost hosts the step's model under the
	// catalogue's family (state.Family), the name apps and the chat default
	// ask for. A model hosted under another name, such as the digest an
	// earlier Setup's file name gave it, is hosted again under the family.
	// A model ModelHost does not host reads as named: Hosting decides that.
	// Nil trusts the journal.
	Named func(ctx context.Context, state StepState) (bool, error)
	// Selected reports whether the chat account default already selects
	// family first; Select writes it through selection-operator@2.
	Selected func(ctx context.Context, family string) (bool, error)
	Select   func(ctx context.Context, family string) error
	// Pictures is the picture part; nil leaves the step to chat alone.
	Pictures *StepPictures
	// Video is the video part an app's request for use video sets up; nil
	// answers such a request with one sentence and no question.
	Video *StepVideo
	// Failure words an outcome the owners know (Fit unavailable or refused,
	// the Keep question unavailable, the question closed by a lock) as one
	// notice for the person about the apps titled who (empty when no app was
	// read); false leaves Setup's own wording.
	Failure func(err error, who string) (StepNotice, bool)
	// Record writes a stopped run to OA logging under the apps titled who;
	// nil records it in the journal alone.
	Record func(ctx context.Context, stopped StepStopped, who string) error
	// Wait sleeps between download observations; nil uses five seconds.
	Wait func(ctx context.Context) error
	Now  func() time.Time
}

// StepModel is the part of ModelController the step drives.
type StepModel interface {
	ReviewedPlan() ModelPlan
	DiskPreflight() (ModelDiskStatus, error)
	StartAccepted(ctx context.Context, approval ModelApproval) (ModelStatus, error)
	Status(ctx context.Context) (ModelStatus, error)
	Advance(ctx context.Context, assetID string) (ModelStatus, error)
}

// ReviewedPlan is the controller's reviewed plan, for the step.
func (c ModelController) ReviewedPlan() ModelPlan { return c.plan() }

// stepOutcome is how one run of the step ended.
type stepOutcome string

const (
	stepSetUp          stepOutcome = "ready"
	stepAlreadySetUp   stepOutcome = "already_set_up"
	stepAnsweredNotNow stepOutcome = "declined"
	stepCannotRun      stepOutcome = "cannot_run"
	stepNoApp          stepOutcome = "no_app"
	// stepDeferredByFinish leaves the next setup choice to Models or an app request.
	stepDeferredByFinish stepOutcome = "deferred_by_finish"
	// stepStoppedByUpdate: the installer's Finish found approved work and
	// left it stopped for the person's Set up.
	stepStoppedByUpdate stepOutcome = "stopped_by_update"
)

// SetupStep is one account's setup step.
type SetupStep struct {
	JournalPath string
	Owners      StepOwners
	// Requester is the app whose applications@3 RequestSetup started this
	// run, as the runtime handed it to the presenter.
	Requester *StepRequester
	// AccountDefaults runs the title-only RequestSetup relay. Its requester
	// gives the question context; it confers no target authority.
	AccountDefaults bool
	// Finish opens the Panel from the core installer. It leaves new setup
	// choices to an explicit action and pauses unfinished approved work.
	Finish bool
	// Update is the installer's explicit upgrade fact. Older bundles omit it;
	// their recorded removal remains the fallback for an update's Finish.
	Update bool
}

// NothingToSetUp reports a run that found nothing to ask or resume.
func (o stepOutcome) NothingToSetUp() bool { return o == stepAlreadySetUp || o == stepNoApp }

// FinishOpensPanel reports whether Setup's Finish opens the Panel after this
// run: always, unless the person answered the question or approved work ran.
// A run that stopped has posted its notice, and the person who pressed
// Finish still gets OpenAbstractions on screen.
func (o stepOutcome) FinishOpensPanel(err error) bool {
	return err != nil || (o != stepSetUp && o != stepAnsweredNotNow)
}

// StepRequester is an app that asked for the step: its display name and the
// use it asked for. It changes no work; the question names it.
type StepRequester struct {
	App     string
	Use     string
	Request string
}

// sentence gives the Setup question's heading for the requesting app and use.
func (r StepRequester) sentence() string {
	return asks.SetupRequestSentence(r.App, r.Use)
}

// DefaultStepJournal is the step journal beside Setup's other journals.
func DefaultStepJournal() (string, error) {
	home, err := CurrentHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home.Config, "step.json"), nil
}

// AccountStepJournal keeps request continuation apart from Settings' app
// setup approvals. Each use has its own reviewed offer and work.
func AccountStepJournal(use string) (string, error) {
	switch use {
	case UseCode, UseImage, UseVideo:
	default:
		return "", errors.New("unknown account setup use")
	}
	home, err := CurrentHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(home.Config, "step-account-"+use+".json"), nil
}

const maxStepBytes = 8192

// Load reads the step journal; a missing journal is stepNew.
func (s SetupStep) Load(ctx context.Context) (StepState, error) {
	raw, err := cas.ReadLimitContext(ctx, s.JournalPath, maxStepBytes)
	if err != nil || raw == nil {
		return StepState{}, err
	}
	var state StepState
	if err := json.Unmarshal(raw, &state); err != nil {
		return StepState{}, err
	}
	return state, nil
}

func (s SetupStep) save(ctx context.Context, change func(*StepState) error) (StepState, error) {
	if s.JournalPath == "" {
		return StepState{}, errors.New("setup step journal path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(s.JournalPath), 0o700); err != nil {
		return StepState{}, err
	}
	var out StepState
	err := cas.ChangeLimitContext(ctx, s.JournalPath, maxStepBytes, func(raw []byte) ([]byte, error) {
		var state StepState
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &state); err != nil {
				return nil, err
			}
		}
		if err := change(&state); err != nil {
			return nil, err
		}
		out = state
		return json.Marshal(state)
	})
	return out, err
}

func (s SetupStep) now() string {
	if s.Owners.Now != nil {
		return s.Owners.Now().UTC().Format(time.RFC3339)
	}
	return time.Now().UTC().Format(time.RFC3339)
}

// HostedModel reports whether the step hosted its coding model: the step
// finished, or approved work hosted the model and still prepares pictures.
func (s StepState) HostedModel() bool {
	return s.Family != "" && !s.Served && (s.Ready() || s.Approved() && s.Hosted)
}

// RecordRemoval records the person's Remove from OA of the step's hosted
// model. The caller checked that the object holds that model; a journal
// whose step hosted no model is left as it is.
func (s SetupStep) RecordRemoval(ctx context.Context) error {
	state, err := s.Load(ctx)
	if err != nil || !state.HostedModel() || state.RemovedFromOA {
		return err
	}
	_, err = s.save(ctx, func(st *StepState) error {
		if st.HostedModel() {
			st.RemovedFromOA = true
		}
		return nil
	})
	return err
}

// Pending reports whether approved work this Panel build was running is
// unfinished: the presenter resumes the step at sign-in when it is. Work an
// earlier build ran stopped with the update and waits for the person's Set
// up (owner, 2026-11-09).
func (s SetupStep) Pending(ctx context.Context) (bool, error) {
	state, err := s.Load(ctx)
	return state.Approved() && state.Build == PanelBuild() && state.ApprovalOccurrence != "", err
}

// SetupAddOccurrence is the approval occurrence the page after the
// installation records for its Finish under the nonce chain.
func SetupAddOccurrence(chain string) string { return setupAddPrefix + chain }

const setupAddPrefix = "setup-add:"

// AddedFromSetup reports approved work the page after the installation of
// this Panel build started.
func AddedFromSetup(state StepState) bool {
	return strings.HasPrefix(state.ApprovalOccurrence, setupAddPrefix) && state.Build == PanelBuild()
}

// stopForUpdate is the installer's Finish finding earlier answered work
// left to do: the installer's update or repair ended the run that drove it.
// The work stays as it is, stopped, with one notice, until the person's Set
// up.
func (s SetupStep) stopForUpdate(ctx context.Context) (stepOutcome, error) {
	stopped := StepStopped{Stage: stageUpdate, Reason: stoppedReason(stageUpdate), At: s.now()}
	// No build drives it now: sign-in leaves it, even after a reinstall of
	// the same build, until the person's Set up.
	if _, err := s.save(ctx, func(st *StepState) error {
		st.Stopped, st.Build = &stopped, ""
		return nil
	}); err != nil {
		return "", atStage(stageJournal, err)
	}
	return stepStoppedByUpdate, s.notify(ctx, StepNotice{Title: stoppedTitle(""), Body: noticeReason(stopped.Reason), Tag: "setup"})
}

// RunAndReport is one run of the step that reports its own failure through
// one notice. A run ended by its context (sign-out) reports nothing: the
// presenter resumes it at the next sign-in.
func (s SetupStep) RunAndReport(ctx context.Context) (stepOutcome, error) {
	outcome, subject, err := s.run(ctx)
	if err != nil && ctx.Err() == nil {
		notice := s.failureNotice(err, subject)
		recordErr := s.recordStopped(ctx, err, notice, subject)
		if notifyErr := s.notify(ctx, notice); notifyErr != nil || recordErr != nil {
			return outcome, errors.Join(err, recordErr, notifyErr)
		}
	}
	return outcome, err
}

// recordStopped keeps why the run stopped: in the step journal, which
// leaves the phase as it was, and through Owners.Record in OA logging. A
// logging service that is not ready loses nothing the journal keeps.
func (s SetupStep) recordStopped(ctx context.Context, err error, notice StepNotice, subject StepTitles) error {
	stopped := StepStopped{Stage: stageOf(err), Reason: strings.TrimSuffix(notice.Body, " "+openModels), Detail: err.Error(), At: s.now()}
	if stopped.Stage == "" {
		stopped.Stage = "unknown"
	}
	var saveErr error
	// The journal records the chat and picture parts; a video request's
	// stop goes to OA logging alone.
	if r := s.Requester; r == nil || r.Use != UseVideo {
		_, saveErr = s.save(ctx, func(st *StepState) error {
			st.Stopped = &stopped
			return nil
		})
	}
	if s.Owners.Record != nil {
		//unchecked: OA logging may not be ready; the journal holds the same record
		_ = s.Owners.Record(ctx, stopped, subject.All())
	}
	return saveErr
}

// errStepDownload is a download job that ended without the reviewed bytes.
var errStepDownload = errors.New("the download did not finish")

// errStepPictures marks a failure of the picture part, so its notice names
// the picture app and pictures.
var errStepPictures = errors.New("the picture part did not finish")

// StepTitles names the app whose request the step serves, by its
// registered title: Chat for a request for code, Pictures for one for
// pictures. Both are empty for a run the person started.
type StepTitles struct {
	Chat     string
	Pictures string
}

// All joins every app the subject names.
func (s StepTitles) All() string {
	var words []string
	for _, w := range []string{s.Chat, s.Pictures} {
		if w != "" {
			words = append(words, w)
		}
	}
	return joinWords(words, "and")
}

// stoppedTitle heads a failure notice about who.
func stoppedTitle(who string) string {
	if who == "" {
		return "Couldn't finish setup"
	}
	return "Couldn't finish setting up " + who
}

// lowerFirst lowercases a clause that follows a semicolon.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// orApps is who, or "apps" when no title was read.
func orApps(who string) string {
	if who == "" {
		return "apps"
	}
	return who
}

// failureNotice words a failure for the person: the owners' mapping for
// the outcomes they know, Setup's own for a stopped download, and one
// general sentence otherwise. No raw error text, hash or path reaches it.
func (s SetupStep) failureNotice(err error, subject StepTitles) StepNotice {
	var missing *EngineMissing
	if errors.As(err, &missing) {
		who := subject.Chat
		if missing.Pictures {
			who = subject.Pictures
		}
		if who == "" {
			who = subject.All()
		}
		return StepNotice{Title: stoppedTitle(who), Body: missing.Sentence + " " + openModels, Tag: "setup"}
	}
	if errors.Is(err, errStepVideo) && s.Requester != nil {
		return StepNotice{Title: stoppedTitle(s.Requester.App + " video"), Body: stoppedReason(stageVideo) + " " + s.Requester.App + " can ask again.", Tag: "setup"}
	}
	if s.Owners.Failure != nil {
		if n, ok := s.Owners.Failure(err, subject.All()); ok {
			n.Tag = "setup"
			return n
		}
	}
	if errors.Is(err, errStepPictures) {
		if errors.Is(err, errStepDownload) {
			return StepNotice{Title: stoppedTitle(subject.Pictures), Body: "The picture model download stopped before it finished. " + openModels, Tag: "setup"}
		}
		return StepNotice{Title: stoppedTitle(subject.Pictures), Body: "Pictures could not be set up. " + openModels, Tag: "setup"}
	}
	who := subject.Chat
	if who == "" {
		who = subject.All()
	}
	return StepNotice{Title: stoppedTitle(who), Body: noticeReason(stoppedReason(stageOf(err))), Tag: "setup"}
}

// Run is one run of the step. A set-up account hears "Already set up" and
// nothing is downloaded. Otherwise Fit, this Setup's reviewed plans and the
// picture offer decide the work now. A new run obtains a fresh answer
// before any effects. Model owners still reuse verified files and jobs.
func (s SetupStep) Run(ctx context.Context) (stepOutcome, error) {
	outcome, _, err := s.run(ctx)
	return outcome, err
}

// run is Run that also answers who the work served, for its failure notice.
func (s SetupStep) run(ctx context.Context) (stepOutcome, StepTitles, error) {
	var subject StepTitles
	r := s.Requester
	if r != nil && r.Use == UseVideo {
		// Notices and the stop record name the requesting app.
		subject.Chat = r.App
		outcome, err := s.runVideo(ctx)
		return outcome, subject, err
	}
	state, err := s.Load(ctx)
	if err != nil {
		return "", subject, atStage(stageJournal, err)
	}
	if s.Finish {
		if state.Approved() && AddedFromSetup(state) {
			// The page after the installation approved this work for this
			// build; the run that adds it, or the next sign-in, continues it.
			return stepDeferredByFinish, subject, nil
		}
		if state.Approved() {
			outcome, err := s.stopForUpdate(ctx)
			return outcome, subject, err
		}
		if !state.Ready() {
			return stepDeferredByFinish, subject, nil
		}
	}
	// The work: the one use an app's request names, or for a run the person
	// started the coding model and, where a picture engine is installed,
	// pictures.
	code := r == nil || r.Use == UseCode
	var pictures *stepPictureWork
	var picturesLate bool
	if r != nil && r.Use == UseCode {
		subject.Chat = r.App
	}
	if r == nil || r.Use == UseImage {
		if r != nil {
			subject.Pictures = r.App
		}
		if r != nil {
			if model := s.installedPicture(ctx); model != "" {
				return stepAlreadySetUp, subject, s.notify(ctx, StepNotice{Title: "Picture default is ready", Body: model + " is the default picture model on this account.", Tag: "setup"})
			}
		}
		if pictures, picturesLate, err = s.pictureWork(ctx); err != nil {
			return "", subject, err
		}
	}
	if r != nil && r.Use == UseImage && pictures == nil && picturesLate {
		return stepCannotRun, subject, s.notify(ctx, StepNotice{Title: "Pictures are unavailable", Body: "The picture engine didn't answer in time. Try again.", Tag: "setup"})
	}
	if r != nil && r.Use == UseImage && pictures == nil {
		return stepCannotRun, subject, s.notify(ctx, StepNotice{Title: "Pictures are unavailable", Body: r.App + " asked for pictures. Install a reviewed picture engine from Setup first.", Tag: "setup"})
	}
	// removed: the person took the coding model this PC hosted out of
	// OA (the Models page's Remove from OA). ModelHost's list decides, not
	// the journal. Nothing runs the step for it at sign-in (Pending), so the
	// removal holds until a new Set up answer. An existing copy of the
	// pinned file can be used where it lies.
	checked, hostedNow, err := s.hostState(ctx, state)
	if err != nil {
		return "", subject, atStage(stageSelect, err)
	}
	removed, ours := checked && !hostedNow, checked && hostedNow
	rehost := removed && r != nil && r.Use == UseCode
	// keep: the removed model stays out of this run. Setup's Finish after
	// an explicit upgrade or the person's recorded removal is an update's
	// Finish (the latter supports older bundles), and approved picture work
	// that kept the removal resumes without it. Settings and a Finish with
	// no recorded removal host it again.
	keep := removed && (s.Finish && (s.Update || state.RemovedFromOA) || state.Approved() && state.RemovedFromOA && r == nil)
	if keep {
		code = false
	}
	if state.RemovedFromOA && !removed {
		// Hosted again outside the step (the Models page's Set up).
		if state, err = s.save(ctx, func(st *StepState) error { st.RemovedFromOA = false; return nil }); err != nil {
			return "", subject, atStage(stageJournal, err)
		}
	}
	// misnamed: ModelHost hosts the coding model under another name than the
	// catalogue's family, as an earlier Setup hosted its download under the
	// file's SHA-256. With a new answer the same verified copy can be
	// hosted under the family.
	misnamed, err := s.misnamed(ctx, state, removed)
	if err != nil {
		return "", subject, atStage(stageHost, err)
	}
	// An answer an earlier release's reviewed plan set up keeps its model
	// serving. The current plan's model becomes the default through a new
	// answer when it fits here and the disk holds it; otherwise the earlier
	// model stays the default and the journal records why.
	if code && !removed && !misnamed && state.Ready() {
		if _, earlier := s.earlierPlan(state); earlier {
			why, err := s.upgradeBlocked(ctx)
			if err != nil {
				return "", subject, err
			}
			if why != "" {
				if state, err = s.keepEarlier(ctx, state, why); err != nil {
					return "", subject, err
				}
				if pictures == nil {
					switch {
					case s.AccountDefaults:
						return stepAlreadySetUp, subject, s.notify(ctx, accountReadyNotice(state, pictures))
					case s.Finish:
						return stepAlreadySetUp, subject, nil
					}
					return stepAlreadySetUp, subject, s.notify(ctx, StepNotice{Title: "Already set up", Body: readySentence(state.Title, state.Pictures), Tag: "setup"})
				}
				code = false
			}
		}
	}
	if state.Progress == stepReady {
		if done, err := s.inPlace(ctx, state, code, pictures, removed, misnamed, keep); err != nil {
			return "", subject, atStage(stageSelect, err)
		} else if done && s.AccountDefaults {
			return stepAlreadySetUp, subject, s.notify(ctx, accountReadyNotice(state, pictures))
		} else if done && s.Finish {
			return stepAlreadySetUp, subject, nil
		} else if done {
			title := state.Title
			if keep {
				title = ""
			}
			return stepAlreadySetUp, subject, s.notify(ctx, StepNotice{Title: "Already set up", Body: readySentence(title, state.Pictures), Tag: "setup"})
		}
	}
	if !code && pictures == nil {
		if s.Finish {
			return stepNoApp, subject, nil
		}
		return stepNoApp, subject, s.notify(ctx, StepNotice{Title: "Nothing to set up", Body: "The coding model was removed from OpenAbstractions. Open Models and choose Set up to add it again.", Tag: "setup"})
	}
	var pick *StepPick
	var plan ModelPlan
	if code {
		fit, err := s.Owners.Fit(ctx, UseCode)
		if err != nil {
			return "", subject, atStage(stageFit, err)
		}
		if pick = localPick(fit); pick == nil {
			body := asks.SetupCannotRunSentence(fit.PoolBytes, fit.SmallestTitle, fit.SmallestNeed)
			title := "This PC cannot run a coding model"
			if subject.Chat != "" {
				title = subject.Chat + " cannot run a model here"
			}
			return stepCannotRun, subject, s.notify(ctx, StepNotice{Title: title, Body: body, Tag: "setup"})
		}
		plan = s.Owners.Model.ReviewedPlan()
		// Fit reads the model the answer set up as served once ModelHost
		// hosts it. It stays Setup's own model, with nothing to download.
		if pick.Served && ours && !misnamed && pick.Family == state.Family {
			pick.Served, pick.Hosted, pick.DownloadBytes = false, true, plan.DownloadBytes
		}
		if !pick.Served && !planDownloads(plan, *pick) {
			return "", subject, atStage(stagePlan, errors.New("the catalogue's pick has no reviewed download plan in this Setup"))
		}
		if !pick.Served && (!pick.Hosted || state.Adopted != nil) && s.Owners.Local != nil {
			found, err := s.findLocal(ctx, plan, subject, state.Adopted)
			if err != nil {
				return "", subject, atStage(stageAdopt, err)
			}
			pick.Local = found.Local
		}
		// Hosting again after an app's request: Setup's own verified
		// download is hosted where Setup stored it; a copy the inventory
		// found is adopted only when that download is not verified. With
		// neither, hosting it again needs a download, which the person
		// answers first.
		if rehost && !pick.Served && state.Adopted == nil {
			verified, err := s.downloadVerified(ctx, state)
			if err != nil {
				return "", subject, atStage(stageHost, err)
			}
			if verified {
				pick.Local = nil
			}
		}
	}
	if s.Finish {
		if state.Ready() && (s.Update || removed || misnamed) {
			outcome, err := s.stopForUpdate(ctx)
			return outcome, subject, err
		}
		return stepDeferredByFinish, subject, nil
	}
	var outcome stepOutcome
	state, outcome, err = s.ask(ctx, pick, plan, pictures, keep)
	if err != nil || outcome != "" {
		return outcome, subject, err
	}
	outcome, err = s.finish(ctx, state, subject, pick, plan, pictures)
	return outcome, subject, err
}

// StepLookup is the model inventory's answer for a plan's pinned file.
type StepLookup struct {
	// Local is the object holding the file, byte for byte.
	Local *StepLocal
	// Hashing: the inventory lists a weights file of the pinned size with no
	// digest yet, and was asked to hash it, so it may still be the file.
	Hashing bool
	// Unknown: the inventory could not answer yet, such as while one of its
	// sources starts, so the file may still be on this PC.
	Unknown bool
}

// LocalCheckBound is how long the step waits for the inventory to finish
// hashing a candidate of size bytes before it offers the download: at
// least half a minute, and about three minutes for 25 GB.
func LocalCheckBound(size int64) time.Duration {
	const rate = 140_000_000 // bytes a second the bound assumes
	bound := time.Duration(size/rate) * time.Second
	if bound < 30*time.Second {
		bound = 30 * time.Second
	}
	return bound
}

// findLocal asks Owners.Local for the plan's pinned file. A same-size
// candidate still being hashed is waited for, within LocalCheckBound, with
// one notice; so is an inventory that cannot answer yet (Unknown). The step
// never offers the download while it may be the file, and offers it with a
// log line at the bound. Owners.Local reads within the same bound. A store
// that cannot be read, or no candidate, leaves the download: the person
// loses only the saved time.
func (s SetupStep) findLocal(ctx context.Context, plan ModelPlan, subject StepTitles, prior *StepLocal) (StepLookup, error) {
	clock := time.Now
	if s.Owners.Now != nil {
		clock = s.Owners.Now
	}
	bound := LocalCheckBound(plan.DownloadBytes)
	deadline := clock().Add(bound)
	lookup, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	announced := false
	for {
		found, err := s.Owners.Local(lookup, plan, prior)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return StepLookup{}, ctxErr
			}
			if lookup.Err() != nil {
				slog.Warn("the model inventory did not answer within {bound}; offering the download", "component", "setup", "bound", bound)
			}
			return StepLookup{}, nil
		}
		if found.Local != nil || !found.Hashing && !found.Unknown {
			return StepLookup{Local: found.Local}, nil
		}
		if !clock().Before(deadline) || lookup.Err() != nil {
			slog.Warn("the model inventory did not confirm a copy on this PC within {bound}; offering the download", "component", "setup", "bound", bound, "hashing", found.Hashing, "unknown", found.Unknown)
			return StepLookup{}, nil
		}
		if !announced {
			if err := s.notify(ctx, StepNotice{Title: "Setting up " + orApps(subject.Chat), Body: "Checking a copy already on this PC.", Tag: "setup"}); err != nil {
				return StepLookup{}, err
			}
			announced = true
		}
		if err := s.wait(lookup); err != nil && ctx.Err() != nil {
			return StepLookup{}, ctx.Err()
		}
	}
}

// installedPicture makes a picture model this PC already serves the
// account's default and answers its name. It answers "" when none is served
// or the default cannot be written; each failure writes a log line and the
// step goes on to its question.
func (s SetupStep) installedPicture(ctx context.Context) string {
	p := s.Owners.Pictures
	if p == nil || p.Installed == nil || p.Select == nil {
		return ""
	}
	model, err := p.Installed(ctx)
	if err != nil {
		slog.Warn("installed picture models cannot be read: {cause}", "component", "setup", "cause", err)
		return ""
	}
	if model == "" {
		return ""
	}
	if p.Selected != nil {
		if selected, err := p.Selected(ctx, model); err == nil && selected {
			return model
		}
	}
	if err := p.Select(ctx, model); err != nil {
		slog.Warn("{model} cannot become the default picture model: {cause}", "component", "setup", "model", model, "cause", err)
		return ""
	}
	return model
}

// PictureProviderLate is the Reason of an offer whose picture provider did
// not answer within the step's limit. It says nothing about whether the
// engine is installed.
const PictureProviderLate = "the picture engine did not answer in time"

// pictureWork is the picture part on this PC: the reviewed picture
// model on an installed picture engine, or nil when none is installed or
// its provider did not answer in time (late).
func (s SetupStep) pictureWork(ctx context.Context) (work *stepPictureWork, late bool, err error) {
	p := s.Owners.Pictures
	if p == nil || p.Offer == nil {
		return nil, false, nil
	}
	offer, err := p.Offer(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", errStepPictures, err)
	}
	if offer.Reason != "" {
		return nil, offer.Reason == PictureProviderLate, nil
	}
	return &stepPictureWork{offer: offer, plan: p.Model.ReviewedPlan()}, false, nil
}

// localPick is Fit's pick when this PC runs or serves it. Slice 1
// writes a local chat candidate only, so a model a paired machine serves is
// no pick yet (slice 2 offers it as a choice with the binding's credential).
func localPick(fit StepFit) *StepPick {
	if fit.Pick == nil || fit.Pick.Machine != "" {
		return nil
	}
	pick := *fit.Pick
	return &pick
}

// ask asks the one question for the work and records the answer. A new
// answer replaces whatever the journal held, so a changed plan asks once
// and resumes from the new answer. With keep, a Set up to the picture part
// keeps the removed model's record so it remains out of that picture run.
func (s SetupStep) ask(ctx context.Context, pick *StepPick, plan ModelPlan, pictures *stepPictureWork, keep bool) (StepState, stepOutcome, error) {
	q := stepQuestionForRequester(pick, plan, pictures, s.Requester)
	if q.renderErr != nil {
		return StepState{}, "", atStage(stageQuestion, q.renderErr)
	}
	yes, err := s.Owners.Ask(ctx, q)
	if err != nil {
		return StepState{}, "", atStage(stageQuestion, err)
	}
	if !yes {
		// Not now writes only the setup state and the declined plan: no rule,
		// selection or download.
		_, err := s.save(ctx, func(st *StepState) error {
			*st = StepState{Progress: stepDeclined, Use: UseCode, At: s.now(), DeclinedPlanID: plan.ID}
			return nil
		})
		return StepState{}, stepAnsweredNotNow, atStage(stageAnswer, err)
	}
	var occurrence string
	if s.Owners.ApprovalOccurrence != nil {
		occurrence = s.Owners.ApprovalOccurrence()
	}
	state, err := s.save(ctx, func(st *StepState) error {
		prior := *st
		*st = StepState{Progress: stepApproved, Use: UseCode, At: s.now(), ApprovalOccurrence: occurrence}
		if keep {
			st.Title, st.Family, st.Served, st.CatalogVersion = prior.Title, prior.Family, prior.Served, prior.CatalogVersion
			// The kept model was removed: the resumed run leaves it out too.
			st.ModelPlanID, st.Adopted, st.Hosted, st.Selected, st.RemovedFromOA = prior.ModelPlanID, prior.Adopted, prior.Hosted, prior.Selected, true
		}
		if pick != nil {
			st.Title, st.Family, st.Served, st.CatalogVersion = pick.Title, pick.Family, pick.Served, pick.CatalogVersion
			if !pick.Served {
				st.ModelPlanID, st.Adopted = plan.ID, pick.Local
				st.Hosted = pick.Hosted
			}
		}
		if pictures != nil {
			st.Pictures, st.PicturePlanID, st.PicturePackages = true, pictures.plan.ID, pictures.offer.PlanID
			if prior.PicturePlanID == st.PicturePlanID && prior.PicturePackages == st.PicturePackages {
				st.PicturesStopped = prior.PicturesStopped
			}
		}
		if st.ModelPlanID == prior.ModelPlanID && st.PicturePlanID == prior.PicturePlanID {
			st.Announced = prior.Announced
		}
		return nil
	})
	if err != nil {
		return StepState{}, "", atStage(stageAnswer, err)
	}
	return state, "", nil
}

// finish runs the approved work in order for the work this run computed:
// the chat part, then the picture part. Each owner's journal decides what
// is already done, so a rerun after sign-out continues the same jobs.
func (s SetupStep) finish(ctx context.Context, state StepState, subject StepTitles, pick *StepPick, plan ModelPlan, pictures *stepPictureWork) (stepOutcome, error) {
	var err error
	// This build drives the approved work now; sign-in resumes it only for
	// this build (Pending).
	if build := PanelBuild(); state.Build != build {
		if state, err = s.save(ctx, func(st *StepState) error { st.Build = build; return nil }); err != nil {
			return "", atStage(stageJournal, err)
		}
	}
	if pick != nil {
		if state, err = s.finishChat(ctx, state, subject, *pick, plan); err != nil {
			return "", err
		}
	}
	if pictures != nil {
		var picturesErr error
		if state, picturesErr = s.finishPictures(ctx, state, *pictures); picturesErr != nil {
			picturesErr = fmt.Errorf("%w: %w", errStepPictures, picturesErr)
			// A chat part that works stays Ready: pictures keep their own
			// state, sentence and retry (architect review 25, A3). A run
			// ended by sign-out resumes both at the next sign-in.
			if pick == nil || ctx.Err() != nil {
				return "", picturesErr
			}
			if state, err = s.save(ctx, func(st *StepState) error {
				st.Progress, st.PicturesStopped, st.At = stepReady, true, s.now()
				return nil
			}); err != nil {
				return "", errors.Join(picturesErr, err)
			}
			stopped := s.failureNotice(picturesErr, subject)
			if err := s.recordStopped(ctx, picturesErr, stopped, subject); err != nil {
				return "", errors.Join(picturesErr, err)
			}
			return stepSetUp, s.notify(ctx, StepNotice{Title: readyTitle + "; " + lowerFirst(stoppedTitle(subject.Pictures)),
				Body: readySentence(state.Title, false) + " " + stopped.Body, Tag: "setup"})
		}
	}
	state, err = s.save(ctx, func(st *StepState) error {
		// A picture part this run did not offer keeps its stopped state for
		// the person's retry.
		st.Progress, st.PicturesStopped, st.At = stepReady, st.PicturesStopped && pictures == nil, s.now()
		if !st.PicturesStopped {
			st.Stopped = nil
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if s.AccountDefaults {
		return stepSetUp, s.notify(ctx, accountReadyNotice(state, pictures))
	}
	// A run that left a removed coding model out names pictures alone.
	title := state.Title
	if pick == nil {
		title = ""
	}
	return stepSetUp, s.notify(ctx, StepNotice{Title: readyTitle, Body: readySentence(title, state.Pictures && !state.PicturesStopped), Tag: "setup"})
}

// finishChat acquires and hosts the approved coding model when necessary,
// then updates the chat chooser. A model already served or hosted needs
// no acquisition.
func (s SetupStep) finishChat(ctx context.Context, state StepState, subject StepTitles, pick StepPick, plan ModelPlan) (StepState, error) {
	var err error
	if !pick.Served && !pick.Hosted {
		switch {
		case pick.Local != nil:
			if s.Owners.Adopt == nil {
				return state, atStage(stageAdopt, errors.New("the local model owner is unavailable"))
			}
			// The copy the inventory found is hosted where it lies. The
			// journal records it, so Hosting checks the copy hosted now
			// (an app's request may host another copy than the answer did).
			local := *pick.Local
			if err := s.Owners.Adopt(ctx, local, pick.Hosting()); err != nil {
				return state, atStage(stageAdopt, err)
			}
			if state, err = s.save(ctx, func(st *StepState) error { st.Hosted, st.Adopted, st.RemovedFromOA = true, &local, false; return nil }); err != nil {
				return state, atStage(stageAdopt, err)
			}
		default:
			if state, err = s.download(ctx, state, s.Owners.Model, plan, "Setting up "+orApps(subject.Chat), pick.Title); err != nil {
				return state, atStage(stageDownload, err)
			}
			if err := s.Owners.Host(ctx, pick.Hosting()); err != nil {
				return state, atStage(stageHost, err)
			}
			if state, err = s.save(ctx, func(st *StepState) error { st.Hosted, st.RemovedFromOA = true, false; return nil }); err != nil {
				return state, atStage(stageHost, err)
			}
		}
	}
	selected, err := s.Owners.Selected(ctx, pick.Family)
	if err != nil {
		return state, atStage(stageSelect, err)
	}
	if !selected {
		if err := s.Owners.Select(ctx, pick.Family); err != nil {
			return state, atStage(stageSelect, err)
		}
	}
	state, err = s.save(ctx, func(st *StepState) error { st.Selected = true; return nil })
	return state, atStage(stageSelect, err)
}

// finishPictures installs the engine the answer approved, prepares the
// reviewed model in it and makes it the account's default picture model.
func (s SetupStep) finishPictures(ctx context.Context, state StepState, work stepPictureWork) (StepState, error) {
	p := s.Owners.Pictures
	for !work.offer.EngineReady && p.Engine != nil {
		done, err := p.Engine(ctx, work.offer)
		if err != nil {
			return state, err
		}
		if done {
			break
		}
		if err := s.wait(ctx); err != nil {
			return state, err
		}
	}
	if !work.offer.Configured {
		var err error
		// A run the person started after the picture part stopped is their
		// retry: a download the job service ended as failed starts again.
		if state.PicturesStopped && s.Requester == nil {
			if err := retryFailed(ctx, p.Model); err != nil {
				return state, err
			}
		}
		if state, err = s.download(ctx, state, p.Model, work.plan, "Setting up the default picture model", work.offer.Title); err != nil {
			return state, err
		}
		if err := p.Configure(ctx); err != nil {
			return state, err
		}
	}
	return state, p.Select(ctx, work.plan.Model)
}

// retryFailed resubmits each download of model the job service ended as
// failed, through the controller's own Retry.
func retryFailed(ctx context.Context, model StepModel) error {
	retrier, ok := model.(interface {
		Retry(context.Context, string) (ModelStatus, error)
	})
	if !ok {
		return nil
	}
	status, err := model.Status(ctx)
	if err != nil {
		return err
	}
	for _, asset := range status.Assets {
		if asset.Phase == Failed {
			if _, err := retrier.Retry(ctx, asset.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

const (
	// unnamedRounds is how many observations a download waits for its job's
	// operation before announcing itself without one.
	unnamedRounds = 3
	// plannedAnnouncement prefixes the plan a notice without an operation
	// announced, in StepState.Announced.
	plannedAnnouncement = "plan:"
)

// download starts or resumes the approved plan's public jobs and waits for
// every asset to be verified. It posts one notice when the download starts,
// bound to the job's operation so the presenter and Activity follow its
// progress; the journal keeps that notice from repeating after sign-in.
func (s SetupStep) download(ctx context.Context, state StepState, model StepModel, plan ModelPlan, heading, title string) (StepState, error) {
	approval := ModelApproval{PlanID: plan.ID, DownloadBytes: plan.DownloadBytes, PeakBytes: plan.PeakBytes, Licenses: plan.Licenses}
	status, err := model.StartAccepted(ctx, approval)
	if err != nil {
		return state, err
	}
	rounds, announcedHere := 0, false
	for {
		verified, operation := true, ""
		for _, asset := range status.Assets {
			switch asset.Phase {
			case Verified:
			case Failed:
				return state, fmt.Errorf("%w: %s: %s", errStepDownload, title, asset.Reason)
			default:
				verified = false
				if asset.Transfer != nil && operation == "" {
					operation = asset.Transfer.Operation
				}
			}
		}
		if verified {
			return state, nil
		}
		// The start notice waits for the job's operation, so the presenter
		// and Activity follow that job; each new operation gets one notice.
		// A job still unnamed after a few rounds is announced without one,
		// so a long download never runs unannounced; the operation that
		// appears later in this run is recorded without a second notice.
		unnamed := plannedAnnouncement + plan.ID
		switch {
		case operation != "" && (state.Announced == operation || announcedHere):
			if state.Announced != operation {
				if state, err = s.save(ctx, func(st *StepState) error { st.Announced = operation; return nil }); err != nil {
					return state, err
				}
			}
		case operation != "" || rounds >= unnamedRounds && state.Announced != unnamed:
			if err := s.notify(ctx, StepNotice{Title: heading, Body: fmt.Sprintf("Downloading %s, about %s. Activity shows its progress.", title, asks.SetupGigabytes(plan.DownloadBytes)),
				Tag: "setup", Operation: operation}); err != nil {
				return state, err
			}
			mark := operation
			if mark == "" {
				mark = unnamed
			}
			if state, err = s.save(ctx, func(st *StepState) error { st.Announced = mark; return nil }); err != nil {
				return state, err
			}
			announcedHere = true
		}
		rounds++
		if err := s.wait(ctx); err != nil {
			return state, err
		}
		for _, asset := range status.Assets {
			if asset.Phase != Verified {
				if status, err = model.Advance(ctx, asset.ID); err != nil {
					return state, err
				}
			}
		}
	}
}

// inPlace re-reads the owners: the chat download is verified (or the pick
// is served here already) and the chat default still selects it; the
// picture part, when offered, is answered, prepared and the account's
// picture default. removed is the run's read of ModelHost's list
// (SetupStep.hostState), and misnamed its read of the hosted name
// (SetupStep.misnamed); with keep the removed coding model is left out.
func (s SetupStep) inPlace(ctx context.Context, state StepState, code bool, pictures *stepPictureWork, removed, misnamed, keep bool) (bool, error) {
	if pictures != nil {
		if !state.Pictures || !pictures.offer.EngineReady || !pictures.offer.Configured ||
			state.PicturePlanID != pictures.plan.ID || state.PicturePackages != pictures.offer.PlanID {
			return false, nil
		}
		if selected, err := s.Owners.Pictures.Selected(ctx, pictures.plan.Model); err != nil || !selected {
			return false, err
		}
	}
	if keep || !code {
		return true, nil
	}
	if state.Family == "" {
		return pictures != nil || state.Pictures, nil
	}
	if s.AccountDefaults && state.Served {
		fit, err := s.Owners.Fit(ctx, UseCode)
		pick := localPick(fit)
		if err != nil || pick == nil || !pick.Served || pick.Family != state.Family {
			return false, err
		}
	}
	// An adopted copy has no download job; Host and the chat default are
	// its record.
	if !state.Served && state.Adopted == nil {
		if verified, err := s.downloadVerified(ctx, state); err != nil || !verified {
			return false, err
		}
	}
	// A model this PC hosts must still be hosted: ModelHost's list
	// decides, not the journal.
	if removed || misnamed {
		return false, nil
	}
	return s.Owners.Selected(ctx, state.Family)
}

// earlierPlan is the coding plan of an earlier release that state's answer
// downloaded, when the reviewed plan is another.
func (s SetupStep) earlierPlan(state StepState) (ModelPlan, bool) {
	if state.Family == "" || state.Served || state.ModelPlanID == "" || state.ModelPlanID == s.Owners.Model.ReviewedPlan().ID {
		return ModelPlan{}, false
	}
	return CodingModelPlanByID(state.ModelPlanID)
}

// upgradeBlocked is why the reviewed plan's model cannot replace an earlier
// release's here, in one sentence; empty when it can: Fit picks its file,
// and the disk holds its download unless the model is already served.
func (s SetupStep) upgradeBlocked(ctx context.Context) (string, error) {
	plan := s.Owners.Model.ReviewedPlan()
	fit, err := s.Owners.Fit(ctx, UseCode)
	if err != nil {
		return "", atStage(stageFit, err)
	}
	pick := localPick(fit)
	if pick == nil || len(plan.Assets) != 1 || pick.Digest != "sha256:"+plan.Assets[0].Download.SHA256 {
		return plan.Title + " needs more memory for models than this PC has.", nil
	}
	if pick.Served {
		return "", nil
	}
	disk, err := s.Owners.Model.DiskPreflight()
	if err != nil {
		return plan.Title + " needs disk space that could not be read now.", nil
	}
	if !disk.Enough {
		return fmt.Sprintf("%s needs %d GB of free disk space; %d GB is free.", plan.Title,
			(disk.RequiredPeakBytes+999_999_999)/1_000_000_000, min(disk.StageAvailableBytes, disk.ProviderAvailableBytes)/1_000_000_000), nil
	}
	return "", nil
}

// keepEarlier keeps the earlier release's model the chat default, records
// why for Settings, and writes one log line when the reason changes.
func (s SetupStep) keepEarlier(ctx context.Context, state StepState, why string) (StepState, error) {
	selected, err := s.Owners.Selected(ctx, state.Family)
	if err != nil {
		return state, atStage(stageSelect, err)
	}
	if !selected {
		if err := s.Owners.Select(ctx, state.Family); err != nil {
			return state, atStage(stageSelect, err)
		}
	}
	if state.Kept == why {
		return state, nil
	}
	slog.Info("{app} stays the chat default: {why}", "component", "setup", "app", state.Title, "why", why)
	state, err = s.save(ctx, func(st *StepState) error { st.Kept = why; return nil })
	return state, atStage(stageJournal, err)
}

// downloadVerified reports whether the coding-model controller's journal
// holds the answer's reviewed plan approved and every file verified.
func (s SetupStep) downloadVerified(ctx context.Context, state StepState) (bool, error) {
	status, err := s.Owners.Model.Status(ctx)
	if err != nil {
		return false, err
	}
	if !status.Approved || len(status.Assets) == 0 || status.Plan.ID != state.ModelPlanID {
		return false, nil
	}
	for _, asset := range status.Assets {
		if asset.Phase != Verified {
			return false, nil
		}
	}
	return true, nil
}

// hostState reads ModelHost's list for a step whose coding model this
// computer hosted: checked is false when there is nothing to read (the step
// hosted no model yet, or nil Hosting trusts the journal). A checked model
// that is not hosted was removed by the person (Remove from OA); one that is
// hosted is Setup's own. The step is finished, or approved picture work kept
// the removed model's answer (ask).
func (s SetupStep) hostState(ctx context.Context, state StepState) (checked, hosted bool, err error) {
	if !(state.Ready() || state.Approved() && state.RemovedFromOA && state.Hosted) || !state.HostedModel() || s.Owners.Hosting == nil {
		return false, false, nil
	}
	hosted, err = s.Owners.Hosting(ctx, state)
	return err == nil, hosted, err
}

// misnamed reports a step whose coding model ModelHost hosts under another
// name than the catalogue's family (Owners.Named). A removed model is
// hosted again by the removal's own path; nil Named trusts the journal.
func (s SetupStep) misnamed(ctx context.Context, state StepState, removed bool) (bool, error) {
	if removed || !state.HostedModel() || s.Owners.Named == nil {
		return false, nil
	}
	named, err := s.Owners.Named(ctx, state)
	return err == nil && !named, err
}

func (s SetupStep) wait(ctx context.Context) error {
	if s.Owners.Wait != nil {
		return s.Owners.Wait(ctx)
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

func (s SetupStep) notify(ctx context.Context, n StepNotice) error {
	if s.Owners.Notify == nil {
		return nil
	}
	return s.Owners.Notify(ctx, n)
}

// planDownloads reports whether plan downloads exactly the pick's file.
func planDownloads(plan ModelPlan, pick StepPick) bool {
	return len(plan.Assets) == 1 && "sha256:"+plan.Assets[0].Download.SHA256 == pick.Digest && plan.DownloadBytes == pick.DownloadBytes
}

// readyTitle and readySentence word the end of the person's run and a
// rerun: the models serve every app on this account.
const readyTitle = "Apps are ready"

// readySentence names the chat model apps use, by its display title, and
// pictures when the run set them up.
func readySentence(title string, pictures bool) string {
	switch {
	case title != "" && pictures:
		return "Apps use " + title + " and make pictures on this PC."
	case pictures:
		return "Apps make pictures on this PC."
	}
	return "Apps use " + title + " on this PC."
}

func accountReadyNotice(state StepState, pictures *stepPictureWork) StepNotice {
	if pictures != nil {
		return StepNotice{Title: "Picture default is ready", Body: pictures.offer.Title + " is the default picture model on this account.", Tag: "setup"}
	}
	return StepNotice{Title: "Chat default is ready", Body: state.Title + " is the default chat model on this account.", Tag: "setup"}
}

// stepQuestionFromFacts words the one question: what the account gets, the
// download and the free space it needs. Licences and sources sit behind
// Show details.
func stepQuestionFromFacts(f asks.SetupQuestionFacts) (StepQuestion, error) {
	slots, err := asks.SetupFactSlots(f)
	if err != nil {
		return StepQuestion{}, err
	}
	body, err := asks.SetupQuestionPresentation(slots)
	if err != nil {
		return StepQuestion{}, err
	}
	return StepQuestion{Title: body.Title, Instruction: body.Instruction, Details: body.Details, Facts: slots}, nil
}

func stepQuestionForRequester(pick *StepPick, plan ModelPlan, pictures *stepPictureWork, requester *StepRequester) StepQuestion {
	f := asks.SetupQuestionFacts{}
	if requester != nil && requester.App != "" {
		f.Requester, f.RequestUse = requester.App, requester.Use
	}
	if pick != nil {
		state := "download"
		if pick.Served {
			state = "served"
		}
		if pick.Hosted {
			state = "hosted"
		}
		if pick.Local != nil && !pick.Hosted {
			state = "local"
		}
		f.Code = &asks.SetupCodeFact{Title: pick.Title, License: pick.License, Source: plan.Source, State: state, DownloadBytes: plan.DownloadBytes, PeakBytes: plan.PeakBytes, Ref: asks.SetupModelFact{Family: pick.Family, CatalogVersion: pick.CatalogVersion, Digest: pick.Digest, Plan: plan.ID, Context: pick.Context}}
	}
	if p := pictures; p != nil {
		fallback, err := asks.SetupFallbackFact(p.offer.Fallback)
		if err != nil {
			return StepQuestion{renderErr: err}
		}
		f.Picture = &asks.SetupPictureFact{Title: p.offer.Title, Configured: p.offer.Configured, Fallback: fallback, DownloadBytes: p.plan.DownloadBytes, PeakBytes: p.plan.PeakBytes, PackageBytes: p.offer.PackageBytes, PackagePeakBytes: p.offer.PackagePeakBytes, Licenses: p.plan.Licenses, PackageLicenses: p.offer.PackageLicenses, Ref: asks.SetupModelFact{Family: p.plan.Model, Plan: p.plan.ID, Packages: p.offer.PlanID}}
	}
	q, err := stepQuestionFromFacts(f)
	if err != nil {
		q.renderErr = err
	}
	return q
}

func joinWords(words []string, conj string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return fmt.Sprintf("%s %s %s", strings.Join(words[:len(words)-1], ", "), conj, words[len(words)-1])
}
