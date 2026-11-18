package main

import (
	"log/slog"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The unpublished @3 receiver forwards these through the existing native
// caller/Program-proof owner. The published @2 dispatcher exposes neither.
func (r *applicationsReceiver) ReadAgentEnrollment(application string) (applications.AgentEnrollmentResult, error) {
	caller := r.caller()
	if peer, err := r.call.Peer(); err == nil && caller.Program != "" {
		caller = r.host.directory.presenceSubject(r.ctx, peer, caller, application)
	}
	return r.host.directory.readAgentEnrollment(r.ctx, caller, application), nil
}
func (r *applicationsReceiver) SetAgentEnrollment(request applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
	result := r.setAgentEnrollment(request)
	logAgentEnrollmentRequest(request, r.caller(), result)
	return result, nil
}

// logAgentEnrollmentRequest writes one line for each enrollment request:
// the app, the caller, the image it names and the answer with its reason.
func logAgentEnrollmentRequest(request applications.AgentEnrollmentRequest, caller rwire.Subject, result applications.AgentEnrollmentResult) {
	attrs := []any{"app", request.Application, "enabled", request.Enabled, "caller", caller.Program, "outcome", result.Outcome.String(), "reason", result.Reason}
	if e := result.Enrollment; e != nil {
		attrs = append(attrs, "state", e.State.String(), "program", e.Program)
	}
	slog.Info("applications: agent enrollment request", attrs...)
}

func (r *applicationsReceiver) setAgentEnrollment(request applications.AgentEnrollmentRequest) applications.AgentEnrollmentResult {
	if r.call == nil || r.call.Recheck() != nil {
		return agentEnrollmentResult(applications.OutcomeForbidden, "caller")
	}
	ctx := r.ctx
	if request.BindCatalogueHost != nil && *request.BindCatalogueHost {
		peer, err := r.call.Peer()
		if err != nil || peer == nil {
			return agentEnrollmentResult(applications.OutcomeForbidden, "caller")
		}
		ctx = rights.WithBoundPeer(ctx, peer)
	}
	return r.host.directory.setAgentEnrollmentChecked(ctx, r.caller(), request, r.call.Recheck)
}

func (r *applicationsReceiver) PrepareAgentUpdate(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
	if r.call == nil || r.call.Recheck() != nil {
		return agentUpdateResult(applications.OutcomeForbidden, "caller"), nil
	}
	return r.host.directory.prepareAgentUpdate(r.ctx, r.caller(), request), nil
}
func (r *applicationsReceiver) FindAgentUpdate(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
	return r.host.directory.findAgentUpdate(r.ctx, r.caller(), request), nil
}
func (r *applicationsReceiver) CommitAgentUpdate(intent string) (applications.AgentUpdateResult, error) {
	if r.call == nil || r.call.Recheck() != nil {
		return agentUpdateResult(applications.OutcomeForbidden, "caller"), nil
	}
	return r.host.directory.commitAgentUpdate(r.ctx, r.caller(), intent), nil
}
