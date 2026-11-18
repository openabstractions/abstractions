package main

import "golang.org/x/sys/unix"

// zombieState is a process that has ended and waits to be reaped (SZOMB).
const zombieState = 5

// groupHasRunningMember asks the system for the members of process group
// pgid. known is false when the list could not be read.
func groupHasRunningMember(pgid int) (running, known bool) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, false
	}
	return anyRunning(procs), true
}

func anyRunning(procs []unix.KinfoProc) bool {
	for _, p := range procs {
		if p.Proc.P_stat != zombieState {
			return true
		}
	}
	return false
}
