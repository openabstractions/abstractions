package main

import (
	"os"
	"strconv"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

func applicationSessionFact(peer *identity.Peer) (string, applicationSessionState) {
	if peer == nil {
		return "", sessionAbsent
	}
	process, err := peer.Process.AtLeast(identity.ProofPID)
	if err != nil || process.PID <= 0 || process.Recycled {
		return "", sessionUnreadCaller
	}
	var caller, runtime uint32
	if windows.ProcessIdToSessionId(uint32(process.PID), &caller) != nil {
		return "", sessionUnreadCaller
	}
	if windows.ProcessIdToSessionId(uint32(os.Getpid()), &runtime) != nil {
		return "", sessionUnreadRuntime
	}
	session := "windows:" + strconv.FormatUint(uint64(caller), 10)
	if caller == 0 || caller != runtime {
		return session, sessionOther
	}
	return session, sessionSame
}
