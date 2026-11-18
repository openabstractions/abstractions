package main

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	modelwire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-watch/go/cursor"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The Registry and wire limits also bound how many simultaneously visible
// offers could receive a plan. The retained encodings have their own byte cap.
const maxModelOfferPlans = maxProviders * 256

type modelOfferCaller struct {
	subject    rights.Subject
	pid        int
	birth      int64
	generation uint32
}

type modelOfferPlan struct {
	caller   modelOfferCaller
	identity providerOfferKey
	revision string
	position int
	encoded  string
	// product and path bind an installed package's offer (ruling AK); its
	// revision is then the file's SHA-256 and identity stays empty.
	product string
	path    string
}

func (r *applicationsOperatorReceiver) modelOfferCaller() (modelOfferCaller, bool) {
	if r.call == nil {
		return modelOfferCaller{}, false
	}
	peer, err := r.call.Peer()
	if err != nil {
		return modelOfferCaller{}, false
	}
	d := r.host.directory
	caller := (&applicationsReceiver{host: r.host, call: r.call, ctx: r.ctx}).verifiedCaller(peer)
	if caller.Program == "" || identity.ValidOneBoxSubject(caller.Program) || d.connectPeer == nil || !d.connectPeer(r.ctx, peer) {
		return modelOfferCaller{}, false
	}
	process, err := peer.Process.AtLeast(identity.ProofBound)
	if err != nil || process.PID <= 0 || process.Recycled || process.StartTime.IsZero() && process.Generation == 0 {
		return modelOfferCaller{}, false
	}
	actor := modelOfferCaller{subject: caller, pid: process.PID, generation: process.Generation}
	if !process.StartTime.IsZero() {
		actor.birth = process.StartTime.UnixNano()
	}
	return actor, true
}

func (r *applicationsOperatorReceiver) ReadModelOffer(provider, model, engine string) (applications.ModelOfferDownloadPlan, error) {
	caller, ok := r.modelOfferCaller()
	if !ok {
		return applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeForbidden, Reason: "caller"}, nil
	}
	return r.host.directory.readModelOfferPlan(r.ctx, caller, provider, model, engine, r.call.Recheck), nil
}

// modelOfferReading is one current reading of the offers the bound Panel may
// see (rulings AH, AK and AP): every kept provider's declared offers and the
// offers of installed engine packages. Rows are ordered by provider, model
// and engine. revisions holds each stored row's revision, kept or not, and
// installed each proven models.json's SHA-256 by product and path, for
// retiring plans.
type modelOfferReading struct {
	p         *runtimeProviders
	bindings  *hostBindingPublication
	view      registryOfferView
	revisions map[providerOfferKey]string
	installed map[[2]string]string
	rows      []modelOfferRow
}

// modelOfferRow is one offer of a kept provider or of an installed package
// (pkg). total is the offer's whole positive size, or zero when a file's pin
// is not a positive sha256 size.
type modelOfferRow struct {
	identity providerOfferKey
	pkg      *installedPackageOffers
	revision string
	position int
	offer    registration.ModelOffer
	total    int64
}

func (r modelOfferRow) provider() string {
	if r.pkg != nil {
		return r.pkg.file.Engine
	}
	return r.identity.Facet.Name
}

func (r modelOfferRow) plan(caller modelOfferCaller, encoded string) modelOfferPlan {
	plan := modelOfferPlan{caller: caller, identity: r.identity, revision: r.revision, position: r.position, encoded: encoded}
	if r.pkg != nil {
		plan.product, plan.path = r.pkg.file.Product, r.pkg.file.Path
	}
	return plan
}

// retains reports whether a retained plan still names an offer of this
// reading's sources.
func (r modelOfferReading) retains(plan modelOfferPlan) bool {
	if plan.path != "" {
		return r.installed[[2]string{plan.product, plan.path}] == plan.revision
	}
	return r.revisions[plan.identity] == plan.revision
}

// offerTotal is the offer's whole positive size, or zero when a file's pin is
// not a positive sha256 size.
func offerTotal(offer registration.ModelOffer) int64 {
	var total int64
	for _, file := range offer.Files {
		if !strings.HasPrefix(file.Artifact.Digest, "sha256:") || file.Artifact.Size <= 0 || file.Artifact.Size > math.MaxInt64-total {
			return 0
		}
		total += file.Artifact.Size
	}
	return total
}

// readModelOffersWaiting is readModelOffers for the Models page's list and
// its Download: while the Registry or the host bindings change, it waits
// for the change to end and reads again; false means the caller's time
// ended first.
func (d *applicationDirectory) readModelOffersWaiting(ctx context.Context) (modelOfferReading, bool) {
	for {
		var changed <-chan struct{}
		if p := d.hostBindingOwner.Load(); p != nil && p.hostBindings != nil {
			changed = p.hostBindings.stateChanged()
		}
		reading, ok := d.readModelOffers(ctx)
		if ok || changed == nil {
			return reading, ok
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return reading, false
		}
	}
}

// readModelOffers is the one source of the Panel's offers: ReadModelOffer
// selects from it and ListModelOffers pages it. False means the Registry
// reading or the host bindings are not current.
func (d *applicationDirectory) readModelOffers(ctx context.Context) (modelOfferReading, bool) {
	p := d.hostBindingOwner.Load()
	if p == nil || p.hostBindings == nil || p.readyRegistrationDirectory.Load() != d {
		return modelOfferReading{}, false
	}
	bindings := p.hostBindings.current.Load()
	if bindings == nil || !bindings.adopted || bindings.pending != 0 || bindings.view == nil {
		return modelOfferReading{}, false
	}
	view, err := d.readRegistryOfferView(ctx)
	if err != nil {
		return modelOfferReading{}, false
	}
	disabled, err := p.readOfferDisabledDeclarations(ctx)
	if err != nil || !p.offerViewCurrent(d, bindings, view) {
		return modelOfferReading{}, false
	}
	reading := modelOfferReading{p: p, bindings: bindings, view: view, revisions: make(map[providerOfferKey]string, len(view.rows)), installed: map[[2]string]string{}}
	// An offer is one provider's: another provider's offer of the same
	// model on the same engine keeps its own row.
	declared := map[[3]string]bool{}
	for _, row := range view.rows {
		revision := applicationV3Hash(row.Offers)
		reading.revisions[row.Identity] = revision
		provider := row.Identity.Facet.Name
		binding, ready := p.keptOfferBinding(view.files[provider], bindings, disabled)
		if !ready {
			return modelOfferReading{}, false
		}
		if binding == "" {
			continue
		}
		list, err := registration.DecodeProviderOffers(row.Offers)
		if err != nil {
			log.Printf("applications: the kept offers of %s are unreadable and show no rows: %v", provider, err)
			continue
		}
		for i, offer := range list.Offers {
			declared[[3]string{provider, offer.Model, offer.Engine}] = true
			if offerNeedsAcceptance(offer, provider) {
				continue
			}
			reading.rows = append(reading.rows, modelOfferRow{identity: row.Identity, revision: revision, position: i, offer: offer, total: offerTotal(offer)})
		}
	}
	// An installed package's offers show before its registration declares
	// them. Its provider's declared offer of the same model on the same
	// engine replaces the package's row, and one provider's offer read from
	// two package files shows once.
	for _, pkg := range append(readInstalledPackageOffers(ctx), p.packageRootOffers()...) {
		pkg := &pkg
		reading.installed[[2]string{pkg.file.Product, pkg.file.Path}] = pkg.sha
		for i, offer := range pkg.offers {
			key := [3]string{packageOfferProvider(pkg.file), offer.Model, offer.Engine}
			if !declared[key] && !offerNeedsAcceptance(offer, pkg.file.Engine) {
				declared[key] = true
				reading.rows = append(reading.rows, modelOfferRow{pkg: pkg, revision: pkg.sha, position: i, offer: offer, total: offerTotal(offer)})
			}
		}
	}
	held := offerHeldObjects(p)
	var fit modelwire.FitResult
	if read := d.offerFit.Load(); read != nil {
		fit = (*read)(ctx)
	}
	reading.rows = slices.DeleteFunc(reading.rows, func(row modelOfferRow) bool {
		return offerHeld(row.offer, held) || offerServed(row.offer, view.kin[row.provider()], row.provider()) ||
			offerDoesNotFit(row.offer, fit, row.provider())
	})
	slices.SortFunc(reading.rows, func(a, b modelOfferRow) int {
		return cmp.Or(strings.Compare(a.provider(), b.provider()), strings.Compare(a.offer.Model, b.offer.Model), strings.Compare(a.offer.Engine, b.offer.Engine))
	})
	return reading, true
}

// packageOfferProvider is the provider facet that declares an installed
// package's offers: a package root's facet, or the facet a catalogued
// installer package's manifest names.
func packageOfferProvider(file product.EngineOffersFile) string {
	if strings.HasPrefix(file.Product, packageOffersProduct) {
		return file.Engine
	}
	if manifest, ok := product.CatalogEnginePackage(file.Engine); ok && manifest.Name != "" {
		return manifest.Name
	}
	return file.Engine
}

// offerHeldObjects is what the router was last told the stores hold. Tests
// replace it.
var offerHeldObjects = func(p *runtimeProviders) []router.HeldObject {
	if p == nil || p.hostBindings == nil || p.hostBindings.router == nil {
		return nil
	}
	return p.hostBindings.router.Held()
}

// offerHeld reports an offer every file of which a store holds by its
// digest, hashed or read from another app's record, under any name: the
// person has the model and Download fetches nothing for it. A file held by
// its name alone keeps the row.
func offerHeld(offer registration.ModelOffer, held []router.HeldObject) bool {
	if len(offer.Files) == 0 {
		return false
	}
	for _, file := range offer.Files {
		if !slices.ContainsFunc(held, func(o router.HeldObject) bool {
			return o.Digest == file.Artifact.Digest && (o.Evidence == content.EvidenceHashed || o.Evidence == content.EvidenceForeign)
		}) {
			return false
		}
	}
	return true
}

// offerServed reports an offer whose model a facet of its provider's
// registration already names for one of the offer's modalities, whether
// that provider runs, starts or is turned off: the person has the model, as
// a set an earlier version placed or a model hosted before, and Download
// fetches nothing for it. A recipe of that model one of whose parts no
// store holds keeps the row.
func offerServed(offer registration.ModelOffer, kin []registration.ProviderFacet, provider string) bool {
	for _, facet := range kin {
		named := slices.ContainsFunc(facet.Models, func(m registration.ScopedModel) bool {
			return m.Model == offer.Model && (len(offer.Modalities) == 0 || slices.Contains(offer.Modalities, m.Modality))
		})
		if !named {
			continue
		}
		if at := slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == offer.Model }); at >= 0 && !recipeStored(facet.Recipes[at]) {
			continue
		}
		if _, said := servedOfferLogged.LoadOrStore(facet.Name+"\x00"+offer.Model+"\x00"+provider, true); !said {
			log.Printf("applications: %s already serves %s, so the %s offer of it from %s shows no Download row", facet.Name, offer.Model, offer.Engine, provider)
		}
		return true
	}
	return false
}

// servedOfferLogged keeps one log line per serving facet, model and
// offering provider.
var servedOfferLogged sync.Map

// recipeStored reports a recipe each of whose part roles has a store
// object.
func recipeStored(recipe registration.ModelRecipe) bool {
	for _, o := range recipe.Objects {
		if o.Store == "" && !slices.ContainsFunc(recipe.Objects, func(s registration.RecipeObject) bool { return s.Role == o.Role && s.Store != "" }) {
			return false
		}
	}
	return true
}

// offerDoesNotFit reports an offer this PC's model memory cannot run,
// as Setup's catalogue judges it: the catalogue entry of the offer's one
// file by digest, else the offer's launch need,
// against Fit's pool. A Fit that did not answer hides nothing.
func offerDoesNotFit(offer registration.ModelOffer, fit modelwire.FitResult, provider string) bool {
	if fit.Outcome != modelwire.FitOutcomeFitted {
		return false
	}
	need := product.OfferNeed(offer)
	if len(offer.Files) == 1 {
		for _, entry := range fit.Entries {
			if entry.Machine == "" && entry.Digest != "" && entry.Digest == offer.Files[0].Artifact.Digest {
				if entry.Fit == modelwire.FitFits {
					return false
				}
				need = entry.NeedBytes
			}
		}
	}
	if need <= fit.PoolBytes {
		return false
	}
	log.Printf("applications: the %s offer of %s from %s needs %d bytes of model memory, this PC has %d, and it shows no Download row", offer.Engine, offer.Model, provider, need, fit.PoolBytes)
	return true
}

// offerNeedsAcceptance reports an offer whose licence carries terms the
// person accepts before use. Download takes no such offer until the Panel
// can ask for that acceptance; it shows no row, with one log line.
func offerNeedsAcceptance(offer registration.ModelOffer, provider string) bool {
	if offer.Terms == "" {
		return false
	}
	log.Printf("applications: the %s offer of %s from %s carries terms to accept (%s) and shows no Download row", offer.Engine, offer.Model, provider, offer.Terms)
	return true
}

func (r modelOfferReading) current(d *applicationDirectory) bool {
	return r.p.offerViewCurrent(d, r.bindings, r.view)
}

func (d *applicationDirectory) readModelOfferPlan(ctx context.Context, caller modelOfferCaller, provider, model, engine string, recheck func() error) applications.ModelOfferDownloadPlan {
	ctx, cancel := context.WithTimeout(ctx, providerRegistrationReadBudget)
	defer cancel()
	for {
		plan, stale := d.readModelOfferPlanOnce(ctx, caller, provider, model, engine, recheck)
		if !stale || ctx.Err() != nil {
			return plan
		}
	}
}

// readModelOfferPlanOnce is one reading of readModelOfferPlan; stale
// reports a reading that changed before its plan was kept, which the caller
// reads again.
func (d *applicationDirectory) readModelOfferPlanOnce(ctx context.Context, caller modelOfferCaller, provider, model, engine string, recheck func() error) (applications.ModelOfferDownloadPlan, bool) {
	unavailable := applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnavailable, Reason: "offers:unavailable"}
	unknown := applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnknown, Reason: "offer"}
	reading, ok := d.readModelOffersWaiting(ctx)
	if !ok {
		return unavailable, false
	}
	index := slices.IndexFunc(reading.rows, func(row modelOfferRow) bool {
		return row.provider() == provider && row.offer.Model == model && row.offer.Engine == engine
	})
	if index < 0 {
		return unknown, false
	}
	row := reading.rows[index]
	if row.total <= 0 {
		return unavailable, false
	}
	chosen := &row.offer
	encoded, err := registrationEncoded(registration.EncodeModelOffer, chosen)
	if err != nil {
		return unavailable, false
	}
	plan := row.plan(caller, string(encoded))
	token, err := applicationToken()
	if err != nil {
		return unavailable, false
	}
	total := row.total
	result := applications.ModelOfferDownloadPlan{Outcome: applications.OutcomePage, Offer: chosen, TotalSize: &total, Token: token}
	if !applicationV3ReplyFits(result) {
		return applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnavailable, Reason: "bound:reply_bytes"}, false
	}
	if recheck() != nil {
		return applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeForbidden, Reason: "caller"}, false
	}
	if !d.lock(ctx) {
		return unavailable, false
	}
	defer d.releaseDirectoryLock()
	if !reading.current(d) || ctx.Err() != nil {
		return unavailable, ctx.Err() == nil
	}
	for key := range d.offerClaims {
		d.offerClaimLocked(key)
	}
	used, tokens := 0, len(d.offerClaims)
	var previous string
	for key, retained := range d.offerPlans {
		claim := d.offerClaims[key]
		if !reading.retains(retained) {
			delete(d.offerPlans, key)
			continue
		}
		used += len(retained.encoded)
		if claim == nil {
			tokens++
			if retained == plan {
				previous = key
			}
		}
	}
	if previous != "" {
		token = previous
	} else {
		if _, exists := d.offerPlans[token]; exists || d.offerClaims[token] != nil || tokens >= maxModelOfferPlans || len(plan.encoded) > providerOffersFileLimit-used {
			return unavailable, false
		}
		if d.offerPlans == nil {
			d.offerPlans = make(map[string]modelOfferPlan)
		}
		d.offerPlans[token] = plan
	}
	result.Token = token
	return result, false
}

// ListModelOffers pages the bound Panel's Download rows (ruling AP 1).
func (r *applicationsOperatorReceiver) ListModelOffers(cursor string) (applications.ModelOfferPage, error) {
	caller, ok := r.modelOfferCaller()
	if !ok {
		return modelOfferPageRefusal(applications.OutcomeForbidden, "caller"), nil
	}
	page := r.host.directory.listModelOffers(r.ctx, caller, cursor)
	if r.call.Recheck() != nil {
		return modelOfferPageRefusal(applications.OutcomeForbidden, "caller"), nil
	}
	return page, nil
}

func modelOfferPageRefusal(outcome applications.Outcome, reason string) applications.ModelOfferPage {
	return applications.ModelOfferPage{Outcome: outcome, Reason: reason, Rows: []applications.ModelOfferRow{}}
}

// maxModelOfferRows is the page's declared row bound.
const maxModelOfferRows = 256

// modelOfferCursor authenticates the offset and reading under this directory's
// private key, including the full native caller occurrence.
func (d *applicationDirectory) modelOfferCursor(caller modelOfferCaller, revision string, offset string) string {
	input, _ := json.Marshal([]string{
		"model-offers", d.epoch, caller.subject.Account, caller.subject.Program,
		strconv.Itoa(caller.pid), strconv.FormatInt(caller.birth, 10),
		strconv.FormatUint(uint64(caller.generation), 10), revision, offset,
	})
	mac := hmac.New(sha256.New, d.offerPageKey[:])
	mac.Write(input)
	return modelOfferCursorCodec.Encode(cursor.Envelope{Epoch: revision, Scope: hex.EncodeToString(mac.Sum(nil)), Payload: offset})
}

// modelOfferCursorCodec is revision.tag.offset: the list revision makes a
// cursor stale, the MAC tag binds the caller and the offset is the position.
var modelOfferCursorCodec = cursor.Codec{Separator: ".", Scoped: true}

func (d *applicationDirectory) readModelOfferCursor(caller modelOfferCaller, value string) (int, string, bool) {
	envelope, ok := modelOfferCursorCodec.Parse(value)
	revision, tag, position := envelope.Epoch, envelope.Scope, envelope.Payload
	offset, err := strconv.Atoi(position)
	if !ok || len(revision) != 2*sha256.Size || len(tag) != 2*sha256.Size || err != nil || offset <= 0 || position != strconv.Itoa(offset) {
		return 0, "", false
	}
	if !hmac.Equal([]byte(value), []byte(d.modelOfferCursor(caller, revision, position))) {
		return 0, "", false
	}
	return offset, revision, true
}

// listModelOffers packs whole rows in (provider, model, engine) order. The
// cursor binds the caller, the runtime epoch, this reading and the
// offset after the last row returned; any other cursor answers stale. A row
// whose files lack positive sha256 sizes is left out with a log line.
func (d *applicationDirectory) listModelOffers(ctx context.Context, caller modelOfferCaller, cursor string) applications.ModelOfferPage {
	ctx, cancel := context.WithTimeout(ctx, providerRegistrationReadBudget)
	defer cancel()
	for {
		page, stale := d.listModelOffersOnce(ctx, caller, cursor)
		if !stale || ctx.Err() != nil {
			return page
		}
	}
}

// listModelOffersOnce is one page of listModelOffers; stale reports a
// reading that changed while it was paged, which the caller reads again.
func (d *applicationDirectory) listModelOffersOnce(ctx context.Context, caller modelOfferCaller, cursor string) (applications.ModelOfferPage, bool) {
	if len(cursor) > 256 {
		return modelOfferPageRefusal(applications.OutcomeStale, "cursor"), false
	}
	offset := 0
	var cursorRevision string
	if cursor != "" {
		var valid bool
		offset, cursorRevision, valid = d.readModelOfferCursor(caller, cursor)
		if !valid {
			return modelOfferPageRefusal(applications.OutcomeStale, "cursor"), false
		}
	}
	reading, ok := d.readModelOffersWaiting(ctx)
	if !ok {
		return modelOfferPageRefusal(applications.OutcomeUnavailable, "offers:unavailable"), false
	}
	type pageRow struct {
		Row      applications.ModelOfferRow
		Identity *providerOfferKey `json:",omitempty"` // a provider's row
		Product  string            `json:",omitempty"` // an installed package's row
		Path     string            `json:",omitempty"`
		Revision string
		Position int
	}
	rows := make([]pageRow, 0, len(reading.rows))
	for _, row := range reading.rows {
		if row.total <= 0 {
			log.Printf("applications: the %s offer of %s from %s has no whole size and shows no Download row", row.offer.Engine, row.offer.Model, row.provider())
			continue
		}
		page := pageRow{
			Row:      applications.ModelOfferRow{Provider: row.provider(), Model: row.offer.Model, Engine: row.offer.Engine, Title: row.offer.Title, TotalSize: row.total},
			Revision: row.revision,
			Position: row.position,
		}
		if row.pkg != nil {
			page.Product, page.Path = row.pkg.file.Product, row.pkg.file.Path
		} else {
			page.Identity = &row.identity
		}
		rows = append(rows, page)
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return modelOfferPageRefusal(applications.OutcomeUnavailable, "offers:unavailable"), false
	}
	revision := applicationV3Hash(raw)
	if cursor != "" && (cursorRevision != revision || offset >= len(rows)) {
		return modelOfferPageRefusal(applications.OutcomeStale, "cursor"), false
	}
	page := modelOfferPageRefusal(applications.OutcomePage, "")
	end := offset
	for end < len(rows) && end-offset < maxModelOfferRows {
		trial := page
		trial.Rows = append(slices.Clone(page.Rows), rows[end].Row)
		if end+1 < len(rows) {
			trial.Cursor = d.modelOfferCursor(caller, revision, strconv.Itoa(end+1))
		} else {
			trial.Cursor = ""
		}
		if !applicationV3ReplyFits(trial) {
			if end == offset {
				return modelOfferPageRefusal(applications.OutcomeUnavailable, "bound:reply_bytes"), false
			}
			break
		}
		page = trial
		end++
	}
	if !reading.current(d) {
		return modelOfferPageRefusal(applications.OutcomeUnavailable, "offers:unavailable"), true
	}
	return page, false
}
