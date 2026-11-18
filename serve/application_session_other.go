//go:build !windows && !linux && !darwin

package main

import identity "github.com/openabstractions/abstraction-identity"

func applicationSessionFact(*identity.Peer) (string, applicationSessionState) {
	return "", sessionAbsent
}
