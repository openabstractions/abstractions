//go:build windows

package main

import (
	"errors"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

const applicationJobQuery = 0x0004 // JOB_OBJECT_QUERY

var isApplicationProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

type nativeApplicationEngineJob windows.Handle

func duplicateApplicationEngineJob(peer *identity.Peer, account string, job int64) (applicationEngineJob, error) {
	if job <= 0 || uint64(job) != uint64(uintptr(job)) {
		return nil, identity.ErrNotProven
	}
	process, err := engineProcessOf(peer, account)
	if err != nil {
		return nil, err
	}
	pin, err := pinEngineProcessWithAccess(process, windows.PROCESS_DUP_HANDLE)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(pin)
	var local windows.Handle
	if err := windows.DuplicateHandle(pin, windows.Handle(job), windows.CurrentProcess(), &local, applicationJobQuery, false, 0); err != nil {
		return nil, err
	}
	if err := liveEngineProcess(pin); err != nil {
		return nil, errors.Join(err, windows.CloseHandle(local))
	}
	return nativeApplicationEngineJob(local), nil
}

func (job nativeApplicationEngineJob) contains(process identity.Process) error {
	pin, err := pinEngineProcess(process)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(pin)
	var member uint32
	result, _, err := isApplicationProcessInJob.Call(uintptr(pin), uintptr(job), uintptr(unsafe.Pointer(&member)))
	if result == 0 {
		return err
	}
	if member == 0 {
		return identity.ErrNotProven
	}
	return liveEngineProcess(pin)
}

func (job nativeApplicationEngineJob) Close() error {
	return windows.CloseHandle(windows.Handle(job))
}
