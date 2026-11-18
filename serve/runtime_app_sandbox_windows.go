//go:build windows

package main

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// openCodeAuthorityDir held the fixed OpenCode profile's manifest and launch
// records of earlier releases; the runtime start reads only its manifest, to
// retire it (KIT-S7).
func openCodeAuthorityDir(state string) string { return filepath.Join(state, "apps", "opencode") }

// configureRuntimeAppSandbox reserves connectivity for this runtime's
// contained applications before any listener constructor: every OA box
// recorded under the runtime's box root, from the start and as each new
// box's first session makes its folder (KIT-B7). Each pipe admits exactly
// these AppContainers, never ALL APPLICATION PACKAGES; the fixed OpenCode
// profile of earlier releases is admitted nowhere (box admission ruling §1).
// Installation, code qualification and operation authority remain the
// launch and rights owners' decisions; a boxed caller is its box subject to
// every service (identity ID-O1). Its release follows every listener,
// including partial startup cleanup.
func configureRuntimeAppSandbox(options runtimeFlags) (func() error, error) {
	endpoints, err := runtimeAppEndpoints(options)
	if err != nil {
		return nil, err
	}
	admission, err := listen.OpenAdmission(endpoints, nil)
	if err != nil {
		return nil, err
	}
	boxes := admitRuntimeBoxes(options, admission)
	return func() error {
		err := boxes()
		admission.Close()
		return err
	}, nil
}

// boxAdmissionLog writes the box admission's log lines; tests capture them.
var boxAdmissionLog = complain

// The box admission's steps; tests replace them to make one fail.
var (
	admitServerQueries = identity.AdmitServerQueries
	revokeBox          = func(a *listen.Admission, sid string) error { return a.Revoke(sid) }
	stopBox            = box.StopSession
)

// admitRuntimeBoxes admits every box under the runtime's box root and each
// new one while the runtime runs, and records them for a box's start to wait
// on (box.WaitForAdmission). A root it cannot hold leaves boxes unadmitted,
// with one log line: a boxed program then reaches no OA service, and every
// other caller is unaffected. It returns the release.
func admitRuntimeBoxes(options runtimeFlags, admission *listen.Admission) func() error {
	root, err := boxRoot(options.stateDir)
	if err != nil {
		boxAdmissionLog("box admission: the box root:", err)
		return func() error { return nil }
	}
	var mu sync.Mutex
	leases := map[string]func() error{}
	subjects := map[string]string{}
	full := map[string]bool{}
	// failed names the boxes this runtime could not admit for a reason other
	// than the cap; the record tells their starts, which then run without
	// OA's services instead of waiting.
	failed := map[string]bool{}
	admit := func(hold *box.AdmissionHold) {
		known, err := box.Boxes(root)
		if err != nil {
			// A listing that failed removes nothing: a box keeps its
			// admission until its folder is seen gone.
			boxAdmissionLog("box admission: listing boxes:", err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		present := map[string]bool{}
		for _, b := range known {
			present[b.SID] = true
		}
		// A removed box's folder is gone: its container reaches no endpoint
		// any more (KIT-B7).
		for sid, restore := range leases {
			if present[sid] {
				continue
			}
			if err := admission.Revoke(sid); err != nil {
				boxAdmissionLog("box admission: dropping a removed box:", err)
			}
			if err := restore(); err != nil {
				boxAdmissionLog("box admission: dropping a removed box:", err)
			}
			delete(leases, sid)
			// The removed box's chats leave every listing.
			boxRemovals.publish(subjects[sid])
			delete(subjects, sid)
		}
		for sid := range full {
			if !present[sid] {
				delete(full, sid)
			}
		}
		for sid := range failed {
			if !present[sid] {
				delete(failed, sid)
			}
		}
		for _, b := range known {
			if leases[b.SID] != nil {
				continue
			}
			// A box this runtime could not admit is tried again on each pass
			// with its server queries admitted first, so the endpoints admit
			// it only together with a lease. Its earlier failure was logged.
			var retried func() error
			if failed[b.SID] {
				restore, err := admitServerQueries(b.SID)
				if err != nil {
					continue
				}
				retried = restore
			}
			// A peer with the box's AppContainer SID is the box only as a
			// member of the job its running session's launch created
			// (ruling 40's second addendum, KIT-B8). The check is admitted
			// before the endpoints admit the box, so no connection of the box
			// is bound without it.
			members := identity.AdmitBoxMembers(b.SID, box.JobMembers(root, b))
			if err := admission.Admit(b.SID); errors.Is(err, listen.ErrAdmissionFull) {
				members()
				if retried != nil {
					if err := retried(); err != nil {
						boxAdmissionLog("box admission: "+b.Subject+":", err)
					}
					delete(failed, b.SID)
				}
				if !full[b.SID] {
					boxAdmissionLog("box admission: "+b.Subject+" cannot reach OA's services: the runtime admits at most 1024 boxes; remove boxes no longer used:", err)
				}
				full[b.SID] = true
				continue
			} else if err != nil {
				boxAdmissionLog("box admission: "+b.Subject+":", err)
			}
			// The box's processes check this runtime's identity before
			// they trust it, as every client does.
			restore, err := retried, error(nil)
			if restore == nil {
				restore, err = admitServerQueries(b.SID)
			}
			if err != nil {
				boxAdmissionLog("box admission: "+b.Subject+":", err)
				members()
				// A box the endpoints still admit, with no lease, is stopped:
				// none of its processes keeps a connection the runtime
				// cannot account for (ruling 49.2).
				if err := revokeBox(admission, b.SID); err != nil {
					boxAdmissionLog("box admission: withdrawing "+b.Subject+" failed, stopping the box:", err)
					if err := stopBox(root, b); err != nil {
						boxAdmissionLog("box admission: stopping "+b.Subject+":", err)
					}
				}
				failed[b.SID] = true
				continue
			}
			delete(full, b.SID)
			delete(failed, b.SID)
			leases[b.SID] = func() error { members(); return restore() }
			subjects[b.SID] = b.Subject
		}
		admitted := make([]string, 0, len(leases))
		for sid := range leases {
			admitted = append(admitted, sid)
		}
		slices.Sort(admitted)
		refused := make([]string, 0, len(full))
		for sid := range full {
			refused = append(refused, sid)
		}
		slices.Sort(refused)
		unadmitted := make([]string, 0, len(failed))
		for sid := range failed {
			unadmitted = append(unadmitted, sid)
		}
		slices.Sort(unadmitted)
		if err := hold.Publish(admitted, refused, unadmitted); err != nil {
			boxAdmissionLog("box admission: recording admitted boxes:", err)
		}
	}
	// The root is the first box's start's to make; until then the runtime
	// makes nothing under its state and waits for it.
	ctx, stop := context.WithCancel(context.Background())
	var holdMu sync.Mutex
	var current *box.AdmissionHold
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !box.WaitForRoot(ctx, root) {
			if ctx.Err() == nil {
				boxAdmissionLog("box admission: the box root cannot be watched; boxes reach no OA service:", root)
			}
			return
		}
		hold, err := box.HoldAdmission(root)
		if err != nil {
			boxAdmissionLog("box admission: boxes reach no OA service:", err)
			return
		}
		holdMu.Lock()
		if ctx.Err() != nil {
			holdMu.Unlock()
			hold.Release()
			return
		}
		current = hold
		holdMu.Unlock()
		hold.Watch(func() { admit(hold) })
		hold.Release()
	}()
	return func() error {
		stop()
		holdMu.Lock()
		if current != nil {
			current.Close()
		}
		holdMu.Unlock()
		<-done
		mu.Lock()
		defer mu.Unlock()
		var errs []error
		for _, restore := range leases {
			errs = append(errs, restore())
		}
		return errors.Join(errs...)
	}
}
