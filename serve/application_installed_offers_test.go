package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// An installed engine package's models.json gives Download rows before the
// package has a registration (ruling AK). The person's click plans the offer
// with a token bound to the product, path and file SHA-256, and the
// reservation repeats the installed-file proof: changed bytes refuse with
// offer_changed. A declared offer of the same model and engine replaces the
// package's row.
func TestInstalledPackageOffersShowAndReserveBeforeRegistration(t *testing.T) {
	// The package builder derives the same component code (build_engine.py
	// engine_component, Python's uuid.uuid5).
	if got := product.EngineComponent("53F20088-975F-4F6E-8ACA-33AD0DDB853D", "offers", "0.9.0"); got != "{1E79FB48-131B-56B0-B733-9055AB63E0BB}" {
		t.Fatalf("offers component code %s", got)
	}
	if got := product.EngineComponent("53F20088-975F-4F6E-8ACA-33AD0DDB853D", "program", "0.9.0"); got != "{8BE6EF68-CF3A-589C-AB20-0650A72D3205}" {
		t.Fatalf("program component code %s", got)
	}
	ctx := t.Context()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	// A kept provider that has declared no offers yet.
	_, holder := fixtureKeptOfferHolder(t, d, "kept-model-provider")
	p := &runtimeProviders{disabledPath: filepath.Join(state, "disabled.json"), hostBindings: &runtimeHostBindings{}}
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	p.readyRegistrationDirectory.Store(d)
	d.hostBindingOwner.Store(p)

	path := filepath.Join(t.TempDir(), "engines", "pytorch", "offers", "0.9.0", "models.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(title string) {
		offers := registration.ModelOffers{Offers: []registration.ModelOffer{fixtureProviderOffer(title, "https://example.invalid/fixture")}}
		if err := os.WriteFile(path, registration.EncodeModelOffers(&offers), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("Installed model")
	const productCode = "{11111111-2222-3333-4444-555555555555}"
	saved := installedEngineOffers
	installedEngineOffers = func(context.Context) ([]product.EngineOffersFile, error) {
		return []product.EngineOffersFile{{Engine: "pytorch", Product: productCode, Path: path}}, nil
	}
	t.Cleanup(func() { installedEngineOffers = saved })

	caller := modelOfferCaller{subject: rights.Subject{Account: "owner", Program: registration1459Program("panel.exe")}, pid: 7, birth: 42}
	page := d.listModelOffers(ctx, caller, "")
	want := applications.ModelOfferRow{Provider: "pytorch", Model: "offered-model", Engine: "fixture-engine", Title: "Installed model", TotalSize: 128}
	if page.Outcome != applications.OutcomePage || len(page.Rows) != 1 || page.Rows[0] != want {
		t.Fatalf("installed package rows: %+v", page)
	}
	plan := d.readModelOfferPlan(ctx, caller, "pytorch", "offered-model", "fixture-engine", ctx.Err)
	retained := d.offerPlans[plan.Token]
	if plan.Outcome != applications.OutcomePage || plan.Offer == nil || retained.product != productCode || retained.path != path || retained.revision == "" {
		t.Fatalf("installed offer plan: %+v, retained %+v", plan, retained)
	}
	reserve := func(token, key string) (job.SetAcceptance, []job.Submission) {
		var admitted []job.Submission
		got := d.reserveModelOffer(ctx, caller, token, key, ctx.Err, func(files []job.Submission) job.SetAcceptance {
			admitted = files
			if files == nil {
				return offerReservationChanged()
			}
			return job.SetAcceptance{Outcome: job.AcceptanceOutcomeAccepted, Receipts: []job.Receipt{{OperationID: "fixture-work"}}}
		})
		return got, admitted
	}
	got, files := reserve(plan.Token, "click")
	if got.Outcome != job.AcceptanceOutcomeAccepted || len(files) != 1 {
		t.Fatalf("installed offer reservation: %+v with %d files", got, len(files))
	}
	spec, err := request.Decode(files[0].Spec)
	if err != nil || spec.Artifact != plan.Offer.Files[0].Artifact || len(spec.Sources) != 1 || spec.Sources[0] != plan.Offer.Files[0].Sources[0] {
		t.Fatalf("Job typed pins: %+v, %v", spec, err)
	}

	next := d.readModelOfferPlan(ctx, caller, "pytorch", "offered-model", "fixture-engine", ctx.Err)
	if next.Outcome != applications.OutcomePage || next.Token == plan.Token {
		t.Fatalf("second plan: %+v", next)
	}
	write("Changed model")
	if got, files := reserve(next.Token, "second-click"); got.Reason != "offer_changed" || files != nil {
		t.Fatalf("a changed models.json reached Job: %+v with %d files", got, len(files))
	}

	fixtureSaveOffer(t, d, holder, "Declared model")
	page = d.listModelOffers(ctx, caller, "")
	if page.Outcome != applications.OutcomePage || len(page.Rows) != 1 || page.Rows[0].Provider != "kept-model-provider" {
		t.Fatalf("the declared offer did not replace the package's row: %+v", page)
	}
}
