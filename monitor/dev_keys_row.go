package main

import (
	"log/slog"
	"strconv"

	identity "github.com/openabstractions/abstraction-identity"
)

// devTrustFolder is the machine's development trust list folder.
var devTrustFolder = identity.DevTrustFolder

// devKeysSlot is where Settings' About shows how many development keys
// this computer trusts.
const devKeysSlot = "<!-- development keys -->"

// devKeysRow is the About row naming the number of development keys on
// the machine's trust list, and nothing while the list is empty or cannot
// be read.
func devKeysRow() string {
	keys, err := readDevTrust(devTrustFolder())
	if err != nil {
		slog.Warn("panel: development keys not shown", "error", err)
	}
	if len(keys) == 0 {
		return ""
	}
	return oaRow("Development keys", "Builds signed with these keys keep their permissions.", strconv.Itoa(len(keys)), "")
}

// readDevTrust reads the trust list. Tests replace it.
var readDevTrust = identity.ReadDevTrust
