//go:build linux

package main

import (
	"os"

	identity "github.com/openabstractions/abstraction-identity"
)

// linuxAccountSession is the one place of every caller of the runtime's own
// account on Linux: the account's user manager, which all of its logins share.
const linuxAccountSession = "linux:account"

// applicationSessionFact admits a proven caller process of the runtime's own
// account, whatever login it came from: the user manager, the user bus and
// every user unit belong to the account. A caller of another account is
// another place. A caller in another user or mount namespace than the
// runtime's is confined below the account, a sandbox, and is refused. Audit
// session ids are not read; the installed runtime, a user unit, has none.
func applicationSessionFact(peer *identity.Peer) (string, applicationSessionState) {
	return linuxSessionFact(peer, os.Geteuid())
}

func linuxSessionFact(peer *identity.Peer, runtimeUID int) (string, applicationSessionState) {
	if peer == nil {
		return "", sessionAbsent
	}
	process, err := peer.Process.AtLeast(identity.ProofPID)
	if err != nil || process.PID <= 0 || process.Recycled {
		return "", sessionUnreadCaller
	}
	// The account is the kernel's proof on the connection.
	user, err := peer.User.AtLeast(identity.ProofKernel)
	if err != nil || user.Kind != "posix" {
		return "", sessionUnreadCaller
	}
	if user.UID != runtimeUID {
		return linuxAccountSession, sessionOther
	}
	// The caller's namespaces were read at bind, under the pidfd proof of
	// this very process; a peer bound without them is unread.
	caller, ok := peer.Namespaces()
	if !ok {
		return "", sessionUnreadCaller
	}
	own, err := identity.SelfNamespaces()
	if err != nil {
		return "", sessionUnreadRuntime
	}
	if caller != own {
		return linuxAccountSession, sessionSandboxed
	}
	return linuxAccountSession, sessionSame
}
