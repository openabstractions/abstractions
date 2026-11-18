//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A helper whose manifest declares one second of readiness and that needs
// three seconds to start answers the start check, which has its own budget;
// a caller without a deadline keeps the declared readiness.
// slowHelperStart is the start time of the slow helper, shorter than
// startCheckBudget.
const slowHelperStart = 3 * time.Second

func TestASlowHelperAnswersTheStartCheck(t *testing.T) {
	run, subject, program := newPanelRun(t)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	app, panel := exampleIntegrationDocuments(t)
	if err := os.WriteFile(program, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	pin, _ := imagePin(t, program)
	if out := run.d.expectConnect(run.ctx, run.f.panel, applications.ConnectExpectation{Application: exampleIntegrationApp, Program: program, SHA256: pin}); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("Connect: %+v", out)
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	started := errors.New("host started")
	gateway := &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}
	gateway.load = gateway.loadDeclaration
	// The helper's own start takes slowHelperStart.
	gateway.start = func(ctx context.Context, image oasetup.OwnedApplicationImage, _ ownedApplicationBinding, _ []string, _ func(context.Context, ownedApplicationBinding) error) (*ownedApplicationSession, error) {
		if image.Close != nil {
			_ = image.Close()
		}
		select {
		case <-time.After(slowHelperStart):
			return nil, started
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	host := &applicationsHost{directory: run.d, v3: gateway}
	check, cancel := context.WithTimeout(run.ctx, startCheckBudget)
	defer cancel()
	if _, _, _, err := host.connectionSessionOn(check, run.d.owner, "desktop", exampleIntegrationApp); !errors.Is(err, started) {
		t.Fatalf("the start check ended before the helper started: %v", err)
	}
	if _, _, _, err := host.connectionSessionOn(run.life, run.d.owner, "desktop", exampleIntegrationApp); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a caller without a deadline outwaited the declared readiness: %v", err)
	}
}
