//go:build darwin

package main

import (
	identity "github.com/openabstractions/abstraction-identity"
	"strconv"
)

// Only a retained native occurrence supplies this session fact. Ordinary XPC
// peers retain their existing unknown generation and audit-session values.
func applicationSessionFact(peer *identity.Peer) (string, applicationSessionState) {
	if peer == nil || peer.Platform != "darwin" {
		return "", sessionAbsent
	}
	u, userErr := peer.User.AtLeast(identity.ProofKernel)
	p, processErr := peer.Process.AtLeast(identity.ProofBound)
	if userErr != nil || processErr != nil || u.Kind != "posix" || p.Generation == 0 || p.PID <= 0 || !p.StartTime.IsZero() || u.AuditSessionID == 0 {
		return "", sessionAbsent
	}
	if p.Recycled {
		return "", sessionUnreadCaller
	}
	self, err := identity.Self()
	if err != nil {
		return "", sessionUnreadRuntime
	}
	session := "darwin:" + strconv.FormatUint(uint64(u.AuditSessionID), 10)
	if self.AuditSessionID == 0 || self.UID != u.UID || self.AuditSessionID != u.AuditSessionID {
		return session, sessionOther
	}
	return session, sessionSame
}
