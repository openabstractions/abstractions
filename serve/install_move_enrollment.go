package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Ruling R5.1: an agent enrollment follows OA's own program when OA's own
// installer moves or replaces it. The person's answer was about the app, and
// the app and its publisher are unchanged. No question is asked and nothing
// is added to Activity; each re-key writes one log line.
//
// Two events carry an enrollment:
//   - An in-place update replaces the file at the same path. At start,
//     repairMovedEnrollments re-keys the mark's file key (and image hash
//     where the platform checks bytes) to the file with product standing.
//   - A move leaves the old tools folder empty. The app's registration still
//     names the old program until the moved program registers again; its
//     Register continues the entry (installMovedSource), and
//     followMovedEnrollmentLocked re-keys the mark in the same edit.

// installMovedSource reports whether next is the program the install-move
// rule moves old to, with the same signer.
func (d *applicationDirectory) installMovedSource(old, next applicationV3Source) bool {
	m := d.installMove.Load()
	if m == nil || !old.signed() || !next.signed() {
		return false
	}
	moved, ok := m.path(old.Program)
	return ok && identity.SameSubjectProgram(moved, next.Program)
}

// movedAgentEntry is an application's registration before a move.
type movedAgentEntry struct {
	descriptor wire.ApplicationDescriptor
	binding    string
	ok         bool
}

func (d *applicationDirectory) movedAgentEntryLocked(legacy map[string]wire.ApplicationDescriptor, name string) movedAgentEntry {
	v, binding, ok := d.agentEntryLocked(legacy, name)
	return movedAgentEntry{descriptor: v, binding: binding, ok: ok}
}

// followMovedEnrollmentLocked re-keys name's enrolled mark after its
// registration moved from before to the current entry. The mark follows only
// when it was bound to before and the descriptor changed in its program
// alone. The caller holds the descriptor CAS and has projected the entry.
func (d *applicationDirectory) followMovedEnrollmentLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, name string, before movedAgentEntry) {
	after, binding, ok := d.agentEntryLocked(legacy, name)
	if !ok {
		return
	}
	same := before.descriptor
	same.Program = after.Program
	if !reflect.DeepEqual(same, after) {
		log.Printf("applications: %s moved with a changed declaration; its enrollment waits for the person", name)
		return
	}
	marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		log.Printf("applications: %s moved; its enrollment was not read: %v", name, err)
		return
	}
	mark, found := marks[name]
	if !found || !enrolledMark(mark) || mark.Agent.Binding != before.binding || mark.Program != before.descriptor.Program {
		return
	}
	m := d.installMove.Load()
	if m == nil {
		return
	}
	image, err := m.image(ctx, after.Program)
	if err != nil {
		log.Printf("applications: %s moved; %s could not be read, so its enrollment waits: %v", name, after.Program, err)
		return
	}
	agent := *mark.Agent
	agent.Binding, agent.MovedKey = binding, mark.ProgramKey
	if applicationAgentBytesChecked {
		agent.ImageHash = image.Hash
	}
	mark.Agent = &agent
	mark.Program, mark.ProgramKey = after.Program, image.Key
	next := maps.Clone(marks)
	next[name] = mark
	d.selfBase = base
	if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
		log.Printf("applications: %s moved; its enrollment was not re-keyed: %v", name, err)
		return
	}
	log.Printf("applications: OA moved %s; its enrollment follows %s from %s", name, after.Program, before.descriptor.Program)
}

// acceptedUpdate asks Rights whether f, the image name's own program registers
// now, continues the app that entry holds, and returns the image's SHA-256 when
// it does. Rights reads files, so the caller holds no directory lock.
func (d *applicationDirectory) acceptedUpdate(ctx context.Context, name string, f applicationV3ManifestFile, held *heldApplicationManifest) string {
	if !d.lock(ctx) {
		return ""
	}
	var old applicationV3ManifestFile
	exists := false
	if d.v3 != nil {
		if e, ok := d.v3.entries[name]; ok && e.State == "enabled" && e.Source == "self" {
			old, exists = d.v3.files[name], true
		}
	}
	d.unlock()
	if !exists || !old.Source.sameProgram(f.Source) || sameApplicationV3Candidate(old, f) {
		return ""
	}
	hash, _, err := d.heldPin(ctx, held)
	if err != nil {
		log.Printf("applications: the updated image of %s was not read; its Connect waits: %v", name, err)
		return ""
	}
	accepted, err := d.appImageContinues(ctx, name, f.Source.Program, f.Source.FileKey, hash)
	if err != nil {
		log.Printf("applications: Rights did not decide on the updated image of %s; its Connect waits: %v", name, err)
		return ""
	}
	if !accepted {
		log.Printf("applications: Rights does not accept the updated image of %s as the same app; its Connect waits for the person", name)
		return ""
	}
	return hash
}

// followUpdatedEnrollmentLocked keeps the person's Connect when name's program
// registers its updated image at the same place: a new registration revision of
// a continuing app removes nothing.
// accepted is the SHA-256 of the image Rights accepted, and the mark takes that
// image. Without it only the binding follows: the mark keeps the file key the
// person connected, so it stays off until Rights accepts the new image. The
// caller holds the descriptor CAS and has projected the entry.
func (d *applicationDirectory) followUpdatedEnrollmentLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, name string, before movedAgentEntry, key, accepted string) error {
	after, binding, ok := d.agentEntryLocked(legacy, name)
	if !ok {
		return nil
	}
	marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		return fmt.Errorf("applications: %s was updated; its enrollment was not read: %w", name, err)
	}
	mark, found := marks[name]
	if !found || !enrolledMark(mark) || mark.Agent.Binding != before.binding || mark.Program != before.descriptor.Program {
		return nil
	}
	if after.Program != before.descriptor.Program || after.Title != before.descriptor.Title {
		log.Printf("applications: %s was updated with another title or program; its enrollment waits for the person", name)
		return nil
	}
	if accepted == "" && key == mark.ProgramKey {
		// The file was rewritten in place: its key cannot tell the images
		// apart, so the mark keeps the old binding and reads answer none.
		log.Printf("applications: %s was rewritten in place and Rights did not accept it; its enrollment waits for the person", name)
		return nil
	}
	agent := *mark.Agent
	agent.Binding = binding
	if accepted != "" {
		if key != mark.ProgramKey {
			agent.MovedKey, mark.ProgramKey = mark.ProgramKey, key
		}
		if applicationAgentBytesChecked {
			agent.ImageHash = accepted
		}
	}
	mark.Agent = &agent
	next := maps.Clone(marks)
	next[name] = mark
	d.selfBase = base
	if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
		return fmt.Errorf("applications: %s was updated; its enrollment did not follow: %w", name, err)
	}
	log.Printf("applications: %s was updated at %s; its enrollment follows, accepted=%t", name, after.Program, accepted != "")
	return nil
}

func enrolledMark(m selfMark) bool {
	return m.Kind == "agent" && m.Agent != nil && m.Agent.State == "enrolled" && !m.Removing && m.Agent.Activation == nil &&
		(m.Agent.Update == nil || m.Agent.Update.Committed)
}

// repairMovedEnrollments re-keys each enrolled mark whose program is an OA
// tool OA's installer replaced in place: the path names a file in the running
// installation's tools folder with product standing, and its file key
// differs from the mark's. The mark keeps its program, binding, revision,
// question and the person's answer.
func (d *applicationDirectory) repairMovedEnrollments(ctx context.Context, m installMove, report func(error)) {
	if d == nil {
		return
	}
	d.installMove.Store(&m)
	if !d.lock(ctx) {
		return
	}
	defer d.unlock()
	var lines []string
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		lines = lines[:0]
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		var next map[string]selfMark
		for name, mark := range marks {
			if !enrolledMark(mark) || !m.updatedInPlace(mark.Program) {
				continue
			}
			image, err := m.image(ctx, mark.Program)
			if err != nil {
				lines = append(lines, fmt.Sprintf("enrollment %s: %s could not be read, so the enrollment stays: %v", name, mark.Program, err))
				continue
			}
			if image.Key == mark.ProgramKey && (!applicationAgentBytesChecked || image.Hash == mark.Agent.ImageHash) {
				continue
			}
			if next == nil {
				next = maps.Clone(marks)
			}
			agent := *mark.Agent
			agent.MovedKey = mark.ProgramKey
			if applicationAgentBytesChecked {
				agent.ImageHash = image.Hash
			}
			mark.Agent = &agent
			mark.ProgramKey = image.Key
			next[name] = mark
			lines = append(lines, fmt.Sprintf("enrollment %s: OA updated %s; the enrollment follows the new file", name, mark.Program))
		}
		if next == nil {
			return nil
		}
		d.selfBase = base
		return d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy)
	})
	if err != nil {
		report(fmt.Errorf("enrollments: OA's updated programs were not re-keyed: %w", err))
		return
	}
	for _, line := range lines {
		report(errors.New(line))
	}
}

// updatedInPlace reports a program in the running installation's tools
// folder with product standing.
func (m installMove) updatedInPlace(program string) bool {
	program = filepath.Clean(program)
	return filepath.IsAbs(program) && product.SameFolder(filepath.Dir(program), m.tools) && m.shipped != nil && m.shipped(program)
}

// image reads program's key and bytes through one open handle, and only when
// that held file has product standing. A path check followed by a second open
// could record a file put at the path in between.
func (m installMove) image(ctx context.Context, program string) (agentUpdateImage, error) {
	if m.shippedHeld == nil {
		return agentUpdateImage{}, errors.New("no standing rule")
	}
	return heldUpdateImage(ctx, program, func(f *os.File) bool { return m.shippedHeld(program, f) })
}
