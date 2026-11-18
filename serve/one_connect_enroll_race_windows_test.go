//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// allowWithAgentSection is newAllowRun with the app's connect question
// answered Allow, a kept Panel manifest that declares an agent section, and
// the agent image reader attached. Turn on enrolls such an app's agent.
func allowWithAgentSection(t *testing.T) (*allowRun, string) {
	t.Helper()
	a := newAllowRun(t, nil)
	if err := a.f.a.rights.policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	app := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: allowApp, Title: "Editor",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	panel := registration.EncodePanelManifest(&registration.PanelManifest{Name: allowApp,
		Panel: &registration.PanelDeclaration{Sections: []registration.PanelSection{{ID: "assistant", Title: "Assistant", Kind: registration.PanelSectionKindAgent}}}})
	program := filepath.Join(t.TempDir(), "editor.exe")
	if err := os.WriteFile(program, namedResourcesPE(false, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
		t.Fatal(err)
	}
	a.program = seedPendingSelfRegistration(t, a.ctx, a.d, allowApp, program)
	a.subject.Program = a.program
	allowed := allowedConnect(t, a)
	if !a.d.declaresAgentSection(a.ctx, allowApp) {
		t.Fatal("the fixture declares no agent section")
	}
	agent1478Attach(t, a.selfRegisteredRun)
	a.d.operator = func(program string) bool { return oasetup.SamePrograms(program, a.f.panel.Program) }
	return a, allowed.ID
}

// holdTurnOnEnrollment makes Turn on's enrollment of the agent wait at its
// image read until release closes; reached closes when it waits there. By
// then Turn on has written the Allow's rights.
func holdTurnOnEnrollment(a *allowRun) (reached, release chan struct{}) {
	reached, release = make(chan struct{}), make(chan struct{})
	image := a.d.agentImage
	var once sync.Once
	a.d.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		if _, turnOn := ctx.Value(agentTurnOnKey{}).(agentTurnOnPress); turnOn {
			once.Do(func() {
				close(reached)
				<-release
			})
		}
		return image(ctx, program, binding)
	}
	return reached, release
}

// panelEnrollmentWaits reports whether an enrollment of app waits for the
// app's Turn on now.
func panelEnrollmentWaits(d *applicationDirectory, app string) bool {
	d.turningOn.mu.Lock()
	defer d.turningOn.mu.Unlock()
	p := d.turningOn.apps[app]
	return p != nil && p.waiting > 0
}

// The person's Allow on an agent app's connect question is the one answer.
// The Panel enrolls the app while the runtime carries out that Allow, after
// its rights are written and before its Turn on enrolls the agent: the
// enrollment waits for the Turn on, asks nothing more, and the Panel's
// read-again finds the app enrolled with no question raised.
func TestOneConnectEnrollmentWhileTheAllowIsCarriedOutAsksOnce(t *testing.T) {
	a, allowed := allowWithAgentSection(t)
	carried, releaseOnce := startHeldAllow(t, a, allowed)
	panel := make(chan applications.AgentEnrollmentResult, 1)
	go func() {
		panel <- a.d.setAgentEnrollment(a.ctx, a.f.panel, applications.AgentEnrollmentRequest{Application: allowApp, Enabled: true})
	}()
	for !panelEnrollmentWaits(a.d, allowApp) {
		select {
		case set := <-panel:
			t.Fatalf("the Panel's enrollment answered while Turn on enrolled the agent: %+v", set)
		case <-t.Context().Done():
			t.Fatal("the Panel's enrollment did not wait for Turn on")
		default:
			runtime.Gosched()
		}
	}
	if all, pending := connectRecords(a); all != 1 || pending != 0 {
		t.Fatalf("the Panel's enrollment during the Allow asked again: %d connect questions, %d waiting", all, pending)
	}
	releaseOnce()
	<-carried
	set := <-panel
	if set.Outcome != applications.OutcomeApplied && set.Outcome != applications.OutcomeConflict {
		t.Fatalf("the Panel's enrollment during the Allow: %+v", set)
	}
	agent1478Wait(t, a.selfRegisteredRun, allowApp, "enrolled")
	// The Panel's switch reads again and presses again at the enrollment's
	// revision: the same image enrolled answers applied.
	read := a.d.currentAgentEnrollment(a.ctx, allowApp)
	if read.Enrollment == nil {
		t.Fatalf("read after the Allow: %+v", read)
	}
	again := a.d.setAgentEnrollment(a.ctx, a.f.panel, applications.AgentEnrollmentRequest{Application: allowApp, ExpectedRevision: read.Enrollment.Revision, Enabled: true})
	if again.Outcome != applications.OutcomeApplied || again.Enrollment == nil || again.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("the Panel's read-again after the Allow: %+v", again)
	}
	if all, pending := connectRecords(a); all != 1 || pending != 0 {
		t.Fatalf("after the Allow: %d connect questions, %d waiting", all, pending)
	}
}

// startHeldAllow carries out the person's Allow on a goroutine and returns
// once Turn on waits at the agent's image read; carried closes when the
// Allow is carried out, and releaseTurnOn lets Turn on go on.
func startHeldAllow(t *testing.T, a *allowRun, allowed string) (carried <-chan struct{}, releaseTurnOn func()) {
	t.Helper()
	reached, release := holdTurnOnEnrollment(a)
	releaseTurnOn = sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseTurnOn)
	revision := a.d.registeredRevisions(a.ctx)[allowApp]
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.k.grantConnect(a.ctx, allowApp, revision, allowed)
	}()
	select {
	case <-reached:
	case <-done:
		t.Fatal("the Allow was carried out without Turn on enrolling the agent")
	case <-t.Context().Done():
		t.Fatal("Turn on did not reach the agent's enrollment")
	}
	return done, releaseTurnOn
}

// A turn-off written while Turn on enrolls the agent stands: Turn on reads
// the enrollment again only for a pending mark.
func TestOneConnectTurnOffDuringTheAllowStands(t *testing.T) {
	a, allowed := allowWithAgentSection(t)
	carried, releaseTurnOn := startHeldAllow(t, a, allowed)
	read := a.d.currentAgentEnrollment(a.ctx, allowApp)
	if read.Enrollment == nil {
		t.Fatalf("read during the Allow: %+v", read)
	}
	off := a.d.setAgentEnrollment(a.ctx, a.f.panel, applications.AgentEnrollmentRequest{Application: allowApp, ExpectedRevision: read.Enrollment.Revision})
	if off.Outcome != applications.OutcomeApplied || off.Enrollment == nil || off.Enrollment.Revision == read.Enrollment.Revision {
		t.Fatalf("the turn-off during the Allow wrote nothing: %+v", off)
	}
	releaseTurnOn()
	<-carried
	if now := a.d.currentAgentEnrollment(a.ctx, allowApp); now.Enrollment == nil || now.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatalf("Turn on enrolled the agent over the later turn-off: %+v", now)
	}
}

// An enrollment that began before Turn on and writes its pending mark after
// Turn on read the enrollment: Turn on reads it again, enrolls the agent at
// the new revision, and the question that mark raised closes.
func TestOneConnectPendingMarkDuringTheAllowIsEnrolledByTurnOn(t *testing.T) {
	a, allowed := allowWithAgentSection(t)
	carried, releaseTurnOn := startHeldAllow(t, a, allowed)
	read := a.d.currentAgentEnrollment(a.ctx, allowApp)
	if read.Enrollment == nil {
		t.Fatalf("read during the Allow: %+v", read)
	}
	image, err := a.d.currentAgentImage(a.ctx, allowApp)
	if err != nil {
		t.Fatal(err)
	}
	// The enrollment is past its wait for a Turn on: it began before the
	// press, and writes its mark now.
	pending := a.d.setAgentEnrollmentAtImage(a.ctx, a.f.panel, applications.AgentEnrollmentRequest{Application: allowApp, ExpectedRevision: read.Enrollment.Revision, Enabled: true}, image)
	if pending.Enrollment == nil || pending.Enrollment.State != applications.AgentEnrollmentStatePending {
		t.Fatalf("the enrollment wrote no pending mark during the Allow: %+v", pending)
	}
	releaseTurnOn()
	<-carried
	agent1478Wait(t, a.selfRegisteredRun, allowApp, "enrolled")
	if _, waiting := connectRecords(a); waiting != 0 {
		t.Fatalf("after Turn on enrolled the agent, %d connect questions wait", waiting)
	}
}
