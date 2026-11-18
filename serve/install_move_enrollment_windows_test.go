//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// agentMoveFixture registers name at program, enrolls it and records the
// person's Keep.
func agentMoveFixture(t *testing.T, name, program string) *selfRegisteredRun {
	t.Helper()
	run := agent1478Fixture(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	v, f := registration1459File(t, name, program, "Moved agent")
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")
	return run
}

func agentMoveMark(t *testing.T, run *selfRegisteredRun, name string) selfMark {
	t.Helper()
	run.d.mu.Lock()
	defer run.d.mu.Unlock()
	return run.d.unconfirmed[name]
}

// R5.1, move: the start leaves the enrollment as it is, and the moved program
// registering again from the running tools folder continues its entry. The
// person's Keep holds at the new program with no question.
func TestInstallMoveEnrollmentHoldsAfterTheAppRegistersAgain(t *testing.T) {
	machine, user, _ := movedInstall(t)
	old, moved := filepath.Join(machine, "provider.exe"), filepath.Join(user, "provider.exe")
	run := agentMoveFixture(t, "movedagent", old)
	before := agentMoveMark(t, run, "movedagent")
	removeInstall(t, machine)
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	run.d.repairMovedEnrollments(run.ctx, m, func(err error) { t.Log(err) })
	v, f := registration1459File(t, "movedagent", moved, "Moved agent")
	if out := run.d.publishApplicationV3(run.ctx, v, f, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register again: %+v", out)
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, "movedagent")
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled || !identity.SameSubjectProgram(got.Enrollment.Program, moved) {
		t.Fatalf("enrollment lost after registering again: %+v", got)
	}
	after := agentMoveMark(t, run, "movedagent")
	if after.Question != before.Question || after.Agent.AnsweredMs != before.Agent.AnsweredMs || after.agentEnrollmentIdentity() != before.agentEnrollmentIdentity() {
		t.Fatalf("the person's answer changed: %+v", after.Agent)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the move asked the person", open[0].Key)
	}
}

// The maker's update changes the app's declaration at the same program: the
// enrollment follows with no question, and a new title is in Activity.
func TestMakerUpdateChangingTheDeclarationStaysConnected(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agentMoveFixture(t, "makeragent", program)
	before := agentMoveMark(t, run, "makeragent")
	var lines []string
	run.d.activity = func(event, msg string, _ map[string]string) { lines = append(lines, msg) }
	v2, f2 := registration1459File(t, "makeragent", program, "Another title")
	if out := run.d.publishApplicationV3(run.ctx, v2, f2, "self", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the maker's update: %+v", out)
	}
	got := run.d.readAgentEnrollment(run.ctx, run.f.panel, "makeragent")
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("the maker's update ended the enrollment: %+v", got)
	}
	after := agentMoveMark(t, run, "makeragent")
	if after.Question != before.Question || after.Agent.AnsweredMs != before.Agent.AnsweredMs {
		t.Fatalf("the person's answer changed: %+v", after.Agent)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatal("the maker's update asked the person", open[0].Key)
	}
	if len(lines) != 1 || lines[0] != "Moved agent was updated and is now called Another title." {
		t.Fatalf("activity: %q", lines)
	}
}

// R5.1, in-place update: OA's installer replaces its program at the same
// path. The start re-keys the enrollment to the new file and keeps the
// person's answer.
func TestInstallMoveReKeysEnrollmentAfterInPlaceUpdate(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agentMoveFixture(t, "updatedagent", program)
	before := agentMoveMark(t, run, "updatedagent")
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, append(data, " updated"...), 0o700); err != nil {
		t.Fatal(err)
	}
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	run.d.repairMovedEnrollments(run.ctx, m, func(err error) { t.Log(err) })
	image, err := updateImage(run.ctx, program)
	if err != nil {
		t.Fatal(err)
	}
	after := agentMoveMark(t, run, "updatedagent")
	if after.ProgramKey != image.Key || after.ProgramKey == before.ProgramKey || after.Agent.MovedKey != before.ProgramKey {
		t.Fatalf("enrollment not re-keyed: %+v", after)
	}
	if after.Question != before.Question || after.Agent.AnsweredMs != before.Agent.AnsweredMs || after.Agent.Binding != before.Agent.Binding || after.Program != before.Program {
		t.Fatalf("the person's answer changed: %+v", after.Agent)
	}
}

// R5.1 security: the re-key records the file whose held bytes have standing.
// A path that showed OA's signed file to the standing check, and another
// file to the read after it, leaves the enrollment as it was.
func TestInstallMoveReKeyRefusesAFileWithoutHeldStanding(t *testing.T) {
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agentMoveFixture(t, "swappedagent", program)
	before := agentMoveMark(t, run, "swappedagent")
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, append(data, " planted"...), 0o700); err != nil {
		t.Fatal(err)
	}
	// The path check still answers yes; the open file is unsigned.
	standingSameSignerHeld = func(*os.File) bool { return false }
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	run.d.repairMovedEnrollments(run.ctx, m, func(err error) { t.Log(err) })
	if after := agentMoveMark(t, run, "swappedagent"); after.ProgramKey != before.ProgramKey || after.Agent.MovedKey != before.Agent.MovedKey {
		t.Fatalf("a file without held standing took the enrollment: %+v", after)
	}
}

// A chat whose helper still runs from the set-aside image of an updated
// package waits as reconnecting: the enrollment's MovedKey names that image
// beside the installed one.
func TestChatOnASetAsideHelperWaitsThroughMovedKey(t *testing.T) {
	self, err := identity.SelfProcess()
	if err != nil {
		t.Skipf("this platform reads no process of its own: %v", err)
	}
	_, user, _ := movedInstall(t)
	program := filepath.Join(user, "provider.exe")
	run := agentMoveFixture(t, "asideagent", program)
	before := agentMoveMark(t, run, "asideagent")
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, append(data, " updated"...), 0o700); err != nil {
		t.Fatal(err)
	}
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	run.d.repairMovedEnrollments(run.ctx, m, func(err error) { t.Log(err) })
	listed, watched := reconnectHelperProcesses, watchReconnectEnd
	t.Cleanup(func() { reconnectHelperProcesses, watchReconnectEnd = listed, watched })
	reconnectHelperProcesses = func(ctx context.Context, d *applicationDirectory, application string) ([]identity.Process, error) {
		_, previous, ok, err := d.enrolledHelperImage(ctx, application)
		if err != nil || !ok || previous != before.ProgramKey {
			return nil, err
		}
		return []identity.Process{self}, nil
	}
	watchReconnectEnd = func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error) { return make(chan struct{}), nil, nil }
	if !chatReconnects(t, run.d, "asideagent", "chat-a") {
		t.Fatal("a chat on the set-aside helper does not wait as reconnecting")
	}
}
