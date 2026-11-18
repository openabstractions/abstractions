package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestModelOfferPlanBindsTheExactKeptRowAndCaller(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	_, holder := fixtureKeptOfferHolder(t, d, "kept-model-provider")
	fixtureSaveOffer(t, d, holder, "Current model")
	p := &runtimeProviders{disabledPath: filepath.Join(state, "disabled.json"), hostBindings: &runtimeHostBindings{}}
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	p.readyRegistrationDirectory.Store(d)
	d.hostBindingOwner.Store(p)
	caller := modelOfferCaller{subject: rights.Subject{Account: "owner", Program: registration1459Program("panel.exe")}, pid: 7, birth: 42}
	read := func(caller modelOfferCaller, recheck func() error) applications.ModelOfferDownloadPlan {
		return d.readModelOfferPlan(ctx, caller, "kept-model-provider", "offered-model", "fixture-engine", recheck)
	}
	first := read(caller, ctx.Err)
	if first.Outcome != applications.OutcomePage || first.Token == "" || first.TotalSize == nil || *first.TotalSize != 128 || first.Offer == nil {
		t.Fatalf("initial plan: %+v", first)
	}
	retained := d.offerPlans[first.Token]
	if retained.caller != caller || retained.identity != holder.Identity || retained.revision == "" || retained.position != 0 || retained.encoded == "" {
		t.Fatalf("plan did not retain the exact proof: %+v", retained)
	}
	again := read(caller, ctx.Err)
	if again.Token == "" || again.Token != first.Token {
		t.Fatalf("same current row and caller lost its plan: %+v", again)
	}
	newProcess := caller
	newProcess.birth++
	other := read(newProcess, ctx.Err)
	if other.Outcome != applications.OutcomePage || other.Token == "" || other.Token == first.Token {
		t.Fatalf("different Panel occurrence shares a token: %+v", other)
	}
	refused := read(caller, func() error { return errors.New("fixture caller disconnected") })
	if refused.Outcome != applications.OutcomeForbidden || refused.Token != "" || len(d.offerPlans) != 2 {
		t.Fatalf("failed peer recheck changed plan state: %+v", refused)
	}
	fixtureSaveOffer(t, d, holder, "Changed model")
	fixtureSaveOffer(t, d, holder, "Current model")
	if _, exists := d.offerPlans[first.Token]; exists {
		t.Fatal("an intermediate declaration let identical restored bytes revive an old token")
	}
	replacement := read(caller, ctx.Err)
	if replacement.Outcome != applications.OutcomePage || replacement.Token == "" || replacement.Token == first.Token || replacement.Offer == nil || replacement.Offer.Title != "Current model" {
		t.Fatalf("current exact retained row: %+v", replacement)
	}
	missing := d.readModelOfferPlan(ctx, caller, "kept-model-provider", "different-model", "fixture-engine", ctx.Err)
	if missing.Outcome != applications.OutcomeUnknown || missing.Token != "" || missing.Offer != nil || missing.TotalSize != nil {
		t.Fatalf("unknown model returned plan data: %+v", missing)
	}
}

func TestOfferReservationPreparesOnlyOneExactKeptSet(t *testing.T) {
	// Bound the fixture's coordination if the reservation does not reach Job.
	const fixtureBudget = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), fixtureBudget)
	defer cancel()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	_, holder := fixtureKeptOfferHolder(t, d, "kept-model-provider")
	fixtureSaveOffer(t, d, holder, "Current model")
	p := &runtimeProviders{disabledPath: filepath.Join(state, "disabled.json"), hostBindings: &runtimeHostBindings{}}
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	p.readyRegistrationDirectory.Store(d)
	d.hostBindingOwner.Store(p)
	caller := modelOfferCaller{subject: rights.Subject{Account: "owner", Program: registration1459Program("panel.exe")}, pid: 7, birth: 42}
	read := func() applications.ModelOfferDownloadPlan {
		result := d.readModelOfferPlan(ctx, caller, "kept-model-provider", "offered-model", "fixture-engine", ctx.Err)
		if result.Outcome != applications.OutcomePage || result.Offer == nil || result.Token == "" {
			t.Fatalf("read kept offer: %+v", result)
		}
		return result
	}
	initial := read()
	complete := p.hostBindings.current.Load()
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, held: true, view: hostBindingView{}})
	// The list waits while the bindings are held; a caller whose time has
	// ended reads unavailable.
	ended, end := context.WithCancel(ctx)
	end()
	if page := d.listModelOffers(ended, caller, ""); page.Outcome != applications.OutcomeUnavailable {
		t.Fatalf("held list: %+v", page)
	}
	listed := make(chan applications.ModelOfferPage, 1)
	go func() { listed <- d.listModelOffers(ctx, caller, "") }()
	if plan := d.readModelOfferPlan(ended, caller, "kept-model-provider", "offered-model", "fixture-engine", ctx.Err); plan.Outcome != applications.OutcomeUnavailable {
		t.Fatalf("held plan: %+v", plan)
	}
	if got := d.reserveModelOffer(ctx, caller, initial.Token, "click", ctx.Err, func([]job.Submission) job.SetAcceptance {
		t.Fatal("held reservation reached Job")
		return job.SetAcceptance{}
	}); got.Outcome != job.AcceptanceOutcomeUnavailable {
		t.Fatalf("held reservation: %+v", got)
	}
	p.hostBindings.swapCurrent(p.hostBindings.current.Load(), complete)
	if page := <-listed; page.Outcome != applications.OutcomePage || len(page.Rows) != 1 {
		t.Fatalf("the list a held binding kept waiting: %+v", page)
	}
	receipt := job.SetAcceptance{Outcome: job.AcceptanceOutcomeAccepted, Receipts: []job.Receipt{{OperationID: "existing-native-owner-work"}}}
	entered, finish := make(chan []job.Submission, 1), make(chan struct{})
	reserved := make(chan job.SetAcceptance, 1)
	go func() {
		reserved <- d.reserveModelOffer(ctx, caller, initial.Token, "click", ctx.Err, func(files []job.Submission) job.SetAcceptance {
			entered <- files
			select {
			case <-finish:
				return receipt
			case <-ctx.Done():
				return offerReservationOutcome(job.AcceptanceOutcomeUnknown, "fixture ended")
			}
		})
	}()
	var files []job.Submission
	select {
	case files = <-entered:
	case <-ctx.Done():
		t.Fatal("kept reservation did not reach the Job admission seam")
	}
	if len(files) != 1 {
		t.Fatalf("planned files: %+v", files)
	}
	spec, err := request.Decode(files[0].Spec)
	file := initial.Offer.Files[0]
	if err != nil || spec.Artifact != file.Artifact || len(spec.Sources) != 1 || spec.Sources[0] != file.Sources[0] {
		t.Fatalf("Job typed pins: %+v, %v", spec, err)
	}
	different := d.reserveModelOffer(ctx, caller, initial.Token, "other-click", ctx.Err, func([]job.Submission) job.SetAcceptance {
		t.Fatal("a different key reached Job for the claimed token")
		return job.SetAcceptance{}
	})
	if different.Outcome != job.AcceptanceOutcomeInvalid || different.Reason != "offer_changed" {
		t.Fatalf("different key: %+v", different)
	}
	// Retiring the exact offer cannot erase the claimant while Job settles.
	fixtureSaveOffer(t, d, holder, "Replacement model")
	close(finish)
	select {
	case got := <-reserved:
		if got.Outcome != job.AcceptanceOutcomeAccepted {
			t.Fatalf("first reservation: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("reservation did not settle")
	}
	recover := func(files []job.Submission) job.SetAcceptance {
		if files != nil {
			t.Fatal("replay attempted a second Job admission")
		}
		return receipt
	}
	if got := d.reserveModelOffer(ctx, caller, initial.Token, "click", ctx.Err, recover); len(got.Receipts) != 1 || got.Receipts[0].OperationID != receipt.Receipts[0].OperationID {
		t.Fatalf("same key did not recover exact accepted work: %+v", got)
	}
	if got := d.reserveModelOffer(ctx, caller, "expired", "click", ctx.Err, recover); got.Outcome != job.AcceptanceOutcomeAccepted {
		t.Fatalf("expired token did not recover exact accepted caller key: %+v", got)
	}

	current := read()
	recheck := func() error { return errors.New("fixture caller disconnected") }
	if got := d.reserveModelOffer(ctx, caller, current.Token, "new-click", recheck, func([]job.Submission) job.SetAcceptance {
		t.Fatal("failed caller recheck reached Job admission")
		return job.SetAcceptance{}
	}); got.Outcome != job.AcceptanceOutcomeForbidden {
		t.Fatalf("failed caller recheck: %+v", got)
	}
	fixtureSaveOffer(t, d, holder, "Latest model")
	if got := d.reserveModelOffer(ctx, caller, current.Token, "new-click", ctx.Err, func(files []job.Submission) job.SetAcceptance {
		if files != nil {
			t.Fatal("changed offer reached Job admission")
		}
		return offerReservationChanged()
	}); got.Reason != "offer_changed" || got.Outcome != job.AcceptanceOutcomeInvalid {
		t.Fatalf("changed offer: %+v", got)
	}
}

// The Panel's Download list pages every kept provider's offers in
// (provider, model, engine) order, through the generated operator codec, and
// a cursor from another caller or an earlier reading answers stale with no rows
// (rulings AO and AP 1).
func TestModelOfferListPagesKeptOffersByRowKey(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	offerValue := func(name, source string) registration.ProviderOffers {
		value := registration.ProviderOffers{Provider: name}
		for i := range 256 {
			offer := fixtureProviderOffer(fmt.Sprintf("Model %03d", i), source)
			offer.Model = fmt.Sprintf("model-%03d", 255-i)
			value.Offers = append(value.Offers, offer)
		}
		return value
	}
	var holders []providerOfferHolder
	for _, name := range []string{"zeta-provider", "alpha-provider"} {
		_, holder := fixtureKeptOfferHolder(t, d, name)
		holders = append(holders, holder)
		value := offerValue(name, "https://example.invalid/fixture")
		if out := d.saveProviderOffers(ctx, holder, registration.EncodeProviderOffers(&value)); out.Outcome != registration.OutcomeApplied {
			t.Fatal(out)
		}
	}
	p := &runtimeProviders{disabledPath: filepath.Join(state, "disabled.json"), hostBindings: &runtimeHostBindings{}}
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{}})
	p.readyRegistrationDirectory.Store(d)
	d.hostBindingOwner.Store(p)
	caller := modelOfferCaller{subject: rights.Subject{Account: "owner", Program: registration1459Program("panel.exe")}, pid: 7, birth: 42}
	list := func(caller modelOfferCaller, cursor string) applications.ModelOfferPage {
		page := d.listModelOffers(ctx, caller, cursor)
		// The answer crosses the generated operator codec as the Panel reads it.
		transport := &applicationV3BoundTransport{receiver: &applications.ApplicationsOperatorDispatcher{Handler: &applicationOfferPlanProbe{page: page}}}
		got, err := applications.NewApplicationsOperatorClient(transport).ListModelOffers(cursor)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	var rows []applications.ModelOfferRow
	first := list(caller, "")
	if first.Outcome != applications.OutcomePage || len(first.Rows) != 256 || first.Cursor == "" {
		t.Fatalf("first page: %s, %d rows, cursor %q", first.Outcome, len(first.Rows), first.Cursor)
	}
	rows = append(rows, first.Rows...)
	last := list(caller, first.Cursor)
	if last.Outcome != applications.OutcomePage || len(last.Rows) != 256 || last.Cursor != "" {
		t.Fatalf("last page: %s, %d rows, cursor %q", last.Outcome, len(last.Rows), last.Cursor)
	}
	rows = append(rows, last.Rows...)
	if !slices.IsSortedFunc(rows, func(a, b applications.ModelOfferRow) int {
		return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.Model, b.Model), strings.Compare(a.Engine, b.Engine))
	}) || rows[0].Provider != "alpha-provider" || rows[0].Model != "model-000" || rows[0].Title != "Model 255" || rows[0].TotalSize != 128 {
		t.Fatalf("rows are not in row-key order: first %+v", rows[0])
	}
	// Each row is the exact selection ReadModelOffer takes.
	if plan := d.readModelOfferPlan(ctx, caller, rows[511].Provider, rows[511].Model, rows[511].Engine, ctx.Err); plan.Outcome != applications.OutcomePage || plan.Offer == nil || plan.Offer.Title != rows[511].Title {
		t.Fatalf("row selection did not read its offer: %+v", plan)
	}
	other := caller
	other.subject.Program = registration1459Program("other.exe")
	if gap := list(other, first.Cursor); gap.Outcome != applications.OutcomeStale || len(gap.Rows) != 0 || gap.Cursor != "" {
		t.Fatalf("another caller used the cursor: %+v", gap)
	}
	for _, tc := range []struct {
		name   string
		change func(*modelOfferCaller)
	}{
		{"account", func(c *modelOfferCaller) { c.subject.Account = "other" }},
		{"pid", func(c *modelOfferCaller) { c.pid++ }},
		{"birth", func(c *modelOfferCaller) { c.birth++ }},
		{"generation", func(c *modelOfferCaller) { c.generation++ }},
	} {
		restarted := caller
		tc.change(&restarted)
		if gap := list(restarted, first.Cursor); gap.Outcome != applications.OutcomeStale || len(gap.Rows) != 0 || gap.Cursor != "" {
			t.Errorf("the cursor crossed a different %s: %+v", tc.name, gap)
		}
	}
	_, signature, _ := strings.Cut(first.Cursor, ".")
	if gap := list(caller, "12."+signature); gap.Outcome != applications.OutcomeStale || len(gap.Rows) != 0 || gap.Cursor != "" {
		t.Errorf("the cursor accepted a different position: %+v", gap)
	}
	path := providerOfferPath(d.v3)
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		caller modelOfferCaller
		cursor string
		want   applications.Outcome
	}{
		{"foreign", other, first.Cursor, applications.OutcomeStale},
		{"malformed", caller, "bad", applications.OutcomeStale},
		{"tampered", caller, "12." + signature, applications.OutcomeStale},
		{"authenticated", caller, first.Cursor, applications.OutcomeUnavailable},
	} {
		if got := list(tc.caller, tc.cursor); got.Outcome != tc.want || len(got.Rows) != 0 || got.Cursor != "" {
			t.Errorf("the %s cursor answered %+v while the Registry was unreadable, want %s", tc.name, got, tc.want)
		}
	}
	if err := os.WriteFile(path, stored, 0600); err != nil {
		t.Fatal(err)
	}
	value := offerValue("alpha-provider", "https://example.invalid/other-source")
	if out := d.saveProviderOffers(ctx, holders[1], registration.EncodeProviderOffers(&value)); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	if gap := list(caller, first.Cursor); gap.Outcome != applications.OutcomeStale || len(gap.Rows) != 0 || gap.Cursor != "" {
		t.Errorf("the cursor survived a source-only change: %+v", gap)
	}
	if refreshed := list(caller, ""); refreshed.Outcome != applications.OutcomePage || !slices.Equal(refreshed.Rows, first.Rows) {
		t.Fatal("the source-only change unexpectedly altered the displayed rows")
	}
	fixtureSaveOffer(t, d, holders[1], "Changed model")
	if gap := list(caller, first.Cursor); gap.Outcome != applications.OutcomeStale || len(gap.Rows) != 0 || gap.Cursor != "" {
		t.Fatalf("an earlier reading's cursor resolved: %+v", gap)
	}
	again := list(caller, "")
	if again.Outcome != applications.OutcomePage || len(again.Rows) != 256 || again.Rows[0] != (applications.ModelOfferRow{
		Provider: "alpha-provider", Model: "offered-model", Engine: "fixture-engine", Title: "Changed model", TotalSize: 128}) {
		t.Fatalf("restarted reading: %s, %d rows, first %+v", again.Outcome, len(again.Rows), again.Rows[0])
	}
}
