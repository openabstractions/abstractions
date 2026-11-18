package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// A model the PC lacks has one download choice per engine that offers it.
// The rows come only from the runtime's one Download list read on the bound
// Panel service (ruling AP 1); Family.offered stays Router's relation. The
// person's click reads the exact pinned offer through the same service (AH)
// and then reserves its download by the returned plan (AL, AM). The Panel
// passes no URL, path or file list. Download fetches the planned pins and
// keeps a copy in the download archive when one is set (m-1).

// libraryOffer is one engine that offers a model, as one Download row.
type libraryOffer struct {
	Host   string `json:"modelHost"`
	Model  string `json:"model"`
	Engine string `json:"engine"`
	Size   int64  `json:"size,omitempty"`
}

func (p *servicePanel) preferLibraryDownloads(models []libraryModel) {
	if !slices.ContainsFunc(models, func(m libraryModel) bool { return !m.Ready && len(m.Offers) > 1 }) {
		return
	}
	journal, err := p.setupJournalForPanel()
	if err != nil {
		return
	}
	catalog := journal.Catalog()
	choice := setupCatalogPictureChoice(catalog, setupOffered(catalog))
	for i := range models {
		m := &models[i]
		if !m.Ready && len(m.Offers) > 1 {
			m.PreferredOffer = libraryPreferredOffer(m.Offers, choice.Host)
		}
	}
}

func libraryPreferredOffer(offers []libraryOffer, provider string) *libraryOffer {
	if provider == "" {
		return nil
	}
	var preferred *libraryOffer
	for i := range offers {
		offer := &offers[i]
		if host := product.SetupModelsHost(provider); offer.Host != provider && (host == "" || offer.Host != host) {
			continue
		}
		if preferred != nil {
			return nil
		}
		preferred = offer
	}
	return preferred
}

// offerDownloadOperator is the runtime's person door for offers; a test
// replaces offerDownloadDoor.
type offerDownloadOperator interface {
	ListModelOffers(cursor string) (applications.ModelOfferPage, error)
	ReadModelOffer(provider, model, engine string) (applications.ModelOfferDownloadPlan, error)
	ReserveOfferDownload(plan, key string) (job.SetAcceptance, error)
}

// A reading restarts from its first page after a gap (ruling AO) at most
// this many times, and reads at most this many pages.
const (
	offerListRestarts = 2
	offerListPages    = 1024
)

// readLibraryOffers is every Download row the runtime lists for this Panel.
// A stale cursor starts the reading again from the first page. Any other answer
// shows no rows and writes a log line.
func readLibraryOffers(ctx context.Context) []applications.ModelOfferRow {
	door, err := offerDownloadDoor(ctx)
	if err != nil {
		slog.Warn("the Download rows could not be read: {cause}", "component", "models", "cause", err)
		return nil
	}
	var rows []applications.ModelOfferRow
	cursor := ""
	for restarts, pages := 0, 0; ; {
		page, err := door.ListModelOffers(cursor)
		if err != nil {
			slog.Warn("the Download rows could not be read: {cause}", "component", "models", "cause", err)
			return nil
		}
		if page.Outcome == applications.OutcomeStale && restarts < offerListRestarts {
			restarts++
			rows, cursor = nil, ""
			continue
		}
		if page.Outcome != applications.OutcomePage {
			slog.Info("the runtime listed no Download rows: {outcome} {reason}", "component", "models", "outcome", page.Outcome, "reason", page.Reason)
			return nil
		}
		rows = append(rows, page.Rows...)
		pages++
		if page.Cursor == "" {
			return rows
		}
		if page.Cursor == cursor || len(page.Rows) == 0 || pages >= offerListPages {
			slog.Warn("the runtime's Download list did not end after {pages} pages", "component", "models", "pages", pages)
			return nil
		}
		cursor = page.Cursor
	}
}

var offerDownloadDoor = func(ctx context.Context) (offerDownloadOperator, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsOperatorClient(panelApplicationsTransport(binding.Transport()).WithContext(ctx)), nil
}

// offerDownloadReply is the page's answer. Outcome is started, changed
// (the offer changed; the page reads the rows again), refused or
// unavailable. Size is the offer's total bytes once it was read.
type offerDownloadReply struct {
	Outcome string `json:"outcome"`
	Size    int64  `json:"size,omitempty"`
	Files   int    `json:"files,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

func (p *servicePanel) inferenceOfferDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var offer libraryOffer
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&offer); err != nil ||
		!rightsText(offer.Host, 128) || !rightsText(offer.Model, 256) || !rightsText(offer.Engine, 64) {
		http.Error(w, "invalid offer", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	door, err := offerDownloadDoor(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	reply := reserveOfferDownload(door, offer, func() map[string]bool { return inFlightDigests(ctx, p.downloadWork()) })
	if reply.Outcome == "started" {
		// The install outlives the click's reply and keeps the caller's
		// deadline, when it has one.
		install, stop := context.WithoutCancel(ctx), context.CancelFunc(func() {})
		if deadline, ok := ctx.Deadline(); ok {
			install, stop = context.WithDeadline(install, deadline)
		}
		go func() {
			defer stop()
			p.installOfferEngine(install, offer.Engine)
		}()
	}
	panelJSON(w, reply)
}

// offerEngineInstalls are the engine packages installing now, by name: one
// install per package at a time.
var offerEngineInstalls sync.Map

// installOfferEngine installs the catalog engine package that provides an
// offer's engine, as every install runs: openabstractions engine install
// <package>. An engine no catalog package lists installs nothing; the
// install keeps a package already installed.
func (p *servicePanel) installOfferEngine(ctx context.Context, engineID string) {
	name, _, err := product.CatalogEngineForID(engineID)
	if err != nil {
		slog.Warn("no engine package to install for {engine_i_d}: {cause}", "component", "models", "engine_i_d", engineID, "cause", err)
		return
	}
	if _, running := offerEngineInstalls.LoadOrStore(name, true); running {
		slog.Info("the engine package {app} for {engine_i_d} is already installing", "component", "models", "app", name, "engine_i_d", engineID)
		return
	}
	defer offerEngineInstalls.Delete(name)
	if _, err := p.modelHostOpenAbstractions(ctx, "engine", "install", name); err != nil {
		slog.Warn("the engine package {app} for {engine_i_d} did not install: {cause}", "component", "models", "app", name, "engine_i_d", engineID, "cause", err)
		return
	}
	slog.Info("the engine package {app} for {engine_i_d} is installed", "component", "models", "app", name, "engine_i_d", engineID)
}

// reserveOfferDownload runs the person's one click: the exact read, then
// the reservation with a fresh key for this click. An offer one of whose
// files a download already fetches, started by Setup, the command line or
// another window, is that download: the click answers started and reserves
// nothing.
func reserveOfferDownload(door offerDownloadOperator, offer libraryOffer, fetching func() map[string]bool) offerDownloadReply {
	plan, err := door.ReadModelOffer(offer.Host, offer.Model, offer.Engine)
	if err != nil {
		slog.Warn("the {engine} offer of {model} could not be read: {cause}", "component", "models", "engine", offer.Engine, "model", offer.Model, "cause", err)
		return offerDownloadReply{Outcome: "unavailable", Reason: err.Error()}
	}
	switch plan.Outcome {
	case applications.OutcomePage:
	case applications.OutcomeUnknown:
		return offerDownloadReply{Outcome: "changed", Reason: plan.Reason}
	case applications.OutcomeForbidden:
		return offerDownloadReply{Outcome: "refused", Reason: plan.Reason}
	default:
		return offerDownloadReply{Outcome: "unavailable", Reason: plan.Reason}
	}
	reply := offerDownloadReply{Outcome: "unavailable"}
	if plan.TotalSize != nil {
		reply.Size = *plan.TotalSize
	}
	if plan.Offer != nil {
		reply.Files = len(plan.Offer.Files)
	}
	if plan.Offer != nil && offerFetching(*plan.Offer, fetching()) {
		slog.Info("the {engine} offer of {model} is downloading already; the click joins that download", "component", "models", "engine", offer.Engine, "model", offer.Model)
		reply.Outcome = "started"
		return reply
	}
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		reply.Reason = err.Error()
		return reply
	}
	accepted, err := door.ReserveOfferDownload(plan.Token, key)
	if err != nil {
		slog.Warn("the {engine} download of {model} could not be reserved: {cause}", "component", "models", "engine", offer.Engine, "model", offer.Model, "cause", err)
		reply.Reason = err.Error()
		return reply
	}
	reply.Reason = accepted.Reason
	switch {
	case accepted.Outcome == job.AcceptanceOutcomeAccepted:
		reply.Outcome = "started"
	case accepted.Outcome == job.AcceptanceOutcomeInvalid && accepted.Reason == "offer_changed":
		reply.Outcome = "changed"
	case accepted.Outcome == job.AcceptanceOutcomeForbidden:
		reply.Outcome = "refused"
	}
	return reply
}

// downloadWork is the panel's download service.
func (p *servicePanel) downloadWork() downloadWork {
	if p.downloads != nil {
		return p.downloads
	}
	return machineDownloads{}
}

// inFlightDownloadPages bounds one reading of the download list.
const inFlightDownloadPages = 16

// inFlightDigests are the digests of the downloads that are still
// fetching, whoever started them. A list that cannot be read gives none,
// with one log line.
func inFlightDigests(ctx context.Context, work downloadWork) map[string]bool {
	out := map[string]bool{}
	cursor := ""
	for pages := 0; pages < inFlightDownloadPages; pages++ {
		page, err := work.ListDownloads(ctx, cursor, 200)
		if err == nil && page.Outcome != job.InventoryOutcomePage {
			err = errors.New(page.Outcome.String())
		}
		if err != nil {
			slog.Warn("the running downloads could not be read: {cause}", "component", "models", "cause", err)
			return out
		}
		var heads []string
		for _, row := range page.Rows {
			state, _ := row.State.WireName()
			if !row.Complete && !row.CancellationRequested && state != "complete" && state != "failed" && state != "cancelled" {
				heads = append(heads, row.Head)
			}
		}
		for _, d := range readDownloadDetails(ctx, work, heads) {
			if d.Digest != "" {
				out[d.Digest] = true
			}
		}
		if page.Complete || page.Next == "" || page.Next == cursor {
			return out
		}
		cursor = page.Next
	}
	return out
}

// offerFetching reports an offer one of whose files a running download
// fetches.
func offerFetching(offer registration.ModelOffer, fetching map[string]bool) bool {
	for _, file := range offer.Files {
		if fetching[file.Artifact.Digest] {
			return true
		}
	}
	return false
}

// markLibraryDownloads marks each model that is not ready and one of whose
// offers a running download fetches, so its row shows the download as the
// person's own click leaves it.
func markLibraryDownloads(ctx context.Context, door offerDownloadOperator, fetching map[string]bool, models []libraryModel) {
	if len(fetching) == 0 || door == nil {
		return
	}
	for i := range models {
		m := &models[i]
		if m.Ready {
			continue
		}
		for _, offer := range m.Offers {
			if ctx.Err() != nil {
				return
			}
			plan, err := door.ReadModelOffer(offer.Host, offer.Model, offer.Engine)
			if err == nil && plan.Outcome == applications.OutcomePage && plan.Offer != nil && offerFetching(*plan.Offer, fetching) {
				m.Downloading = true
				break
			}
		}
	}
}
