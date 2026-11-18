package main

import (
	"fmt"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
)

// runtimeSelfCDHash reads the cdhash of the runtime's own running code once.
var runtimeSelfCDHash = sync.OnceValues(identity.SelfCDHash)

// runtimeOwnCDHash is the runtime's own cdhash, or "" when its own running
// code cannot be read or does not prove a program; the log then says why.
func runtimeOwnCDHash(report func(error)) string {
	hash, err := runtimeSelfCDHash()
	if err != nil {
		report(fmt.Errorf("runtime cdhash: %w", err))
		return ""
	}
	return hash
}
