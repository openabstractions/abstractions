package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log"
	"maps"
	"strings"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// agentHelperServed reports whether an installer placed the helper image
// named base in an integrations folder; tests replace it.
var agentHelperServed = product.AgentHelperServed

// agentUpdateUnserved reports whether application is one of
// OpenAbstractions' own connections, oa-<party>-integration with an optional
// -<32 hex> version, whose helper image no integrations folder carries any
// more. The helper update batch serves only images installers placed there.
func agentUpdateUnserved(application string) bool {
	base := application
	if i := strings.LastIndexByte(base, '-'); i > 0 && oasetup.AgentHex(base[i+1:], 16) {
		base = base[:i]
	}
	party, ok := strings.CutPrefix(base, "oa-")
	if !ok {
		return false
	}
	party, ok = strings.CutSuffix(party, "-integration")
	return ok && party != "" && !agentHelperServed(base)
}

// unservedAgentUpdateMember is the first member of u the batch no longer
// serves, or "".
func unservedAgentUpdateMember(u *applicationAgentUpdate) string {
	for _, m := range u.Members {
		if agentUpdateUnserved(m.Application) {
			return m.Application
		}
	}
	return ""
}

// agentUpdateUnpublished reports whether no member's registered program holds
// its staged image yet. A member whose registration or program is gone holds
// none. A program that cannot be read for another cause answers ok false: the
// update is left for the next start.
func (d *applicationDirectory) agentUpdateUnpublished(ctx context.Context, u *applicationAgentUpdate) (unpublished, ok bool) {
	for _, m := range u.Members {
		v, _, err := d.agentSnapshot(ctx, m.Application)
		if errors.Is(err, errAgentRegistrationGone) {
			continue
		}
		if err != nil {
			return false, false
		}
		now, err := updateImage(ctx, v.Program)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, false
		}
		if sameUpdateImage(m.Staged, now) {
			return false, true
		}
	}
	return true, true
}

// retireUnservedAgentUpdates retires each uncommitted update that names a
// connection the helper update batch no longer serves and whose images are
// not yet in place, through the same self-mark write a removed member uses.
// An update already published is left for its commit, which moves the
// enrollments to the new images. Staged copies and enrollments stay; the
// batch prepares a new update for the connections it serves. A retired update
// is gone from the marks, so the next start finds nothing; a failure or an
// unreadable image logs its cause and is tried again then.
func (d *applicationDirectory) retireUnservedAgentUpdates(ctx context.Context) {
	if !d.lock(ctx) {
		return
	}
	var candidates []*applicationAgentUpdate
	err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		for _, u := range agentUpdateIndex(marks) {
			if !u.Committed && unservedAgentUpdateMember(u) != "" {
				copy := *u
				candidates = append(candidates, &copy)
			}
		}
		return err
	})
	d.unlock()
	if err != nil {
		log.Printf("applications: connection updates for connections no longer updated stay until the next start (%v)", err)
		return
	}
	retire := map[string]bool{}
	for _, u := range candidates {
		unpublished, ok := d.agentUpdateUnpublished(ctx, u)
		switch {
		case !ok:
			log.Printf("applications: connection update %s stays until the next start: an image of it could not be read", u.ID)
		case unpublished:
			retire[u.ID] = true
		}
	}
	if len(retire) == 0 {
		return
	}
	if !d.lock(ctx) {
		return
	}
	defer d.unlock()
	err = d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		live := map[string]bool{}
		for id, u := range agentUpdateIndex(marks) {
			if retire[id] && !u.Committed {
				if unpublished, ok := d.agentUpdateUnpublishedLocked(ctx, legacy, u); !ok || !unpublished {
					log.Printf("applications: connection update %s stays: its images changed while the start read them", id)
					continue
				}
				live[id] = true
				log.Printf("applications: connection update %s is retired: %s is no longer updated by OpenAbstractions; the other connections get a new update", id, unservedAgentUpdateMember(u))
			}
		}
		if len(live) == 0 {
			return nil
		}
		next := maps.Clone(marks)
		retireAgentUpdateMarks(next, live)
		d.selfBase = base
		return d.persistAgentUpdate(ctx, next, legacy, live)
	})
	if err != nil {
		log.Printf("applications: connection updates for connections no longer updated stay until the next start (%v)", err)
		return
	}
	for _, u := range candidates {
		if !retire[u.ID] {
			continue
		}
		for _, m := range u.Members {
			if agentUpdateUnserved(m.Application) {
				removeUnservedStagedCopy(ctx, m)
			}
		}
	}
}

// agentUpdateUnpublishedLocked is agentUpdateUnpublished for a caller that
// holds the directory and registration locks, so the images it reads belong
// to the record it retires.
func (d *applicationDirectory) agentUpdateUnpublishedLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, u *applicationAgentUpdate) (unpublished, ok bool) {
	for _, m := range u.Members {
		v, _, found := d.agentEntryLocked(legacy, m.Application)
		if !found {
			continue
		}
		now, err := updateImage(ctx, v.Program)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, false
		}
		if sameUpdateImage(m.Staged, now) {
			return false, true
		}
	}
	return true, true
}

// removeUnservedStagedCopy removes the staged copy OpenAbstractions placed for
// a connection it no longer updates: only the file at the recorded name whose
// bytes, read through the handle that deletes it, are the recorded staged
// image. A link, another file or a missing file stays as it is.
func removeUnservedStagedCopy(ctx context.Context, m agentUpdateCapture) {
	if m.Staged.Program == "" {
		return
	}
	removed, err := removeHeldImage(ctx, m.Staged.Program, m.Staged)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("applications: the staged copy for %s stays: %v", m.Application, err)
	} else if !removed && err == nil {
		log.Printf("applications: the staged copy for %s stays: it is not the recorded image", m.Application)
	}
}

// unservedMembersAtOld names each member of an uncommitted update that the
// batch no longer serves and whose program still holds its old image. Such a
// member is finished at its old image: the commit leaves it out, and its
// enrollment and pins stay as they are. A member whose new image is already
// placed stays in the update, so its enrollment follows the image it runs.
func (d *applicationDirectory) unservedMembersAtOld(ctx context.Context, u *applicationAgentUpdate) map[string]bool {
	if u.Committed {
		return nil
	}
	var result map[string]bool
	for _, m := range u.Members {
		if !agentUpdateUnserved(m.Application) {
			continue
		}
		v, _, err := d.agentSnapshot(ctx, m.Application)
		if err != nil || !updateImageMatches(ctx, m.Old, v.Program) {
			continue
		}
		if result == nil {
			result = map[string]bool{}
		}
		result[m.Application] = true
	}
	if len(result) == len(u.Members) {
		return nil
	}
	return result
}

// leaveAgentUpdateMark takes name out of update id: its reservation and, when
// it holds the record, the record. The rest of its mark stays.
func leaveAgentUpdateMark(marks map[string]selfMark, name, id string) {
	m := marks[name]
	if m.Agent == nil {
		return
	}
	a := *m.Agent
	if a.UpdateReservation == id {
		a.UpdateReservation = ""
	}
	if a.Update != nil && a.Update.ID == id {
		a.Update = nil
	}
	m.Agent = &a
	marks[name] = m
}
