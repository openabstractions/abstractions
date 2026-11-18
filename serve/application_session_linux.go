//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"

	identity "github.com/openabstractions/abstraction-identity"
)

// linuxAuditSession reads one audit session id: its value, whether it is set
// (the kernel's unset value is 2^32-1) and whether it could be read.
func linuxAuditSession(path string) (value uint64, set, read bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false, false
	}
	value, err = strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
	if err != nil {
		return 0, false, false
	}
	return value, value != 1<<32-1, true
}

func applicationSessionFact(peer *identity.Peer) (string, applicationSessionState) {
	if peer == nil {
		return "", sessionAbsent
	}
	process, err := peer.Process.AtLeast(identity.ProofPID)
	if err != nil || process.PID <= 0 || process.Recycled {
		return "", sessionUnreadCaller
	}
	runtime, runtimeSet, runtimeRead := linuxAuditSession("/proc/self/sessionid")
	if !runtimeRead {
		return "", sessionUnreadRuntime
	}
	caller, callerSet, callerRead := linuxAuditSession("/proc/" + strconv.Itoa(process.PID) + "/sessionid")
	if !callerRead {
		return "", sessionUnreadCaller
	}
	session := "linux:" + strconv.FormatUint(caller, 10)
	if !runtimeSet || !callerSet || caller != runtime {
		return session, sessionOther
	}
	return session, sessionSame
}
