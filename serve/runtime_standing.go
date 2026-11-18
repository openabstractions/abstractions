package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// standingInference is inference.Config.Standing: it decides again, asking
// nobody, whether s may still complete on the model server named host and,
// for a credential this runtime applied, use that credential (inference
// CONTRACT.md INF-A6). A remote peer's operation is decided under the subject
// its certificate mapped to, so its revoke ends it the same way. The next
// Start of a refused program is what asks again.
func (c *runtimeCredentials) standingInference(ctx context.Context, s inference.Subject, host, credential string) (string, error) {
	refusal, err := c.standingInferenceOnce(ctx, s, host, credential)
	return refusal, namedStanding(err, s, host)
}

// namedStanding adds the right and the program to a standing decision that
// came back undecided, so its log line says whose decision it was.
func namedStanding(err error, s inference.Subject, host string) error {
	var undecided standingUndecided
	if errors.As(err, &undecided) {
		return fmt.Errorf("%w: complete on %s for %s", err, inference.ResourceHost(host), s.Program)
	}
	return err
}

// standingUndecided is a standing decision that came back without an
// evaluated outcome.
type standingUndecided rwire.DecisionOutcome

func (u standingUndecided) Error() string {
	return "standing decision: " + rwire.DecisionOutcome(u).String()
}

func (c *runtimeCredentials) standingInferenceOnce(ctx context.Context, s inference.Subject, host, credential string) (string, error) {
	call, incoming := ctx.Value(incomingRemoteKey{}).(incomingRemoteCall)
	if incoming || remote.ValidSubjectProgram(s.Program) {
		if !incoming || c == nil || c.runtimeRights == nil || !call.matchesSubject(c.runtimeRights.owner, s.Account, s.Program) {
			return "remote:unavailable", nil
		}
		currentAdmission := call.standingAdmission(ctx)
		if currentAdmission != nil {
			if err := currentAdmission(call.peer); errors.Is(err, errPairingBusy) {
				// A trusted state edit temporarily denies new input. It supplies no
				// withdrawal decision for already accepted work (INF-A6).
				return "", err
			}
		}
		check := func(action, resource, prefix string) (string, error) {
			admit := currentAdmission
			var admissionErr error
			if admit != nil {
				admit = func(peer remote.Peer) error {
					err := currentAdmission(peer)
					if errors.Is(err, errPairingBusy) {
						admissionErr = err
					}
					return err
				}
			}
			decision := c.runtimeRights.decideRemote(ctx, call.peer, admit, action, resource, call.minimum)
			// SubjectOf maps admission errors to Forbidden. Retain the busy
			// observation from this exact invocation even if a later read clears.
			if admissionErr != nil {
				return "", admissionErr
			}
			if decision.Outcome == rwire.DecisionOutcomePermitted && decision.PolicyRevision != "" {
				return "", nil
			}
			// An edit can acquire the state lock after the first admission
			// above. Preserve only an actual current contention observation;
			// the owner's post-unlock event repeats this complete decision.
			if currentAdmission != nil {
				if err := currentAdmission(call.peer); errors.Is(err, errPairingBusy) {
					return "", err
				}
			}
			if decision.Outcome == rwire.DecisionOutcomeForbidden {
				// An actual removed pairing is a withdrawal, even though no
				// policy revision accompanies the failed subject admission.
				return prefix + decision.Outcome.String(), nil
			}
			if decision.PolicyRevision == "" || !enforce.Evaluated(decision.Outcome) {
				return "", standingUndecided(decision.Outcome)
			}
			return prefix + decision.Outcome.String(), nil
		}
		if refusal, err := check(inference.ActionComplete, inference.ResourceHost(host), "rights:"); refusal != "" || err != nil {
			return refusal, err
		}
		if credential != "" {
			// The typed credential owner uses the same standing observation.
			// SubjectOf's refusal mapping must retain a busy read as uncertainty.
			var admissionErr error
			standingCall := call
			standingCall.admit = nil // currentAdmission already composes both callbacks.
			standingCall.admitContext = func(_ context.Context, peer remote.Peer) error {
				err := currentAdmission(peer)
				if errors.Is(err, errPairingBusy) {
					admissionErr = err
				}
				return err
			}
			standingCtx := context.WithValue(ctx, incomingRemoteKey{}, standingCall)
			outcome := c.useDecision(standingCtx, rwire.Subject{Account: s.Account, Program: s.Program}, credentials.ResourceFor(credential))
			if admissionErr != nil {
				return "", admissionErr
			}
			if refusal, err := standingWord("credential:", outcome); refusal != "" || err != nil {
				return refusal, err
			}
		}
		return "", nil
	}
	bound := rwire.Subject{Account: s.Account, Program: s.Program}
	var complete rwire.DecisionOutcome
	if declared := c.hostedServerCredential(host); declared != "" {
		// Standing asks nobody and keeps the selected host binding.
		complete = c.decideHostedUse(ctx, bound, inference.ResourceHost(host), declared, false)
	} else {
		complete = c.runtimeRights.decide(ctx, bound, inference.ActionComplete, inference.ResourceHost(host)).Outcome
	}
	if refusal, err := standingWord("rights:", complete); refusal != "" || err != nil {
		return refusal, err
	}
	if credential == "" {
		return "", nil
	}
	refusal, err := standingWord("credential:", c.useDecision(ctx, bound, credentials.ResourceFor(credential)))
	if refusal != "" {
		refusal = "credential:not_permitted"
	}
	return refusal, err
}

// standingWord reads one decision as a standing answer: "" for permitted, the
// prefix and word for a refusal Start would refuse with, and an error for a
// decision that could not be obtained.
func standingWord(prefix string, outcome rwire.DecisionOutcome) (string, error) {
	switch {
	case outcome == rwire.DecisionOutcomePermitted:
		return "", nil
	case enforce.Evaluated(outcome):
		return prefix + outcome.String(), nil
	}
	return "", standingUndecided(outcome)
}

// recheckInferenceOnChange has every committed rights change end the running
// inference operations it revoked before the edit replies (inference INF-A6,
// rights RIGHTS-R23). A rule's expiry reaches it the same way, from the
// decision policy's timer. The returned function removes the hook.
func recheckInferenceOnChange(rights *runtimeRights, provider rechecker) func() {
	if rights == nil || rights.policy == nil || provider == nil {
		return func() {}
	}
	return recheckRightsOnChange(rights, provider.RecheckChecked)
}

// recheckWindowsOnChange has each committed rights change, each rule's
// expiry and each change to a local key check the gateway window's realtime
// sessions again, so a revoke ends every session it refused before it
// returns (inference INF-W8, credentials OnLocalKeyChange). Each hook joins
// its own checked pass while the runtime owns it. The returned
// function removes both hooks.
func recheckWindowsOnChange(rights *runtimeRights, holder *credentials.Holder, pass func(context.Context) error) func() {
	unhook := []func(){}
	if rights != nil && rights.policy != nil {
		unhook = append(unhook, recheckRightsOnChange(rights, pass))
	}
	if holder != nil {
		settler := watch.NewCheckedRecheck(context.Background(), 0, pass)
		remove := holder.OnLocalKeyChange(settler.RequestAndWait)
		unhook = append(unhook, func() { remove(); settler.Stop() })
	}
	return func() {
		for _, remove := range unhook {
			remove()
		}
	}
}

// recheckRightsOnChange keeps the edit reply joined to its own checked pass.
// Removing the subscription alone cannot stop a callback already captured by
// a committed edit: Stop also cancels and joins that pass before owners close.
func recheckRightsOnChange(rights *runtimeRights, pass func(context.Context) error) func() {
	settler := watch.NewCheckedRecheck(context.Background(), 0, pass)
	remove := rights.policy.OnChangeChecked(settler.RequestAndWait)
	return func() { remove(); settler.Stop() }
}

// A rechecker decides what it keeps running again (inference.Provider).
type rechecker interface {
	RecheckChecked(ctx context.Context) error
}

// gateJobStanding has every accepted job decided again while it runs, asking
// nobody, as Submit decided it, and rechecks unfinished jobs on each committed
// rights change (abstraction-job JOB-A18, rights RIGHTS-R23). A download the
// account-wide download default admitted keeps running until the person turns
// the default off or Blocks that program. A runtime without rights decides
// nothing: its jobs wait, as its Submit refuses.
func gateJobStanding(o *host.Options, rights *runtimeRights) {
	if o.JobRoot == "" {
		return
	}
	o.JobStanding = namedJobRefusal(host.JobStandingFromRights(rights.jobSubjectDecision))
	if rights != nil && rights.policy != nil {
		o.JobStandingChanges = rights.policy.OnChange
	}
}

// jobSubjectDecision is host.SubjectDecider over the in-process policy.
func (r *runtimeRights) jobSubjectDecision(ctx context.Context, account, program, action, resource string) (string, error) {
	if r == nil || r.policy == nil {
		return rwire.DecisionOutcomeUnavailable.String(), nil
	}
	return r.decide(ctx, rwire.Subject{Account: account, Program: program}, action, resource).Outcome.String(), nil
}

// namedJobRefusal logs, for each refusal decide answers, the right the
// refusal's words leave unnamed: submit on the job kind for the program.
func namedJobRefusal(decide acceptanceprovider.StandingDecider) acceptanceprovider.StandingDecider {
	return func(ctx context.Context, subject acceptanceprovider.AuthenticatedSubject, kind string) (string, error) {
		refusal, err := decide(ctx, subject, kind)
		if refusal != "" {
			runtimeDiagnostic(logstore.LevelWarn, fmt.Sprintf("runtime: job %s: %s on %s or %s for %s", refusal, host.JobSubmitAction,
				host.JobKindResource(kind), host.JobResource, subject.Program))
		}
		return refusal, err
	}
}
