//go:build darwin || linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// posixAgentHelper copies this test program, a native executable, into a
// private folder as Setup copies the installed gateway.
func posixAgentHelper(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	path := filepath.Join(root, "oa-codex-integration")
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		t.Fatal(err)
	}
	return identity.NormalizeSubjectProgram(path)
}

// An enrolled helper rewritten in place keeps its file key. The enrollment
// recorded its bytes, and the next read after the stamp changes refuses it
// (p-1 ruling, 2026-12-05).
func TestPOSIXAgentEnrollmentRefusesAHelperRewrittenInPlace(t *testing.T) {
	run := agent1478Fixture(t)
	program := posixAgentHelper(t)
	agent1478Register(t, run, "native-agent", program)
	run.d.agentImage = nil // the production native reader
	agent1478Set(t, run, "native-agent", "", true)
	answer(t, run.f, agent1478Question(t, run, "native-agent").ID, "keep")
	agent1478Wait(t, run, "native-agent", "enrolled")

	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	run.d.mu.Lock()
	recorded := run.d.unconfirmed["native-agent"].Agent.ImageHash
	run.d.mu.Unlock()
	if recorded != hex.EncodeToString(sum[:]) {
		t.Fatalf("enrollment recorded %q, image bytes are %x", recorded, sum)
	}
	ctx := context.Background()
	if got := run.d.currentAgentEnrollment(ctx, "native-agent"); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("unchanged helper: %+v", got)
	}

	before, err := os.Stat(program)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(program, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Same inode, same size and still a valid executable: only one byte of
	// its code differs.
	middle := len(raw) / 2
	if _, err := file.WriteAt([]byte{raw[middle] ^ 0xff}, int64(middle)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(program)
	if err != nil || !os.SameFile(before, after) || after.Size() != before.Size() {
		t.Fatal("the fixture must keep the file and its size", err)
	}
	if got := run.d.currentAgentEnrollment(ctx, "native-agent"); got.Outcome != applications.OutcomePage || got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatalf("helper rewritten in place: %+v", got)
	}
}

// posixEnrolledHelper enrolls a copied native helper as native-agent through
// the production native reader and returns the run, the helper and its mark.
func posixEnrolledHelper(t *testing.T) (*selfRegisteredRun, string, selfMark) {
	t.Helper()
	run := agent1478Fixture(t)
	program := posixAgentHelper(t)
	agent1478Register(t, run, "native-agent", program)
	run.d.agentImage = nil // the production native reader
	agent1478Set(t, run, "native-agent", "", true)
	answer(t, run.f, agent1478Question(t, run, "native-agent").ID, "keep")
	agent1478Wait(t, run, "native-agent", "enrolled")
	run.d.mu.Lock()
	mark := run.d.unconfirmed["native-agent"]
	run.d.mu.Unlock()
	if mark.Agent == nil || mark.Agent.ImageHash == "" {
		t.Fatalf("enrollment recorded no image hash: %+v", mark.Agent)
	}
	return run, program, mark
}

// posixRewriteOneByte flips one byte of program in place: same inode, same
// size, still a native executable.
func posixRewriteOneByte(t *testing.T, program string) {
	t.Helper()
	raw, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(program, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	middle := len(raw) / 2
	if _, err := file.WriteAt([]byte{raw[middle] ^ 0xff}, int64(middle)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// A retained admission whose image verdict has no folder watch reads the
// image again on reuse. A helper rewritten in place keeps its key, and its
// enrolled bytes refuse the reuse (security review of p-1, 2026-12-05).
func TestPOSIXAgentAdmissionReuseRefusesAHelperRewrittenInPlace(t *testing.T) {
	run, program, mark := posixEnrolledHelper(t)
	ctx := context.Background()
	image, err := run.d.admittedAgentImage(ctx, mark.Program, mark.Agent.Binding)
	if err != nil {
		t.Fatal(err)
	}
	view := agentEnrollmentView("native-agent", mark.Program, mark.Agent.Binding, run.d.owner, mark)
	key := agentAdmissionKey{application: "native-agent", account: run.d.owner, program: image.Key, pid: 1, start: 1}
	// The verdict of a folder that could not be watched: reuse reads the
	// image verdict again.
	run.d.storeAgentAdmission(key, agentAdmissionMemo{
		admission: applicationAgentAdmission{Enrollment: view, Image: image},
		mark:      mark, program: mark.Program, binding: mark.Agent.Binding,
		verdict: agentImageVerdict{at: run.d.now()}, at: run.d.now(),
	}, run.d.agentAdmissionGeneration())
	lock := func(ctx context.Context) error {
		if !run.d.lock(ctx) {
			return errors.New("directory lock unavailable")
		}
		return nil
	}
	if handled, allowed, err := run.d.reuseAgentAdmission(ctx, key, nil, nil, lock); !handled || !allowed || err != nil {
		t.Fatalf("unchanged helper was not reused: %v %v %v", handled, allowed, err)
	}
	posixRewriteOneByte(t, program)
	if handled, allowed, err := run.d.reuseAgentAdmission(ctx, key, nil, nil, lock); handled && allowed {
		t.Fatal("a helper rewritten in place was admitted from a retained verdict", err)
	}
}

// The warm note path reads both parties' images itself. A helper rewritten in
// place keeps its key, and its enrolled bytes refuse it there too.
func TestPOSIXWarmNoteRefusesAHelperRewrittenInPlace(t *testing.T) {
	run, program, mark := posixEnrolledHelper(t)
	ctx := context.Background()
	entry := messageRegistrationEntry{agentEnrollmentView("native-agent", mark.Program, mark.Agent.Binding, run.d.owner, mark), mark}
	for _, sender := range []bool{true, false} {
		if _, ok := entry.currentImage(ctx, run.d, sender); !ok {
			t.Fatalf("unchanged helper refused (sender %v)", sender)
		}
	}
	posixRewriteOneByte(t, program)
	for _, sender := range []bool{true, false} {
		if _, ok := entry.currentImage(ctx, run.d, sender); ok {
			t.Fatalf("a helper rewritten in place was current (sender %v)", sender)
		}
	}
}
