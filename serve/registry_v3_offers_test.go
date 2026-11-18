package main

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

func fixtureProviderOffer(title, locator string) registration.ModelOffer {
	return registration.ModelOffer{Model: "offered-model", Title: title, Engine: "fixture-engine", Modalities: []string{"chat"}, License: "MIT",
		Files: []registration.OfferFile{{Role: "weights", Name: "fixture.gguf",
			Artifact: request.Artifact{Digest: "sha256:" + strings.Repeat("a", 64), Size: 128},
			Sources:  []request.Source{{Scheme: "https", Locator: locator}}}}}
}

func fixtureKeptOfferHolder(t *testing.T, d *applicationDirectory, name string) (registration.Registration, providerOfferHolder) {
	t.Helper()
	candidate := registry3Candidate(t, name)
	candidate.Spec.Providers[0].Engines = []registration.EngineFact{{ID: "fixture-engine", Name: "Fixture Engine"}}
	source := applicationV3Source{Program: candidate.Key, FileKey: "fixture-image-" + name,
		Code: identity.Code{Trusted: true, Subject: "synthetic storage test provenance"}, Proof: identity.ProofBound}
	return candidate, fixturePersistKeptOfferHolder(t, d, candidate, source)
}

func fixturePersistKeptOfferHolder(t *testing.T, d *applicationDirectory, candidate registration.Registration, source applicationV3Source) providerOfferHolder {
	t.Helper()
	ctx := t.Context()
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		out, err := programRegistrationEdit("", true, candidate, &source, "operator", false, false, nil)(s, next)
		if err == nil && out.Outcome == registration.OutcomeApplied {
			s.programApprovals[candidate.Key] = registrationProgramApproval{KeptGeneration: s.programs[candidate.Key].Epoch}
		}
		return out, err
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	var holder providerOfferHolder
	err := d.readOfferRegistration(ctx, func(snapshot *applicationV3Registrations) error {
		current, facet := snapshot.keptOfferHolder(candidate.Key, candidate.Spec.Providers[0].Name)
		if facet == nil {
			return errors.New("fixture's kept provider is missing")
		}
		holder = current
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return holder
}

// fixtureReplacedProvider is candidate with its provider's engine renamed:
// a changed registration, which takes a new epoch.
func fixtureReplacedProvider(candidate registration.Registration) registration.Registration {
	candidate.Spec.Providers = slices.Clone(candidate.Spec.Providers)
	candidate.Spec.Providers[0].Engines = []registration.EngineFact{{ID: "fixture-engine", Name: "Replaced Fixture Engine"}}
	return candidate
}

func fixtureSaveOffer(t *testing.T, d *applicationDirectory, holder providerOfferHolder, title string) {
	t.Helper()
	value := registration.ProviderOffers{Provider: holder.Identity.Facet.Name, Offers: []registration.ModelOffer{
		fixtureProviderOffer(title, "https://example.invalid/fixture"),
	}}
	if out := d.saveProviderOffers(t.Context(), holder, registration.EncodeProviderOffers(&value)); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
}

func TestRegistryOffersPersistReplaceAndClearExactKeptTuple(t *testing.T) {
	state := t.TempDir()
	d := registration1459Directory(t, state)
	_, holder := fixtureKeptOfferHolder(t, d, "offers-restart")
	fixtureSaveOffer(t, d, holder, "Before restart")
	_, _, err := readStoredProviderOffers(t.Context(), providerOfferPath(d.v3))
	if err != nil {
		t.Fatal(err)
	}
	d = registration1459Directory(t, state)
	fixtureSaveOffer(t, d, holder, "After restart")
	rows, _, err := readStoredProviderOffers(t.Context(), providerOfferPath(d.v3))
	if err != nil || len(rows) != 1 || rows[0].Identity != holder.Identity {
		t.Fatal(rows, err)
	}
	offer, err := registration.DecodeProviderOffers(rows[0].Offers)
	if err != nil || len(offer.Offers) != 1 || offer.Offers[0].Title != "After restart" {
		t.Fatal(offer, err)
	}
	if clear := d.saveProviderOffers(t.Context(), holder, nil); clear.Outcome != registration.OutcomeApplied {
		t.Fatal(clear)
	}
	rows, _, err = readStoredProviderOffers(t.Context(), providerOfferPath(d.v3))
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestRegistryOffersRetireBeforePublishAndRestoreOnKnownFailure(t *testing.T) {
	ctx := t.Context()
	d := registration1459Directory(t, t.TempDir())
	candidate, holder := fixtureKeptOfferHolder(t, d, "offers-retire")
	_, sibling := fixtureKeptOfferHolder(t, d, "offers-sibling")
	fixtureSaveOffer(t, d, holder, "Retiring model")
	fixtureSaveOffer(t, d, sibling, "Continuing model")
	path := providerOfferPath(d.v3)
	_, before, err := readStoredProviderOffers(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(d.v3.dir, "index.json")
	oldIndex, err := cas.ReadLimitContext(ctx, index, applicationV3IndexLimit)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	checked := cas.WithCommitCheck(ctx, func() error {
		rows, _, err := readStoredProviderOffers(ctx, path)
		if err != nil {
			return err
		}
		if seen || len(rows) != 1 || rows[0].Identity != sibling.Identity {
			return nil
		}
		seen = true
		prior, err := cas.ReadLimitContext(ctx, index, applicationV3IndexLimit)
		if err != nil || bytes.Equal(prior, oldIndex) {
			// The existing index writes only Prepared allocations before this
			// guard. Its authoritative program still has the old tuple.
			t.Fatalf("expected allocation-only index before commit: %v", err)
		}
		snapshot := &applicationV3Registrations{dir: d.v3.dir, decode: d.v3.decode}
		if _, err := snapshot.readProgramIndex(ctx, prior); err != nil || snapshot.programs[candidate.Key].Epoch != holder.Identity.Epoch {
			t.Fatalf("offers retired after new epoch publication: %v", err)
		}
		return errors.New("fixture stops the final Registry commit")
	})
	out := d.publishProgramRegistration(checked, holder.Revision, false, fixtureReplacedProvider(candidate), &holder.Source, "operator")
	if !seen || out.Outcome != registration.OutcomeUnavailable {
		t.Fatal(seen, out)
	}
	_, restored, err := readStoredProviderOffers(ctx, path)
	if err != nil || !bytes.Equal(restored.Data, before.Data) {
		t.Fatal("known failure lost exact offer bytes", err)
	}
	out = d.publishProgramRegistration(ctx, holder.Revision, false, fixtureReplacedProvider(candidate), &holder.Source, "operator")
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	rows, _, err := readStoredProviderOffers(ctx, path)
	if err != nil || len(rows) != 1 || rows[0].Identity != sibling.Identity {
		t.Fatal(rows, err)
	}
	if stale := d.saveProviderOffers(ctx, holder, nil); stale.Outcome != registration.OutcomeConflict {
		t.Fatal(stale)
	}
}

func TestRegistryOffersRestoreAfterCancellationAtIndexedCommit(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := registration1459Directory(t, t.TempDir())
	candidate, holder := fixtureKeptOfferHolder(t, d, "offers-cancel")
	fixtureSaveOffer(t, d, holder, "Current model")
	path := providerOfferPath(d.v3)
	_, before, err := readStoredProviderOffers(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	checked := cas.WithCommitCheck(ctx, func() error {
		rows, _, err := readStoredProviderOffers(ctx, path)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			cancel()
		}
		return ctx.Err()
	})
	out := d.publishProgramRegistration(checked, holder.Revision, false, fixtureReplacedProvider(candidate), &holder.Source, "operator")
	if !errors.Is(ctx.Err(), context.Canceled) || out.Outcome != registration.OutcomeUnavailable {
		t.Fatal(ctx.Err(), out)
	}
	_, restored, err := readStoredProviderOffers(t.Context(), path)
	if err != nil || !bytes.Equal(restored.Data, before.Data) {
		t.Fatal("canceled known failure lost the preimage", err)
	}
}

type observeOfferCutContext struct {
	context.Context
	observe func()
}

func (c observeOfferCutContext) Err() error {
	c.observe()
	return c.Context.Err()
}

func TestRegistryOffersRestoreWhenCutLandsBeforeReadback(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := registration1459Directory(t, t.TempDir())
	candidate, holder := fixtureKeptOfferHolder(t, d, "offers-readback")
	fixtureSaveOffer(t, d, holder, "Current model")
	path := providerOfferPath(d.v3)
	_, before, err := readStoredProviderOffers(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	seenCut := false
	observed := observeOfferCutContext{Context: ctx, observe: func() {
		if seenCut {
			return
		}
		rows, actual, err := readStoredProviderOffers(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 && bytes.Equal(actual.Data, []byte("[]")) {
			seenCut = true
			cancel()
		}
	}}
	out := d.publishProgramRegistration(observed, holder.Revision, false, fixtureReplacedProvider(candidate), &holder.Source, "operator")
	if !seenCut || out.Outcome != registration.OutcomeUnavailable {
		t.Fatal("cut readback was not interrupted", seenCut, out)
	}
	_, restored, err := readStoredProviderOffers(t.Context(), path)
	if err != nil || !bytes.Equal(restored.Data, before.Data) {
		t.Fatal("interrupted cut lost the exact offer preimage", err)
	}
	records, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil || len(records) != 1 || records[0].Revision != holder.Revision {
		t.Fatal("registry change committed despite interrupted cut", records, err)
	}
}

func TestRegistryOffersRestoreOnlyStillStoredEpochOffers(t *testing.T) {
	for _, retired := range []bool{false, true} {
		name := "live"
		if retired {
			name = "retired"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			state := t.TempDir()
			d := registration1459Directory(t, state)
			candidate, holder := fixtureKeptOfferHolder(t, d, "offers-restore")
			fixtureSaveOffer(t, d, holder, "Kept model")
			path := providerOfferPath(d.v3)
			ref := d.v3.programFiles[candidate.Key]
			program, err := d.v3.readProgramFile(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if retired {
				removed := d.changeProgramFacet(ctx, holder.Revision, holder.Identity.Facet, nil)
				if removed.Outcome != registration.OutcomeApplied {
					t.Fatal(removed)
				}
				if _, _, _, _, _, err := d.programRegistrations(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				// Exercise the actual whole-index recovery path. It moves the
				// index and its valid payload bytes together out of the scan.
				if !d.lock(ctx) {
					t.Fatal("fixture did not acquire the directory")
				}
				err = d.withRegistrationStorageLocked(ctx, func(_ map[string]facade.ApplicationDescriptor) error {
					return d.v3.setAsideLocked(ctx, []registryUnreadable{{kind: "store", err: errors.New("fixture prior reader")}})
				})
				d.releaseDirectoryLock()
				if err != nil {
					t.Fatal(err)
				}
			}
			if retired {
				// An older set-aside copy may predate a later retirement.
				// The fixture reintroduces only the exact old Registry bytes.
				index, err := registrationJSON(registrationProgramIndex{Version: 1,
					Entries: map[string]applicationV3Registration{}, Programs: []registrationProgramFile{ref},
					Removals: []registrationProgramFile{}, Revision: holder.Revision})
				if err != nil {
					t.Fatal(err)
				}
				_, err = setAsideItem(setAsideFolder(d.v3.dir), setAsideMeta{Kind: "program", Name: candidate.Key, Reason: "fixture prior reader"},
					map[string][]byte{"index.json": index, ref.Revision + ".json": program}, nil)
				if err != nil {
					t.Fatal(err)
				}
			}
			// The set-aside record holds back its own provider's offers; the
			// read restores nothing.
			if err := d.readOfferRegistration(ctx, func(snapshot *applicationV3Registrations) error {
				if _, facet := snapshot.keptOfferHolder(candidate.Key, holder.Identity.Facet.Name); facet != nil {
					return errors.New("the set-aside provider still holds its offers")
				}
				return nil
			}); err != nil {
				t.Fatal("offers read restored or served a set-aside record", err)
			}
			d = registration1459Directory(t, state)
			if err := d.readOfferRegistration(ctx, func(snapshot *applicationV3Registrations) error {
				current, facet := snapshot.keptOfferHolder(candidate.Key, holder.Identity.Facet.Name)
				if facet == nil || current.Identity != holder.Identity {
					return errors.New("restart did not restore the exact epoch")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			rows, _, err := readStoredProviderOffers(ctx, path)
			if err != nil || retired && len(rows) != 0 || !retired && (len(rows) != 1 || rows[0].Identity != holder.Identity) {
				t.Fatal("restore changed the offers that actually remained", rows, err)
			}
		})
	}
}

func TestRegistryOffersPagesKeepWholeProvidersAndBindOccurrence(t *testing.T) {
	ctx := t.Context()
	locator := "https://example.invalid/" + strings.Repeat("s", 570<<10)
	rows := []storedProviderOffers{}
	for _, name := range []string{"second", "first"} {
		page := registration.ProviderOffers{Provider: name, Offers: []registration.ModelOffer{fixtureProviderOffer(name, locator)}}
		rows = append(rows, storedProviderOffers{Identity: providerOfferKey{Key: registration1459Program(name + ".exe"),
			Facet: registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}, Epoch: strings.Repeat("a", 48)},
			Offers: registration.EncodeProviderOffers(&page)})
	}
	caller := inference.Subject{Account: "owner", Program: registration1459Program("panel.exe")}
	initial := pageProviderOffers(ctx, "registry-epoch", caller, "", rows)
	if initial.Outcome != registration.OutcomePage || len(initial.Providers) != 1 || initial.Providers[0].Provider != "first" || initial.Next == "" {
		t.Fatalf("first page %s count %d, cursor %q", initial.Outcome, len(initial.Providers), initial.Next)
	}
	last := pageProviderOffers(ctx, "registry-epoch", caller, initial.Next, rows)
	if last.Outcome != registration.OutcomePage || len(last.Providers) != 1 || last.Providers[0].Provider != "second" || last.Next != "" {
		t.Fatalf("last page %s count %d, cursor %q", last.Outcome, len(last.Providers), last.Next)
	}
	other := inference.Subject{Account: caller.Account, Program: registration1459Program("other.exe")}
	if gap := pageProviderOffers(ctx, "registry-epoch", other, initial.Next, rows); gap.Outcome != registration.OutcomeGap || len(gap.Providers) != 0 || gap.Next != "" {
		t.Fatal("another peer used the cursor", gap)
	}
	rows[0].Identity.Epoch = strings.Repeat("b", 48)
	if gap := pageProviderOffers(ctx, "registry-epoch", caller, initial.Next, rows); gap.Outcome != registration.OutcomeGap || len(gap.Providers) != 0 || gap.Next != "" {
		t.Fatal("a replacement reused the previous occurrence's cursor", gap)
	}
}

func TestRegistryOffersRouterUsesKeptOccurrence(t *testing.T) {
	ctx := t.Context()
	state := t.TempDir()
	d := registration1459Directory(t, state)
	candidate, old := fixtureKeptOfferHolder(t, d, "old-provider")
	fixtureSaveOffer(t, d, old, "Old model")
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	q := testRights(t, t.TempDir())
	t.Cleanup(q.close)
	if err := q.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{principal: principal, disabledPath: filepath.Join(state, "provider-disabled.json"), hostBindings: &runtimeHostBindings{rights: q}}
	p.readyRegistrationDirectory.Store(d)
	d.hostBindingOwner.Store(p)
	other := "unrelated-host"
	binding := providerBindingPrefix + strings.Repeat("b", 64)
	viewWithOtherHost := &hostBindingPublication{adopted: true, view: hostBindingView{other: {binding: binding, serving: true}}}
	p.hostBindings.current.Store(viewWithOtherHost)
	q.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	if err := q.policy.AdoptHostBindings(ctx, map[string]string{other: binding}); err != nil {
		t.Fatal(err)
	}
	subject := q.self()
	resource := inference.ResourceHost(other)
	rule := rwire.PolicyRule{Subject: subject, Action: inference.ActionComplete, Resource: resource, Permit: true}
	wrote, err := q.policy.EnsureRules(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: subject, Why: hostAddWhy, HostBinding: binding}, ctx.Err)
	if err != nil || len(wrote) != 1 || !wrote[0] {
		t.Fatalf("unrelated bound permit setup: %v, %v", wrote, err)
	}
	r := router.New()
	r.SetModelOffersSource(p.routerModelOffers)
	assert := func(fresh, shown bool) {
		t.Helper()
		if fresh {
			if err := r.SurveyContext(ctx); err != nil {
				t.Fatal(err)
			}
		}
		families, _ := r.Models(false)
		var offers []router.ModelEngine
		for _, family := range families {
			offers = append(offers, family.Offered...)
		}
		if !shown && len(offers) != 0 || shown && (len(offers) != 1 || offers[0].Host != "old-provider" || offers[0].Source != "offer") {
			t.Fatalf("offer shown %v: %+v", shown, offers)
		}
	}
	assert(true, true)
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, held: true, view: viewWithOtherHost.view})
	if _, _, err := p.routerModelOffers(ctx, nil, nil); err != errOffersUnreadable {
		t.Fatalf("held router offers: %v", err)
	}
	p.invalidateHostBindings()
	assert(false, false)
	assert(true, false)
	p.hostBindings.current.Store(viewWithOtherHost)
	assert(true, true)
	digest := fixtureProviderOffer("", "").Files[0].Artifact.Digest
	r.SetHeld([]router.HeldObject{{Store: archive.StoreName, Digest: digest, Evidence: content.EvidenceHashed}})
	assert(true, true)
	r.SetHeld([]router.HeldObject{{Store: "local", Digest: digest, Evidence: content.EvidenceHashed}})
	assert(true, false)
	r.SetHeld(nil)
	assert(true, true)
	fixtureSaveOffer(t, d, old, "Same holder changed its sidecar")
	if p.hostBindings.current.Load() != viewWithOtherHost || q.policy.Decide(subject, inference.ActionComplete, resource).Outcome != rwire.DecisionOutcomePermitted {
		t.Fatal("an offers-only save withdrew independent host authority")
	}
	assert(false, false)
	assert(true, true)
	view, err := d.readRegistryOfferView(ctx)
	if err != nil || len(view.rows) != 1 {
		t.Fatal(view, err)
	}
	stale := &router.Host{Name: "old-provider", BindingID: view.files["old-provider"].bindingID()}
	// Use the same kept-fixture owner as the initial Registry registration,
	// with a new exact epoch and binding under the same visible host name.
	candidate.Spec.Providers[0].Arguments = []string{"replacement"}
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		out, err := programRegistrationEdit(old.Revision, false, candidate, &old.Source, "operator", false, false, nil)(s, next)
		if err == nil && out.Outcome == registration.OutcomeApplied {
			s.programApprovals[candidate.Key] = registrationProgramApproval{KeptGeneration: s.programs[candidate.Key].Epoch}
		}
		return out, err
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	assert(false, false)
	assert(true, false)
	if _, known := p.hostBindings.currentHostBinding(other); known {
		t.Fatal("actual Registry edits must invalidate the previous host observation")
	}
	// This inert fixture supplies the next checked view itself. The actual
	// Registry edit still proved that it retired the previous observation.
	p.hostBindings.current.Store(viewWithOtherHost)
	var replacement providerOfferHolder
	err = d.readOfferRegistration(ctx, func(s *applicationV3Registrations) error {
		current, facet := s.keptOfferHolder(candidate.Key, old.Identity.Facet.Name)
		if facet == nil || current.Identity.Epoch == old.Identity.Epoch {
			return errors.New("the replacement did not keep its own epoch")
		}
		replacement = current
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	fixtureSaveOffer(t, d, replacement, "Different provider occurrence")
	assert(true, true)
	rows, _, err := p.routerModelOffers(ctx, []*router.Host{stale}, nil)
	if err != nil || len(rows) != 0 {
		t.Fatalf("new offer joined the previous same-name binding: %v, %v", rows, err)
	}
	p.hostBindings.current.Store(&hostBindingPublication{adopted: true, view: hostBindingView{
		stale.Name: {binding: stale.BindingID, serving: true},
	}})
	assert(true, false)
}

func TestRegistryOffersRouterDiscardsPagesWhenSidecarChanges(t *testing.T) {
	ctx := t.Context()
	d := registration1459Directory(t, t.TempDir())
	locator := "https://example.invalid/" + strings.Repeat("s", 570<<10)
	var first providerOfferHolder
	for _, name := range []string{"first-offer", "second-offer"} {
		_, holder := fixtureKeptOfferHolder(t, d, name)
		if first.Revision == "" {
			first = holder
		}
		value := registration.ProviderOffers{Provider: name, Offers: []registration.ModelOffer{fixtureProviderOffer(name, locator)}}
		if out := d.saveProviderOffers(ctx, holder, registration.EncodeProviderOffers(&value)); out.Outcome != registration.OutcomeApplied {
			t.Fatal(out)
		}
	}
	view, err := d.readRegistryOfferView(ctx)
	if err != nil || len(view.rows) != 2 {
		t.Fatalf("complete initial view: rows=%d err=%v", len(view.rows), err)
	}
	reader := &routerOfferPages{ctx: ctx, rows: view.rows, epoch: d.epoch, caller: inference.Subject{Account: "account"}, current: func() bool {
		select {
		case <-view.changed:
			return false
		default:
			return true
		}
	}}
	client := registration.NewRegistryV3Client(&registryV3BoundTransport{dispatcher: &registration.RegistryV3Dispatcher{Handler: reader}})
	calls := 0
	rows, err := readRouterOfferPages(func(cursor string) (registration.OffersPage, error) {
		calls++
		page, err := client.ListOffers(cursor)
		if calls == 1 {
			if err != nil || len(page.Providers) != 1 || page.Next == "" {
				t.Fatalf("first page must have a continuation: rows=%d next=%q err=%v", len(page.Providers), page.Next, err)
			}
			fixtureSaveOffer(t, d, first, "First row changed during paging")
		}
		return page, err
	})
	if err == nil || rows != nil || calls != 2 {
		t.Fatalf("partial Registry snapshot escaped: rows=%d calls=%d err=%v", len(rows), calls, err)
	}
}
