package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	digest "github.com/openabstractions/abstraction-storage/go/digest"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Keep a bounded set that can span multiple whole-provider reply pages. The
// record lives outside registrations/, which old readers scan for their files.
const providerOffersFileLimit = 8 * registrationRecordFileLimit

type providerOfferKey struct {
	Key   string                      `json:"key"`
	Facet registration.FacetReference `json:"facet"`
	Epoch string                      `json:"epoch"`
}

type storedProviderOffers struct {
	Identity providerOfferKey `json:"identity"`
	Offers   json.RawMessage  `json:"offers"`
}

type providerOfferHolder struct {
	Identity providerOfferKey
	Revision string
	Source   applicationV3Source
}

var errOffersUnreadable = errors.New("registrations: offers unavailable")

func (s *applicationV3Registrations) keptOfferHolder(key, name string) (providerOfferHolder, *registration.ProviderFacet) {
	ref := registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}
	record, exists := s.programs[key]
	source, hasSource := s.programSources[key]
	approval := s.programApprovals[key]
	condition := registrationConditionOf(s, key, ref)
	if !exists || !hasSource || !source.valid() || record.State != registration.StateEnabled ||
		record.IdentityEvidence != registration.IdentityEvidenceProgram ||
		record.Verification != registration.VerificationVerified && record.Verification != registration.VerificationUnverified ||
		approval.KeptGeneration != record.Epoch || approval.Pending || approval.Removing || condition.Pending || condition.Disabled ||
		s.holds.imports || s.holds.programs[key] || s.holds.names[name] {
		return providerOfferHolder{}, nil
	}
	for i := range record.Spec.Providers {
		if record.Spec.Providers[i].Name == name {
			return providerOfferHolder{Identity: providerOfferKey{Key: key, Facet: ref, Epoch: record.Epoch},
				Revision: record.Revision, Source: source}, &record.Spec.Providers[i]
		}
	}
	return providerOfferHolder{}, nil
}

// Offers may describe models a kept engine does not have installed yet. Bind
// the offer to its declared engine and modalities, not its installed models.
func validProviderOffers(facet *registration.ProviderFacet, offers []registration.ModelOffer) bool {
	type modelEngine struct{ model, engine string }
	seen := make(map[modelEngine]bool, len(offers))
	for _, offer := range offers {
		key := modelEngine{offer.Model, offer.Engine}
		if seen[key] || !slices.ContainsFunc(facet.Engines, func(engine registration.EngineFact) bool { return engine.ID == offer.Engine }) {
			return false
		}
		seen[key] = true
		for _, modality := range offer.Modalities {
			if !facetServesModality(*facet, modality) {
				return false
			}
		}
		for _, file := range offer.Files {
			if !digest.Valid(file.Artifact.Digest) || file.Artifact.Size <= 0 {
				return false
			}
			for _, source := range file.Sources {
				if source.Scheme == "" || source.Locator == "" || source.Credential != "" {
					return false
				}
			}
		}
	}
	return true
}

func providerOfferPath(s *applicationV3Registrations) string {
	return filepath.Join(filepath.Dir(s.dir), "offers.json")
}

func readStoredProviderOffers(ctx context.Context, path string) ([]storedProviderOffers, casapi.Value, error) {
	raw, err := cas.ReadLimitContext(ctx, path, providerOffersFileLimit)
	base := casapi.Value{Data: raw}
	rows := []storedProviderOffers{}
	if err != nil || raw == nil {
		return rows, base, err
	}
	rows, err = decodeStoredProviderOffers(raw)
	return rows, base, err
}

func decodeStoredProviderOffers(raw []byte) ([]storedProviderOffers, error) {
	var rows []storedProviderOffers
	if retainedExact(raw, &rows, registrationJSON, errOffersUnreadable) != nil || rows == nil || len(rows) > maxProviders {
		return nil, errOffersUnreadable
	}
	seen := map[providerOfferKey]bool{}
	for _, row := range rows {
		id := row.Identity
		page, err := registration.DecodeProviderOffers(row.Offers)
		if err != nil || seen[id] || !identity.ValidSubjectProgram(id.Key) || !registryRevisionName(id.Epoch) ||
			id.Facet.Kind != registration.FacetKindProvider || !providerName.MatchString(id.Facet.Name) || page.Provider != id.Facet.Name {
			return nil, errOffersUnreadable
		}
		seen[id] = true
	}
	return rows, nil
}

func writeStoredProviderOffers(ctx context.Context, path string, base casapi.Value, data []byte) error {
	if err := (casapi.BoundedFileStore{MaxBytes: providerOffersFileLimit}).WriteContext(ctx, path, base, data); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	actual, err := cas.ReadLimitContext(ctx, path, providerOffersFileLimit)
	if err != nil || !bytes.Equal(actual, data) {
		return errors.Join(errOffersUnreadable, err)
	}
	return ctx.Err()
}

type providerOfferRetirement struct {
	path string
	old  []byte
	new  []byte
}

// retireProviderOffers compares the old authoritative index and planned new
// index while the descriptor CAS is still held. Prepared allocation rows do
// not grant or retire offers. A Disable can keep bytes for the same tuple.
func (s *applicationV3Registrations) retireProviderOffers(ctx context.Context, beforeIndex, afterIndex []byte) (*providerOfferRetirement, error) {
	path := providerOfferPath(s)
	raw, readErr := cas.ReadLimitContext(ctx, path, providerOffersFileLimit)
	if raw == nil && readErr == nil {
		return nil, nil
	}
	tuples := func(index []byte) (map[providerOfferKey]bool, error) {
		snapshot := &applicationV3Registrations{dir: s.dir, decode: s.decode}
		if _, err := snapshot.readProgramIndex(ctx, index); err != nil {
			return nil, err
		}
		rows := map[providerOfferKey]bool{}
		for key, record := range snapshot.programs {
			for _, facet := range record.Spec.Providers {
				rows[providerOfferKey{Key: key, Epoch: record.Epoch,
					Facet: registration.FacetReference{Kind: registration.FacetKindProvider, Name: facet.Name}}] = true
			}
		}
		return rows, nil
	}
	before, err := tuples(beforeIndex)
	if err != nil {
		return nil, err
	}
	after, err := tuples(afterIndex)
	if err != nil {
		return nil, err
	}
	for identity := range before {
		if after[identity] {
			delete(before, identity)
		}
	}
	if len(before) == 0 {
		return nil, nil
	}
	if readErr != nil {
		return nil, readErr
	}
	rows, err := decodeStoredProviderOffers(raw)
	if err != nil {
		return nil, err
	}
	count := len(rows)
	rows = slices.DeleteFunc(rows, func(row storedProviderOffers) bool { return before[row.Identity] })
	if len(rows) == count {
		return nil, nil
	}
	data, err := registrationJSON(rows)
	if err != nil {
		return nil, err
	}
	retirement := &providerOfferRetirement{path: path, old: raw, new: data}
	return retirement, writeStoredProviderOffers(ctx, path, casapi.Value{Data: raw}, data)
}

// A write error alone does not establish a failed Registry publication. Only
// the exact old index proves the old offers can be restored.
func (r *providerOfferRetirement) restoreKnownFailure(index string, before []byte) error {
	if r == nil {
		return nil
	}
	// This is synchronous owner cleanup under the descriptor CAS. The failed
	// request's cancellation or commit check cannot own the rollback.
	ctx, cancel := context.WithTimeout(context.Background(), applicationV3SettleWait)
	defer cancel()
	actual, err := cas.ReadLimitContext(ctx, index, applicationV3IndexLimit)
	if err != nil || (actual == nil) != (before == nil) || !bytes.Equal(actual, before) {
		return err
	}
	current, err := cas.ReadLimitContext(ctx, r.path, providerOffersFileLimit)
	if err != nil || bytes.Equal(current, r.old) {
		return err
	}
	if !bytes.Equal(current, r.new) {
		return errOffersUnreadable
	}
	return writeStoredProviderOffers(ctx, r.path, casapi.Value{Data: r.new}, r.old)
}

// readOfferRegistration repeats the Registry's bounded snapshot read under
// its descriptor CAS. Work on a private copy and never restore, repair, move
// or reclaim registry files on an offers read.
func (d *applicationDirectory) readOfferRegistration(ctx context.Context, read func(*applicationV3Registrations) error) error {
	if d == nil || !d.lock(ctx) {
		return errOffersUnreadable
	}
	defer d.releaseDirectoryLock()
	if d.v3 == nil {
		return errOffersUnreadable
	}
	return d.withRegistrationDescriptorLocked(ctx, func(descriptors []byte) ([]byte, error) {
		if _, err := decodeLegacyApplications(descriptors); err != nil {
			return nil, errOffersUnreadable
		}
		snapshot := &applicationV3Registrations{dir: d.v3.dir, decode: d.v3.decode}
		unreadable, err := snapshot.readOnceLocked(ctx)
		if err != nil || len(unreadable) != 0 {
			return nil, errOffersUnreadable
		}
		snapshot.loadHoldsLocked()
		if snapshot.holds.incomplete || snapshot.holds.unknown {
			return nil, errOffersUnreadable
		}
		return descriptors, read(snapshot)
	})
}

func (d *applicationDirectory) saveProviderOffers(ctx context.Context, holder providerOfferHolder, raw []byte) registration.Change {
	unavailable := registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "offers:store"}
	out := unavailable
	// Retain the same Directory and descriptor CAS for the holder check and
	// the sidecar write. No Registry record changes in this transaction.
	err := d.readOfferRegistration(ctx, func(snapshot *applicationV3Registrations) error {
		current, _ := snapshot.keptOfferHolder(holder.Identity.Key, holder.Identity.Facet.Name)
		if current != holder {
			out = registration.Change{Outcome: registration.OutcomeConflict, Reason: "revision"}
			return nil
		}
		path := providerOfferPath(snapshot)
		rows, base, err := readStoredProviderOffers(ctx, path)
		if err != nil {
			return err
		}
		var previous []byte
		rows = slices.DeleteFunc(rows, func(row storedProviderOffers) bool {
			if row.Identity != holder.Identity {
				return false
			}
			previous = row.Offers
			return true
		})
		if raw != nil {
			rows = append(rows, storedProviderOffers{Identity: holder.Identity, Offers: raw})
		}
		if len(rows) > maxProviders {
			return errOffersUnreadable
		}
		data, err := registrationJSON(rows)
		if err != nil {
			return err
		}
		d.invalidateOfferViewLocked()
		if !bytes.Equal(previous, raw) {
			for token, plan := range d.offerPlans {
				if plan.identity == holder.Identity {
					delete(d.offerPlans, token)
				}
			}
		}
		if err = writeStoredProviderOffers(ctx, path, base, data); err != nil {
			return err
		}
		out = registration.Change{Outcome: registration.OutcomeApplied, Revision: holder.Revision}
		return nil
	})
	if err != nil {
		return unavailable
	}
	return out
}

func (r *registryV3Receiver) DeclareOffers(provider string, offers []registration.ModelOffer) (registration.Change, error) {
	unavailable := registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "offers:store"}
	forbidden := registration.Change{Outcome: registration.OutcomeForbidden, Reason: "identity:provider"}
	invalid := registration.Change{Outcome: registration.OutcomeInvalid, Reason: "offers:invalid"}
	peer, err := r.call.Peer()
	if err != nil {
		return forbidden, nil
	}
	caller, admission := identity.AdmitOwner(peer, listen.Program, r.host.owner)
	if admission != identity.OwnerAdmitted || identity.ValidOneBoxSubject(caller.Program) {
		return forbidden, nil
	}
	if !providerName.MatchString(provider) {
		return invalid, nil
	}
	d := r.host.registry.programDirectory()
	var holder providerOfferHolder
	var facet *registration.ProviderFacet
	if err = d.readOfferRegistration(r.ctx, func(snapshot *applicationV3Registrations) error {
		holder, facet = snapshot.keptOfferHolder(caller.Program, provider)
		return nil
	}); err != nil {
		return unavailable, nil
	}
	if facet == nil || !oasetup.SamePrograms(caller.Program, holder.Source.Program) {
		return forbidden, nil
	}
	page := registration.ProviderOffers{Provider: provider, Offers: offers}
	raw, err := registrationEncoded(registration.EncodeProviderOffers, &page)
	if err != nil || !validProviderOffers(facet, offers) || !providerOffersReplyFits(registration.OffersPage{
		Outcome: registration.OutcomePage, Providers: []registration.ProviderOffers{page}, Next: strings.Repeat("0", 256),
	}) {
		return invalid, nil
	}
	if len(offers) == 0 {
		raw = nil
	}
	held, err := openRegistryProgramImage(r.ctx, peer, holder.Source.Program)
	if err != nil {
		return forbidden, nil
	}
	defer held.Close()
	source := holder.Source
	if applicationV3HeldKey(held) != source.FileKey || held.Code != source.Code || held.Proof != source.Proof ||
		source.Proof == identity.ProofUnsigned && source.ImageSHA256 == "" {
		return forbidden, nil
	}
	if source.ImageSHA256 != "" {
		hash, err := oasetup.RegistryHeldImageSHA256(r.ctx, held)
		if err != nil || hash != source.ImageSHA256 {
			return forbidden, nil
		}
	}
	if held.Recheck(r.ctx) != nil || r.call.Recheck() != nil {
		return forbidden, nil
	}
	// The native occurrence and compared bytes stay held through the same
	// Registry transaction and bounded sidecar replace. All native checks above
	// precede the descriptor lock.
	return d.saveProviderOffers(r.ctx, holder, raw), nil
}

func (s *applicationV3Registrations) visibleProviderOffers(ctx context.Context) ([]storedProviderOffers, error) {
	rows, _, err := readStoredProviderOffers(ctx, providerOfferPath(s))
	if err != nil {
		return nil, err
	}
	var visible []storedProviderOffers
	for _, row := range rows {
		current, facet := s.keptOfferHolder(row.Identity.Key, row.Identity.Facet.Name)
		if facet == nil || current.Identity != row.Identity {
			continue
		}
		list, err := registration.DecodeProviderOffers(row.Offers)
		if err != nil {
			return nil, errOffersUnreadable
		}
		if kept := slices.DeleteFunc(slices.Clone(list.Offers), product.OfferNamesCredential); len(kept) != len(list.Offers) {
			log.Printf("providers: %s offers %d model(s) whose source names a credential; they are left out", row.Identity.Facet.Name, len(list.Offers)-len(kept))
			if len(kept) == 0 {
				continue
			}
			list.Offers = kept
			if row.Offers, err = registrationEncoded(registration.EncodeProviderOffers, list); err != nil {
				return nil, errOffersUnreadable
			}
		}
		if !validProviderOffers(facet, list.Offers) {
			return nil, errOffersUnreadable
		}
		visible = append(visible, row)
	}
	return visible, nil
}

// invalidateOfferViewLocked withdraws an in-process observation before the
// owning Registry write or repair may affect its record or sidecar. It
// neither changes saved offers nor waits for a Router reader.
func (d *applicationDirectory) invalidateOfferViewLocked() {
	if d.offerViewChanged != nil {
		close(d.offerViewChanged)
		d.offerViewChanged = nil
	}
}

type registryOfferView struct {
	rows  []storedProviderOffers
	files map[string]providerFile
	// kin maps each provider facet's name to every provider facet of the
	// registration that declares it, turned on or off.
	kin     map[string][]registration.ProviderFacet
	changed <-chan struct{}
}

func (d *applicationDirectory) readRegistryOfferView(ctx context.Context) (registryOfferView, error) {
	var view registryOfferView
	err := d.readOfferRegistration(ctx, func(snapshot *applicationV3Registrations) error {
		rows, err := snapshot.visibleProviderOffers(ctx)
		if err != nil {
			return err
		}
		view.files = make(map[string]providerFile, len(rows))
		view.kin = map[string][]registration.ProviderFacet{}
		for _, record := range snapshot.programs {
			for _, facet := range record.Spec.Providers {
				view.kin[facet.Name] = append(view.kin[facet.Name], record.Spec.Providers...)
			}
		}
		for _, row := range rows {
			id := row.Identity
			files, err := snapshot.programProviderProjection(ctx, id.Key, false)
			if err != nil {
				return err
			}
			for _, file := range files {
				if file.ProviderFacet == nil || file.Disabled || file.Declaration.Name != id.Facet.Name ||
					file.RegistrationKey != id.Key || file.Generation != id.Epoch {
					continue
				}
				if _, exists := view.files[id.Facet.Name]; exists {
					return errOffersUnreadable
				}
				view.files[id.Facet.Name] = file
				view.rows = append(view.rows, row)
			}
		}
		if d.offerViewChanged == nil {
			d.offerViewChanged = make(chan struct{})
		}
		view.changed = d.offerViewChanged
		return nil
	})
	return view, err
}

func (p *runtimeProviders) offerViewCurrent(d *applicationDirectory, bindings *hostBindingPublication, view registryOfferView) bool {
	select {
	case <-view.changed:
		return false
	default:
		return p.readyRegistrationDirectory.Load() == d && p.hostBindings.current.Load() == bindings
	}
}

func (p *runtimeProviders) keptOfferBinding(file providerFile, bindings *hostBindingPublication, disabled map[string]bool) (string, bool) {
	name := file.Declaration.Name
	if name == "" || file.Source != declarationSourceOperator && disabled[name] {
		return "", true
	}
	selected, known := bindings.view[name]
	if !known && bindings.held {
		return "", false
	}
	binding := p.withCurrentProductObservations([]providerFile{file})[0].bindingID()
	if known && (!selected.serving || selected.binding != binding) {
		return "", true
	}
	return binding, true
}

func (p *runtimeProviders) routerModelOffers(ctx context.Context, hosts []*router.Host, held []router.HeldObject) ([]router.ModelEngine, func() bool, error) {
	d := p.readyRegistrationDirectory.Load()
	if d == nil || p.hostBindings == nil || ctx.Err() != nil {
		return nil, nil, errOffersUnreadable
	}
	bindings := p.hostBindings.current.Load()
	if bindings == nil || !bindings.adopted || bindings.pending != 0 || bindings.view == nil {
		return nil, nil, errOffersUnreadable
	}
	ctx, cancel := context.WithTimeout(ctx, providerRegistrationReadBudget)
	defer cancel()
	view, err := d.readRegistryOfferView(ctx)
	if err != nil {
		return nil, nil, err
	}
	current := func() bool { return p.offerViewCurrent(d, bindings, view) }
	if len(view.rows) == 0 {
		return nil, current, nil
	}
	disabled, err := p.readOfferDisabledDeclarations(ctx)
	if err != nil || !current() {
		return nil, nil, errOffersUnreadable
	}
	account, err := p.principal.Account()
	if err != nil {
		return nil, nil, err
	}
	reader := &routerOfferPages{ctx: ctx, rows: view.rows, epoch: d.epoch, caller: inference.Subject{Account: account}, current: current}
	transport := &registryV3BoundTransport{dispatcher: &registration.RegistryV3Dispatcher{Handler: reader}}
	pages, err := readRouterOfferPages(registration.NewRegistryV3Client(transport).ListOffers)
	if err != nil || !current() {
		return nil, nil, errOffersUnreadable
	}
	byName := make(map[string]*router.Host, len(hosts))
	for _, host := range hosts {
		byName[host.Name] = host
	}
	localDigests := make(map[string]bool, len(held))
	for _, object := range held {
		if object.Evidence == content.EvidenceHashed && object.Store != archive.StoreName {
			localDigests[object.Digest] = true
		}
	}
	var out []router.ModelEngine
	for _, offers := range pages {
		binding, ready := p.keptOfferBinding(view.files[offers.Provider], bindings, disabled)
		if !ready {
			return nil, nil, errOffersUnreadable
		}
		if binding == "" {
			continue
		}
		if host := byName[offers.Provider]; host != nil && (host.Hosted || host.Domain != "" || host.BindingID != binding) {
			continue
		}
		for _, offer := range offers.Offers {
			if slices.ContainsFunc(offer.Files, func(file registration.OfferFile) bool { return !localDigests[file.Artifact.Digest] }) {
				out = append(out, router.ModelEngine{Host: offers.Provider, Model: offer.Model, Engine: offer.Engine,
					Profiles: offer.Modalities, Source: "offer"})
			}
		}
	}
	return out, current, nil
}

// The runtime's own survey uses the generated ListOffers frames over an exact
// immutable Registry observation. This dispatcher is never installed on a
// listener; the public Registry reader still checks its native caller.
type routerOfferPages struct {
	registration.RegistryV3
	ctx     context.Context
	rows    []storedProviderOffers
	epoch   string
	caller  inference.Subject
	current func() bool
}

func (r *routerOfferPages) ListOffers(cursor string) (registration.OffersPage, error) {
	if !r.current() {
		return offersRefusal(registration.OutcomeUnavailable), nil
	}
	return pageProviderOffers(r.ctx, r.epoch, r.caller, cursor, r.rows), nil
}

func readRouterOfferPages(list func(string) (registration.OffersPage, error)) ([]registration.ProviderOffers, error) {
	var rows []registration.ProviderOffers
	cursor := ""
	for range maxProviders {
		page, err := list(cursor)
		if err != nil || page.Outcome != registration.OutcomePage || len(rows)+len(page.Providers) > maxProviders {
			return nil, errOffersUnreadable
		}
		rows = append(rows, page.Providers...)
		if page.Next == "" {
			return rows, nil
		}
		if page.Next == cursor || len(page.Providers) == 0 {
			return nil, errOffersUnreadable
		}
		cursor = page.Next
	}
	return nil, errOffersUnreadable
}

// offersRefusal is an OffersPage that is not a page: no providers and an
// empty continuation (ruling AP 2).
func offersRefusal(outcome registration.Outcome) registration.OffersPage {
	return registration.OffersPage{Outcome: outcome, Providers: []registration.ProviderOffers{}}
}

func (r *registryV3Receiver) ListOffers(cursor string) (registration.OffersPage, error) {
	caller := r.caller()
	if outcome, _ := r.host.registry.registrationGate(r.peerContext(), caller); outcome != 0 {
		return offersRefusal(registration.OutcomeForbidden), nil
	}
	d := r.host.registry.programDirectory()
	var visible []storedProviderOffers
	err := d.readOfferRegistration(r.ctx, func(snapshot *applicationV3Registrations) error {
		var err error
		visible, err = snapshot.visibleProviderOffers(r.ctx)
		return err
	})
	if err != nil {
		return offersRefusal(registration.OutcomeUnavailable), nil
	}
	page := pageProviderOffers(r.ctx, d.epoch, caller, cursor, visible)
	if outcome, _ := r.host.registry.registrationGate(r.peerContext(), caller); outcome != 0 {
		return offersRefusal(registration.OutcomeForbidden), nil
	}
	return page, nil
}

// pageProviderOffers packs whole provider lists in name order. A cursor
// another caller, epoch or reading minted answers gap; one provider list
// over the reply limit answers unavailable.
func pageProviderOffers(ctx context.Context, epoch string, caller inference.Subject, cursor string, rows []storedProviderOffers) registration.OffersPage {
	slices.SortFunc(rows, func(a, b storedProviderOffers) int {
		return strings.Compare(a.Identity.Facet.Name, b.Identity.Facet.Name)
	})
	raw, err := registrationJSON(rows)
	if err != nil {
		return offersRefusal(registration.OutcomeUnavailable)
	}
	revision := applicationV3Hash(raw)
	offset := 0
	if cursor != "" {
		offset, err = strconv.Atoi(cursor[strings.LastIndexByte(cursor, '.')+1:])
		if err != nil || offset <= 0 || offset >= len(rows) || cursor != registrationCursor(epoch, caller, revision, offset) {
			return offersRefusal(registration.OutcomeGap)
		}
	}
	page := registration.OffersPage{Outcome: registration.OutcomePage, Providers: []registration.ProviderOffers{}}
	for i := offset; i < len(rows); i++ {
		if ctx.Err() != nil {
			return offersRefusal(registration.OutcomeUnavailable)
		}
		value, err := registration.DecodeProviderOffers(rows[i].Offers)
		if err != nil {
			return offersRefusal(registration.OutcomeUnavailable)
		}
		trial := registration.OffersPage{Outcome: registration.OutcomePage, Providers: append(page.Providers, *value)}
		if i+1 < len(rows) {
			trial.Next = registrationCursor(epoch, caller, revision, i+1)
		}
		if !providerOffersReplyFits(trial) {
			if i == offset {
				return offersRefusal(registration.OutcomeUnavailable)
			}
			break
		}
		page = trial
	}
	return page
}

type providerOffersPageReceiver struct {
	registration.RegistryV3
	page registration.OffersPage
}

func (r *providerOffersPageReceiver) ListOffers(string) (registration.OffersPage, error) {
	return r.page, nil
}

func providerOffersReplyFits(page registration.OffersPage) bool {
	transport := &registryV3BoundTransport{dispatcher: &registration.RegistryV3Dispatcher{
		Handler: &providerOffersPageReceiver{page: page},
	}}
	_, err := registration.NewRegistryV3Client(transport).ListOffers("")
	return err == nil && transport.size <= 1<<20
}
