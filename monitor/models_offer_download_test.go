package main

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	operators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

func TestLibraryDownloadPreferenceUsesTheChosenProvider(t *testing.T) {
	portable := libraryOffer{Host: "lemonade-image", Model: "user.Z-Image-Turbo", Engine: "sdcpp"}
	standalone := libraryOffer{Host: "modelhost", Model: "z-image-turbo", Engine: "sdcpp"}
	optimized := libraryOffer{Host: product.DiffusersModelsHost, Model: "z-image-turbo", Engine: "pytorch"}
	offers := []libraryOffer{standalone, optimized, portable}
	for _, test := range []struct {
		provider string
		want     *libraryOffer
	}{
		{"lemonade-image", &portable},
		{product.Diffusers, &optimized},
		{"example-image", nil},
		{"", nil},
	} {
		if got := libraryPreferredOffer(offers, test.provider); !reflect.DeepEqual(got, test.want) {
			t.Errorf("chosen provider %q: got %+v, want %+v", test.provider, got, test.want)
		}
	}
	ambiguous := append(offers, libraryOffer{Host: "lemonade-image", Model: portable.Model, Engine: "alternate"})
	if got := libraryPreferredOffer(ambiguous, "lemonade-image"); got != nil {
		t.Fatalf("an ambiguous backend became the primary download: %+v", got)
	}
}

// Ruling AP 1: the Models page lists Download rows only from the runtime's
// paged list read. A stale cursor restarts the reading, rows join the model they
// name, a model the PC lacks gets its own row, and Family.offered adds none.
func TestModelsLibraryListsDownloadRowsFromTheListRead(t *testing.T) {
	catalog := rclient.ModelsSnapshot{Models: []rclient.Family{{
		Family: "flux.2-klein-4b", Title: "FLUX.2 Klein 4B", Names: []rclient.Alias{{Name: "flux.2-klein-4b", HeldIn: []string{"models"}}},
		Offered: []rclient.ModelEngine{{Host: "router-only", Model: "flux.2-klein-4b", Engine: "router-only", Profiles: []string{"image"}, Source: "offer"}},
	}}}
	useLibrary(t, catalog, nil, &libraryInventory{page: content.InventoryPage{Outcome: content.InventoryOutcomePage, Complete: true}})
	klein := applications.ModelOfferRow{Provider: "pytorch", Model: "flux.2-klein-4b", Engine: "pytorch", Title: "FLUX.2 Klein 4B", TotalSize: 9}
	qwen := applications.ModelOfferRow{Provider: "lemonade", Model: "qwen3-4b", Engine: "llamacpp", Title: "Qwen3 4B", TotalSize: 7}
	door := &offerDoorFake{pages: []applications.ModelOfferPage{
		{Outcome: applications.OutcomeStale, Reason: "cursor", Rows: []applications.ModelOfferRow{}},
		{Outcome: applications.OutcomePage, Cursor: "next", Rows: []applications.ModelOfferRow{klein}},
		{Outcome: applications.OutcomePage, Rows: []applications.ModelOfferRow{qwen}},
	}}
	useOfferDoor(t, door)
	view := readLibrary(t)
	if !reflect.DeepEqual(door.calls, []string{"list ", "list ", "list next"}) {
		t.Fatalf("list calls %v", door.calls)
	}
	if len(view.Models) != 2 {
		t.Fatalf("models %+v", view.Models)
	}
	if m := view.Models[0]; m.Key != "flux.2-klein-4b" || !reflect.DeepEqual(m.Offers, []libraryOffer{{Host: "pytorch", Model: "flux.2-klein-4b", Engine: "pytorch", Size: 9}}) {
		t.Fatalf("held model rows %+v", m)
	}
	if m := view.Models[1]; m.Key != "qwen3-4b" || m.Title != "Qwen3 4B" || m.Ready || len(m.Objects) != 0 ||
		!reflect.DeepEqual(m.Offers, []libraryOffer{{Host: "lemonade", Model: "qwen3-4b", Engine: "llamacpp", Size: 7}}) {
		t.Fatalf("offered-only model %+v", m)
	}
	door.pages, door.calls = []applications.ModelOfferPage{{Outcome: applications.OutcomeUnavailable, Reason: "offers:unavailable", Rows: []applications.ModelOfferRow{}}}, nil
	if view := readLibrary(t); len(view.Models) != 1 || len(view.Models[0].Offers) != 0 {
		t.Fatalf("an unavailable list showed rows: %+v", view.Models)
	}
}

// useOfferDoor answers the Panel's offer reads from door for one test.
func useOfferDoor(t *testing.T, door offerDownloadOperator) {
	t.Helper()
	previous := offerDownloadDoor
	offerDownloadDoor = func(context.Context) (offerDownloadOperator, error) { return door, nil }
	t.Cleanup(func() { offerDownloadDoor = previous })
}

type offerDoorFake struct {
	calls []string
	pages []applications.ModelOfferPage
	plan  applications.ModelOfferDownloadPlan
	reply job.SetAcceptance
	token string
	key   string
}

func (f *offerDoorFake) ListModelOffers(cursor string) (applications.ModelOfferPage, error) {
	f.calls = append(f.calls, "list "+cursor)
	if len(f.pages) == 0 {
		return applications.ModelOfferPage{Outcome: applications.OutcomePage, Rows: []applications.ModelOfferRow{}}, nil
	}
	page := f.pages[0]
	if len(f.pages) > 1 {
		f.pages = f.pages[1:]
	}
	return page, nil
}

func (f *offerDoorFake) ReadModelOffer(provider, model, engine string) (applications.ModelOfferDownloadPlan, error) {
	f.calls = append(f.calls, "read "+provider+" "+model+" "+engine)
	return f.plan, nil
}

func (f *offerDoorFake) ReserveOfferDownload(plan, key string) (job.SetAcceptance, error) {
	f.calls = append(f.calls, "reserve")
	f.token, f.key = plan, key
	return f.reply, nil
}

// Rulings AH and AL: one click reads the exact offer, then reserves it by
// its plan token with a fresh key. A changed offer is reported so the page
// reads the rows again; a read without a plan reserves nothing.
func TestOfferDownloadClickReadsThenReserves(t *testing.T) {
	total := int64(1234)
	token := "plan-token-0123456789abcdef0123456789abcdef0123"
	offer := libraryOffer{Host: "pytorch", Model: "flux.2-klein-4b", Engine: "pytorch"}
	door := &offerDoorFake{
		plan:  applications.ModelOfferDownloadPlan{Outcome: applications.OutcomePage, Token: token, TotalSize: &total, Offer: &registration.ModelOffer{Files: make([]registration.OfferFile, 2)}},
		reply: job.SetAcceptance{Outcome: job.AcceptanceOutcomeAccepted, Receipts: []job.Receipt{{OperationID: "op"}}},
	}
	got := reserveOfferDownload(door, offer, noDownloads)
	if got.Outcome != "started" || got.Size != total || got.Files != 2 ||
		!reflect.DeepEqual(door.calls, []string{"read pytorch flux.2-klein-4b pytorch", "reserve"}) || door.token != token || door.key == "" {
		t.Fatalf("click %+v calls %v token %q key %q", got, door.calls, door.token, door.key)
	}
	first := door.key
	door.calls = nil
	door.reply = job.SetAcceptance{Outcome: job.AcceptanceOutcomeInvalid, Reason: "offer_changed"}
	if got := reserveOfferDownload(door, offer, noDownloads); got.Outcome != "changed" || door.key == first {
		t.Fatalf("changed offer %+v, key reused %v", got, door.key == first)
	}
	door.calls = nil
	door.plan = applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnknown, Reason: "offer"}
	if got := reserveOfferDownload(door, offer, noDownloads); got.Outcome != "changed" || len(door.calls) != 1 {
		t.Fatalf("missing offer %+v calls %v", got, door.calls)
	}
}

// On get, Setup installs the catalog engine package that lists the offer's
// engine ID through the one install command.
func TestOfferEngineInstallRunsEngineInstallForTheCatalogPackage(t *testing.T) {
	var ran [][]string
	p := &servicePanel{modelHostOA: func(_ context.Context, args ...string) ([]byte, error) {
		ran = append(ran, args)
		return nil, nil
	}}
	p.installOfferEngine(t.Context(), "sdcpp")
	p.installOfferEngine(t.Context(), "no-such-engine")
	name, _, err := product.CatalogEngineForID("sdcpp")
	if err != nil {
		t.Skipf("no catalog package lists sdcpp on this platform: %v", err)
	}
	if len(ran) != 1 || !slices.Equal(ran[0], []string{"engine", "install", name}) {
		t.Fatalf("ran %q, want one engine install of %s", ran, name)
	}
}

// A package already installing is not installed a second time at once.
func TestOfferEngineInstallRunsOnePerPackage(t *testing.T) {
	name, _, err := product.CatalogEngineForID("sdcpp")
	if err != nil {
		t.Skipf("no catalog package lists sdcpp on this platform: %v", err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	calls := 0
	p := &servicePanel{modelHostOA: func(ctx context.Context, args ...string) ([]byte, error) {
		calls++
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	}}
	done := make(chan struct{})
	go func() { p.installOfferEngine(t.Context(), "sdcpp"); close(done) }()
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal("the first install did not start")
	}
	p.installOfferEngine(t.Context(), "sdcpp")
	close(release)
	<-done
	if calls != 1 {
		t.Fatalf("%s installed %d times at once", name, calls)
	}
}

// noDownloads is a download list with nothing running.
func noDownloads() map[string]bool { return nil }

// A download of the offer's file that Setup, the command line or another
// window started marks the model's row as downloading, and the person's
// press joins it: the click reads the offer and reserves no second job.
func TestARunningDownloadIsTheOffersDownload(t *testing.T) {
	total := int64(1234)
	digest := "sha256:" + strings.Repeat("ab", 32)
	offer := libraryOffer{Host: "modelhost", Model: "Qwen4-35B-A3B", Engine: "llamacpp"}
	door := &offerDoorFake{plan: applications.ModelOfferDownloadPlan{Outcome: applications.OutcomePage, Token: "plan", TotalSize: &total,
		Offer: &registration.ModelOffer{Files: []registration.OfferFile{{Role: "weights", Artifact: request.Artifact{Digest: digest, Size: total}}}}}}
	work := &runningDownloads{rows: []operators.DownloadRow{
		{Head: "op-setup", State: job.WorkStateRunning, Label: "Qwen4-35B-A3B.gguf"},
		{Head: "op-old", State: job.WorkStateFailed},
	}, details: map[string]operators.DownloadDetails{
		"op-setup": {Head: "op-setup", Digest: digest},
		"op-old":   {Head: "op-old", Digest: "sha256:" + strings.Repeat("cd", 32)},
	}}
	fetching := inFlightDigests(t.Context(), work)
	if !fetching[digest] || len(fetching) != 1 {
		t.Fatalf("running downloads %v", fetching)
	}
	models := []libraryModel{{Key: "qwen4", Offers: []libraryOffer{offer}}, {Key: "ready", Ready: true, Offers: []libraryOffer{offer}}}
	markLibraryDownloads(t.Context(), door, fetching, models)
	if !models[0].Downloading || models[1].Downloading {
		t.Fatalf("marked %+v", models)
	}
	door.calls = nil
	got := reserveOfferDownload(door, offer, func() map[string]bool { return fetching })
	if got.Outcome != "started" || got.Size != total || slices.Contains(door.calls, "reserve") {
		t.Fatalf("click %+v calls %v", got, door.calls)
	}
}

// runningDownloads lists rows as the download service lists them.
type runningDownloads struct {
	downloadWork
	rows    []operators.DownloadRow
	details map[string]operators.DownloadDetails
}

func (r *runningDownloads) ReadDownloadDetails(_ context.Context, heads []string) (operators.DownloadDetailsPage, error) {
	page := operators.DownloadDetailsPage{Outcome: job.InventoryOutcomePage, Details: []operators.DownloadDetails{}}
	for _, head := range heads {
		if d, ok := r.details[head]; ok {
			page.Details = append(page.Details, d)
		}
	}
	return page, nil
}

func (r *runningDownloads) ListDownloads(context.Context, string, int64) (operators.DownloadPage, error) {
	return operators.DownloadPage{Outcome: job.InventoryOutcomePage, Rows: r.rows, Complete: true}, nil
}
