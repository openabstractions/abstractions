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

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-watch/go/cursor"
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
	declared := map[[2]string]bool{}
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
			declared[[2]string{offer.Model, offer.Engine}] = true
			reading.rows = append(reading.rows, modelOfferRow{identity: row.Identity, revision: revision, position: i, offer: offer, total: offerTotal(offer)})
		}
	}
	// An installed package's offers show before its registration declares
	// them (ruling AK). A declared offer of the same model on the same engine
	// replaces the package's row.
	for _, pkg := range readInstalledPackageOffers(ctx) {
		pkg := &pkg
		reading.installed[[2]string{pkg.file.Product, pkg.file.Path}] = pkg.sha
		for i, offer := range pkg.offers {
			if !declared[[2]string{offer.Model, offer.Engine}] {
				reading.rows = append(reading.rows, modelOfferRow{pkg: pkg, revision: pkg.sha, position: i, offer: offer, total: offerTotal(offer)})
			}
		}
	}
	slices.SortFunc(reading.rows, func(a, b modelOfferRow) int {
		return cmp.Or(strings.Compare(a.provider(), b.provider()), strings.Compare(a.offer.Model, b.offer.Model), strings.Compare(a.offer.Engine, b.offer.Engine))
	})
	return reading, true
}

func (r modelOfferReading) current(d *applicationDirectory) bool {
	return r.p.offerViewCurrent(d, r.bindings, r.view)
}

func (d *applicationDirectory) readModelOfferPlan(ctx context.Context, caller modelOfferCaller, provider, model, engine string, recheck func() error) applications.ModelOfferDownloadPlan {
	unavailable := applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnavailable, Reason: "offers:unavailable"}
	unknown := applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnknown, Reason: "offer"}
	ctx, cancel := context.WithTimeout(ctx, providerRegistrationReadBudget)
	defer cancel()
	reading, ok := d.readModelOffers(ctx)
	if !ok {
		return unavailable
	}
	index := slices.IndexFunc(reading.rows, func(row modelOfferRow) bool {
		return row.provider() == provider && row.offer.Model == model && row.offer.Engine == engine
	})
	if index < 0 {
		return unknown
	}
	row := reading.rows[index]
	if row.total <= 0 {
		return unavailable
	}
	chosen := &row.offer
	encoded, err := registrationEncoded(registration.EncodeModelOffer, chosen)
	if err != nil {
		return unavailable
	}
	plan := row.plan(caller, string(encoded))
	token, err := applicationToken()
	if err != nil {
		return unavailable
	}
	total := row.total
	result := applications.ModelOfferDownloadPlan{Outcome: applications.OutcomePage, Offer: chosen, TotalSize: &total, Token: token}
	if !applicationV3ReplyFits(result) {
		return applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeUnavailable, Reason: "bound:reply_bytes"}
	}
	if recheck() != nil {
		return applications.ModelOfferDownloadPlan{Outcome: applications.OutcomeForbidden, Reason: "caller"}
	}
	if !d.lock(ctx) {
		return unavailable
	}
	defer d.releaseDirectoryLock()
	if !reading.current(d) || ctx.Err() != nil {
		return unavailable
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
			return unavailable
		}
		if d.offerPlans == nil {
			d.offerPlans = make(map[string]modelOfferPlan)
		}
		d.offerPlans[token] = plan
	}
	result.Token = token
	return result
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
	if len(cursor) > 256 {
		return modelOfferPageRefusal(applications.OutcomeStale, "cursor")
	}
	offset := 0
	var cursorRevision string
	if cursor != "" {
		var valid bool
		offset, cursorRevision, valid = d.readModelOfferCursor(caller, cursor)
		if !valid {
			return modelOfferPageRefusal(applications.OutcomeStale, "cursor")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, providerRegistrationReadBudget)
	defer cancel()
	reading, ok := d.readModelOffers(ctx)
	if !ok {
		return modelOfferPageRefusal(applications.OutcomeUnavailable, "offers:unavailable")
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
		return modelOfferPageRefusal(applications.OutcomeUnavailable, "offers:unavailable")
	}
	revision := applicationV3Hash(raw)
	if cursor != "" && (cursorRevision != revision || offset >= len(rows)) {
		return modelOfferPageRefusal(applications.OutcomeStale, "cursor")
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
				return modelOfferPageRefusal(applications.OutcomeUnavailable, "bound:reply_bytes")
			}
			break
		}
		page = trial
		end++
	}
	if !reading.current(d) {
		return modelOfferPageRefusal(applications.OutcomeUnavailable, "offers:unavailable")
	}
	return page
}
