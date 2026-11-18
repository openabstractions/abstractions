package main

import (
	"context"
	"errors"
	"reflect"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// prepareAgentUndo answers every Undo request unavailable: a helper changes
// only through its package's installer, which keeps no way back.
func (d *applicationDirectory) prepareAgentUndo(_ context.Context, _ rights.Subject, request applications.AgentUpdateRequest) applications.AgentUpdateResult {
	if len(request.Members) != 0 || request.SourceProgram != "" {
		return agentUpdateResult(applications.OutcomeInvalid, "members")
	}
	return agentUpdateResult(applications.OutcomeUnavailable, "state")
}

// agentUndoSourceHolds reports whether an Undo child's source is its parent's
// or a proven release at the same path with the parent's maker, component and
// channel.
func agentUndoSourceHolds(parent, child *applicationAgentUpdate) bool {
	if reflect.DeepEqual(parent.Source, child.Source) && reflect.DeepEqual(parent.SourceRelease, child.SourceRelease) {
		return true
	}
	return fileid.SameSubjectProgram(parent.Source.Program, child.Source.Program) && child.SourceRelease.provenFor(child.Source) && child.SourceRelease.Origin != agentReleaseOriginKept && sameAgentReleaseLine(child.SourceRelease, parent.SourceRelease)
}

// sameAgentReleaseLine reports whether two releases share maker, component
// and channel.
func sameAgentReleaseLine(a, b *agentNativeRelease) bool {
	return a != nil && b != nil && a.PublisherKey == b.PublisherKey && a.Component == b.Component && a.Channel == b.Channel
}

// restoreAgentUndo checks the child's current Keep for each member before its
// helper image moves back.
func (d *applicationDirectory) restoreAgentUndo(ctx context.Context, s rights.Subject, u *applicationAgentUpdate) error {
	if u.Request.UndoOf == "" {
		return nil
	}
	var parent *applicationAgentUpdate
	if !d.lock(ctx) {
		return errors.New("undo state unavailable")
	}
	err := d.withRegistrationReadLocked(ctx, func(_ map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err == nil {
			parent = agentUpdateIndex(marks)[u.Request.UndoOf]
		}
		return err
	})
	d.unlock()
	if err != nil || parent == nil || len(parent.Members) != len(u.Members) {
		return errors.New("undo parent unavailable")
	}
	authorize := func() error {
		if d.agentOperator(ctx, s) != wire.ApplicationOutcomeApplied || !d.agentMaintenanceProof(ctx, u) {
			return errors.New("undo authority changed")
		}
		if !d.lock(ctx) {
			return errors.New("undo state unavailable")
		}
		defer d.unlock()
		return d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return err
			}
			if !committedAgentUpdateCurrent(d, legacy, marks, u) {
				return errors.New("undo current Keep changed")
			}
			return nil
		})
	}
	for i, c := range u.Members {
		if parent.Members[i].Application != c.Application {
			return errors.New("undo member changed")
		}
		if err := authorize(); err != nil {
			return err
		}
	}
	return nil
}

func (d *applicationDirectory) agentUndoProof(ctx context.Context, u *applicationAgentUpdate) bool {
	if u.Request.UndoOf == "" || u.UndoAction == nil {
		return false
	}
	if !d.lock(ctx) {
		return false
	}
	var parent *applicationAgentUpdate
	err := d.withRegistrationReadLocked(ctx, func(_ map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err == nil {
			parent = agentUpdateIndex(marks)[u.Request.UndoOf]
		}
		return err
	})
	d.unlock()
	if err != nil || parent == nil || parent.ReadyAt <= 0 || parent.Request.UndoOf != "" || len(parent.Members) != len(u.Members) || !agentUndoSourceHolds(parent, u) {
		return false
	}
	action, err := d.agentUpdateUndoAction(parent)
	if err != nil || !reflect.DeepEqual(&action, u.UndoAction) {
		return false
	}
	for i, c := range u.Members {
		prior := parent.Members[i]
		if prior.Application != c.Application || prior.Binding != c.Binding || prior.Backup != c.Staged.Program || prior.Old.Key != c.Staged.Key || prior.Old.Hash != c.Staged.Hash || prior.Old.Bytes != c.Staged.Bytes || prior.Staged.Key != c.Old.Key || prior.Staged.Hash != c.Old.Hash || prior.Staged.Bytes != c.Old.Bytes || prior.Maintenance == nil || !reflect.DeepEqual(c.Release, &prior.Maintenance.Kept.Current) {
			return false
		}
	}
	return true
}

func strictlyNewerAgentRelease(next, prior *agentNativeRelease) bool {
	if !next.valid() || !prior.valid() || next.Component != prior.Component || next.PublisherKey != prior.PublisherKey || next.Channel != prior.Channel {
		return false
	}
	for i := range prior.Release {
		if next.Release[i] != prior.Release[i] {
			return next.Release[i] > prior.Release[i]
		}
	}
	return false
}

// An unsigned installed copy has no order: different installed bytes are a
// new generation an Undo did not refuse.
func differentInstalledAgentRelease(next, prior *agentNativeRelease) bool {
	return next.proven() && next.Origin == agentReleaseOriginInstalled && prior.proven() && next.ImageHash != prior.ImageHash
}

// Suppression is the retained child's native action evidence. It grants no
// authority and manufactures no answer to an Update question.
func (d *applicationDirectory) agentUndoSuppression(ctx context.Context, request applications.AgentUpdateRequest, source *agentNativeRelease) (string, error) {
	if !d.lock(ctx) {
		return "", errors.New("undo state unavailable")
	}
	defer d.unlock()
	id := ""
	err := d.withRegistrationReadLocked(ctx, func(_ map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		for _, u := range agentUpdateIndex(marks) {
			if !u.Committed || u.Request.UndoOf == "" || strictlyNewerAgentRelease(source, u.SourceRelease) || differentInstalledAgentRelease(source, u.SourceRelease) {
				continue
			}
			for _, wanted := range request.Members {
				for _, c := range u.Members {
					m := marks[c.Application]
					if wanted.Application == c.Application && m.Agent != nil && m.Agent.State == "enrolled" && m.Agent.Account == d.owner && m.Agent.Binding == c.Binding && m.RegistrationRevision == c.CommittedRevision && m.ProgramKey == c.Staged.Key {
						id = u.ID
						return nil
					}
				}
			}
		}
		return nil
	})
	return id, err
}
