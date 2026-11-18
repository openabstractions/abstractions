package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"reflect"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func committedAgentUpdateCurrent(d *applicationDirectory, legacy map[string]wire.ApplicationDescriptor, marks map[string]selfMark, u *applicationAgentUpdate) bool {
	for _, c := range u.Members {
		v, binding, ok := d.agentEntryLocked(legacy, c.Application)
		m := marks[c.Application]
		if !ok || binding != c.Binding || !applicationRegistrationPrograms(v.Program, c.Old.Program, m.ProgramKey, c.Staged.Key) || m.Agent == nil || m.Removing || m.Agent.Activation != nil || m.Agent.State != "enrolled" || m.Agent.Account != d.owner || m.Agent.Binding != binding || m.ProgramKey != c.Staged.Key || c.CommittedRevision == "" || m.RegistrationRevision != c.CommittedRevision || !bytes.Equal(m.Agent.Companions, c.CompanionsAfter) {
			return false
		}
	}
	return true
}

// Ready follows the helper's Commit. A companion declaration an earlier
// release recorded is kept as recorded and no longer read back: the member is
// Ready on its helper alone, with one log line.
func (d *applicationDirectory) readyAgentUpdate(ctx context.Context, s rights.Subject, u *applicationAgentUpdate, result applications.AgentUpdateResult) applications.AgentUpdateResult {
	goals := make([]json.RawMessage, len(u.Members))
	for i, c := range u.Members {
		goals[i] = bytes.Clone(c.CompanionsAfter)
		if len(c.CompanionsAfter) > 0 && !agentUpdateUnserved(c.Application) {
			slog.Info("agent update: the recorded companion declaration is ignored", "update", u.ID, "application", c.Application)
		}
	}
	if !d.lock(ctx) {
		return agentUpdateResult(applications.OutcomeUnavailable, "state")
	}
	var done *applicationAgentUpdate
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		index := agentUpdateIndex(marks)
		stored := index[u.ID]
		anchor := marks[u.Members[0].Application]
		if !reflect.DeepEqual(stored, u) || anchor.Agent == nil || anchor.Agent.Update == nil || anchor.Agent.Update.ID != u.ID || !committedAgentUpdateCurrent(d, legacy, marks, u) {
			return errors.New("agent ready: committed binding changed")
		}
		if d.agentOperator(ctx, s) != wire.ApplicationOutcomeApplied {
			return errors.New("agent ready: operator changed")
		}
		if u.ReadyAt > 0 {
			done = u
			return nil
		}
		copy := *u
		copy.Members = append([]agentUpdateCapture(nil), u.Members...)
		copy.ReadyAt = d.now().UnixMilli()
		if copy.ReadyAt <= 0 {
			return errors.New("agent ready: ordinary service time unavailable")
		}
		if copy.ReadyAt < copy.CommittedMs {
			copy.ReadyAt = copy.CommittedMs
		}
		next := maps.Clone(marks)
		for i, c := range copy.Members {
			copy.Members[i].CompanionsAfter = bytes.Clone(goals[i])
			m := next[c.Application]
			a := *m.Agent
			a.Companions = bytes.Clone(goals[i])
			m.Agent = &a
			next[c.Application] = m
		}
		m := next[copy.Members[0].Application]
		a := *m.Agent
		a.Update = &copy
		m.Agent = &a
		next[copy.Members[0].Application] = m
		d.selfBase = base
		if err := d.persistAgentUpdate(ctx, next, legacy, map[string]bool{u.ID: true}); err != nil {
			return err
		}
		done = &copy
		return nil
	})
	d.unlock()
	if err != nil {
		return agentUpdateResult(applications.OutcomeConflict, "registration")
	}
	phase := applications.AgentUpdatePhaseReady
	result.Phase = &phase
	at := done.ReadyAt
	result.ReadyUnixMs = &at
	d.postAgentUpdateReady(ctx, done)
	return result
}

// companionDeclarationMaxBytes bounds a companion declaration an earlier
// release recorded in a mark.
const companionDeclarationMaxBytes = 256 << 10

func companionDeclarationBounded(raw []byte) bool {
	return len(raw) > 0 && len(raw) <= companionDeclarationMaxBytes && json.Valid(raw)
}
func companionDeclarationDigest(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
