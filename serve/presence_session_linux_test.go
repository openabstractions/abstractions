//go:build linux

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A caller of the runtime's account is the runtime's place, whatever its
// login: here neither the runtime nor the caller has an audit session.
func TestLinuxSameAccountWithoutSessionsAnnounces(t *testing.T) {
	peer, recheck := nativeSelfPeer(t)
	if session, state := applicationSessionFact(peer); state != sessionSame || session != linuxAccountSession {
		t.Fatalf("same account: %q %v", session, state)
	}
	subject, session, err := presenceCaller(t.Context(), peer, nil, recheck, presenceOwnerAccount(t, peer))
	if err != nil || session != linuxAccountSession || subject.Program == "" {
		t.Fatalf("presence caller: %+v %q %v", subject, session, err)
	}
}

// The rule reads no login session number: a caller from another login of
// the same account, and the installed runtime that has none, are one place.
func TestLinuxSameAccountDifferentSessionsAnnounces(t *testing.T) {
	peer, _ := nativeSelfPeer(t)
	for _, session := range []string{"/proc/self/sessionid"} {
		raw, err := os.ReadFile(session)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("this process's audit session: %s", raw)
	}
	// The same proven caller answers the same, whatever the runtime's own
	// login number is: the function takes only the account.
	if _, state := linuxSessionFact(peer, os.Geteuid()); state != sessionSame {
		t.Fatalf("same account in another login: %v", state)
	}
}

// Another account is another place, decided by the session function itself
// from the kernel's proof of the caller's account.
func TestLinuxOtherAccountRefusedWithReason(t *testing.T) {
	peer, recheck := nativeSelfPeer(t)
	if _, state := linuxSessionFact(peer, os.Geteuid()+1); state != sessionOther {
		t.Fatalf("another account is %v", state)
	}
	if _, _, err := presenceCaller(t.Context(), peer, nil, recheck, "another-account"); presenceCallerOutcome(err) != "forbidden" || presenceCallerReason(err) != callerAnotherAccount {
		t.Fatalf("another account: %v", err)
	}
}

const mountNamespaceCaller = "OA_TEST_PRESENCE_MOUNT_NAMESPACE_SOCKET"

// A caller of the same account in its own mount namespace, as a sandbox
// runs it, is not the program: it gets no presence.
func TestLinuxCallerInAnotherMountNamespaceIsNotTheProgram(t *testing.T) {
	if endpoint := os.Getenv(mountNamespaceCaller); endpoint != "" {
		conn, err := listen.Dial(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := listen.WriteFrameTo(conn, []byte("{}"), ownedApplicationFrameLimit); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		_, _ = conn.Read(b[:])
		return
	}
	dir, err := os.MkdirTemp("/tmp", "oa-mntns-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	endpoint := filepath.Join(dir, "p")
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestLinuxCallerInAnotherMountNamespaceIsNotTheProgram$", "-test.v")
	cmd.Env = append(os.Environ(), mountNamespaceCaller+"="+endpoint)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	if err := cmd.Start(); err != nil {
		t.Skipf("not run: this machine starts no process in its own user and mount namespace: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ended := false
	end := func() {
		if !ended {
			ended = true
			_ = cmd.Process.Kill()
			<-exited
		}
	}
	t.Cleanup(end)
	// The caller either calls or ends; one that ends first tells why.
	type accepted struct {
		conn listen.Conn
		err  error
	}
	calls := make(chan accepted, 1)
	go func() {
		conn, err := l.Accept()
		calls <- accepted{conn, err}
	}()
	// A caller that neither calls nor ends is reported with its output while
	// half of the test's time is left, before the package's deadline ends
	// the run without it.
	wait := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		wait, cancel = context.WithDeadline(wait, time.Now().Add(time.Until(deadline)/2))
		defer cancel()
	}
	var conn listen.Conn
	select {
	case a := <-calls:
		if a.err != nil {
			t.Fatal(a.err)
		}
		conn = a.conn
	case err := <-exited:
		ended = true
		if restricted, _ := os.ReadFile("/proc/sys/kernel/apparmor_restrict_unprivileged_userns"); strings.TrimSpace(string(restricted)) == "1" && strings.Contains(out.String(), syscall.EACCES.Error()) {
			t.Skipf("not run: this machine's AppArmor confines a process in its own user namespace, and it can't reach the endpoint: %v", err)
		}
		t.Fatalf("the caller in its own namespaces ended without calling: %v\n%s", err, out.Bytes())
	case <-wait.Done():
		end()
		t.Fatalf("the caller in its own namespaces neither called nor ended: %v\n%s", wait.Err(), out.Bytes())
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call, err := listen.ReceiveFramed(ctx, conn, listen.Program, ownedApplicationFrameLimit)
	if err != nil {
		t.Logf("the namespaced caller is refused at its binding: %v", err)
		return
	}
	defer call.Close()
	peer, peerErr := call.Peer()
	if peerErr != nil {
		t.Logf("the namespaced caller is refused at its peer: %v", peerErr)
		return
	}
	_, _, err = presenceCaller(ctx, peer, nil, call.Recheck, presenceOwnerAccount(t, peerOf(t)))
	if presenceCallerOutcome(err) != "forbidden" || presenceCallerReason(err) != callerSandboxed {
		t.Fatalf("a caller in another mount namespace: %v", err)
	}
	// Jobs, owned instances and opening later read the same fact.
	if _, ok := applicationSession(peer); ok {
		t.Fatal("a sandboxed caller is the program's place")
	}
	// The caller ends and its pid is free for another process: the fact
	// was taken at bind, so the readers still see the sandbox.
	end()
	if _, state := applicationSessionFact(peer); state != sessionSandboxed {
		t.Fatalf("after the caller ended: %v", state)
	}
	if party := applicationV3PartyOf(applicationV3Caller{peer: peer}); party.known {
		t.Fatalf("a job reader admits the ended sandboxed caller: %+v", party)
	}
}

// Opening a window on Linux needs the runtime's own display; a runtime
// without one starts nothing, whatever place the caller is in.
func TestLinuxActivationWithoutADisplayStartsNothing(t *testing.T) {
	for _, name := range []string{"DISPLAY", "WAYLAND_DISPLAY", "XDG_SESSION_ID"} {
		t.Setenv(name, "")
		os.Unsetenv(name)
	}
	marker := filepath.Join(t.TempDir(), "started")
	if err := launchApplication("/bin/sh", []string{"-c", "touch " + marker}); err == nil {
		t.Fatal("activation without a display started a program")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the program ran")
	}
}

func peerOf(t *testing.T) *identity.Peer {
	t.Helper()
	peer, _ := nativeSelfPeer(t)
	return peer
}

// A job belongs to the account's program: the same program calling over
// another connection, as from another login, is the same party and is not
// another caller of the job's key.
func TestLinuxJobOwnerIsTheAccountsProgram(t *testing.T) {
	first, second := peerOf(t), peerOf(t)
	subject := presenceOwnerAccount(t, first)
	program, err := credservice.SubjectFromPeer(first)
	if err != nil {
		t.Fatal(err)
	}
	a := applicationV3PartyOf(applicationV3Caller{peer: first, subject: rights.Subject{Account: subject, Program: program.Program}})
	b := applicationV3PartyOf(applicationV3Caller{peer: second, subject: rights.Subject{Account: subject, Program: program.Program}})
	if !a.known || a != b || a.desktop != linuxAccountSession {
		t.Fatalf("one program over two connections: %+v and %+v", a, b)
	}
	var jobs applicationV3JobTable
	jobs.keys = map[string]applicationV3Party{"job": a}
	if jobs.heldByOther("job", b) {
		t.Fatal("the same program from another connection is another job owner")
	}
}
