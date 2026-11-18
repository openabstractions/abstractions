//go:build windows

package main

import (
	"context"
	"errors"
	"math"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

const maxEngineAncestors = 32

// pinEngineDescent captures a listener's parent chain. The caller supplies
// the kept image, runs the returned liveness check at its write guard, and
// releases the pins once the write returns.
func pinEngineDescent(ctx context.Context, peer *identity.Peer, account, program string) (func() error, func(), error) {
	if account == "" || program == "" {
		return nil, nil, identity.ErrNotProven
	}
	var pins []windows.Handle
	release := func() {
		for _, pin := range pins {
			//unchecked: releasing a query-only process pin
			windows.CloseHandle(pin)
		}
	}
	retained := false
	defer func() {
		if !retained {
			release()
		}
	}()
	process, err := engineProcessOf(peer, account)
	if err != nil {
		return nil, nil, err
	}
	pin, err := pinEngineProcess(process)
	if err != nil {
		return nil, nil, err
	}
	pins = append(pins, pin)
	for range maxEngineAncestors {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		parent, err := identity.LauncherOf(peer, &identity.Options{SkipCodeSignature: true})
		if err != nil {
			return nil, nil, err
		}
		next, err := earlierEngineParent(parent, process, account)
		if err != nil {
			return nil, nil, err
		}
		pin, err := pinEngineProcess(next)
		if err != nil {
			return nil, nil, err
		}
		pins = append(pins, pin)
		programOfParent, err := parent.Path.AtLeast(identity.ProofBound)
		if err != nil {
			return nil, nil, err
		}
		if identity.SameSubjectProgram(program, programOfParent) {
			retained = true
			return func() error {
				for _, member := range pins {
					if err := liveEngineProcess(member); err != nil {
						return err
					}
				}
				return ctx.Err()
			}, release, nil
		}
		peer, process = parent, next
	}
	return nil, nil, identity.ErrNotProven
}

func engineProcessOf(peer *identity.Peer, account string) (identity.Process, error) {
	if peer == nil {
		return identity.Process{}, identity.ErrNoBinding
	}
	user, err := peer.User.AtLeast(identity.ProofBound)
	if err != nil {
		return identity.Process{}, err
	}
	current, err := user.Account()
	if err != nil || current != account {
		return identity.Process{}, errors.Join(identity.ErrNotProven, err)
	}
	process, err := peer.Process.AtLeast(identity.ProofBound)
	if err != nil || process.Recycled || process.PID <= 0 || uint64(process.PID) > math.MaxUint32 || process.StartTime.IsZero() {
		return identity.Process{}, errors.Join(identity.ErrNoBinding, err)
	}
	return process, nil
}

func earlierEngineParent(parent *identity.Peer, child identity.Process, account string) (identity.Process, error) {
	process, err := engineProcessOf(parent, account)
	if err != nil {
		return identity.Process{}, err
	}
	if process.PID == child.PID || !process.StartTime.Before(child.StartTime) {
		return identity.Process{}, identity.ErrNoLauncher
	}
	return process, nil
}

func pinEngineProcess(process identity.Process) (windows.Handle, error) {
	return pinEngineProcessWithAccess(process, 0)
}

func pinEngineProcessWithAccess(process identity.Process, access uint32) (windows.Handle, error) {
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE|access, false, uint32(process.PID))
	if err != nil {
		return 0, err
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(handle))
	}
	if !time.Unix(0, created.Nanoseconds()).Equal(process.StartTime) {
		return 0, errors.Join(identity.ErrPeerMoved, windows.CloseHandle(handle))
	}
	if err := liveEngineProcess(handle); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(handle))
	}
	return handle, nil
}

func liveEngineProcess(handle windows.Handle) error {
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return err
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		return identity.ErrPeerGone
	}
	return nil
}
