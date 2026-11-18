package main

import (
	"path/filepath"

	asks "github.com/openabstractions/abstraction-asks/go"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// asksBookFiles names every file of the asks Book family in the runtime
// state folder: the previous version's file, this version's file, its side
// file and its kept unreadable copies. Factory reset, restore and every
// inventory take all of them in one step.
func asksBookFiles(state string) ([]string, error) {
	return asks.BookFiles(filepath.Join(state, "asks"))
}

// answerReceipted reports whether the shared rights state still holds the
// receipt of the answer id: the first-use allow or the typed permission
// effect it applied.
func answerReceipted(policy *rights.DecisionPolicy, id string) (bool, error) {
	if applied, err := policy.AppliedFirstUseAllow(id); err != nil || applied {
		return applied, err
	}
	return policy.AppliedPermissionEffect(id)
}
