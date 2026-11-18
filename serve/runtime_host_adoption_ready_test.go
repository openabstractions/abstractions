package main

import (
	"testing"
)

// A registry writer from outside startup can hold the host state for as long
// as it waits, as for a person's answer or another program. Startup hands a
// read it displaced to the background owner and reports ready without
// waiting for that writer; the adoption follows once the writer ends.
func TestStartupReadinessWaitsForNoOutsideWriter(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	var providers *runtimeProviders
	var release func()
	hostAdoptionStarting = func(p *runtimeProviders) {
		providers = p
		release = p.reserveStartupHostMutation()
	}
	t.Cleanup(func() {
		hostAdoptionStarting = nil
		if release != nil {
			release()
		}
	})
	observePermissionAdoptionStartup(t, options, func(*runtimeRights) {
		if providers == nil || providers.hostBindings == nil || release == nil {
			t.Fatal("the test's writer did not hold the startup host read")
		}
		if current := providers.hostBindings.current.Load(); current == nil || current.pending == 0 {
			t.Fatal("the test's writer was released before readiness")
		}
		release()
		release = nil
		select {
		case <-providers.hostBindings.startedRights:
		case <-t.Context().Done():
			t.Fatal("the background owner did not adopt after the writer ended")
		}
	})
}

// The first installation pass waits for startup's host read, so startup's own
// registry edit never displaces the adoption past readiness.
func TestFirstInstallationPassFollowsStartupHostRead(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	options, _ := isolatedRuntime(t)
	var providers *runtimeProviders
	hostAdoptionStarting = func(p *runtimeProviders) { providers = p }
	t.Cleanup(func() { hostAdoptionStarting = nil })
	observePermissionAdoptionStartup(t, options, func(*runtimeRights) {
		if providers == nil || providers.hostBindings == nil {
			t.Fatal("the start composed no host permissions")
		}
		select {
		case <-providers.hostBindings.startedRights:
		default:
			t.Fatal("the runtime reported ready before its own host adoption finished")
		}
	})
}
