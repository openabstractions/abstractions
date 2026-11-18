package main

import (
	"context"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

// The runtime's images are the runtime only in the serving process (architect
// ruling 2026-11-27, runtime image is not the runtime). The runtime writes
// rules for its own program: at installation, when a host or provider is
// added, when a credential is stored and when an app registers itself. Every
// process started from a runtime image shares that program's file identity,
// the CLI run from an agent's shell among them. A rule the runtime wrote
// therefore admits such a process only for operator administration. For
// every other action it admits the serving runtime alone, and another
// process of a runtime image is decided as an ordinary program: its permit
// comes from a rule the person gave, an account default, or not at all.

// operatorAdministration reports an action an operator program holds by
// file identity: settings, the credential holder's administration, inference
// host, key and selection administration, the application and provider
// directories, and the machine's model catalogue and routes.
func operatorAdministration(action string) bool {
	switch action {
	case host.ConfigEditAction, host.ConfigKeyReadAction,
		credentials.ActionManage, credentials.ActionRead,
		inference.ActionHostManage, inference.ActionKeyIssue, inference.ActionSelectionManage, inference.ActionSelectionManageFor,
		ActionApplicationManage, ActionApplicationRead, ActionApplicationActivate, ActionProviderManage,
		host.ModelLookupAction, routerservice.ActionInventory, routerservice.ActionRoute:
		return true
	}
	return false
}

// runtimeWrittenWhy reports a rule reason only the runtime writes, for its
// operator programs or for the programs a declaration names. A rule the
// person gave carries another reason.
func runtimeWrittenWhy(why string) bool {
	switch why {
	case installationWhy, installMovedWhy, hostAddWhy, credentialStoreWhy, hostedApplyStartWhy, providerAddWhy, keptHoldWhy, registeredSelfWhy, registeredPanelWhy, registeredPanelWhyBefore, registeredApplicationWhy, engineCheckWhy:
		return true
	}
	return false
}

// runtimeImage reports a program that is one of the runtime's images: this
// runtime's own, or the console or windowless twin installed beside it.
func (r *runtimeRights) runtimeImage(ctx context.Context, program string) bool {
	return r != nil && len(r.operators) > 0 && runtimeImageOf(ctx, r.operators[0], program)
}

// runtimeImageOf reports whether program is own, the runtime's own image, or
// the console or windowless twin installed beside it.
//
// Each file's identity is read once per call (identity.WithCallPrograms).
func runtimeImageOf(ctx context.Context, own, program string) bool {
	if own == "" || program == "" {
		return false
	}
	if identity.SameCallSubjectProgram(ctx, program, own) {
		return true
	}
	for _, name := range oasetup.OaProgramFiles(oasetup.OaRuntimeProgramStems) {
		if identity.SameCallSubjectProgram(ctx, program, filepath.Join(filepath.Dir(own), name)) {
			return true
		}
	}
	return false
}

// callerPeerKey carries the peer a receiving policy bound for a decision
// that has no other way to name it (withCallerPeer).
type callerPeerKey struct{}

// withCallerPeer names the process a policy decides for to servingStanding,
// and to rights as the observed peer whose image digest a pin check reads.
// It is no rights.WithBoundPeer: the elevated-callers default reads that
// one, and these decisions never admitted it.
func withCallerPeer(ctx context.Context, peer *identity.Peer) context.Context {
	if peer == nil {
		return ctx
	}
	return context.WithValue(rights.WithObservedPeer(identity.WithCallPrograms(ctx), peer), callerPeerKey{}, peer)
}

// decidingPeer is the live process a decision is about: the peer the
// receiving service bound, or the one a policy named through withCallerPeer.
func decidingPeer(ctx context.Context) *identity.Peer {
	if peer := rights.BoundPeer(ctx); peer != nil {
		return peer
	}
	peer, _ := ctx.Value(callerPeerKey{}).(*identity.Peer)
	return peer
}

// servingPeer reports the serving runtime process: the bound peer's process
// id and creation time equal this process's. On engine check's own runtime
// the check that started it counts too (ownProgramPeer, ruling 48.1): that
// runtime is the check's.
func (r *runtimeRights) servingPeer(peer *identity.Peer) bool {
	if r == nil || peer == nil {
		return false
	}
	if r.serving != nil && r.serving(peer) {
		return true
	}
	return r.ownProgramPeer(peer)
}

// servingSelfKey marks a decision the serving runtime makes for its own
// program, in process (asServing).
type servingSelfKey struct{}

// asServing marks ctx for the serving runtime's own decision about its own
// program: the yield switch it holds over a lease holder, the router
// survey's credential apply and the notifications it posts as itself. Only
// this package sets it, at those call sites; no receiving path reads it from
// a caller.
func asServing(ctx context.Context) context.Context {
	return context.WithValue(ctx, servingSelfKey{}, true)
}

// servingSelf reports a decision asServing marked.
func servingSelf(ctx context.Context) bool {
	marked, _ := ctx.Value(servingSelfKey{}).(bool)
	return marked
}

// decideOwn decides action on resource for the runtime's own program, as
// the serving runtime in process.
func (r *runtimeRights) decideOwn(ctx context.Context, action, resource string) rwire.Decision {
	return r.decide(asServing(ctx), r.self(), action, resource)
}

// ownSubject reports the runtime's own subject: its account and its own
// image, the one decideOwn decides for.
func (r *runtimeRights) ownSubject(subject rwire.Subject) bool {
	self := r.self()
	return subject.Account == self.Account && identity.SameSubjectProgram(subject.Program, self.Program)
}

// servingStanding decides a permitted decision for a runtime image again. A
// permit whose exact rule the runtime wrote holds for operator
// administration, for a decision asServing marks about the runtime's own
// subject, and for a bound peer that
// is the serving runtime and binds the subject. Every other decision reads
// not_granted there: one without a bound peer, one whose peer binds another
// subject and one bound to another process of a runtime image. A spending
// action then admits its first-use question as for any program.
func (r *runtimeRights) servingStanding(ctx context.Context, subject rwire.Subject, action, resource string, decision rwire.Decision) rwire.Decision {
	if decision.Outcome != rwire.DecisionOutcomePermitted || operatorAdministration(action) || !r.runtimeImage(ctx, subject.Program) {
		return decision
	}
	if servingSelf(ctx) && r.ownSubject(subject) {
		return decision
	}
	if peer := decidingPeer(ctx); peerBinds(peer, subject) && r.servingPeer(peer) {
		return decision
	}
	// The serving runtime's download runner holds the awake lease for a job it
	// admitted, in the job owner's name: for an owner that is a runtime image
	// (the command line), the installation's awake rule stands for that hold
	// and for nothing else.
	if action == resourceservice.ActionHold && resource == resourceservice.ResourceAwake && runtimeDownloadWakeEnforcer(ctx, decidingPeer(ctx), action, resource) {
		return decision
	}
	read := r.policy.ReadRule(subject, action, resource)
	if read.Outcome == rwire.RuleReadOutcomeFound && read.Record != nil && read.Record.Rule.Permit && runtimeWrittenWhy(read.Record.Why) {
		if r.engineCheckJobStanding(ctx, action, read.Record.Why) {
			return decision
		}
		return rwire.Decision{Outcome: rwire.DecisionOutcomeNotGranted, PolicyRevision: decision.PolicyRevision}
	}
	return decision
}

// engineCheckJobStanding reports a job submit permit that engine check wrote
// on its own runtime, decided again with no bound peer: the claim and the
// rechecks of a job the check's command submitted. That runtime's policy is
// the check's, in its scratch folder, and ends with the check.
func (r *runtimeRights) engineCheckJobStanding(ctx context.Context, action, why string) bool {
	return r.engineCheck && why == engineCheckWhy && action == host.JobSubmitAction && decidingPeer(ctx) == nil
}
