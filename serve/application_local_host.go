package main

import "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

func (r *applicationV3Receiver) DeclareLocalHost(host applications.LocalHostDeclaration) (applications.DeclareLocalHostResult, error) {
	if r.call == nil || r.host == nil || r.host.directory == nil {
		return applications.DeclareLocalHostResult{Outcome: applications.OutcomeForbidden, Reason: "caller"}, nil
	}
	outcome, reason := r.host.directory.declareApplicationLocalHost(r.ctx, r.host.ctx, r.caller(), r.call.SessionDone(), host.Base, host.Profiles, host.Job, host.Wire, host.ModelsWire)
	return applications.DeclareLocalHostResult{Outcome: outcome, Reason: reason}, nil
}
