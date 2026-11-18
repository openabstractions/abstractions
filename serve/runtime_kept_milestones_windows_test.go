//go:build windows

package main

import (
	"testing"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
)

// A model host's lifecycle records reach the disk at every keep level only
// from the process this runtime started for a provider with product
// standing and still supervises. Another process, or another program,
// writing the same record names stays below the kept level. The peer is a
// real caller over OA IPC.
func TestOwnProviderLifecycleRecordsAloneAreKept(t *testing.T) {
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
	standing := true
	shipped := func(providerFile) bool { return standing }
	kept := func(message string) bool {
		if !providerLifecycleRecords[message] {
			return false
		}
		return ownProviderProcess([]*providerSupervisor{s}, shipped, peer)
	}
	for message := range providerLifecycleRecords {
		if !kept(message) {
			t.Fatalf("%q from the supervised model host stayed below the kept level", message)
		}
	}
	if kept("engine output") {
		t.Fatal("an ordinary record of the model host was kept")
	}
	child.pid = process.PID + 4
	if kept("model load") {
		t.Fatal("another process of the same program writing \"model load\" was kept")
	}
	child.pid = process.PID
	s.file.Declaration.Program = subject.Program + ".other.exe"
	if kept("model load") {
		t.Fatal("a process of another program writing \"model load\" was kept")
	}
	s.file.Declaration.Program = subject.Program
	standing = false
	if kept("model load") {
		t.Fatal("a supervised provider without product standing was kept")
	}
}
