package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"time"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
)

// The runtime designates the one program that may call credentials wrap@1:
// the program of its installed model host's declaration, the model host
// that seals the persisted prompt cache (credentials CRED-W1; ruling 13 of
// 2026-11-24). The caller's program is the Program-proven peer the
// credentials host bound, and its process is the model host child this
// runtime started and still supervises. Until inference composes its
// providers no program is designated.

// designateKeyWrap names the providers whose model host may call wrap@1.
func (c *runtimeCredentials) designateKeyWrap(providers *runtimeProviders) {
	if c == nil || providers == nil {
		return
	}
	c.keyWrapProviders.Store(providers)
}

// keyWrapCaller is credservice.Host.KeyWrapCaller for this runtime.
func (c *runtimeCredentials) keyWrapCaller(ctx context.Context, peer *identity.Peer) bool {
	providers := c.keyWrapProviders.Load()
	if providers == nil || ctx.Err() != nil {
		return false
	}
	return keyWrapAdmits(keyWrapHosts(providers), peer)
}

// keyWrapAdmits admits peer to wrap@1 when its program is a designated
// model host's program and its process is the one that host's supervisor
// started and still supervises, by PID and start time (ruling 2026-12-05
// batch 2 addendum A2). Another process running the same program, a reused
// PID and an unknown start time are refused.
func keyWrapAdmits(hosts []*providerSupervisor, peer *identity.Peer) bool {
	if peer == nil {
		return false
	}
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil {
		return false
	}
	process, err := peer.Process.AtLeast(identity.ProofKernel)
	if err != nil || process.Recycled || process.PID <= 0 || process.StartTime.IsZero() {
		return false
	}
	for _, s := range hosts {
		if oasetup.SamePrograms(s.file.Declaration.Program, subject.Program) && s.supervisesProcess(process.PID, process.StartTime) {
			return true
		}
	}
	return false
}

// supervisesProcess reports whether pid, started at started, is the child
// this supervisor started and still supervises.
func (s *providerSupervisor) supervisesProcess(pid int, started time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.child == nil || s.childExitErr != nil {
		return false
	}
	child, ok := s.child.(interface{ StartTime() time.Time })
	if !ok {
		return false
	}
	at := child.StartTime()
	return !at.IsZero() && s.child.PID() == pid && at.Equal(started)
}

// runtimeKin reports a program the runtime hands its own credentials and
// borrow names to: its signer equals the runtime's own, or it stands in a
// folder only an administrator can write, whoever signed it. A program
// with standing from another publisher in a folder others can change keeps
// its general standing and gets neither.
func runtimeKin(program string) bool {
	return program != "" && (integrationMachineCheck(program) == nil || standingSameSigner(program))
}

// keyWrapHosts are the supervisors of the model host declarations this
// runtime ships and runs locally: enabled, neither remote nor a hosted
// server, with standing (an installed package that declares the name is
// one), and of the runtime's own kin (runtimeKin).
func keyWrapHosts(providers *runtimeProviders) []*providerSupervisor {
	var hosts []*providerSupervisor
	for _, s := range providers.sorted() {
		d := s.file.Declaration
		if d.Name != modelHostName || d.remote() || d.host() || s.file.Disabled || !providers.shippedProvider(s.file) || !runtimeKin(d.Program) {
			continue
		}
		hosts = append(hosts, s)
	}
	return hosts
}
