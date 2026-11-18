//go:build windows

package main

import (
	"errors"
	"testing"
	"time"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
)

type keyWrapTestChild struct {
	pid     int
	started time.Time
}

func (c *keyWrapTestChild) PID() int             { return c.pid }
func (*keyWrapTestChild) Stop() error            { return nil }
func (*keyWrapTestChild) Wait() (int, error)     { return 0, nil }
func (c *keyWrapTestChild) StartTime() time.Time { return c.started }

// Ruling 2026-12-05 batch 2 addendum A2: wrap@1 admits the designated model
// host program only in the process its supervisor started and still
// supervises. The peer is a real caller over OA IPC.
func TestKeyWrapAdmitsOnlyTheSupervisedModelHostProcess(t *testing.T) {
	call, _ := messages1608Call(t)
	peer, err := call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil {
		t.Fatal(err)
	}
	process, err := peer.Process.AtLeast(identity.ProofKernel)
	if err != nil {
		t.Fatal(err)
	}
	child := &keyWrapTestChild{pid: process.PID, started: process.StartTime}
	s := &providerSupervisor{child: child}
	s.file.Declaration.Name = modelHostName
	s.file.Declaration.Program = subject.Program
	hosts := []*providerSupervisor{s}
	if !keyWrapAdmits(hosts, peer) {
		t.Fatal("the supervised model host process was refused")
	}

	child.started = process.StartTime.Add(-time.Second)
	if keyWrapAdmits(hosts, peer) {
		t.Fatal("a process reusing the supervised child's PID was admitted")
	}
	child.started = time.Time{}
	if keyWrapAdmits(hosts, peer) {
		t.Fatal("a child with an unknown start time was admitted")
	}
	child.started, child.pid = process.StartTime, process.PID+4
	if keyWrapAdmits(hosts, peer) {
		t.Fatal("another process running the model host program was admitted")
	}
	child.pid = process.PID
	s.childExitErr = errors.New("exit-unconfirmed")
	if keyWrapAdmits(hosts, peer) {
		t.Fatal("a child whose exit is unconfirmed was admitted")
	}
	s.childExitErr, s.child = nil, nil
	if keyWrapAdmits(hosts, peer) {
		t.Fatal("a model host with no supervised child was admitted")
	}
	s.child = child
	s.file.Declaration.Program = subject.Program + ".other.exe"
	if keyWrapAdmits(hosts, peer) {
		t.Fatal("a supervised child of another program was admitted")
	}
}
