package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"sync/atomic"

	cas "github.com/openabstractions/abstraction-cas/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// automaticPermissionReceipts retains receipts that could not yet reach the
// installation marker. Readers use immutable snapshots. The rights file and
// marker keep their existing CAS locks.
type automaticPermissionReceipts struct {
	pending         atomic.Pointer[[]appliedRule]
	saveFailed      atomic.Bool
	saveReported    atomic.Bool
	badMarker       atomic.Bool
	markReported    atomic.Bool
	moveBlocked     atomic.Pointer[installationReceiptHold]
	adoptionChecked atomic.Bool
	adoptionPending atomic.Bool
}

type installationReceiptHold struct {
	programs  []string
	directory string
}

func (h *installationReceiptHold) blocks(program string) bool {
	if h == nil {
		return false
	}
	if h.directory != "" && identity.SamePathName(h.directory, filepath.Dir(program)) {
		return true
	}
	return slices.ContainsFunc(h.programs, func(blocked string) bool {
		return identity.SameSubjectProgram(blocked, program)
	})
}

func automaticPermissionAction(action string) bool {
	switch action {
	case ActionInventoryProvide, inventoryReadAction, storageservice.OperatorReadAction, contentReadAction,
		ActionProviderManage, ActionApplicationRead, ActionApplicationActivate, ActionApplicationManage,
		resourceservice.ActionHold, resourceservice.LendAction,
		credentials.ActionApply, credentials.ActionManage, credentials.ActionRead,
		inference.ActionComplete, inference.ActionHostManage, inference.ActionKeyIssue, inference.ActionAuditRead,
		inference.ActionSelectionManage, inference.ActionSelectionManageFor,
		host.ConfigEditAction, host.ConfigKeyReadAction, host.LogHistoryAction,
		host.JobSubmitAction, host.JobCancelAction, host.JobInventoryAction,
		host.DownloadOperatorReadAction, host.DownloadScheduleRaiseAction, host.DownloadRestartAction, host.DownloadPartialDeleteAction,
		host.ModelLookupAction, host.ResourceTableReadAction, routerservice.ActionInventory, routerservice.ActionRoute:
		return true
	default:
		return false
	}
}

func automaticPermissionTarget(rule rwire.PolicyRule) appliedRule {
	return appliedRule{rule.Subject.Program, rule.Action, rule.Resource}
}

func (r *runtimeRights) permissionRules(program string, rules []installationRule) []rwire.PolicyRule {
	subject := rwire.Subject{Account: r.owner, Program: program}
	out := make([]rwire.PolicyRule, 0, len(rules))
	for _, rule := range rules {
		out = append(out, rwire.PolicyRule{Subject: subject, Action: rule.Action, Resource: rule.Resource, Permit: true})
	}
	return out
}

func containsPermissionReceipt(receipts []appliedRule, target appliedRule) bool {
	return slices.ContainsFunc(receipts, func(receipt appliedRule) bool {
		return receipt.Action == target.Action && receipt.Resource == target.Resource &&
			identity.SameSubjectProgram(receipt.Program, target.Program)
	})
}

func (r *runtimeRights) rememberAutomaticReceipts(receipts []appliedRule) {
	if r.policyOutage {
		return
	}
	if len(receipts) == 0 {
		return
	}
	for {
		previous := r.automaticReceipts.pending.Load()
		var next []appliedRule
		if previous != nil {
			next = slices.Clone(*previous)
		}
		for _, receipt := range receipts {
			if !containsPermissionReceipt(next, receipt) {
				next = append(next, receipt)
			}
		}
		if r.automaticReceipts.pending.CompareAndSwap(previous, &next) {
			return
		}
	}
}

// flushAutomaticReceipts makes one bounded marker save. A missed save leaves
// the complete snapshot eligible for the next pass or shutdown.
func (r *runtimeRights) flushAutomaticReceipts(ctx context.Context) error {
	snapshot := r.automaticReceipts.pending.Load()
	if snapshot == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
	defer cancel()
	if err := r.writeMarkerContext(ctx, defaultsMarker{Applied: *snapshot}); err != nil {
		r.automaticReceipts.saveFailed.Store(true)
		return err
	}
	r.automaticReceipts.pending.CompareAndSwap(snapshot, nil)
	return nil
}

// recordAutomaticPermissionRemoval runs inside the rights transaction after
// audit. The marker save and in-memory receipt precede the policy commit.
func (r *runtimeRights) recordAutomaticPermissionRemoval(ctx context.Context, removed []rwire.PolicyRule) {
	r.captureHostPermitRemovals(ctx, removed)
	receipts := make([]appliedRule, 0, len(removed))
	for _, rule := range removed {
		if rule.Subject.Account == r.owner && automaticPermissionAction(rule.Action) {
			receipts = append(receipts, automaticPermissionTarget(rule))
		}
	}
	if len(receipts) == 0 {
		return
	}
	var err error
	if rights.AuditCause(ctx) == rights.AuditCauseImage {
		// An image revocation is not the person's removal: its receipts go,
		// so the next sweep writes the rule for the new image again.
		err = r.forgetAutomaticReceipts(ctx, receipts)
	} else {
		r.rememberAutomaticReceipts(receipts)
		err = r.flushAutomaticReceipts(ctx)
	}
	if err != nil {
		if capture, _ := ctx.Value(hostPermitRemovalKey{}).(*hostPermitRemovals); capture != nil && capture.abort != nil {
			// The Rights CAS checks cancellation again before replacement.
			capture.abort(err)
		}
	}
}

// forgetAutomaticReceipts drops targets' receipts from the pending snapshot
// and the marker. It runs inside the rights transaction that removes them.
func (r *runtimeRights) forgetAutomaticReceipts(ctx context.Context, targets []appliedRule) error {
	if r.policyOutage {
		return nil
	}
	for {
		previous := r.automaticReceipts.pending.Load()
		if previous == nil {
			break
		}
		next := slices.DeleteFunc(slices.Clone(*previous), func(receipt appliedRule) bool {
			return containsPermissionReceipt(targets, receipt)
		})
		if r.automaticReceipts.pending.CompareAndSwap(previous, &next) {
			break
		}
	}
	ctx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
	defer cancel()
	err := cas.ChangeLimitContext(ctx, r.marker, maxDefaultsMarker, func(cur []byte) ([]byte, error) {
		if cur == nil {
			return cur, nil
		}
		current, err := r.decodeMarker(cur)
		if err != nil {
			return nil, err
		}
		kept := map[appliedRule]bool{}
		for _, receipt := range current.Applied {
			if !containsPermissionReceipt(targets, receipt) {
				kept[receipt] = true
			}
		}
		if len(kept) == len(current.Applied) {
			return cur, nil
		}
		return markerBytesWithConfig(kept, current.ConfigRemoved, current.ProviderConfig)
	})
	if err != nil {
		// The rules still leave with the re-pin; their receipts stay and the
		// sweep skips them until someone clears the receipts.
		slog.Warn("rights: an image revocation's automatic permission receipts could not be cleared; those permissions stay off",
			"rules", len(targets), "error", err)
	}
	return err
}

func (r *runtimeRights) reportAutomaticReceiptFailure() {
	if r.automaticReceipts.saveFailed.Load() && !r.automaticReceipts.saveReported.Swap(true) {
		slog.Warn("rights: an automatic permission receipt could not be saved")
	}
	if r.automaticReceipts.badMarker.Load() && !r.automaticReceipts.markReported.Swap(true) {
		slog.Warn("rights: automatic permission receipts are unavailable")
	}
}

func (r *runtimeRights) automaticMarker(ctx context.Context, rules []rwire.PolicyRule, pending *[]appliedRule) (defaultsMarker, bool) {
	data, err := cas.ReadLimitContext(ctx, r.marker, maxDefaultsMarker)
	if err != nil || len(data) == 0 || len(data) >= maxDefaultsMarker {
		return defaultsMarker{}, false
	}
	marker, err := r.decodeMarker(data)
	if err != nil || marker.Applied == nil {
		return defaultsMarker{}, false
	}
	projected := make(map[appliedRule]bool, len(marker.Applied)+len(rules))
	for _, receipt := range marker.Applied {
		projected[receipt] = true
	}
	if pending != nil {
		for _, receipt := range *pending {
			projected[receipt] = true
		}
	}
	for _, rule := range rules {
		target := automaticPermissionTarget(rule)
		if !containsPermissionReceipt(marker.Applied, target) &&
			(pending == nil || !containsPermissionReceipt(*pending, target)) {
			projected[target] = true
		}
	}
	next, err := markerBytesWithConfig(projected, marker.ConfigRemoved, marker.ProviderConfig)
	return marker, err == nil && len(next) <= maxDefaultsMarker
}

// ensureAutomaticPermissions shares the policy's state lock with removal.
// The caller already admitted the underlying provider, installation or
// credential operation.
func (r *runtimeRights) ensureAutomaticPermissions(ctx context.Context, rules []rwire.PolicyRule, edit rights.RuleEdit) error {
	_, err := r.ensureAutomaticPermissionState(ctx, rules, edit, ctx.Err)
	return err
}

func (r *runtimeRights) ensureAutomaticPermissionState(ctx context.Context, rules []rwire.PolicyRule, edit rights.RuleEdit, authorize func() error) (bool, error) {
	r.flushAutomaticReceipts(ctx)
	var loaded, available, targetHeld bool
	var marker defaultsMarker
	var beforeRead *[]appliedRule
	held := func(target appliedRule) bool {
		return r.automaticReceipts.moveBlocked.Load().blocks(target.Program) ||
			r.automaticReceipts.adoptionPending.Load() && legacyAutomaticPermission(target)
	}
	except := func(rule rwire.PolicyRule) bool {
		if !loaded {
			loaded = true
			readCtx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
			defer cancel()
			// A concurrent save can finish between our disk read and later
			// checks. Retain the receipts already present before that read.
			beforeRead = r.automaticReceipts.pending.Load()
			marker, available = r.automaticMarker(readCtx, rules, beforeRead)
			if !available {
				r.automaticReceipts.badMarker.Store(true)
			}
			if edit.Exact && available {
				// A receipt hold makes the whole add-only batch unavailable.
				// Check all targets before considering the first one.
				targetHeld = slices.ContainsFunc(rules, func(candidate rwire.PolicyRule) bool {
					return held(automaticPermissionTarget(candidate))
				})
			}
		}
		if !available || edit.Exact && targetHeld {
			return true
		}
		target := automaticPermissionTarget(rule)
		if !edit.Exact && held(target) {
			targetHeld = true
			return true
		}
		pending := r.automaticReceipts.pending.Load()
		return containsPermissionReceipt(marker.Applied, target) ||
			beforeRead != nil && containsPermissionReceipt(*beforeRead, target) ||
			pending != nil && containsPermissionReceipt(*pending, target)
	}
	done, err := r.policy.EnsureRulesExcept(ctx, rules, edit, authorize, except)
	if available && (!edit.Exact || !targetHeld) {
		r.savePermissionResults(ctx, rules, done, marker.Applied)
	}
	r.reportAutomaticReceiptFailure()
	return available && !targetHeld, err
}

func (r *runtimeRights) ensureDeliberatePermissions(ctx context.Context, rules []rwire.PolicyRule, edit rights.RuleEdit) error {
	done, err := r.policy.EnsureRules(ctx, rules, edit, ctx.Err)
	r.savePermissionResults(ctx, rules, done, nil)
	r.reportAutomaticReceiptFailure()
	return err
}

func (r *runtimeRights) savePermissionResults(ctx context.Context, rules []rwire.PolicyRule, done []bool, saved []appliedRule) {
	receipts := make([]appliedRule, 0, len(rules))
	for i, written := range done {
		if target := automaticPermissionTarget(rules[i]); written && !containsPermissionReceipt(saved, target) {
			receipts = append(receipts, target)
		}
	}
	r.rememberAutomaticReceipts(receipts)
	r.flushAutomaticReceipts(ctx)
}
