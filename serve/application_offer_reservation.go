package main

import (
	"context"
	"crypto/sha256"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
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
	var submissions []job.Submission
	current := func() bool { return true }
	if plan.path != "" {
		// An installed package's offer (ruling AK): the recheck repeats the
		// installed-file proof and compares the planned files byte for byte.
		var err error
		if submissions, err = installedOfferSubmissions(readCtx, plan); err != nil {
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
			if submissions, err = exactOfferSubmissions(plan, view.rows); err != nil {
				return unavailable
			}
		}
		current = func() bool { return p.offerViewCurrent(d, bindings, view) }
	}
	if recheck() != nil {
		return offerReservationOutcome(job.AcceptanceOutcomeForbidden, "caller")
	}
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
	return result
}

// The offer supplies the byte-for-byte authenticated source order. Download's
// existing request validation, admission and execution still own the transfer.
func exactOfferSubmissions(plan modelOfferPlan, rows []storedProviderOffers) ([]job.Submission, error) {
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
		return plannedOfferSubmissions(plan, &list.Offers[plan.position])
	}
	return nil, nil
}

// plannedOfferSubmissions is one Job submission per file of the offer when it
// encodes byte for byte as planned, and nil when it changed.
func plannedOfferSubmissions(plan modelOfferPlan, offer *registration.ModelOffer) ([]job.Submission, error) {
	encoded, err := registrationEncoded(registration.EncodeModelOffer, offer)
	if err != nil {
		return nil, err
	}
	if string(encoded) != plan.encoded {
		return nil, nil
	}
	files := make([]job.Submission, 0, len(offer.Files))
	for _, file := range offer.Files {
		spec := request.Encode(&request.Request{Artifact: file.Artifact, Sources: file.Sources})
		if err := downloadserve.ValidateRequest(spec); err != nil {
			return nil, err
		}
		files = append(files, job.Submission{Spec: spec, RequiredGuarantees: job.AdmissionGuarantees, Label: file.Name})
	}
	return files, nil
}
