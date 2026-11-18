package main

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// OpenCode's Connect enrolls through the one agent enrollment: it requests
// the Keep for oa-opencode-integration on the helper image, binds the
// catalogue host, and reports every stage it reaches.
func TestOpenCodeConnectRequestsItsKeepThroughTheSharedEnrollment(t *testing.T) {
	if title, _ := integrations.TitleOf(integrations.HelperOf("opencode")); title+" integration" != "OpenCode integration" {
		t.Fatalf("the Keep question would read Connect %s integration?", title)
	}
	program := filepath.Join(t.TempDir(), "oa-opencode-integration.exe")
	if err := os.WriteFile(program, []byte("inert"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := fileid.Resolve(t.Context(), fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	image := &claudePanelFixtureImage{program: program, key: id.Key()}
	enrolled := applications.AgentEnrollmentResult{Outcome: applications.OutcomeApplied, Enrollment: &applications.AgentEnrollment{
		Application: "oa-opencode-integration", Program: program, Revision: "kept", State: applications.AgentEnrollmentStateEnrolled}}
	native := &agent1478PanelFake{read: applications.AgentEnrollmentResult{Outcome: applications.OutcomePage, Enrollment: &applications.AgentEnrollment{
		Application: "oa-opencode-integration", Program: program, Revision: "seen", State: applications.AgentEnrollmentStateNone}}, setResult: &enrolled}
	panel := &servicePanel{setupApps: native}
	var mu sync.Mutex
	var stages []string
	ctx := withAgentEnrollmentObserver(t.Context(), func(stage string, _ map[string]string) {
		mu.Lock()
		defer mu.Unlock()
		stages = append(stages, stage)
	})
	state, err := panel.enrollAgentImage(ctx, setup.AgentOpenCode, image)
	if err != nil || state != "enrolled" {
		t.Fatal(state, err)
	}
	if len(native.sets) != 1 || native.sets[0].Application != "oa-opencode-integration" || !native.sets[0].Enabled ||
		native.sets[0].ExpectedRevision != "seen" || native.sets[0].BindCatalogueHost == nil || !*native.sets[0].BindCatalogueHost {
		t.Fatal(native.sets)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"first_read", "read", "request_sent", "answer"} {
		found := false
		for _, s := range stages {
			found = found || s == want
		}
		if !found {
			t.Fatalf("stage %s not reported: %v", want, stages)
		}
	}
}

// Without the installed helper, OpenCode's Connect ends with a logged error
// naming the image stage.
func TestOpenCodeConnectReportsAMissingHelper(t *testing.T) {
	path, _ := setup.InstalledAgentImagePath(setup.AgentOpenCode)
	if _, err := os.Lstat(path); err == nil {
		t.Skip("this machine has the OpenCode integration installed")
	}
	var failed map[string]string
	ctx := withAgentEnrollmentObserver(context.Background(), func(stage string, attrs map[string]string) {
		if stage == "image" {
			failed = attrs
		}
	})
	if _, err := appConnectEnrollStep(&servicePanel{}, ctx, setup.AgentOpenCode); err == nil || failed["error"] == "" {
		t.Fatal(err, failed)
	}
}
