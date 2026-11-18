package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The Setup page's facts beside its ticks (architect ruling 2026-11-09 in
// done/hp4-hp5-adopter-updates.md): which catalog rows this computer is
// offered, the engine OA chose for pictures, each installed package's size
// and folder, the picture and coding models with whether each is ready, and
// the coding app and its integration. The plan, its
// sizes and the install progress stay with /setup/plan and /setup/state.

type setupOverview struct {
	// Version is this release's version, for the OpenAbstractions row.
	Version string `json:"version,omitempty"`
	// Offered are the catalog choices this computer is offered
	// (setup.Catalog.Available); the page shows no row for another.
	Offered []setup.AppID `json:"offered"`
	// PictureEngine is the engine pictures run in on this computer, the one
	// a picture app's plan includes; "" when no picture app is offered.
	PictureEngine setup.AppID `json:"picture_engine,omitempty"`
	// Installed is each installed package by component: its size on disk
	// and its folder, as its install receipt records them.
	Installed map[string]setupInstalledPackage `json:"installed"`
	// PictureModels are PictureEngine's models, the recommended one first.
	PictureModels []setupPictureOffer `json:"picture_models"`
	// PictureNeededBy are the titles of the registered apps whose kept
	// manifest declares an image ModelNeed (setupDeclaredNeeds). With one,
	// the page ticks the recommended picture model on arrival.
	PictureNeededBy []string `json:"picture_needed_by"`
	// CodingModel is the coding model for chat apps.
	CodingModel setupChatModel `json:"coding_model"`
	// DesktopIntegration reports the desktop app and this release's action.
	DesktopIntegration setupDesktopIntegrationFacts `json:"desktop_integration"`
	// Fixes are the installed apps' adopter fix-ups (setup.Fixup): an app
	// whose fix is gone shows its sentence and Repair, never Installed.
	Fixes []setup.FixupStatus `json:"fixes"`
	// Engines are the engines OA ships or adopts that this computer has or
	// is offered, each under its upstream name with the capabilities it
	// serves for OA (architect ruling 2026-11-09, option c).
	Engines []setupEngine `json:"engines"`
	// Integrations are the apps and agents OA can add or connect, each with
	// its state button (setup_integrations.go).
	Integrations []setupIntegration `json:"integrations"`
	// Disk is the drive packages and models go on and its free space, when
	// Setup could read it. The page ticks no model on arrival that does not
	// fit, and the model's row says so.
	Disk *setupDisk `json:"disk,omitempty"`
	// CheckedEngine is the engine package whose declaration names a
	// readiness check (setup.CheckedEngine). Its row counts as installed
	// only once its provider registration is ready.
	CheckedEngine setupCheckedEngine `json:"checked_engine"`
}

// setupCheckedEngine names the checked engine by its choice ID, package
// component and title; all empty when no engine declares the check.
type setupCheckedEngine struct {
	ID        setup.AppID `json:"id"`
	Component string      `json:"component"`
	Title     string      `json:"title"`
}

func checkedEngineFacts() setupCheckedEngine {
	id, component, title := setup.CheckedEngine()
	return setupCheckedEngine{ID: id, Component: component, Title: title}
}

// setupEngine is one Engines row. Kind is "included" for the model host's
// llama.cpp, "provider" for an installed engine whose state the page shows
// without a tick, and "package" for a catalogue choice the page ticks. Ready
// is a provider's picture model in place. Adapter is the state of the
// engine's own installer (installer/engines): a missing one carries the
// sentence that names it and the release page "Get engine" opens.
type setupEngine struct {
	ID              setup.AppID             `json:"id"`
	Title           string                  `json:"title"`
	Caption         string                  `json:"caption"`
	Kind            string                  `json:"kind"`
	Ready           bool                    `json:"ready,omitempty"`
	CanRemove       bool                    `json:"can_remove,omitempty"`
	Adapter         *setup.FeatureStatus    `json:"adapter,omitempty"`
	ReadinessState  string                  `json:"readiness_state,omitempty"`
	ReadinessReason string                  `json:"readiness_reason,omitempty"`
	TurnOn          *registryProviderTurnOn `json:"turn_on,omitempty"`
}

var setupEngineAdapter = setup.EngineFeatureStatus

// engineAdapter is the engine's own installer's state, nil for an engine
// without one or when the read fails; a failed read is logged and the row
// shows without it.
func engineAdapter(id setup.AppID) *setup.FeatureStatus {
	if _, ok := setup.EngineInstallerOf(id); !ok {
		return nil
	}
	status, err := setupEngineAdapter(id)
	if err != nil {
		log.Printf("setup: reading the %s engine installer's program: %v", id, err)
		return nil
	}
	return &status
}

// modelHostEngineWords are the model host's upstream engine and what it
// serves for OA. A catalogue engine reads by its provider's title and words
// (through the choice's Host), so Setup and the Panel name
// each engine alike. A runtime it needs (the ROCm torch runtime) has no row;
// it is in the download line of what needs it. An engine without provider
// words shows under its catalogue title.
var modelHostEngineWords = [2]string{shippedEngineTitle(product.ModelHost), "Chat and embeddings"}

var setupInstalledEngineOverview = setup.InstalledEngineOverview

func setupOffered(catalog setup.Catalog) []setup.AppID {
	offered := []setup.AppID{}
	for _, choice := range catalog.Choices {
		if catalog.Available(choice.ID) {
			offered = append(offered, choice.ID)
		}
	}
	return offered
}

// setupCatalogPictureChoice is the engine shown under Chosen for this computer.
// The same catalogue choice also orders a model's offered downloads. Setup's
// ranked picture engines decide it; a catalogue without them falls back to
// the first choice that lists engines.
func setupCatalogPictureChoice(catalog setup.Catalog, offered []setup.AppID) setup.Choice {
	if engine := catalog.RankedPictureEngine(); engine != "" {
		for _, choice := range catalog.Choices {
			if choice.ID == engine && slices.Contains(offered, engine) {
				return choice
			}
		}
		return setup.Choice{}
	}
	for _, app := range catalog.Choices {
		if len(app.Engines) == 0 {
			continue
		}
		engine := catalog.PictureEngine(app.ID)
		if slices.Contains(offered, engine) {
			for _, choice := range catalog.Choices {
				if choice.ID == engine {
					return choice
				}
			}
		}
		break
	}
	return setup.Choice{}
}

// setupEngines lists the Engines rows: the model host's llama.cpp, then
// each offered catalogue engine or its installed core provider fallback.
func setupEngines(ctx context.Context, catalog setup.Catalog, journal setup.Journal, offered []setup.AppID) []setupEngine {
	engines := []setupEngine{{ID: "modelhost", Title: modelHostEngineWords[0], Caption: modelHostEngineWords[1], Kind: "included"}}
	for _, choice := range catalog.Choices {
		if choice.Application || choice.Host == "" {
			continue
		}
		title, caption := choice.Name(), ""
		if name, description, ok := product.EnginePresentation(choice.Host); ok {
			title, caption = name, description
		}
		if slices.Contains(offered, choice.ID) {
			engines = append(engines, setupEngine{
				ID: choice.ID, Title: title, Caption: caption, Kind: "package",
				CanRemove: setup.PictureEngineRemoval(choice.ID) != nil,
				Adapter:   engineAdapter(choice.ID),
			})
			continue
		}
		if installed, ready := setupInstalledEngineOverview(ctx, journal, choice.ID); installed {
			engines = append(engines, setupEngine{ID: choice.ID, Title: title, Caption: caption, Kind: "provider", Ready: ready, Adapter: engineAdapter(choice.ID)})
		}
	}
	// One order for listing and routing (architect ruling 2026-11-09):
	// llama.cpp for chat first, then the picture engines in the order image@1
	// asks them (product.EngineRank).
	rank := func(id setup.AppID) int {
		if id == "modelhost" {
			return product.EngineRank(product.ModelHost)
		}
		for _, choice := range catalog.Choices {
			if choice.ID == id {
				return product.EngineRank(choice.Host)
			}
		}
		return product.EngineRank("")
	}
	slices.SortStableFunc(engines, func(a, b setupEngine) int { return rank(a.ID) - rank(b.ID) })
	return engines
}

type setupInstalledPackage struct {
	Bytes  int64  `json:"bytes"`
	Folder string `json:"folder"`
}

type setupChatModel struct {
	setup.ModelPlan
	// Installed is whether the model is on this computer: Setup's own
	// download is verified, or the setup step set it up.
	Installed bool `json:"installed"`
	Archived  bool `json:"archived,omitempty"`
}

type setupDesktopIntegrationFacts struct {
	App    setup.AppID `json:"app,omitempty"`
	Coding bool        `json:"coding,omitempty"`
	// Installed is whether the official desktop program is present.
	Installed bool   `json:"installed"`
	Action    string `json:"action,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Blocked: Windows stopped the official installer, and Reason says how
	// to install again; Detail is the row's Technical details.
	Blocked bool   `json:"blocked,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// setupOverviewStep reads the setup step's journal; tests replace it.
var setupOverviewStep = func(p *servicePanel, ctx context.Context) setup.StepState { return p.readStepState(ctx) }

// desktopProgramPresent reports the declared official program in the
// account's local application data; tests replace it.
var desktopProgramPresent = officialProgramPresent

func officialProgramPresent(official setup.OfficialProgram) bool {
	local, err := layout.LocalAppData()
	if err != nil {
		return false
	}
	info, err := os.Stat(filepath.Join(local, filepath.FromSlash(official.LocalAppData)))
	return err == nil && info.Mode().IsRegular()
}

func (p *servicePanel) setupOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	journal, err := p.setupJournalForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	if err := setupFillImageDefault(ctx, journal); err != nil {
		log.Printf("setup: picture default: %v", err)
	}
	if err := setupFillVideoDefault(ctx); err != nil {
		log.Printf("setup: video default: %v", err)
	}
	panelJSON(w, p.readSetupOverview(ctx, journal))
}

// readSetupOverview gathers the overview. A fact Setup cannot read is left
// at its zero value and logged; the page then shows less, never an error.
func (p *servicePanel) readSetupOverview(ctx context.Context, journal setup.Journal) setupOverview {
	catalog := setupDeclaredCatalog(ctx, journal.Catalog())
	overview := setupOverview{Installed: map[string]setupInstalledPackage{}, PictureModels: []setupPictureOffer{}, PictureNeededBy: []string{}, Fixes: []setup.FixupStatus{}, CheckedEngine: checkedEngineFacts()}
	if version, err := setup.ReleaseVersion(); err == nil {
		overview.Version = version
	}
	if volume, free, err := setupInstallDisk(); err == nil {
		overview.Disk = &setupDisk{Volume: volume, FreeBytes: free}
	}
	overview.Offered = setupOffered(catalog)
	overview.PictureEngine = setupCatalogPictureChoice(catalog, overview.Offered).ID
	if installed, err := journal.InstalledVersions(ctx); err != nil {
		log.Printf("setup: installed versions: %v", err)
	} else {
		for id, artifact := range installed {
			if folder, bytes, err := setup.InstalledSize(artifact); err == nil {
				overview.Installed[id] = setupInstalledPackage{Bytes: bytes, Folder: folder}
			}
		}
	}
	if overview.PictureEngine != "" {
		if _, _, offers, err := setupPictureOffers(ctx, journal, overview.PictureEngine, nil); err != nil {
			log.Printf("setup: picture models: %v", err)
		} else {
			for i := range offers {
				offers[i].Archived = !offers[i].Prepared && setup.ArchiveHolds(offers[i].Downloads())
			}
			overview.PictureModels = append(overview.PictureModels, offers...)
		}
	}
	if titles, err := setupDeclaredNeeds(ctx, "image"); err != nil {
		log.Printf("setup: declared picture needs: %v", err)
	} else if titles != nil {
		overview.PictureNeededBy = titles
	}
	overview.Engines = setupEngines(ctx, catalog, journal, overview.Offered)
	overview.observeCatalogPictures(ctx, journal)
	overview.observeEngineRegistrationIntent(ctx, catalog)
	overview.CodingModel = p.setupCodingFacts(ctx, catalog)
	// A model the archive's listing does not hold lists the archive again in
	// the background, at most every ten minutes; this read waits for none.
	var wanted []setup.PinnedDownload
	for _, offer := range overview.PictureModels {
		if !offer.Prepared && !offer.Archived {
			wanted = append(wanted, offer.Downloads()...)
		}
	}
	if !overview.CodingModel.Installed && !overview.CodingModel.Archived {
		wanted = append(wanted, overview.CodingModel.Downloads()...)
	}
	setup.ArchiveLookFor(wanted)
	overview.DesktopIntegration = setupDesktopApp(catalog)
	overview.Integrations = setupIntegrations(ctx, overview.DesktopIntegration)
	if fixes, err := setupFixups(ctx, catalog); err != nil {
		log.Printf("setup: fix-ups: %v", err)
	} else {
		overview.Fixes = fixes
	}
	return overview
}

func (o *setupOverview) observeEngineRegistrationIntent(ctx context.Context, catalog setup.Catalog) {
	registry, err := panelMachine().ResolveRegistry(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err != nil {
		return
	}
	rows := registryTurnOnRows(list)
	readings := make(map[string]string, len(list.Declarations))
	for _, row := range list.Declarations {
		readings[row.Declaration.Name] = row.Why
	}
	names := map[setup.AppID]string{"modelhost": product.ModelHost}
	for _, choice := range catalog.Choices {
		if !choice.Application && choice.Host != "" {
			names[choice.ID] = choice.Host
		}
	}
	for i := range o.Engines {
		engine := &o.Engines[i]
		if engine.Adapter != nil && !engine.Adapter.Installed {
			continue
		}
		name := names[engine.ID]
		if target, ok := rows[name]; ok {
			engine.TurnOn = &target
			engine.ReadinessState, engine.ReadinessReason = "turned_off", "Turned off"
			engine.Ready = false
		} else if readings[name] == "registration:preparing" {
			engine.ReadinessState, engine.ReadinessReason = "preparing", "Preparing"
			engine.Ready = false
		} else if readings[name] == "approval:pending" {
			engine.ReadinessState, engine.ReadinessReason = "program_question", "Waiting for your answer"
			engine.Ready = false
		}
	}
}

// observeCatalogPictures keeps prepared files distinct from picture
// readiness on arrival. It does not change offer selection or staged files.
func (o *setupOverview) observeCatalogPictures(ctx context.Context, journal setup.Journal) {
	for i := range o.Engines {
		engine := &o.Engines[i]
		var feature setup.FeatureStatus
		if engine.Adapter != nil {
			feature = *engine.Adapter
		}
		observation := setup.ReadCatalogPicture(ctx, journal, engine.ID, feature)
		if !observation.Applies() {
			continue
		}
		engine.ReadinessState, engine.ReadinessReason = observation.State, observation.Reason
		if engine.Ready {
			// The fallback's prior Ready names preparation only.
			engine.Ready = false
			if engine.ReadinessState == "" {
				engine.ReadinessState = "could_not_check"
				engine.ReadinessReason = "The picture model's current readiness could not be verified."
			}
		}
		if engine.ID != o.PictureEngine {
			continue
		}
		for i := range o.PictureModels {
			model := &o.PictureModels[i]
			if !model.Prepared {
				continue
			}
			status := observation.ForModel(ctx, engine.ID, setup.ModelStatus{Plan: model.ModelPlan, ProviderConfigured: true})
			model.ReadinessState, model.ReadinessReason = status.ReadinessState, status.ReadinessReason
		}
	}
}

// setupCodingFacts is the coding model's row: ready when Setup's own
// download is verified or the setup step set it up and it was not removed
// from OA since, used by the apps the step gave it.
func (p *servicePanel) setupCodingFacts(ctx context.Context, catalog setup.Catalog) setupChatModel {
	step := setupOverviewStep(p, ctx)
	// A step that approved an earlier release's coding plan (Qwen3.6 on a
	// machine upgraded from 0.9.0) shows that plan until Qwen4 replaces it.
	model := setupChatModel{ModelPlan: setup.StepModelPlan(step, setup.CodingModelPlan())}
	if c, err := p.codingModelController(); err == nil && model.ID == setup.CodingModelPlan().ID {
		if status, err := c.Status(ctx); err == nil {
			model.Installed = len(status.Assets) > 0 && status.Assets[0].Phase == setup.Verified
		}
	}
	// The step's pick is this model when it approved this plan's download,
	// or served or adopted the model's own family; its title is display.
	sameModel := step.ModelPlanID == model.ID || (step.ModelPlanID == "" && step.Family != "" && strings.EqualFold(step.Family, model.Model))
	if step.Ready() && sameModel && !step.RemovedFromOA {
		model.Installed = true
	}
	model.Archived = !model.Installed && setup.ArchiveHolds(model.Downloads())
	return model
}
