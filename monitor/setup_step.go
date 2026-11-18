package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	model "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The setup step's Panel side (research/first-run/DECISION.md §4): the
// --setup mode runs Setup's Step with the effects below, each an existing
// owner: catalog@1 Fit, Applications, the coding-model controller, the
// ModelHost Setup operations, selection-operator@2 and notification@1.

func (p *servicePanel) setupStep(ctx context.Context, ask func(context.Context, setup.StepQuestion) (bool, error), requester *setup.StepRequester) (setup.SetupStep, error) {
	account := requester != nil
	var journal string
	var err error
	if account {
		journal, err = setup.AccountStepJournal(requester.Use)
	} else {
		journal, err = setup.DefaultStepJournal()
	}
	if err != nil {
		return setup.SetupStep{}, err
	}
	controller, err := p.codingModelController()
	if err != nil {
		return setup.SetupStep{}, err
	}
	// An app's RequestSetup("image") brings the picture engine this PC
	// fits. The person's own run uses a picture engine already installed;
	// without one it sets up chat alone.
	var pictures *setup.StepPictures
	// The installed-record backfill runs the provider's setup-info. The
	// installer's Finish and the sign-in give the step no end, so the
	// backfill runs beside the step and never holds it.
	if !account {
		go func() {
			if err := setupReconcileProviderRecords(ctx); err != nil {
				slog.Warn("setup step failed", "component", "setup step", "cause", err)
			}
		}()
	}
	switch {
	case !account:
		pictures, err = p.stepPictures(ctx)
	case requester.Use == setup.UseImage:
		pictures, err = p.stepRequestedPictures(ctx)
	}
	if err != nil {
		slog.Warn("pictures are not offered: {cause}", "component", "setup step", "cause", err)
		pictures = nil
		// An app that asked for pictures hears that the provider was
		// late, never that no engine is installed.
		if errors.Is(err, errProviderLate) {
			pictures = &setup.StepPictures{Offer: func(context.Context) (setup.StepPictureOffer, error) {
				return setup.StepPictureOffer{Reason: setup.PictureProviderLate}, nil
			}}
		}
	}
	return setup.SetupStep{JournalPath: journal, Requester: requester, AccountDefaults: account, Owners: setup.StepOwners{
		Pictures: pictures,
		Video:    p.stepVideo(),
		Fit:      stepFit,
		Ask:      ask,
		Notify:   stepNotify,
		Model:    controller,
		// The model inventory finds the pinned coding model already on this
		// computer by its SHA-256; ModelHost hosts it where it lies.
		Local: func(ctx context.Context, plan setup.ModelPlan, prior *setup.StepLocal) (setup.StepLookup, error) {
			inventory, err := stepResolveInventory(ctx)
			if err != nil {
				return setup.StepLookup{}, err
			}
			return stepFindPinned(ctx, plan, inventory, prior)
		},
		Adopt: func(ctx context.Context, local setup.StepLocal, hosting setup.StepHosting) error {
			return p.stepHostInPlace(ctx, local, controller.ReviewedPlan(), hosting.Name)
		},
		Host: func(ctx context.Context, hosting setup.StepHosting) error {
			return p.stepHost(ctx, controller, hosting)
		},
		Hosting: func(ctx context.Context, state setup.StepState) (bool, error) {
			return p.stepHosting(ctx, controller, state)
		},
		Named: func(ctx context.Context, state setup.StepState) (bool, error) {
			return p.stepNamed(ctx, controller, state)
		},
		// A hosted model is the one apps get: the runtime picks it for a
		// request without a model, and Setup writes no default.
		Selected: func(context.Context, string) (bool, error) { return true, nil },
		Select:   func(context.Context, string) error { return nil },
	}}, nil
}

// stepRecordedProgram is the program Setup's own install record gives name.
// Setup installs no app's own build any more, so it is always "".
func (p *servicePanel) stepRecordedProgram(context.Context, string) string {
	return ""
}

// stepFit reads catalog@1 Fit for use and keeps its pick: the first entry
// this PC serves or fits.
func stepFit(ctx context.Context, use string) (setup.StepFit, error) {
	catalog, err := panelMachine().ResolveModelCatalog(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return setup.StepFit{}, fmt.Errorf("%w: %v", errStepFit, err)
	}
	word := model.CatalogUseCode
	if use != setup.UseCode {
		return setup.StepFit{}, fmt.Errorf("the setup step has no use %q", use)
	}
	result, err := catalog.WithContext(ctx).Fit(word)
	if err != nil {
		return setup.StepFit{}, fmt.Errorf("%w: %v", errStepFit, err)
	}
	return stepFitOf(result)
}

func stepFitOf(result model.FitResult) (setup.StepFit, error) {
	if result.Outcome != model.FitOutcomeFitted {
		return setup.StepFit{}, fmt.Errorf("%w: %s", errStepFit, result.Outcome)
	}
	// The catalogue marks the pick and the smallest local need
	// (FitResult.pick, smallest): an entry a paired machine serves is
	// neither, and its need says nothing about this PC.
	fit := setup.StepFit{PoolBytes: result.PoolBytes}
	if e, ok := fitEntryAt(result, result.Smallest); ok {
		fit.SmallestTitle, fit.SmallestNeed = e.Title, e.NeedBytes
	} else if slices.ContainsFunc(result.Entries, func(e model.FitEntry) bool { return e.Machine == "" }) {
		// A catalogue older than FitResult.smallest marks no pick; the step
		// reads that as nothing fitting, and says so once in the log.
		slog.Info("the model catalogue marked no smallest local entry among {entries}; it may predate FitResult.pick", "component", "setup step", "entries", len(result.Entries))
	}
	if e, ok := fitEntryAt(result, result.Pick); ok {
		fit.Pick = &setup.StepPick{Title: e.Title, Family: e.Family, Machine: e.Machine, Served: e.Availability == model.AvailabilityServed,
			DownloadBytes: e.DownloadBytes, NeedBytes: e.NeedBytes, License: e.License, Digest: e.Digest, CatalogVersion: result.CatalogVersion,
			Context: e.Context}
	}
	return fit, nil
}

// fitEntryAt is the entry an index of FitResult names; an absent or
// out-of-range index names none.
func fitEntryAt(result model.FitResult, index *int64) (model.FitEntry, bool) {
	if index == nil || *index < 0 || *index >= int64(len(result.Entries)) {
		return model.FitEntry{}, false
	}
	return result.Entries[*index], true
}

var stepNoticeSerial atomic.Uint64

// stepNotify posts one notification@1 notice; the presenter shows it.
func stepNotify(ctx context.Context, n setup.StepNotice) error {
	notifications, err := panelMachine().ResolveAsksNotification(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	now := time.Now()
	until := now.Add(24 * time.Hour).UnixMilli()
	key := "oa-setup-" + n.Tag + "-" + strconv.FormatInt(now.UnixNano(), 36) + "-" + strconv.FormatUint(stepNoticeSerial.Add(1), 36)
	q := asksapi.NotificationRequest{RequestRef: asksapi.RequestRef{Key: key, ReplayUntilMs: until}, Title: n.Title, Body: n.Body,
		Tag: n.Tag, Delivery: asksapi.NotificationDeliveryNow, ExpiresMs: until, Actions: []asksapi.NotificationAction{}, OperationID: n.Operation}
	posted, err := notifications.WithContext(ctx).Post(q)
	if err != nil {
		return err
	}
	switch posted.Outcome {
	case asksapi.NotificationOutcomePosted, asksapi.NotificationOutcomeScheduled:
		return nil
	}
	return fmt.Errorf("the notice was not posted: %s", posted.Outcome)
}

func stepAccountDefault(ctx context.Context, policy string) (*iwire.SelectionOperatorV2Client, iwire.SelectionReadV2, error) {
	operator, err := panelMachine().ResolveInferenceSelectionOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, iwire.SelectionReadV2{}, err
	}
	read, err := operator.WithContext(ctx).ReadAccountDefault(policy)
	if err != nil {
		return nil, iwire.SelectionReadV2{}, err
	}
	if read.Outcome != iwire.SelectionReadOutcomeFound && read.Outcome != iwire.SelectionReadOutcomeUnknown {
		return nil, iwire.SelectionReadV2{}, fmt.Errorf("the account default cannot be read: %s", read.Outcome)
	}
	return operator, read, nil
}

// imagePolicy is the account default selection policy read by picture apps
// and written by the Models page's Use for pictures action.
const imagePolicy = "oa-image-default"

// stepInventory is the runtime's storage inventory as the step reads it:
// Find by digest, List for same-size candidates, and Holders, which
// re-reads one manifest through its source's Verify and so asks the source
// to hash that manifest's weights (LS-13). Tests replace it.
type stepInventory interface {
	Find(digest string) (content.InventoryPage, error)
	ListPages(limit int64) func(func(content.InventoryPage, error) bool)
	Holders(target string) (content.InventoryPage, error)
}

// stepInventoryAt gives the inventory reads under one context.
type stepInventoryAt func(context.Context) stepInventory

var stepResolveInventory = func(ctx context.Context) (stepInventoryAt, error) {
	operator, err := panelStorageOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) stepInventory { return operator.WithContext(ctx) }, nil
}

// stepFindPinned answers the step's lookup for plan's pinned file: the
// inventory object holding it, or, when the inventory lists weights files of
// the pinned size with no digest yet, Hashing after asking it to hash
// exactly those (Holders on each id). An inventory that answers unavailable
// does not know yet: the lookup answers Unknown, and the step asks again
// within its bound. An inventory that cannot be read otherwise is an error,
// which leaves the download.
func stepFindPinned(ctx context.Context, plan setup.ModelPlan, inventory stepInventoryAt, prior ...*setup.StepLocal) (setup.StepLookup, error) {
	if len(plan.Assets) != 1 {
		return setup.StepLookup{}, nil
	}
	var preferred *setup.StepLocal
	if len(prior) > 0 {
		preferred = prior[0]
	}
	found, err := stepPinnedLocal(ctx, plan, inventory, preferred)
	if errors.Is(err, errInventoryNotKnown) {
		return setup.StepLookup{Unknown: true}, nil
	}
	if err != nil || found.Local != nil {
		return found, err
	}
	reads := inventory(ctx)
	pages, continuation := 0, ""
	for page, err := range reads.ListPages(256) {
		var restart *content.ListRestart
		if errors.As(err, &restart) {
			continue
		}
		if outcome, refused := inventoryRefusal(err); refused && outcome == content.InventoryOutcomeUnavailable {
			return setup.StepLookup{Unknown: true}, nil
		} else if refused {
			return setup.StepLookup{}, fmt.Errorf("storage inventory is %s", outcome.String())
		}
		if err != nil {
			return setup.StepLookup{}, err
		}
		if candidates := setup.SameSizeCandidates(plan, page.Manifests); len(candidates) > 0 {
			for _, id := range candidates {
				//unchecked: Holders only asks the source to hash; a refusal leaves the candidate unhashed and the bounded wait offers the download
				_, _ = reads.Holders(id)
			}
			return setup.StepLookup{Hashing: true}, nil
		}
		if pages++; pages == 512 || page.Continuation == continuation {
			break
		}
		continuation = page.Continuation
	}
	return setup.StepLookup{}, nil
}

// errInventoryNotKnown is a Find the inventory answered unavailable, or one
// that reached the lookup's bound first.
var errInventoryNotKnown = errors.New("storage inventory is unavailable")

// stepPinnedLocal reads the current digest holders. A former object is
// only preferred after its identity and pinned bytes match. A holder in a
// folder other accounts can write is used where it lies; its load proves
// it (inference CONTRACT.md INF-F7). The read waits at most
// setup.LocalCheckBound for the plan's size; an unavailable inventory, or
// one that reaches that bound, is errInventoryNotKnown.
func stepPinnedLocal(ctx context.Context, plan setup.ModelPlan, inventory stepInventoryAt, preferred *setup.StepLocal) (setup.StepLookup, error) {
	if len(plan.Assets) != 1 {
		return setup.StepLookup{}, nil
	}
	bounded, cancel := context.WithTimeout(ctx, setup.LocalCheckBound(plan.DownloadBytes))
	defer cancel()
	page, err := inventory(bounded).Find("sha256:" + plan.Assets[0].Download.SHA256)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return setup.StepLookup{}, ctxErr
		}
		if bounded.Err() != nil {
			return setup.StepLookup{}, errInventoryNotKnown
		}
		return setup.StepLookup{}, err
	}
	if page.Outcome == content.InventoryOutcomeUnavailable {
		return setup.StepLookup{}, errInventoryNotKnown
	}
	if page.Outcome != content.InventoryOutcomePage {
		return setup.StepLookup{}, fmt.Errorf("storage inventory is %s", page.Outcome.String())
	}
	var found setup.StepLookup
	for i, item := range page.Manifests {
		local, _ := setup.PinnedEntry(plan, page.Manifests[i:i+1])
		if local == nil {
			continue
		}
		if found.Local != nil && (preferred == nil || item.Manifest.Store != preferred.Store || item.Manifest.ID != preferred.Object) {
			continue
		}
		found = setup.StepLookup{Local: local}
		if preferred == nil || *local == *preferred {
			return found, nil
		}
	}
	return found, nil
}

// stepHostInPlace hosts the inventory object the answer adopted, where it
// lies, under name: the bundled engine is staged once, and ModelHost
// declares that object, as it declares one in Setup's own model folder.
// Nothing is copied. The object hosted under another name is declared
// again under name.
func (p *servicePanel) stepHostInPlace(ctx context.Context, local setup.StepLocal, plan setup.ModelPlan, name string) error {
	if len(plan.Assets) != 1 {
		return errors.New("the coding model plan names no single file")
	}
	inventory, err := stepResolveInventory(ctx)
	if err != nil {
		return err
	}
	found, err := stepPinnedLocal(ctx, plan, inventory, &local)
	if err != nil {
		return err
	}
	if found.Local == nil || *found.Local != local {
		return errors.New("the adopted file no longer matches the reviewed model and trusted path")
	}
	if _, err := p.ensureChatPackage(ctx); err != nil {
		return err
	}
	digest := "sha256:" + plan.Assets[0].Download.SHA256
	want := digest + ":" + strconv.FormatInt(plan.Assets[0].Download.Bytes, 10)
	if found, err := p.stepHostedContent(ctx, local.Store, local.Object, name, want); err != nil || found {
		return err
	}
	args := modelHostHostArgs(local.Store, local.Object, plan.EngineArgs, name, digest)
	if _, err := p.modelHostOpenAbstractions(ctx, args...); err != nil {
		return fmt.Errorf("the model host declaration was not written: %w", err)
	}
	hosted, err := p.stepHostedContent(ctx, local.Store, local.Object, name, want)
	if err != nil {
		return err
	}
	if !hosted {
		return errors.New("the runtime did not retain the pinned hosted model declaration")
	}
	return nil
}

// stepHost runs the existing ModelHost Setup operations for the downloaded
// coding model: stage the bundled engine, register its folder, host it
// under hosting's name and context. The person's one answer approved them;
// each is idempotent.
func (p *servicePanel) stepHost(ctx context.Context, controller setup.ModelController, hosting setup.StepHosting) error {
	approved := func(string) bool { return true }
	if _, err := p.ensureChatPackage(ctx); err != nil {
		return err
	}
	root, err := p.modelHostRegisterRoot(ctx, controller.StageDir, approved)
	if err != nil {
		return err
	}
	plan := controller.ReviewedPlan()
	return stepHostDownloaded(ctx, plan, root, hosting, p.stepHostedContent,
		func(model modelHostChatModel, digest string) error {
			return p.modelHostHostModel(ctx, root.Store, model.ID, approved, plan.EngineArgs, hosting.Name, digest)
		})
}

func stepHostDownloaded(ctx context.Context, plan setup.ModelPlan, root modelHostRootState, hosting setup.StepHosting,
	hosted func(context.Context, string, string, string, string) (bool, error),
	host func(modelHostChatModel, string) error) error {
	if len(plan.Assets) != 1 {
		return errors.New("the coding model plan names no single file")
	}
	want := "sha256:" + plan.Assets[0].Download.SHA256
	selected := map[string]bool{}
	for _, object := range stepDownloadedObjects(plan, root.Store, root.Models) {
		selected[object.Object] = true
	}
	for _, m := range root.Models {
		if !selected[m.ID] {
			continue
		}
		if m.Hosted {
			pinned, err := hosted(ctx, root.Store, m.ID, hosting.Name,
				want+":"+strconv.FormatInt(plan.Assets[0].Download.Bytes, 10))
			if err != nil || pinned {
				return err
			}
		}
		return host(m, want)
	}
	if root.Reason != "" {
		return errors.New(root.Reason)
	}
	return errors.New("the downloaded model is not in the model folder's inventory yet")
}

func (p *servicePanel) stepHostedContent(ctx context.Context, store, object, name, content string) (bool, error) {
	hosted, err := p.modelHostHosted(ctx)
	if err != nil {
		return false, err
	}
	for _, model := range hosted {
		if model.Store == store && model.Object == object && (name == "" || model.Name == name) && model.Content == content {
			return true, nil
		}
	}
	return false, nil
}

// stepHosting reports whether ModelHost hosts the step's model now, read
// from its hosted list: the adopted copy by its inventory object, or the
// downloaded file by the same digest or pinned name stepHost hosts. The
// Models page's Remove from OA unhosts either one.
func (p *servicePanel) stepHosting(ctx context.Context, controller setup.ModelController, state setup.StepState) (bool, error) {
	hosted, err := p.modelHostHosted(ctx)
	if err != nil {
		return false, err
	}
	objects, err := p.stepModelObjects(ctx, controller, state)
	if err != nil {
		return false, err
	}
	for _, object := range objects {
		if stepHostedAs(hosted, object, "", stepModelContent(setup.StepModelPlan(state, controller.ReviewedPlan()))) {
			return true, nil
		}
	}
	return false, nil
}

// stepModelObjects lists the inventory objects that hold the step's model:
// the adopted copy, or the downloaded file in Setup's model folder.
func (p *servicePanel) stepModelObjects(ctx context.Context, controller setup.ModelController, state setup.StepState) ([]setup.StepLocal, error) {
	if state.Adopted != nil {
		inventory, err := stepResolveInventory(ctx)
		if err != nil {
			return nil, err
		}
		found, err := stepPinnedLocal(ctx, setup.StepModelPlan(state, controller.ReviewedPlan()), inventory, state.Adopted)
		if err != nil || found.Local == nil {
			return nil, err
		}
		return []setup.StepLocal{*found.Local}, nil
	}
	if p.stepModelFolder != nil {
		store, models, err := p.stepModelFolder(ctx)
		if err != nil {
			return nil, err
		}
		return stepObservedDownloads(setup.StepModelPlan(state, controller.ReviewedPlan()), store, models), nil
	}
	home, programs, err := p.modelHostInstalled(ctx, false)
	if err != nil {
		return nil, err
	}
	root, err := p.modelHostSavedRoot(ctx, home, programs)
	if err != nil || root == nil {
		return nil, err
	}
	return stepObservedDownloads(setup.StepModelPlan(state, controller.ReviewedPlan()), root.Store, root.Models), nil
}

// stepDownloadedObjects finds staging candidates. The host command checks
// the reviewed content before the model is served.
func stepDownloadedObjects(plan setup.ModelPlan, store string, models []modelHostChatModel) []setup.StepLocal {
	if len(plan.Assets) != 1 {
		return nil
	}
	want := "sha256:" + plan.Assets[0].Download.SHA256
	staged := plan.Assets[0].DigestStageName()
	var objects []setup.StepLocal
	for _, m := range models {
		if m.Digest == want || identity.SamePathName(m.Name, staged) {
			objects = append(objects, setup.StepLocal{Store: store, Object: m.ID})
		}
	}
	return objects
}

// stepObservedDownloads proves ready state from the live inventory. A
// staged filename identifies a candidate for hosting, not verified bytes.
func stepObservedDownloads(plan setup.ModelPlan, store string, models []modelHostChatModel) []setup.StepLocal {
	if len(plan.Assets) != 1 {
		return nil
	}
	pin := plan.Assets[0].Download
	want := "sha256:" + pin.SHA256
	var objects []setup.StepLocal
	for _, m := range models {
		if m.Digest == want && m.Size == pin.Bytes {
			objects = append(objects, setup.StepLocal{Store: store, Object: m.ID})
		}
	}
	return objects
}

// recordStepRemoval keeps the person's Remove from OA in the step journal
// when the object holds the model the step hosted, so Setup's Finish after
// an update leaves it removed (owner, 2026-11-01). The Models page records
// before it unhosts: a record whose unhost then fails is cleared by the
// step's next run, which finds the model still hosted. An error means the
// record could not be written, and the page removes nothing. A Panel whose
// Setup keeps no state for its runtime (setup.UseNoState) has no step to
// record for.
func (p *servicePanel) recordStepRemoval(ctx context.Context, store, object string) error {
	if setup.NoState() {
		return nil
	}
	journal, err := setup.DefaultStepJournal()
	if err != nil {
		return err
	}
	step := setup.SetupStep{JournalPath: journal}
	state, err := step.Load(ctx)
	if err != nil || !state.HostedModel() {
		return err
	}
	controller, err := p.codingModelController()
	if err != nil {
		return err
	}
	objects, err := p.stepModelObjects(ctx, controller, state)
	if err != nil {
		return err
	}
	if !slices.Contains(objects, setup.StepLocal{Store: store, Object: object}) {
		return nil
	}
	return step.RecordRemoval(ctx)
}

// stepNamed reports whether ModelHost hosts the step's model under the
// catalogue's family the journal records: every hosted copy of the model
// carries that name. A model hosted nowhere reads as named; stepHosting
// reports that case.
func (p *servicePanel) stepNamed(ctx context.Context, controller setup.ModelController, state setup.StepState) (bool, error) {
	hosted, err := p.modelHostHosted(ctx)
	if err != nil {
		return false, err
	}
	objects, err := p.stepModelObjects(ctx, controller, state)
	if err != nil {
		return false, err
	}
	for _, object := range objects {
		want := stepModelContent(setup.StepModelPlan(state, controller.ReviewedPlan()))
		if stepHostedAs(hosted, object, "", want) && !stepHostedAs(hosted, object, state.Family, want) {
			return false, nil
		}
	}
	return true, nil
}

func stepModelContent(plan setup.ModelPlan) string {
	if len(plan.Assets) != 1 {
		return ""
	}
	pin := plan.Assets[0].Download
	return "sha256:" + pin.SHA256 + ":" + strconv.FormatInt(pin.Bytes, 10)
}

// stepHostedAs matches an independently verified object and its expected
// hosted pin. Older declarations had no pin; their live inventory proof
// still permits observation.
func stepHostedAs(hosted []modelHostHostedEntry, object setup.StepLocal, name, want string) bool {
	for _, item := range hosted {
		if item.Store == object.Store && item.Object == object.Object && (name == "" || item.Name == name) &&
			(item.Content == want || item.Content == "") {
			return true
		}
	}
	return false
}

// stepView is the Settings row's established state. Every field reads as a
// sentence; none is empty (owner rule: no empty fields). Label names the
// registered apps the row sets up.
type stepView struct {
	Label       string `json:"label"`
	Model       string `json:"model"`
	SignIn      string `json:"sign_in"`
	ChatDefault string `json:"chat_default"`
	Action      string `json:"action"`
	Ready       bool   `json:"ready"`
}

func stepViewOf(state setup.StepState, signIn *applications.SignInStart, signInErr error, chatSelected bool, chatErr error) stepView {
	v := stepView{Label: stepLabel, Model: "Not set up yet", SignIn: "Starts when an app is set up", ChatDefault: "Apps choose their own model", Action: "Set up"}
	// The answer's work in one phrase: the chat model, pictures or both.
	pictures := "pictures"
	work := state.Title
	if state.Pictures {
		work = "P" + pictures[1:]
		if state.Title != "" {
			work = state.Title + " and " + pictures
		}
	}
	switch {
	case state.Ready() && state.PicturesStopped:
		// Chat works; pictures keep their own sentence and retry (A3).
		v.Model, v.Action, v.Ready = state.Title+" on this PC; "+pictures+" stopped", "Try pictures again", true
	case state.Ready() && state.Kept != "":
		// An earlier release's model stays the default, and the row says why.
		v.Model, v.Action, v.Ready = work+" on this PC. "+state.Kept, "Check", true
	case state.Ready():
		v.Model, v.Action, v.Ready = work+" on this PC", "Check", true
	case state.Approved():
		v.Model, v.Action = work+": setting up", "Show progress"
	case state.Declined() && chatSelected && chatErr == nil:
		// The person said Not now and chose a model of their own: the row
		// names that model's state.
		v.Model = "Apps use the chat model you chose"
	case state.Declined():
		v.Model = "Not set up; you chose Not now"
	}
	switch {
	case signInErr != nil || signIn == nil:
		v.SignIn = "Sign-in start cannot be read now"
	case signIn.Runtime && signIn.Presenter:
		v.SignIn = "Starts at sign-in"
	case signIn.Wanted:
		v.SignIn = "Starting at sign-in is being turned on"
	}
	switch {
	case chatErr != nil:
		v.ChatDefault = "The chat default cannot be read now"
	case chatSelected:
		v.ChatDefault = "Chat default for apps"
	case state.Ready() && state.Title != "":
		v.ChatDefault = "Not the chat default for apps"
		v.Action = "Make default"
	}
	return v
}

// stepLabel names what the row sets up: the account's models, which serve
// every app.
const stepLabel = "Coding model and pictures for apps"

// Outcomes the step's owners know, which the person reads as sentences.
var (
	errStepFit = errors.New("the model catalogue did not answer")
	// errStepQuestionClosed: the session locked while the question was
	// open, which dismissed it with no answer.
	errStepQuestionClosed = errors.New("the question closed when this PC locked")
)

// stepFailureNotice words the known outcomes for the person about the apps
// titled who, with no raw error text, hash or path. A lock is a neutral
// pointer to Settings.
func stepFailureNotice(err error, who string) (setup.StepNotice, bool) {
	stopped := "Couldn't finish setup"
	if who != "" {
		stopped = "Couldn't finish setting up " + who
	}
	switch {
	case errors.Is(err, errStepQuestionClosed):
		title := "Set up from Models"
		if who != "" {
			title = "Set up " + who + " from Models"
		}
		return setup.StepNotice{Title: title, Body: "The question closed when this PC locked. Open Models and choose Set up."}, true
	case errors.Is(err, errStepFit):
		return setup.StepNotice{Title: stopped, Body: "OpenAbstractions cannot tell now which model fits this PC. Open Models and choose Set up."}, true
	}
	return setup.StepNotice{}, false
}

// recordStepStopped writes a stopped run to OA logging as the Panel, with
// the apps it served, its stage, its sentence and the error behind it.
func (p *servicePanel) recordStepStopped(ctx context.Context, stopped setup.StepStopped, who string) error {
	return p.log.record(ctx, slog.LevelWarn, "setup step stopped", map[string]string{"panel.action": "setup.step",
		"setup.step.apps": who, "setup.step.stage": stopped.Stage, "setup.step.reason": stopped.Reason, "setup.step.detail": stopped.Detail})
}

// stepClickSentence is the one sentence the Settings row writes on click,
// chosen from the row's own action as it was shown before the launch.
func stepClickSentence(action string, open bool) string {
	switch {
	case open:
		return "Catalog is already open."
	case action == "Show progress":
		return "Continuing…"
	case action == "Make default":
		return "Making it the chat default…"
	case action == "Check":
		return "Checking…"
	case action == "Try pictures again":
		return "Trying pictures again…"
	}
	return "Answer the question in the window that opened."
}

// stepInstalledOnly is the row's sentence and the click's answer on a Panel
// that serves an explicit runtime: the --setup process binds only the
// installed runtime and this account's own step journal.
const stepInstalledOnly = "Setup runs only on the installed OpenAbstractions."

// setupStepLaunch starts the --setup process; a test replaces it so no step
// process starts.
var setupStepLaunch = launchSetupStep

// setupStepState answers the Settings row (GET) and starts the step (POST).
// The step runs in its own --setup process, so the Panel can close. A Panel
// serving an explicit runtime starts nothing (as the presenter's resume and
// request watch, tray_windows.go).
func (p *servicePanel) setupStepState(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := panelCall(r)
	defer cancel()
	switch r.Method {
	case http.MethodGet:
		view := p.readStepView(ctx)
		// The row says Setup runs only on the installed OpenAbstractions where
		// Setup has no state to run with: an explicit runtime without its
		// state folder. With that folder the row reads its own step journal
		// there, as the Setup page does; the click below still starts nothing.
		if panelExplicit != nil && panelExplicit.StateDir == "" {
			view.Model, view.Action, view.Ready = stepInstalledOnly, "Set up", false
		}
		panelJSON(w, view)
	case http.MethodPost:
		if panelExplicit != nil {
			panelJSON(w, struct {
				Message string `json:"message"`
			}{stepInstalledOnly})
			return
		}
		// The row is read once, before the launched step can change it.
		action := p.readStepView(ctx).Action
		release, free, err := setupStepClaim()
		if err != nil {
			http.Error(w, "Setup cannot start now.", http.StatusConflict)
			return
		}
		if free {
			release()
			if err := setupStepLaunch(); err != nil {
				http.Error(w, "Setup cannot start now.", http.StatusConflict)
				return
			}
		}
		panelJSON(w, struct {
			Message string `json:"message"`
		}{stepClickSentence(action, !free)})
	default:
		http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
	}
}

func (p *servicePanel) readStepState(ctx context.Context) setup.StepState {
	var state setup.StepState
	if journal, err := setup.DefaultStepJournal(); err == nil {
		state, _ = setup.SetupStep{JournalPath: journal}.Load(ctx)
	}
	return state
}

func (p *servicePanel) readStepView(ctx context.Context) stepView {
	state := p.readStepState(ctx)
	signIn, signInErr := readSignInStart(ctx)
	v := stepViewOf(state, signIn, signInErr, state.Family != "", nil)
	return stepUpgradeView(v, state, p.readCodingJournal(ctx))
}

// stepUpgradeView turns the row into the switch to the recommended coding
// model when the account's model came from an earlier release's plan.
// Switch runs the step, which asks once and downloads it.
func stepUpgradeView(v stepView, state setup.StepState, codingJournal []byte) stepView {
	if plan, ok := setup.UpgradeOffer(state, codingJournal); ok {
		v.Model, v.Action = plan.Title+" is the new recommended model", "Switch"
	}
	return v
}

// readCodingJournal is the coding-model journal's bytes, nil when it cannot
// be read; the row then offers no switch and logs why.
func (p *servicePanel) readCodingJournal(ctx context.Context) []byte {
	controller, err := p.codingModelController()
	if err != nil {
		return nil
	}
	raw, err := cas.ReadLimitContext(ctx, controller.JournalPath, 1<<20)
	if err != nil {
		slog.Warn("the coding-model journal cannot be read: {cause}", "component", "setup step", "cause", err)
		return nil
	}
	return raw
}

func readSignInStart(ctx context.Context) (*applications.SignInStart, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	result, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).ReadSignInStart()
	if err != nil {
		return nil, err
	}
	if result.Outcome != applications.OutcomePage || result.State == nil {
		return nil, fmt.Errorf("sign-in start: %s %s", result.Outcome, result.Reason)
	}
	return result.State, nil
}

// launchSetupStep starts the Panel's --setup mode in the person's own
// session, detached from the caller.
func launchSetupStep() error {
	self, err := panelExecutable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "--setup")
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// runSetupStep is the --setup mode: one run of the step with the native
// question, then exit. One step runs per session. Its failure is one
// notice, never an error box at each sign-in.
// setupStepClaim is the session's one-step claim the run takes; a test
// replaces it so no run reaches the account's installed runtime.
var setupStepClaim = claimSetupStep

// The step run's Panel and the owners of its notices; a test replaces them
// so no run reaches the account's installed runtime or the screen.
var (
	newStepPanel        = func() *servicePanel { return new(servicePanel) }
	setupStepNotify     = stepNotify
	stepPresenterLaunch = launchPresenter
)

// runSetupStep runs one step. The core installer's Finish leaves setup
// choices for an explicit action. Its caller opens the Panel even when an
// earlier step stopped, failed to start, or already runs in another process.
func runSetupStep(ctx context.Context, question *setupQuestionSession, requester *setup.StepRequester, finish bool, update ...bool) (open bool, err error) {
	release, acquired, err := setupStepClaim()
	if err != nil {
		return false, err
	}
	if !acquired {
		return finish, nil
	}
	defer release()
	p := newStepPanel()
	step, err := p.setupStep(ctx, question.ask, requester)
	step.Finish = finish
	step.Update = finish && len(update) != 0 && update[0]
	if err != nil {
		return finish, setupStepNotify(context.Background(), setup.StepNotice{Title: "Couldn't finish setup", Body: "Setup couldn't start. Open Models and choose Set up.", Tag: "setup"})
	}
	step.Owners.ApprovalOccurrence = func() string { return question.occurrence }
	step.Owners.Notify = presenterFirst(stepPresenterLaunch, setupStepNotify)
	step.Owners.Failure = stepFailureNotice
	step.Owners.Record = p.recordStepStopped
	outcome, err := step.RunAndReport(context.Background())
	drain, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p.log.close(drain)
	return finish && outcome.FinishOpensPanel(err), err
}

// presenterFirst starts the background presenter once before the first
// notice, so the first session of a per-machine install shows progress and
// Ready. A running presenter keeps its claim and the new one exits. It
// writes no sign-in entry.
func presenterFirst(start func() error, notify func(context.Context, setup.StepNotice) error) func(context.Context, setup.StepNotice) error {
	var once sync.Once
	return func(ctx context.Context, n setup.StepNotice) error {
		once.Do(func() {
			if err := start(); err != nil {
				slog.Warn("start the background presenter failed", "component", "start the background presenter", "cause", err)
			}
		})
		return notify(ctx, n)
	}
}

// resumeSetupStep starts the step again when approved work is unfinished:
// the background presenter calls it at sign-in.
func resumeSetupStep(ctx context.Context, launch func() error) error {
	journal, err := setup.DefaultStepJournal()
	if err != nil {
		return err
	}
	pending, err := (setup.SetupStep{JournalPath: journal}).Pending(ctx)
	if err != nil || !pending {
		return err
	}
	return launch()
}

// setupStepRow is the row of the established setup (VISION L1339): the
// model, sign-in start and the chat default in one caption, and Set up or
// Change, which starts the same step. It shows state on arrival. It sits in
// the Models page's Used by your apps (decisions/P-J1a.md, Models page).
var setupStepRow = `<div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="setup-step-label">Coding model and pictures for apps</span><span class="oa-row-caption" id="setup-step-caption">Checking…</span></div><div class="oa-row-control"><button id="setup-step-action" type="button">Set up</button></div>` + oaStatusLine("setup-step-status", false) + `</div>`

// setupStepSection is the Settings row of the established setup: the same
// label and caption, and a link to Models, where Set up and Change are.
var setupStepSection = `<section id="setup-step" class="oa-group"><h2>Models for apps</h2><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="setup-step-label">Coding model and pictures for apps</span><span class="oa-row-caption" id="setup-step-caption">Checking…</span></div><div class="oa-row-control"><a id="setup-step-models" href="/inference">Open Models</a></div>` + oaStatusLine("setup-step-status", false) + `</div></section>`

// setupStepRead reads /setup/step into the row's label and caption; it
// needs the page's call and el.
const setupStepRead = `
async function setupStepLoad(){try{const v=await call('/setup/step');if(!v||!v.action)console.warn('Setup: the step answer names no action');el('setup-step-label').textContent=v&&v.label||'Coding model and pictures for apps';el('setup-step-caption').textContent=String(v&&v.model||'No model chosen yet').replace(/[.]$/,'');if(el('setup-step-action'))el('setup-step-action').textContent=v&&v.action||'Set up';
// On Models the row shows only until the first setup ran; after it, the
// default choosers below say the same.
if(el('setup-step-wrap'))el('setup-step-wrap').hidden=!!(v&&v.action&&v.action!=='Set up');oaSetStatus('setup-step-status','idle','')}catch(e){oaShowError('setup-step-status',e)}}
var setupStepReady=setupStepLoad();
`

// setupStepScript reads /setup/step on arrival and starts the step on
// click (the Models page).
const setupStepScript = setupStepRead + `el('setup-step-action').onclick=async()=>{try{const r=await call('/setup/step',{});oaSetStatus('setup-step-status','ok',r.message)}catch(e){oaShowError('setup-step-status',e)}};
`

// setupStepLinkScript reads the row on arrival and points its link at the
// Models page's Used by your apps (Settings).
const setupStepLinkScript = setupStepRead + `el('setup-step-models').href='/inference?k='+encodeURIComponent(key||'')+'#selection-section';
`
