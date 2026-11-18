//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
	"golang.org/x/sys/windows"
)

// ownedAgentConnectionUpdates uses the existing configuration owners' positive
// inventory. Every foreign row stays with its current configuration owner.
func ownedAgentConnectionUpdates(ctx context.Context, p *servicePanel, only ...setup.AgentParty) error {
	pruneMovedAgentImages(ctx, func(party setup.AgentParty) (applications.AgentUpdateResult, error) {
		return findRetainedAgentUpdateResult(ctx, party)
	})
	for _, party := range agentHelperParties() {
		if agentConnectionPartySelected(party.party, only) {
			setup.RetireInstalledAgentCopy(ctx, panelMachine(), party.party)
		}
	}
	return ownedAgentConnectionUpdatesWith(ctx, p, func(ctx context.Context, party setup.AgentParty) (string, string) {
		return setup.EnrolledAgentImageUpdate(ctx, panelMachine(), party)
	}, only...)
}

func ownedAgentConnectionUpdatesWith(ctx context.Context, p *servicePanel, currency func(context.Context, setup.AgentParty) (string, string), only ...setup.AgentParty) error {
	var failures []error
	for _, party := range agentHelperParties() {
		if !agentConnectionPartySelected(party.party, only) {
			continue
		}
		state, _ := currency(ctx, party.party)
		if state == "disconnected" {
			noteAgentConnectionSkip(party.name, state, "its helper is kept but OpenAbstractions no longer has it enrolled; open the "+party.name+" page in OpenAbstractions and select Connect")
			continue
		}
		if state == "unknown" {
			noteAgentConnectionSkip(party.name, state, "its helper or enrollment could not be read; open the "+party.name+" page in OpenAbstractions and select Connect")
			failures = append(failures, setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("%s connection image unavailable", party.name)))
			continue
		}
		if state == "update" {
			// The helper is a copy an earlier install left in agent-integrations.
			// It keeps its enrollment until the installed helper holds it.
			noteAgentConnectionSkip(party.name, state, "its helper copy from an earlier install stays until the installed OpenAbstractions for "+party.name+" package holds its connection")
		}
	}
	return errors.Join(failures...)
}

func agentConnectionPartySelected(party setup.AgentParty, only []setup.AgentParty) bool {
	if len(only) == 0 {
		return true
	}
	for _, selected := range only {
		if selected == "" || selected == party {
			return true
		}
	}
	return false
}

func runAgentConnectionUpdateBatch(ctx context.Context) error {
	err := runAgentConnectionUpdateBatchWithResult(ctx, "", nil)
	reason := recordAgentConnectionRetry(ctx, err, func(party setup.AgentParty) applications.AgentUpdateResult {
		return findRetainedAgentUpdate(ctx, party)
	}, setup.RecordAgentUpdateRetry)
	if reason != "" {
		// The Panel shows only the fixed reason; the raw error stays in the log.
		p := &servicePanel{}
		//unchecked: logging is diagnostic; the retry and its record proceed without it
		_ = p.log.record(ctx, slog.LevelWarn, "connection update stopped", map[string]string{"panel.action": "connection.update_stopped", "reason": reason, "error": err.Error()})
		p.log.close(ctx)
	}
	return err
}

// recordAgentConnectionRetry keeps the background retry's last stop beside the
// approved intents it concerns and returns the recorded reason. Success and
// running apps clear it; the Panel then reads "current" or "restart" from the
// image and the intent alone.
func recordAgentConnectionRetry(ctx context.Context, err error, find func(setup.AgentParty) applications.AgentUpdateResult, record func([]string, string) error) string {
	reason := agentConnectionRetryReason(ctx, err)
	var intents []string
	if reason != "" {
		seen := map[string]bool{}
		for _, party := range agentHelperParties() {
			found := find(party.party)
			if found.Outcome == applications.OutcomeApplied && found.Reason == "update_ready" && found.Intent != "" && !seen[found.Intent] {
				seen[found.Intent] = true
				intents = append(intents, found.Intent)
			}
		}
	}
	if len(intents) == 0 {
		reason = ""
	}
	//unchecked: the record only words the Panel's sentence; the retry and the native intent stay authoritative
	_ = record(intents, reason)
	return reason
}

// The fixed reasons the Panel shows as "Update stopped: <reason>.".
const (
	agentStopInUse   = "a connector file is in use by another program"
	agentStopCheck   = "the new connector failed its check"
	agentStopSave    = "OpenAbstractions could not save the update"
	agentStopChanged = "a connection changed since the question"
	agentStopOther   = "it could not finish"
)

// agentConnectionRetryReason maps a retry stop to one fixed reason. An empty
// reason means nothing stopped the update apart from apps that still run the
// previous connector.
func agentConnectionRetryReason(ctx context.Context, err error) string {
	var pending *agentConnectionUpdatePending
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	var syscallErr *os.SyscallError
	switch {
	case err == nil, ctx.Err() != nil, errors.As(err, &pending), errors.Is(err, setup.ErrAgentUpdateRestartRequired):
		return ""
	case errors.Is(err, windows.ERROR_SHARING_VIOLATION), errors.Is(err, windows.ERROR_LOCK_VIOLATION), errors.Is(err, windows.STATUS_SHARING_VIOLATION), errors.Is(err, windows.ERROR_ACCESS_DENIED), errors.Is(err, windows.STATUS_ACCESS_DENIED):
		return agentStopInUse
	case errors.As(err, &pathErr), errors.As(err, &linkErr), errors.As(err, &syscallErr):
		return agentStopSave
	case errors.Is(err, setup.ErrAgentStopCheck):
		return agentStopCheck
	case errors.Is(err, setup.ErrAgentStopChanged):
		return agentStopChanged
	case errors.Is(err, setup.ErrAgentStopSave):
		return agentStopSave
	}
	return agentStopOther
}

// agentManualUpdateFinished reports a Panel Update that left nothing pending.
func agentManualUpdateFinished(result agentHelperUpdateResult, err error) bool {
	return err == nil && (result.Outcome == "updated" || result.Outcome == "current")
}

func runAgentConnectionUpdateBatchWithResult(ctx context.Context, only setup.AgentParty, report func(agentHelperUpdateResult), nomination ...applications.AgentUpdateRequest) error {
	request := applications.AgentUpdateRequest{}
	if len(nomination) == 1 {
		request = nomination[0]
	}
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	api := applications.NewApplicationsClient(binding.Transport().WithContext(ctx))
	p := &servicePanel{}
	defer p.log.close(ctx)
	ready := func(applications.AgentUpdateResult) error { return nil }
	complete := func(result applications.AgentUpdateResult) error { return postAgentConnectionCompletion(ctx, result) }
	return runAgentConnectionUpdateBatchOwned(ctx, only, report, request, agentConnectionBatchOperations{
		find: api.FindAgentUpdate, commit: api.CommitAgentUpdate, ready: ready, complete: complete,
		inventory: func(ctx context.Context, parties ...setup.AgentParty) error {
			return ownedAgentConnectionUpdates(ctx, p, parties...)
		},
		settle: func(ctx context.Context, retained applications.AgentUpdateResult) error {
			return settleRetainedAgentUpdate(ctx, api, retained)
		},
	})
}

type agentConnectionBatchOperations struct {
	find            func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error)
	commit          func(string) (applications.AgentUpdateResult, error)
	inventory       func(context.Context, ...setup.AgentParty) error
	ready, complete func(applications.AgentUpdateResult) error
	// settle ends a retained update this program no longer publishes: one
	// that an earlier install left staged. Nil keeps such an update preserved.
	settle func(context.Context, applications.AgentUpdateResult) error
}

// agentConnectionUpdateWait is a service-owned update that waits, as for a
// file another program holds. It holds only its own members: the pass goes
// on with every other update.
type agentConnectionUpdateWait struct {
	intent  string
	parties []setup.AgentParty
	cause   error
}

func (e *agentConnectionUpdateWait) Error() string {
	if e.cause != nil {
		return "connection update " + e.intent + " waits: " + e.cause.Error()
	}
	return "connection update " + e.intent + " waits for a file in use"
}

func (e *agentConnectionUpdateWait) Unwrap() error { return e.cause }

// agentConnectionWaitLines keeps the waits already logged: one line per
// update and cause.
var agentConnectionWaitLines sync.Map

func agentConnectionWaitParties(only setup.AgentParty, images []applications.AgentUpdateImage) []setup.AgentParty {
	parties, err := agentConnectionRetainedParties(applications.AgentUpdateResult{StagedImages: images})
	if err != nil {
		parties = nil
	}
	if only != "" && !agentConnectionPartySelected(only, parties) {
		parties = append(parties, only)
	}
	return parties
}

// runAgentConnectionUpdateBatchOwned tries every retained update in party
// order, then prepares one fresh batch from the members no retained update
// holds. An update that waits holds only its own members; the pass ends
// with agentConnectionUpdatePending when any waits.
func runAgentConnectionUpdateBatchOwned(ctx context.Context, only setup.AgentParty, report func(agentHelperUpdateResult), request applications.AgentUpdateRequest, ops agentConnectionBatchOperations) error {
	find := ops.find
	ready, complete := ops.ready, ops.complete
	var retained []applications.AgentUpdateResult
	seen := map[string]bool{}
	held, waiting := map[setup.AgentParty]bool{}, map[setup.AgentParty]bool{}
	var waits []string
	wait := func(err error) bool {
		var w *agentConnectionUpdateWait
		if !errors.As(err, &w) {
			return false
		}
		if _, seen := agentConnectionWaitLines.LoadOrStore(err.Error(), true); !seen {
			slog.Warn("{cause}; the other updates go on", "component", "agent connection update", "cause", err)
		}
		for _, party := range w.parties {
			held[party], waiting[party] = true, true
		}
		waits = append(waits, w.intent)
		return true
	}
	var declined *applications.AgentUpdateResult
	if request.ReviewOf == "" {
		for _, party := range agentHelperParties() {
			if !agentConnectionPartySelected(party.party, []setup.AgentParty{only}) || waiting[party.party] {
				continue
			}
			result, _, err := retainedAgentConnectionUpdateResult(party.party, find, ops.commit, ready, complete)
			if wait(err) {
				continue
			}
			if err != nil {
				return err
			}
			if report != nil && result.Outcome != "" && result.Outcome != "not_now" {
				report(result.agentHelperUpdateResult)
			}
			retainedReady := result.ready
			if result.pending != nil {
				if report != nil {
					return nil
				}
				retainedReady = result.pending
			}
			if result.declined != nil {
				declined = result.declined
				for _, p := range agentConnectionWaitParties(party.party, declined.StagedImages) {
					held[p] = true
				}
			}
			if retainedReady != nil && !seen[retainedReady.Intent] {
				retained = append(retained, *retainedReady)
				seen[retainedReady.Intent] = true
				for _, p := range agentConnectionWaitParties(party.party, retainedReady.StagedImages) {
					held[p] = true
				}
			}
		}
	}
	for _, capture := range retained {
		if err := checkAgentConnectionMembers(ctx, nil, ops, &capture); err != nil && !wait(err) {
			return err
		}
	}
	if len(retained) == 0 && len(waits) == 0 {
		return checkAgentConnectionMembers(ctx, []setup.AgentParty{only}, ops, nil)
	}
	var fresh []setup.AgentParty
	for _, party := range agentHelperParties() {
		if agentConnectionPartySelected(party.party, []setup.AgentParty{only}) && !held[party.party] {
			fresh = append(fresh, party.party)
		}
	}
	if len(fresh) > 0 {
		// The declined update's members are held; the fresh batch has none of them.
		if err := checkAgentConnectionMembers(ctx, fresh, ops, nil); err != nil && !wait(err) {

			return err
		}
	}
	if len(waits) > 0 {
		return &agentConnectionUpdatePending{Intent: waits[0], Err: errAgentConnectionWaits}
	}
	return nil
}

// checkAgentConnectionMembers reads the connection members of parties, or
// of a retained update's roster, through the inventory, which retires the
// copies earlier installs left. A retained update ready for publication
// stays preserved: its members are no longer staged by this program.
func checkAgentConnectionMembers(ctx context.Context, parties []setup.AgentParty, ops agentConnectionBatchOperations, retainedReady *applications.AgentUpdateResult) error {
	if retainedReady != nil {
		var err error
		if parties, err = agentConnectionRetainedParties(*retainedReady); err != nil {
			return err
		}
	}
	if err := ops.inventory(ctx, parties...); err != nil {
		return err
	}
	if retainedReady != nil {
		if ops.settle == nil {
			return setup.AgentStop(setup.ErrAgentStopSave, errors.New("retained connection members are unavailable; preserved"))
		}
		if err := ops.settle(ctx, *retainedReady); err != nil {
			return &agentConnectionUpdateWait{intent: retainedReady.Intent, parties: parties, cause: err}
		}
		if _, logged := agentConnectionSettledLines.LoadOrStore(retainedReady.Intent, true); !logged {
			slog.Info("the update {intent} an earlier install left staged is settled; {parties} keep their current helper, connection and permissions", "component", "agent connection update", "intent", retainedReady.Intent, "parties", parties)
		}
	}
	return nil
}

// agentConnectionSettledLines keeps the settled updates already logged.
var agentConnectionSettledLines sync.Map

func agentConnectionRetainedParties(prepared applications.AgentUpdateResult) ([]setup.AgentParty, error) {
	var parties []setup.AgentParty
	seen := map[setup.AgentParty]bool{}
	for _, image := range prepared.StagedImages {
		base := nativecli.AgentApplicationBase(image.Application)
		matched := false
		for _, party := range agentHelperParties() {
			if base != "oa-"+string(party.party)+"-integration" {
				continue
			}
			matched = true
			if !seen[party.party] {
				parties = append(parties, party.party)
				seen[party.party] = true
			}
		}
		if !matched {
			return nil, setup.AgentStop(setup.ErrAgentStopSave, errors.New("retained connection member is unavailable; preserved"))
		}
	}
	if len(parties) == 0 {
		return nil, setup.AgentStop(setup.ErrAgentStopSave, errors.New("retained connection members unavailable; preserved"))
	}
	return parties, nil
}

// A button observes the same retained service intent as login. Pending and
// declined intents return their actual state before any new Prepare or staging.
type agentConnectionBatchObservation struct {
	agentHelperUpdateResult
	ready             *applications.AgentUpdateResult
	pending, declined *applications.AgentUpdateResult
}

func retainedAgentConnectionUpdateResult(only setup.AgentParty, find func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error), commit func(string) (applications.AgentUpdateResult, error), ready ...func(applications.AgentUpdateResult) error) (agentConnectionBatchObservation, bool, error) {
	found, err := find(applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-" + string(only) + "-integration"}}})
	if err != nil {
		return agentConnectionBatchObservation{}, false, err
	}
	if found.Outcome == applications.OutcomeUnknown && found.Intent == "" {
		return agentConnectionBatchObservation{}, false, nil
	}
	if found.Outcome != applications.OutcomeApplied || found.Intent == "" {
		return agentConnectionBatchObservation{}, false, setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("retained connection update lookup stopped: %s", found.Reason))
	}
	result, err := commit(found.Intent)
	if err != nil {
		return agentConnectionBatchObservation{}, false, err
	}
	if result.Outcome == applications.OutcomeConflict && result.Reason == "source_changed" {
		return agentConnectionBatchObservation{}, false, nil
	}
	if result.Outcome == applications.OutcomeUnavailable && result.Reason == "update_pending" {
		return agentConnectionBatchObservation{}, false, &agentConnectionUpdateWait{intent: found.Intent, parties: agentConnectionWaitParties(only, found.StagedImages)}
	}
	if result.Outcome != applications.OutcomeApplied {
		return agentConnectionBatchObservation{}, false, setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("retained connection update stopped: %s", result.Reason))
	}
	switch result.Reason {
	case "permission_pending":
		return agentConnectionBatchObservation{agentHelperUpdateResult: agentConnectionBatchProjection(result, result.Reason, false), pending: &result}, true, nil
	case "not_now":
		return agentConnectionBatchObservation{agentHelperUpdateResult: agentConnectionBatchProjection(result, result.Reason, false), declined: &result}, true, nil
	case "updated":
		err := finishAgentConnectionReady(found.Intent, result, commit, ready...)
		// Completion can be an Undo child. Inventory must still compare the
		// installed source, whose Prepare supplies the actual suppression intent.
		return agentConnectionBatchObservation{agentHelperUpdateResult: agentConnectionBatchProjection(result, "updated", false)}, false, err
	case "update_ready":
		return agentConnectionBatchObservation{ready: &result}, false, nil
	default:
		return agentConnectionBatchObservation{}, false, setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("retained connection update stopped: %s", result.Reason))
	}
}

func agentConnectionBatchProjection(result applications.AgentUpdateResult, outcome string, restart bool) agentHelperUpdateResult {
	return agentHelperUpdateResult{Outcome: outcome, Intent: result.Intent, Question: result.Question, Reason: result.Reason, RestartRequired: restart}
}

// A published image can outlive the final Commit reply. Discover the owning
// intent before enrollment-gated inventory; only Commit can establish updated.
func resumeAgentConnectionUpdates(find func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error), commit func(string) (applications.AgentUpdateResult, error), ready ...func(applications.AgentUpdateResult) error) error {
	seen := map[string]bool{}
	for _, party := range agentHelperParties() {
		found, err := find(applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-" + string(party.party) + "-integration"}}})
		if err != nil {
			return err
		}
		if found.Outcome == applications.OutcomeUnknown && found.Intent == "" {
			continue
		}
		if found.Outcome != applications.OutcomeApplied || found.Intent == "" {
			return setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("retained connection update lookup stopped: %s", found.Reason))
		}
		if seen[found.Intent] {
			continue
		}
		seen[found.Intent] = true
		result, err := commit(found.Intent)
		if err != nil {
			return err
		}
		// A newer runtime can supersede a completed source. Fresh inventory
		// must still prove the current enrollment before preparing that update.
		if result.Outcome == applications.OutcomeConflict && result.Reason == "source_changed" {
			continue
		}
		if result.Outcome != applications.OutcomeApplied {
			return setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("retained connection update stopped: %s", result.Reason))
		}
		switch result.Reason {
		case "updated":
			if err := finishAgentConnectionReady(found.Intent, result, commit, ready...); err != nil {
				return err
			}
		case "update_ready", "permission_pending", "not_now":
		default:
			return setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("retained connection update stopped: %s", result.Reason))
		}
	}
	return nil
}

// agentUpdateAnswer waits until the person answers the update's question,
// named by its id, or ctx ends.
type agentUpdateAnswer func(ctx context.Context, question string) error

func finishAgentConnectionUpdateBatch(ctx context.Context, intent string, commit func(string) (applications.AgentUpdateResult, error), publish func() error, answer agentUpdateAnswer, ready ...func(applications.AgentUpdateResult) error) error {
	return finishAgentConnectionUpdateBatchWithResult(ctx, intent, commit, publish, answer, nil, ready...)
}

// finishAgentConnectionUpdateBatchWithResult commits the intent until it ends.
// Without report, a pending question is followed through the asks operator's
// Observe until the person answers it (ruling 49.7), and Commit then reads
// that answer.
func finishAgentConnectionUpdateBatchWithResult(ctx context.Context, intent string, commit func(string) (applications.AgentUpdateResult, error), publish func() error, await agentUpdateAnswer, report func(agentHelperUpdateResult), ready ...func(applications.AgentUpdateResult) error) error {
	project := func(result applications.AgentUpdateResult, outcome string, restart bool) {
		if report != nil {
			report(agentConnectionBatchProjection(result, outcome, restart))
		}
	}
	for {
		answer, err := commit(intent)
		if err != nil {
			return err
		}
		if answer.Outcome == applications.OutcomeUnavailable && answer.Reason == "update_pending" {
			return &agentConnectionUpdateWait{intent: intent}
		}
		if answer.Outcome != applications.OutcomeApplied {
			return setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("connection update refused: %s", answer.Reason))
		}
		switch answer.Reason {
		case "not_now":
			project(answer, "not_now", false)
			return nil
		case "updated":
			if err := finishAgentConnectionReady(intent, answer, commit, ready...); err != nil {
				return err
			}
			project(answer, "updated", false)
			return nil
		case "update_ready":
			if err := publish(); err != nil {
				if !errors.Is(err, setup.ErrAgentUpdateRestartRequired) {
					return err
				}
				if report != nil {
					project(answer, "update_pending", true)
					return nil
				}
				return &agentConnectionUpdatePending{Intent: intent, RestartRequired: true, Err: err}
			}
			final, err := commitPublishedAgentUpdate(ctx, intent, commit)
			if err != nil {
				return err
			}
			if final.Outcome == applications.OutcomeUnavailable && final.Reason == "update_pending" {
				return &agentConnectionUpdateWait{intent: intent}
			}
			if final.Outcome != applications.OutcomeApplied || final.Reason != "updated" {
				return fmt.Errorf("connection update pending: %s", final.Reason)
			}
			if err := finishAgentConnectionReady(intent, final, commit, ready...); err != nil {
				return err
			}
			project(final, "updated", false)
			return nil
		case "permission_pending":
			if report != nil {
				project(answer, "permission_pending", false)
				return nil
			}
			if await == nil {
				return errors.New("connection update question cannot be followed")
			}
			if err := await(ctx, answer.Question); err != nil {
				return err
			}
		default:
			return setup.AgentStop(setup.ErrAgentStopSave, fmt.Errorf("connection update stopped: %s", answer.Reason))
		}
	}
}

func finishAgentConnectionReady(intent string, result applications.AgentUpdateResult, commit func(string) (applications.AgentUpdateResult, error), ready ...func(applications.AgentUpdateResult) error) error {
	if result.Phase != nil && *result.Phase == applications.AgentUpdatePhaseReady {
		if result.ReadyUnixMs == nil || result.Intent != intent {
			return errors.New("connection Ready proof incomplete")
		}
		if len(ready) > 1 && ready[1] != nil {
			return ready[1](result)
		}
		return nil
	}
	if len(ready) == 0 || ready[0] == nil {
		return nil
	}
	if err := ready[0](result); err != nil {
		return fmt.Errorf("connection companion update pending (%s): %w", intent, err)
	}
	final, err := commit(intent)
	if err != nil {
		return err
	}
	if final.Outcome != applications.OutcomeApplied || final.Reason != "updated" {
		return fmt.Errorf("connection update readback pending: %s", final.Reason)
	}
	// Terminal presentation follows both the owning companion check and the
	// final native readback. Its retained request uses this exact intent.
	if len(ready) > 1 && ready[1] != nil {
		if final.Intent != intent {
			return setup.AgentStop(setup.ErrAgentStopChanged, errors.New("connection update completion intent changed"))
		}
		return ready[1](final)
	}
	return nil
}

func commitPublishedAgentUpdate(ctx context.Context, intent string, commit func(string) (applications.AgentUpdateResult, error)) (applications.AgentUpdateResult, error) {
	var result applications.AgentUpdateResult
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		result, err = commit(intent)
		if err == nil {
			return result, nil
		}
		if attempt == 2 {
			break
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-timer.C:
		}
	}
	return result, err
}

var agentConnectionSkips sync.Map

// noteAgentConnectionSkip logs once per process why a start skipped an agent's
// connection update and what the person can do next.
func noteAgentConnectionSkip(name, state, why string) {
	if _, seen := agentConnectionSkips.LoadOrStore(name+"|"+state, true); seen {
		return
	}
	slog.Info("{app} skipped: {why}", "component", "agent connection update", "app", name, "why", why)
}
