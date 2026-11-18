package main

import identity "github.com/openabstractions/abstraction-identity"

// applicationSessionState is what the runtime learned about a caller's
// desktop session for one call (ruling 2026-11-28, 1).
type applicationSessionState int

const (
	// sessionSame: the caller's established session is the runtime's.
	sessionSame applicationSessionState = iota
	// sessionOther: an established session that differs from the runtime's,
	// session 0 included. The runtime refuses it.
	sessionOther
	// sessionAbsent: this transport or build never carries the session fact
	// for this caller. The runtime refuses it.
	sessionAbsent
	// sessionUnreadCaller and sessionUnreadRuntime: a lookup failed this
	// time, for the caller's process or for the runtime itself. A fresh call
	// may read it; the runtime answers unavailable.
	sessionUnreadCaller
	sessionUnreadRuntime
	// sessionSandboxed: the caller runs confined below the runtime's
	// account, in its own user or mount namespace. The runtime refuses it in
	// every reader.
	sessionSandboxed
)

// applicationSessionOf names the session fact for one call. A test replaces
// it to fail one lookup; production reads applicationSessionFact.
var applicationSessionOf = applicationSessionFact

// applicationSession reports the caller's session and whether it is the
// runtime's own.
func applicationSession(peer *identity.Peer) (string, bool) {
	session, state := applicationSessionOf(peer)
	return session, state == sessionSame
}
