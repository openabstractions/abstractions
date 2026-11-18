//go:build windows

package main

import (
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The Panel removes an app, reads the removals and connects the removal
// again through framed operator@1 calls on the runtime's applications
// listener, with this test program bound as the Panel. A self registration
// in between reads forbidden reason removed.
func TestRemovalThroughALiveOperatorCall(t *testing.T) {
	run := newRemovalRun(t)
	exe := testProgram(t)
	held, err := openPanelImage(t.Context(), fileid.Self, exe, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	run.policy.operators = []string{exe}
	run.policy.panels = panelRoster{images: []fileid.Handle{held}, imagePaths: []string{exe}}
	run.panel = rights.Subject{Account: run.d.owner, Program: exe}
	if err := run.policy.policy.Set(run.panel, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	endpoint, err := runtimeApplicationsEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	host, err := listenApplications(endpoint, run.d, run.d.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	host.v3 = run.gateway
	ctx, cancel := runtimeTestContext(t, t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	transport := (listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint),
		Timeout: time.Duration(runtimeTestBudgetMillis(t, time.Hour)) * time.Millisecond, MaxFrame: listen.DefaultMaxFrame}).WithContext(ctx)
	operator := applications.NewApplicationsOperatorClient(transport)

	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("first register: %+v", out)
	}
	removed, err := operator.RemoveForPerson(applications.ChangeRequest{Application: "comfyui", ExpectedRevision: run.d.v3.entries["comfyui"].Revision})
	if err != nil || removed.Outcome != applications.OutcomeApplied || removed.Revision == "" {
		t.Fatalf("RemoveForPerson: %+v %v", removed, err)
	}
	page, err := operator.RemovalsForPerson("")
	if err != nil || page.Outcome != applications.OutcomePage || len(page.Removals) != 1 || page.Removals[0].Application != "comfyui" {
		t.Fatalf("RemovalsForPerson: %+v %v", page, err)
	}
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeForbidden || out.Reason != "removed" {
		t.Fatalf("a self register after the Remove: %+v", out)
	}
	connected, err := operator.Connect(applications.ChangeRequest{Application: "comfyui", ExpectedRevision: page.Removals[0].Revision})
	if err != nil || connected.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Connect of the removal: %+v %v", connected, err)
	}
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register after Connect: %+v", out)
	}
}
