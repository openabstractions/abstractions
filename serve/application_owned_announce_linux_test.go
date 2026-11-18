//go:build linux

package main

import (
	"bytes"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// TestLinuxOwnedAnnouncementFromAnotherProcessRefused: a process of the same
// account running the same program file as the runtime's started helper,
// with another pid, announces over its own connection for the helper's
// session. The bind is refused, the session binds no instance, and one log
// line names the refusal.
func TestLinuxOwnedAnnouncementFromAnotherProcessRefused(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	dir, err := os.MkdirTemp(home, "oa-owned-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ctx := testContext(t)
	program := copyHelper(t, dir, 0o700)
	s, _, err := startOwnedLinuxHelper(ctx, program, filepath.Join(dir, "note"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	other := exec.CommandContext(ctx, program, "-test.run=^TestLinuxAgentCallerHelper$")
	other.Env = append(os.Environ(), linuxAgentCallerSocket+"="+socket)
	stdin, err := other.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { stdin.Close(); _ = other.Wait() }()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	binding, err := identity.BindConn(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer binding.Close()
	peer, err := binding.Peer()
	if err != nil {
		t.Fatal(err)
	}
	if p, err := peer.Process.AtLeast(identity.ProofKernel); err != nil || p.PID != other.Process.Pid || p.PID == s.bindingValue().pid {
		t.Fatalf("the other process's connection %+v %v, helper pid %d", p, err, s.bindingValue().pid)
	}

	var logs bytes.Buffer
	log.SetOutput(io.MultiWriter(&logs, os.Stderr))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	matcher := func(*identity.Binding, *identity.SealedResourceEvidence) (identity.Code, identity.Proof, error) {
		return identity.Code{}, identity.ProofNone, nil
	}
	if err := s.bindAnnouncedInstance(ctx, peer, "fixture", "instance-1", func() error { return nil }, matcher); err == nil {
		t.Fatal("an announcement from another process bound the helper's session")
	}
	if b := s.bindingValue(); b.instance != "" {
		t.Fatalf("the session bound instance %q", b.instance)
	}
	if n := strings.Count(logs.String(), "did not bind the runtime's started helper"); n != 1 {
		t.Fatalf("%d refusal lines, want one: %s", n, logs.String())
	}
}
