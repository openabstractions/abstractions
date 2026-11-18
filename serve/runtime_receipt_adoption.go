package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// A receipt without a program or action can never match a valid rights target.
var automaticPermissionAdoption = appliedRule{Resource: "automatic permission adoption"}

var errInitialPermissionMarker = errors.New("rights: could not save the new account's permission marker")

func legacyAutomaticPermission(rule appliedRule) bool {
	return rule.Action == ActionInventoryProvide ||
		rule.Action == resourceservice.ActionHold &&
			(rule.Resource == resourceservice.ResourceAwake || strings.HasPrefix(rule.Resource, "card:"))
}

// beginAutomaticPermissionAdoption proves a fresh or already adopted account
// before runtime receivers are composed. Prior accounts remain pending until
// their saved registrations can be used to finish the same marker transaction.
func (r *runtimeRights) beginAutomaticPermissionAdoption(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.automaticReceipts.adoptionChecked.Store(true)
	r.automaticReceipts.adoptionPending.Store(true)
	r.adoptionReadPolicy = false
	r.adoptionInitialize = false
	r.adoptionReadPredecessor = false
	r.adoptionResetHeld = false
	// The start's own deadline bounds the marker save. A fixed budget let a
	// slow disk read a fresh account as a prior one, and the run then had no
	// rights.
	state := filepath.Dir(filepath.Dir(r.path))
	registry := &applicationV3Registrations{dir: nativeRegistrationPath(state)}
	var policyAbsent bool
	if oasetup.ResetSafePath(ctx, r.path) == nil {
		info, err := os.Lstat(r.path)
		policyAbsent = errors.Is(err, fs.ErrNotExist)
		r.adoptionReadPolicy = err == nil && info.Mode().IsRegular()
	}
	if err := oasetup.ResetSafePath(ctx, r.marker); err != nil {
		return nil
	}
	// The integrity record lives outside the rights folder, so losing that
	// whole folder, the marker and audit included, still reads as a lost
	// policy and starts the outage (RIGHTS-MISSING-STATE-FAILS-CLOSED).
	var resetStamp string
	noPrior := func() bool {
		if !policyAbsent || !adoptionPathAbsent(ctx, r.path) {
			return false
		}
		saved := readSavedPermissions(ctx, state, r.resetRoaming)
		resetStamp = ""
		if saved.staleRecord {
			resetStamp = saved.reset
		}
		// A default reset keeps the saved registrations and leaves its own
		// backups beside the provider declarations, so a completed one
		// answers for both folders.
		return saved.none && (saved.reset != "" || noPriorProviderState(ctx, state, registry.dir))
	}
	// An unopened marker lock must not let an observed new account create
	// policy or registration state before its marker is saved. The locked
	// edit will repeat the same account checks before creating the marker.
	freshBeforeLock := adoptionPathAbsent(ctx, r.marker) && noPrior() && !holdForUnfinishedReset(ctx, state, r.resetRoaming)
	var adopted bool
	var fresh bool
	var checkedInLock bool
	err := cas.ChangeLimitContext(ctx, r.marker, maxDefaultsMarker, func(data []byte) ([]byte, error) {
		checkedInLock = true
		var current defaultsMarker
		var markerErr error
		if data != nil {
			current, markerErr = r.decodeMarker(data)
			if markerErr == nil && slices.Contains(current.Applied, automaticPermissionAdoption) {
				adopted = true
				// Only the first-start marker can precede the first policy save.
				// Recheck the rest of the account while this marker is locked.
				if len(data) < maxDefaultsMarker && len(current.Applied) == 1 && len(current.ConfigRemoved) == 0 && len(current.ProviderConfig) == 0 && noPrior() {
					r.adoptionResetHeld = holdForUnfinishedReset(ctx, state, r.resetRoaming)
					r.adoptionInitialize = !r.adoptionResetHeld
				}
				return data, nil
			}
		}
		if holdForUnfinishedReset(ctx, state, r.resetRoaming) {
			r.adoptionResetHeld = true
			return data, nil
		}
		if data != nil {
			if markerErr != nil {
				return nil, markerErr
			}
			r.adoptionReadPredecessor = current.Applied != nil
			return data, nil
		}
		if !noPrior() {
			return data, nil
		}
		fresh = true
		adopted = true
		return markerBytes(map[appliedRule]bool{automaticPermissionAdoption: true})
	})
	if err != nil && (fresh || (freshBeforeLock && !checkedInLock && !errors.Is(err, cas.ErrTooLarge))) {
		return fmt.Errorf("%w: %w", errInitialPermissionMarker, err)
	}
	if err != nil {
		r.adoptionInitialize = false
		r.adoptionReadPredecessor = false
		return nil
	}
	if adopted {
		r.adoptionInitialize = r.adoptionInitialize || fresh
		if r.adoptionInitialize || r.adoptionReadPolicy {
			r.automaticReceipts.adoptionPending.Store(false)
		}
		if r.adoptionInitialize && resetStamp != "" {
			setAsideResetRecord(ctx, state, resetStamp)
		}
	}
	// An already composed caller can verify its current policy here. Startup
	// runs the same completion only after loading a readable policy.
	if r.adoptionReadPredecessor && r.policy != nil && r.adoptionReadPolicy && r.policy.CheckState(ctx) == nil {
		r.adoptPriorPermissionTargets(ctx)
	}
	return nil
}

func (r *runtimeRights) adoptPriorPermissionTargets(ctx context.Context) {
	state := filepath.Dir(filepath.Dir(r.path))
	registry := &applicationV3Registrations{dir: nativeRegistrationPath(state)}
	var roster *predecessorProviderRoster
	var err error
	if r.installedPredecessor != nil {
		roster, err = r.installedPredecessor(ctx)
	}
	if err == nil {
		if targets, proven := registry.priorAutomaticPermissionTargets(ctx, state, roster); proven {
			if r.policy.CheckState(ctx) == nil && r.writeMarkerContext(ctx, defaultsMarker{Applied: append(targets, automaticPermissionAdoption)}) == nil {
				r.automaticReceipts.adoptionPending.Store(false)
				slog.Info("rights: adopted prior automatic permission targets", "count", len(targets))
			}
		}
	}
}
