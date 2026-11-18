package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"log"
	"net/url"
	"slices"
	"strings"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// offerAdmission hands the original bound Panel call to the runtime's Job
// owner. Nil files read the accepted set by caller and key (ruling AM).
type offerAdmission func(ctx context.Context, call *listen.FramedCall, key string, files []job.Submission) job.SetAcceptance

// The claim serializes one token without holding the Directory during Job
// admission. Closing done publishes the outcome to concurrent callers. The
// Job journal owns the accepted receipt, including response-loss recovery.
type modelOfferClaim struct {
	caller  modelOfferCaller
	key     [sha256.Size]byte
	done    chan struct{}
	outcome job.AcceptanceOutcome
	reason  string
}

func (d *applicationDirectory) offerClaimLocked(token string) *modelOfferClaim {
	claim := d.offerClaims[token]
	if claim == nil {
		return nil
	}
	select {
	case <-claim.done:
		switch claim.outcome {
		case job.AcceptanceOutcomeAccepted, job.AcceptanceOutcomeUnknown:
			delete(d.offerPlans, token)
		default:
			delete(d.offerClaims, token)
			return nil
		}
	default:
	}
	return claim
}

func offerReservationOutcome(outcome job.AcceptanceOutcome, reason string) job.SetAcceptance {
	return job.SetAcceptance{Outcome: outcome, Receipts: []job.Receipt{}, Reason: reason}
}

func offerReservationChanged() job.SetAcceptance {
	return offerReservationOutcome(job.AcceptanceOutcomeInvalid, "offer_changed")
}

func (r *applicationsOperatorReceiver) ReserveOfferDownload(token, key string) (job.SetAcceptance, error) {
	caller, ok := r.modelOfferCaller()
	if !ok {
		return offerReservationOutcome(job.AcceptanceOutcomeForbidden, "caller"), nil
	}
	admit := r.host.offerDownload.Load()
	if admit == nil {
		return offerReservationOutcome(job.AcceptanceOutcomeUnavailable, "offer reservation unavailable"), nil
	}
	result := r.host.directory.reserveModelOffer(r.ctx, caller, token, key, r.call.Recheck, func(files []job.Submission) job.SetAcceptance {
		return (*admit)(r.ctx, r.call, key, files)
	})
	return result, nil
}

func (d *applicationDirectory) reserveModelOffer(ctx context.Context, caller modelOfferCaller, token, key string, recheck func() error, admit func([]job.Submission) job.SetAcceptance) job.SetAcceptance {
	unavailable := offerReservationOutcome(job.AcceptanceOutcomeUnavailable, "offer reservation unavailable")
	if !d.lock(ctx) {
		return unavailable
	}
	plan := d.offerPlans[token]
	existing := d.offerClaimLocked(token)
	d.releaseDirectoryLock()
	keyHash := sha256.Sum256([]byte(key))
	replay := func(claim *modelOfferClaim) job.SetAcceptance {
		if claim != nil && claim.caller == caller {
			if claim.key != keyHash {
				return offerReservationChanged()
			}
			select {
			case <-claim.done:
				if claim.outcome != job.AcceptanceOutcomeAccepted && claim.outcome != job.AcceptanceOutcomeUnknown {
					return offerReservationOutcome(claim.outcome, claim.reason)
				}
			case <-ctx.Done():
				return unavailable
			}
		}
		return admit(nil)
	}
	if existing != nil || plan.caller != caller || plan.encoded == "" {
		return replay(existing)
	}

	readCtx, cancel := context.WithTimeout(ctx, providerRegistrationReadBudget)
	defer cancel()
	credentialFor := d.offerCredentialFor(caller.subject.Account)
	var submissions []job.Submission
	current := func() bool { return true }
	if plan.path != "" {
		// An installed package's offer (ruling AK): the recheck repeats the
		// installed-file proof and compares the planned files byte for byte.
		var err error
		var roots []installedPackageOffers
		if p := d.hostBindingOwner.Load(); p != nil {
			roots = p.packageRootOffers()
		}
		if submissions, err = installedOfferSubmissions(readCtx, plan, roots, credentialFor); err != nil {
			return unavailable
		}
	} else {
		p := d.hostBindingOwner.Load()
		if p == nil || p.hostBindings == nil || p.readyRegistrationDirectory.Load() != d {
			return unavailable
		}
		bindings := p.hostBindings.current.Load()
		if bindings == nil || !bindings.adopted || bindings.pending != 0 || bindings.view == nil {
			return unavailable
		}
		view, err := d.readRegistryOfferView(readCtx)
		if err != nil {
			return unavailable
		}
		disabled, err := p.readOfferDisabledDeclarations(readCtx)
		if err != nil || !p.offerViewCurrent(d, bindings, view) {
			return unavailable
		}
		binding, ready := p.keptOfferBinding(view.files[plan.identity.Facet.Name], bindings, disabled)
		if !ready {
			return unavailable
		}
		if binding != "" {
			if submissions, err = exactOfferSubmissions(plan, view.rows, credentialFor); err != nil {
				return unavailable
			}
		}
		current = func() bool { return p.offerViewCurrent(d, bindings, view) }
	}
	if recheck() != nil {
		return offerReservationOutcome(job.AcceptanceOutcomeForbidden, "caller")
	}
	submissions = withoutHeldFiles(submissions, offerHeldObjects(d.hostBindingOwner.Load()))
	if !d.lock(readCtx) {
		return unavailable
	}
	existing = d.offerClaimLocked(token)
	if existing != nil || d.offerPlans[token] != plan {
		d.releaseDirectoryLock()
		return replay(existing)
	}
	if !current() || readCtx.Err() != nil {
		d.releaseDirectoryLock()
		return unavailable
	}
	if submissions == nil {
		delete(d.offerPlans, token)
		d.releaseDirectoryLock()
		return replay(nil)
	}
	claim := &modelOfferClaim{caller: caller, key: keyHash, done: make(chan struct{}), outcome: job.AcceptanceOutcomeUnknown}
	if d.offerClaims == nil {
		d.offerClaims = make(map[string]*modelOfferClaim)
	}
	d.offerClaims[token] = claim
	d.releaseDirectoryLock()
	cancel()
	defer close(claim.done)
	result := admit(submissions)
	claim.outcome, claim.reason = result.Outcome, result.Reason
	if result.Outcome == job.AcceptanceOutcomeAccepted {
		d.offerDownloadAccepted(ctx, plan)
	}
	return result
}

// withoutHeldFiles leaves out the submissions whose file a store already
// holds by its hashed digest: the Download fetches only what this PC
// lacks. Submissions that would all be left out stay as they are.
func withoutHeldFiles(submissions []job.Submission, held []router.HeldObject) []job.Submission {
	var kept []job.Submission
	for _, s := range submissions {
		spec, err := request.Decode(s.Spec)
		if err == nil && slices.ContainsFunc(held, func(o router.HeldObject) bool {
			return o.Digest == spec.Artifact.Digest && (o.Evidence == content.EvidenceHashed || o.Evidence == content.EvidenceForeign)
		}) {
			continue
		}
		kept = append(kept, s)
	}
	if len(kept) == 0 {
		return submissions
	}
	return kept
}

// The offer supplies the byte-for-byte authenticated source order. Download's
// existing request validation, admission and execution still own the transfer.
func exactOfferSubmissions(plan modelOfferPlan, rows []storedProviderOffers, credentialFor func(locator string) string) ([]job.Submission, error) {
	for _, row := range rows {
		if row.Identity != plan.identity || applicationV3Hash(row.Offers) != plan.revision {
			continue
		}
		list, err := registration.DecodeProviderOffers(row.Offers)
		if err != nil {
			return nil, err
		}
		if plan.position < 0 || plan.position >= len(list.Offers) {
			return nil, nil
		}
		return plannedOfferSubmissions(plan, &list.Offers[plan.position], credentialFor)
	}
	return nil, nil
}

// plannedOfferSubmissions is one Job submission per file of the offer when it
// encodes byte for byte as planned, and nil when it changed or when a source
// of the offer names a credential. Where
// credentialFor names a credential for a source's locator, a second source
// of the same locator carries it, after the open one, and the submission
// requires credentials@2.
func plannedOfferSubmissions(plan modelOfferPlan, offer *registration.ModelOffer, credentialFor func(locator string) string) ([]job.Submission, error) {
	encoded, err := registrationEncoded(registration.EncodeModelOffer, offer)
	if err != nil {
		return nil, err
	}
	if string(encoded) != plan.encoded {
		return nil, nil
	}
	if product.OfferNamesCredential(*offer) {
		log.Printf("model offers: the offer of %s names a credential in a source; it is not downloaded", offer.Model)
		return nil, nil
	}
	files := make([]job.Submission, 0, len(offer.Files))
	for _, file := range offer.Files {
		sources := make([]request.Source, 0, 2*len(file.Sources))
		required := job.AdmissionGuarantees
		for _, source := range file.Sources {
			sources = append(sources, source)
			if credentialFor == nil {
				continue
			}
			if name := credentialFor(source.Locator); name != "" {
				sources = append(sources, request.Source{Scheme: source.Scheme, Locator: source.Locator, Credential: name})
				required = append(slices.Clone(job.AdmissionGuarantees), request.ScopedCredentialGuarantees...)
			}
		}
		spec := request.Encode(&request.Request{Artifact: file.Artifact, Sources: sources})
		if err := downloadserve.ValidateRequest(spec); err != nil {
			return nil, err
		}
		files = append(files, job.Submission{Spec: spec, RequiredGuarantees: required, Label: file.Name})
	}
	return files, nil
}

// offerCredentialLister lists an account's saved credentials, metadata only.
type offerCredentialLister func(account string) ([]cwire.Metadata, error)

// offerCredentialFor gives, for a source locator, the one active credential
// of account whose scope hosts include the locator's host and whose
// consumers include Download's HTTP execution; "" when none or several do,
// or when the credentials cannot be read.
func (d *applicationDirectory) offerCredentialFor(account string) func(locator string) string {
	list := d.offerCredentials.Load()
	if list == nil || account == "" {
		return nil
	}
	records, err := (*list)(account)
	if err != nil {
		log.Printf("model offers: saved credentials could not be read; downloads go without one: %v", err)
		return nil
	}
	var usable []cwire.Metadata
	for _, r := range records {
		if r.State == cwire.StateActive && slices.Contains(r.Scope.Consumers, downloadserve.CredentialConsumer) {
			usable = append(usable, r)
		}
	}
	if len(usable) == 0 {
		return nil
	}
	return func(locator string) string {
		var found []string
		for _, r := range usable {
			if name := credentialRides(r.Name, r.Scope.Targets)(locator); name != "" {
				found = append(found, name)
			}
		}
		if len(found) > 1 {
			host := ""
			if u, err := url.Parse(locator); err == nil {
				host = strings.ToLower(u.Hostname())
			}
			log.Printf("model offers: %d saved credentials cover %s; the download goes without one", len(found), host)
		}
		if len(found) != 1 {
			return ""
		}
		return found[0]
	}
}

// offerDownloadAccepted clears the person's removal of the offer's model:
// the Download asks for the model again.
func (d *applicationDirectory) offerDownloadAccepted(ctx context.Context, plan modelOfferPlan) {
	p := d.hostBindingOwner.Load()
	offer, err := registration.DecodeModelOffer([]byte(plan.encoded))
	if p == nil || err != nil {
		return
	}
	if err := p.clearModelHostRemoval(ctx, offer.Model); err != nil {
		p.report(errors.Join(errors.New("model host removals"), err))
	}
}
