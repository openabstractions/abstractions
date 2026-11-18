package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	rawcas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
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
	// host is the kept agent_host declaration, nil when none.
	host *registrationwire.AgentHost
	// raw is the kept manifest, nil for a legacy registration.
	raw []byte
	// key is the kept image's file identity, and proof names its bytes.
	key, proof string
}

func (d *applicationDirectory) movedAgentEntryLocked(legacy map[string]wire.ApplicationDescriptor, name string) movedAgentEntry {
	v, binding, ok := d.agentEntryLocked(legacy, name)
	e := movedAgentEntry{descriptor: v, binding: binding, ok: ok, host: d.keptAgentHostLocked(name)}
	if d.v3 != nil {
		if _, found := d.v3.entries[name]; found {
			f := d.v3.files[name]
			e.raw, e.key, e.proof = f.Raw, f.Source.FileKey, agentHostProof(f)
		}
	}
	return e
}

// keptAgentHostLocked is name's kept agent_host declaration, or nil.
func (d *applicationDirectory) keptAgentHostLocked(name string) *registrationwire.AgentHost {
	panel, _ := d.keptPanelLocked(name)
	if panel == nil || panel.AgentHost == nil {
		return nil
	}
	host := *panel.AgentHost
	return &host
}

// agentHostCarry is an agent_host change a carried update made: the app,
// its title, the host declared before and the host declared now. The
// enrollment carries; the runtime's rights act on the change after the
// registration lock is released.
type agentHostCarry struct {
	name, title   string
	before, after *registrationwire.AgentHost
}

// change names what the update did to agent_host: "added", "changed" for
// another signer or package family, "dropped", or "" when the signer and
// package family stay. A changed path under the same signer is "".
func (c agentHostCarry) change() string {
	switch {
	case c.before == nil && c.after == nil:
		return ""
	case c.before == nil:
		return "added"
	case c.after == nil:
		return "dropped"
	case c.before.Signer != c.after.Signer || c.before.PackageFamily != c.after.PackageFamily:
		return "changed"
	}
	return ""
}

// hostCarryLocked is name's agent_host change since before, or nil when the
// signer and package family stay. The connection carries whatever it reads.
func (d *applicationDirectory) hostCarryLocked(name, title string, before movedAgentEntry) *agentHostCarry {
	c := agentHostCarry{name: name, title: title, before: before.host, after: d.keptAgentHostLocked(name)}
	change := c.change()
	if change == "" {
		return nil
	}
	log.Printf("applications: %s was updated and its agent host was %s; the connection carries and only answering questions waits for the person", name, change)
	return &c
}

// followMovedEnrollmentLocked re-keys name's enrolled mark after its
// registration moved from before to the current entry. The mark follows
// when it was bound to before, whatever else the app's update changed in
// its declaration. The caller holds the descriptor CAS and has projected the entry.
func (d *applicationDirectory) followMovedEnrollmentLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, name string, before movedAgentEntry) (carry *agentHostCarry) {
	after, binding, ok := d.agentEntryLocked(legacy, name)
	if !ok {
		return
	}
	// The app moved with its maker's update: a changed declaration keeps
	// the enrollment. What it was allowed keeps working, and an added
	// request asks at its first use. A changed agent host carries too.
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
	agent.Binding, agent.MovedKey, agent.MovedHash = binding, mark.ProgramKey, mark.Agent.ImageHash
	agent.MovedSigner, agent.Signer = mark.Agent.Signer, nil
	if agentImageHashKept(agent.ImageHash) {
		agent.ImageHash = image.Hash
	}
	old := mark
	mark.Agent = &agent
	mark.Program, mark.ProgramKey = after.Program, image.Key
	if err := d.carryCatalogueCompanionLocked(ctx, name, old, mark); err != nil {
		log.Printf("applications: %s moved; its catalogue host record was not carried: %v", name, err)
		return
	}
	next := maps.Clone(marks)
	next[name] = mark
	d.selfBase = base
	if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
		log.Printf("applications: %s moved; its enrollment was not re-keyed: %v", name, err)
		return
	}
	log.Printf("applications: OA moved %s; its enrollment follows %s from %s", name, after.Program, before.descriptor.Program)
	d.noteCarriedLocked(ctx, name, before, after.Title)
	return d.hostCarryLocked(name, after.Title, before)
}

// noteCarriedLocked writes the Activity lines of a carried update: a new
// title, and each command whose class the update lowered or added with a
// class that needs no person-only question. The update asks nothing.
func (d *applicationDirectory) noteCarriedLocked(ctx context.Context, name string, before movedAgentEntry, title string) {
	shownBefore := d.titledDisplayLocked(before.descriptor)
	if host := d.hostTitleLocked(before.host, name, before.key, before.proof); host != "" {
		shownBefore = host
	}
	// A helper shown under its host keeps the host's title: the person sees
	// no rename.
	underHost := d.hostTitleLocked(d.keptAgentHostLocked(name), name, d.keptFileKeyLocked(name), d.keptProofLocked(name)) != ""
	title = d.shownTitleLocked(name, title)
	if !underHost {
		d.noteRenamedLocked(name, shownBefore, title)
	}
	if d.activity == nil || d.v3 == nil {
		return
	}
	was := map[string]appmodel.CommandClass{}
	for _, c := range oasetup.ApplicationOffers(before.raw) {
		was[c.Name] = c.Class
	}
	lowered := lowerCommandClasses(oasetup.ApplicationOffers(before.raw), oasetup.ApplicationOffers(d.v3.files[name].Raw))
	for _, c := range lowered {
		from := "none"
		if old, ok := was[c.Name]; ok {
			from = old.String()
		}
		log.Printf("applications: the update of %s moves its command %s from class %s to %s", name, c.Name, from, c.Class.String())
	}
	for _, more := range d.widenedGrantsLocked(ctx, name, was, lowered) {
		line := "After an update, " + activityTitle(more.title) + " can use " + strconv.Itoa(more.count) + " more " + activityTitle(title) + " commands without asking you."
		if more.count == 1 {
			line = "After an update, " + activityTitle(more.title) + " can use one more " + activityTitle(title) + " command without asking you."
		}
		d.activity("application.updated.command", line, map[string]string{"app": name, "holder": more.program, "commands": strconv.Itoa(more.count)})
	}
}

// widenedGrant is another app whose grants on an updated app now cover
// count more of its commands.
type widenedGrant struct {
	program, title string
	count          int
}

// widenedGrantsLocked lists, in program order, each other app of this
// account holding an Allow in force on name's commands that covers a lowered
// or added command now and did not cover it before. An Allow is a live exact
// rule on a command class of the app, or a live selector rule on one of its
// commands in a class.
func (d *applicationDirectory) widenedGrantsLocked(ctx context.Context, name string, was map[string]appmodel.CommandClass, lowered []appmodel.DeclaredCommand) []widenedGrant {
	if len(lowered) == 0 || d.connectRules == nil || d.connectRules.policy == nil {
		return nil
	}
	policy := d.connectRules.policy
	snapshot, err := policy.RevokingSnapshot()
	if err != nil {
		log.Printf("applications: the grants on %s do not read, so the update's command lines are only logged: %v", name, err)
		return nil
	}
	own := ""
	if d.v3 != nil {
		own = d.v3.files[name].Source.Program
	}
	other := func(s rwire.Subject) bool {
		return s.Account == d.owner && s.Program != "" && !oasetup.SamePrograms(s.Program, own)
	}
	const prefix = "abstraction.facade/command."
	var targets []rwire.PolicyRule
	for _, rule := range snapshot.Rules {
		if strings.HasPrefix(rule.Action, prefix) && rule.Permit && rule.Resource == "app:"+name && other(rule.Subject) {
			targets = append(targets, rule)
		}
	}
	classes := map[string]map[string]bool{}
	held := func(program string) map[string]bool {
		if classes[program] == nil {
			classes[program] = map[string]bool{}
		}
		return classes[program]
	}
	reads, _ := policy.ReadRulesForRestore(ctx, targets)
	for i, read := range reads {
		if read.Outcome == rwire.RuleReadOutcomeFound && read.Record != nil && read.Record.Rule.Permit {
			held(targets[i].Subject.Program)[strings.TrimPrefix(targets[i].Action, prefix)] = true
		}
	}
	_, selectors, err := policy.SelectorSnapshotContext(ctx)
	if err != nil {
		log.Printf("applications: the command grants on %s do not read, so the update counts class grants only: %v", name, err)
	}
	now := time.Now()
	if policy.Clock != nil {
		now = policy.Clock()
	}
	type commandGrant struct{ program, class, command string }
	commands := map[commandGrant]bool{}
	live := func(expires string) bool {
		if expires == "" {
			return true
		}
		at, err := time.Parse(rights.StampFormat, expires)
		return err == nil && at.After(now)
	}
	for _, record := range selectors {
		rule := record.Rule
		class, ok := strings.CutPrefix(rule.Selection.Permission.Action, prefix)
		if !ok || !rule.Permit || !other(rule.Subject) || !live(record.Expires) {
			continue
		}
		for _, c := range lowered {
			for _, cls := range []string{c.Class.String(), was[c.Name].String()} {
				if cls != class {
					continue
				}
				want, err := grants.AppCommandSelection(prefix+class, grants.AppCommandTarget{App: name, Command: c.Name})
				if err == nil && want.Permission == rule.Selection.Permission && want.Selector.Kind == rule.Selection.Selector.Kind &&
					bytes.Equal(want.Selector.Target, rule.Selection.Selector.Target) {
					commands[commandGrant{rule.Subject.Program, class, c.Name}] = true
					held(rule.Subject.Program)
				}
			}
		}
	}
	covers := func(program, class, command string) bool {
		return classes[program][class] || commands[commandGrant{program, class, command}]
	}
	var out []widenedGrant
	for _, program := range slices.Sorted(maps.Keys(classes)) {
		count := 0
		for _, c := range lowered {
			old, existed := was[c.Name]
			if covers(program, c.Class.String(), c.Name) && (!existed || !covers(program, old.String(), c.Name)) {
				count++
			}
		}
		if count > 0 {
			out = append(out, widenedGrant{program: program, title: d.programShownTitleLocked(program), count: count})
		}
	}
	return out
}

// shownTitleLocked is the title Activity and the Apps page show for name:
// the title of the app registered for the program its kept agent_host
// declares, else title.
func (d *applicationDirectory) shownTitleLocked(name, title string) string {
	if host := d.hostTitleLocked(d.keptAgentHostLocked(name), name, d.keptFileKeyLocked(name), d.keptProofLocked(name)); host != "" {
		return host
	}
	return title
}

// keptFileKeyLocked is the file identity of name's kept image, or empty.
func (d *applicationDirectory) keptFileKeyLocked(name string) string {
	if d.v3 == nil {
		return ""
	}
	return d.v3.files[name].Source.FileKey
}

// keptProofLocked names the bytes of name's kept image, or is empty.
func (d *applicationDirectory) keptProofLocked(name string) string {
	if d.v3 == nil {
		return ""
	}
	f, ok := d.v3.files[name]
	if !ok {
		return ""
	}
	return agentHostProof(f)
}

// hostTitleLocked is the title of the app, other than name, registered for
// the program host declares, or the empty string. The declaration counts
// only when the image key of name, with proof, has an honoured agent_host.
func (d *applicationDirectory) hostTitleLocked(host *registrationwire.AgentHost, name, key, proof string) string {
	if host == nil || host.Program == "" || !d.agentHostVerdictLocked(name, key, proof) {
		return ""
	}
	path, ok := agentHostPath(host.Program)
	if !ok {
		return ""
	}
	for other, desc := range d.descriptors {
		if other != name && desc.Program != "" && identity.SameSubjectProgram(path, desc.Program) {
			return d.displayTitleLocked(desc)
		}
	}
	return ""
}

// programShownTitleLocked is the title of the app whose program is program,
// or its file name when no app is registered for it.
func (d *applicationDirectory) programShownTitleLocked(program string) string {
	for _, desc := range d.descriptors {
		if desc.Program != "" && oasetup.SamePrograms(desc.Program, program) {
			if title := d.shownTitleLocked(desc.Name, d.displayTitleLocked(desc)); title != "" {
				return title
			}
		}
	}
	return programFileStem(program)
}

// lowerCommandClasses lists, in after's order, each command of after whose
// class is lower than its class in before, and each command added with a
// class that needs no person-only question.
func lowerCommandClasses(before, after []appmodel.DeclaredCommand) []appmodel.DeclaredCommand {
	was := make(map[string]appmodel.CommandClass, len(before))
	for _, c := range before {
		was[c.Name] = c.Class
	}
	var out []appmodel.DeclaredCommand
	for _, c := range after {
		old, existed := was[c.Name]
		if existed && c.Class < old || !existed && c.Class != appmodel.CommandClassDestroy && c.Class != appmodel.CommandClassSend {
			out = append(out, c)
		}
	}
	return out
}

// noteRenamedLocked writes the Activity line of an app whose update gave it
// a new title.
func (d *applicationDirectory) noteRenamedLocked(name, before, after string) {
	if before == "" || after == "" || before == after || d.activity == nil {
		return
	}
	d.activity("application.updated", activityTitle(before)+" was updated and is now called "+activityTitle(after)+".", map[string]string{"app": name})
}

// activityTitle is a title on one line with no control characters, and an
// app's title cannot shape an Activity line.
func activityTitle(title string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, title))
}

// acceptedUpdate asks Rights whether f, the image name's own program registers
// now, continues the app that entry holds, and returns the image's SHA-256 when
// it does. It is the first half of followUpdatedApp: in the same answer Rights
// moves the app's image pin to the accepted image. Rights reads files, so the
// caller holds no directory lock.
func (d *applicationDirectory) acceptedUpdate(ctx context.Context, name string, f applicationV3ManifestFile, held *oasetup.HeldApplicationManifest) string {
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
	if exists {
		// The pin moves only for an app that is on: an agent app the person
		// turned off, or one being removed, carries nothing.
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			exists = false
		} else if m, ok := marks[name]; ok && (m.Removing || m.Kind == "agent" && !enrolledMark(m)) {
			exists = false
		}
	}
	d.unlock()
	if !exists || !old.Source.sameProgram(f.Source) || sameApplicationV3Candidate(old, f) || unsignedDocumentsChanged(old, f) {
		return ""
	}
	hash, _, err := d.heldPin(ctx, held)
	if err != nil {
		log.Printf("applications: the updated image of %s was not read; its Connect waits: %v", name, err)
		return ""
	}
	accepted, err := d.appImageFollows(ctx, name, f.Source.Program, f.Source.FileKey, hash)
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

// followUpdatedApp keeps the person's Connect when name's program registers
// its updated image at the same place: a new registration revision of a
// continuing app removes nothing. It is the one writer of an app's image
// continuity. acceptedUpdate gave Rights' AppContinues answer and moved the
// image pin; this edit moves the connect-kept record, the enrollment mark,
// the catalogue host record and the receiver holder to that image.
// accepted is the SHA-256 of the image Rights accepted, and the mark takes that
// image. Without it only the binding follows: the mark keeps the file key the
// person connected, so it stays off until Rights accepts the new image. The
// caller holds the descriptor CAS and has projected the entry.
func (d *applicationDirectory) followUpdatedApp(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, name string, before movedAgentEntry, program, key, accepted string) (*agentHostCarry, error) {
	marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		return nil, fmt.Errorf("applications: %s was updated; its enrollment was not read: %w", name, err)
	}
	// The app may have been turned off or begun its removal after Rights
	// accepted the image: such an app carries nothing.
	if m, ok := marks[name]; ok && (m.Removing || m.Kind == "agent" && !enrolledMark(m)) {
		if accepted != "" {
			log.Printf("applications: %s was turned off or is being removed during its update; its Connect record stays", name)
		}
		return nil, nil
	}
	if accepted != "" {
		if err := d.followConnectKeptLocked(ctx, name, program, key, accepted); err != nil {
			return nil, fmt.Errorf("applications: %s was updated; its Connect record did not follow: %w", name, err)
		}
	}
	if !before.ok {
		return nil, nil
	}
	after, binding, ok := d.agentEntryLocked(legacy, name)
	if !ok {
		return nil, nil
	}
	mark, found := marks[name]
	if !found || !enrolledMark(mark) || mark.Agent.Binding != before.binding || mark.Program != before.descriptor.Program {
		d.declineFollowLocked(name, key, "its app's enrollment changed during the update")
		return nil, nil
	}
	if after.Program != before.descriptor.Program {
		log.Printf("applications: A different program registered as %s (%s, before %s); it is a new registration", name, after.Program, before.descriptor.Program)
		d.declineFollowLocked(name, key, "a different program registered as its app")
		return nil, nil
	}
	if accepted == "" && key == mark.ProgramKey {
		// The file was rewritten in place: its key cannot tell the images
		// apart, so the mark keeps the old binding and reads answer none.
		log.Printf("applications: %s was rewritten in place and Rights did not accept it; its enrollment waits for the person", name)
		d.declineFollowLocked(name, key, "its app's file was rewritten in place and Rights did not accept it")
		return nil, nil
	}
	old := mark
	agent := *mark.Agent
	agent.Binding = binding
	if accepted != "" {
		if key != mark.ProgramKey {
			agent.MovedKey, mark.ProgramKey = mark.ProgramKey, key
			d.movedPlacementLocked(name, key, d.now())
		}
		if agentImageHashKept(agent.ImageHash) {
			agent.ImageHash = accepted
		}
	}
	mark.Agent = &agent
	if err := d.carryCatalogueCompanionLocked(ctx, name, old, mark); err != nil {
		return nil, fmt.Errorf("applications: %s was updated; its catalogue host record did not follow: %w", name, err)
	}
	next := maps.Clone(marks)
	next[name] = mark
	d.selfBase = base
	if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
		return nil, fmt.Errorf("applications: %s was updated; its enrollment did not follow: %w", name, err)
	}
	log.Printf("applications: %s was updated at %s; its enrollment follows, accepted=%t (AppContinues)", name, after.Program, accepted != "")
	if accepted == "" {
		// Rights asks the person about the new file; the running helpers
		// keep their chats until the answer.
		if _, held := d.followAsked[name]; !held {
			d.reconnectsAskedLocked(name, key)
		}
	} else {
		delete(d.followDeclined, name)
		delete(d.followAsked, name)
		d.reconnectsFollowedLocked(name)
	}
	d.noteCarriedLocked(ctx, name, before, after.Title)
	return d.hostCarryLocked(name, after.Title, before), nil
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
			if image.Key == mark.ProgramKey && (!agentImageHashKept(mark.Agent.ImageHash) || image.Hash == mark.Agent.ImageHash) {
				continue
			}
			if next == nil {
				next = maps.Clone(marks)
			}
			agent := *mark.Agent
			agent.MovedKey, agent.MovedHash = mark.ProgramKey, mark.Agent.ImageHash
			agent.MovedSigner, agent.Signer = mark.Agent.Signer, nil
			if agentImageHashKept(agent.ImageHash) {
				agent.ImageHash = image.Hash
			}
			mark.Agent = &agent
			mark.ProgramKey = image.Key
			next[name] = mark
			d.movedPlacementLocked(name, image.Key, d.now())
			delete(d.followDeclined, name)
			delete(d.followAsked, name)
			d.reconnectsFollowedLocked(name)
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

// legacyEnrollment is an enrolled app's legacy registration and mark, read
// before an installed integration replaces that legacy entry. A runtime
// before applications@3 manifests registered OA's own agent helpers as
// legacy descriptors; the installed helper's manifest continues them.
type legacyEnrollment struct {
	name   string
	before movedAgentEntry
	mark   selfMark
	// noted is true when a takeover note holds this enrollment.
	noted bool
}

type legacyEnrollmentKey struct{}

func withLegacyEnrollment(ctx context.Context, e *legacyEnrollment) context.Context {
	if e == nil {
		return ctx
	}
	return context.WithValue(ctx, legacyEnrollmentKey{}, *e)
}

// legacyEnrollmentFor is the legacy enrollment this registration of name by
// the installed image to continues, when the installed image took name over
// from the legacy entry's program.
func legacyEnrollmentFor(ctx context.Context, name, to string) (legacyEnrollment, bool) {
	e, ok := ctx.Value(legacyEnrollmentKey{}).(legacyEnrollment)
	if !ok || e.name != name || !integrationTookOver(ctx, name, e.mark.Program, to) {
		return legacyEnrollment{}, false
	}
	return e, true
}

// readLegacyEnrollmentLocked reads name's enrolled mark bound to its legacy
// entry, or nil when name has none. The caller holds the directory lock.
func (d *applicationDirectory) readLegacyEnrollmentLocked(ctx context.Context, name string) *legacyEnrollment {
	var out *legacyEnrollment
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		mark, found := marks[name]
		if !found || !enrolledMark(mark) {
			return nil
		}
		before := d.movedAgentEntryLocked(legacy, name)
		if !before.ok || mark.Agent.Binding != before.binding || !oasetup.SamePrograms(mark.Program, before.descriptor.Program) {
			log.Printf("applications: %s's enrollment is not bound to its legacy entry; the installed integration is a new registration (entry %v, binding %v, program %v)",
				name, before.ok, mark.Agent.Binding == before.binding, oasetup.SamePrograms(mark.Program, before.descriptor.Program))
			return nil
		}
		out = &legacyEnrollment{name: name, before: before, mark: mark}
		return nil
	})
	if err != nil {
		log.Printf("applications: %s's enrollment could not be read before its legacy entry was replaced; it is a new registration: %v", name, err)
		return nil
	}
	return out
}

// restoreLegacyEnrollmentLocked writes e's mark back for the installed
// image's registration of e.name, bound to that registration and image. The
// person's answer, its Asks record and the mark's basis stay as they were.
// The caller holds the descriptor CAS and has projected the entry.
func (d *applicationDirectory) restoreLegacyEnrollmentLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, e legacyEnrollment, f applicationV3ManifestFile) *agentHostCarry {
	after, binding, ok := d.agentEntryLocked(legacy, e.name)
	if !ok || !oasetup.SamePrograms(after.Program, f.Source.Program) {
		log.Printf("applications: %s's enrollment was not carried to its installed integration: its entry is missing or names another program (entry %v)", e.name, ok)
		d.dropTakeoverNoteLocked(ctx, e.name)
		return nil
	}
	marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		log.Printf("applications: %s's enrollment was not carried to its installed integration: %v", e.name, err)
		return nil
	}
	if current, found := marks[e.name]; found && current.Kind == "agent" {
		// A mark written after the legacy entry went stands: the carry
		// already ran, or the person acted on the app since.
		d.dropTakeoverNoteLocked(ctx, e.name)
		return nil
	}
	mark := e.mark
	agent := *mark.Agent
	agent.Binding = binding
	if mark.ProgramKey != f.Source.FileKey {
		agent.MovedKey, agent.MovedHash = mark.ProgramKey, agent.ImageHash
		agent.MovedSigner = agent.Signer
	}
	// The enrollment holds for the installed image: a signed one by its
	// trusted publisher, an unsigned one by its bytes.
	image, err := d.verifyAgentImage(ctx, after.Program, binding)
	if err != nil {
		log.Printf("applications: %s's enrollment was not carried to its installed integration: %s could not be read: %v", e.name, after.Program, err)
		return nil
	}
	if image.Key != f.Source.FileKey {
		log.Printf("applications: %s's enrollment was not carried to its installed integration: %s changed since its registration", e.name, after.Program)
		return nil
	}
	switch {
	case image.Publisher.Trusted:
		mark.Publisher, mark.Trusted = image.Publisher.Subject, true
		agent.ImageHash = ""
	case agentImageHashKept(agent.ImageHash):
		agent.ImageHash = image.Hash
	}
	mark.Agent = &agent
	mark.Program, mark.ProgramKey = after.Program, f.Source.FileKey
	if err := d.carryCatalogueCompanionLocked(ctx, e.name, e.mark, mark); err != nil {
		log.Printf("applications: %s's catalogue host record was not carried to its installed integration: %v", e.name, err)
		return nil
	}
	next := maps.Clone(marks)
	if next == nil {
		next = map[string]selfMark{}
	}
	next[e.name] = mark
	d.selfBase = base
	if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
		log.Printf("applications: %s's enrollment was not carried to its installed integration: %v", e.name, err)
		return nil
	}
	log.Printf("applications: %s's enrollment follows its installed integration %s from %s", e.name, after.Program, e.mark.Program)
	if err := takeoverStep("restored"); err != nil {
		log.Printf("applications: %s's takeover stopped before its note was removed: %v", e.name, err)
		return nil
	}
	d.dropTakeoverNoteLocked(ctx, e.name)
	d.noteCarriedLocked(ctx, e.name, e.before, after.Title)
	return d.hostCarryLocked(e.name, after.Title, e.before)
}

// takeoverStep runs after each write of a legacy takeover. Tests stop the
// takeover there.
var takeoverStep = func(string) error { return nil }

// followConnectKeptLocked moves name's connect-kept record to the accepted
// image at the same program: its file key and digest name the new image, and
// the record no longer carries a publisher of its own. A record of another
// program, or none, stays as it is.
func (d *applicationDirectory) followConnectKeptLocked(ctx context.Context, name, program, key, accepted string) error {
	raw, err := rawcas.ReadLimitContext(ctx, filepath.Join(d.dir, connectKeptFile), connectKeptLimit)
	if errors.Is(err, os.ErrNotExist) || err == nil && raw == nil {
		return nil
	}
	if err != nil {
		return err
	}
	kept := map[string]connectKept{}
	if json.Unmarshal(raw, &kept) != nil {
		return nil
	}
	record, ok := kept[name]
	if !ok || !identity.SameSubjectProgram(record.Program, program) || record.FileKey == key && strings.EqualFold(record.SHA256, accepted) {
		return nil
	}
	record.FileKey, record.SHA256, record.Publisher = key, accepted, ""
	return d.recordConnectKeepLocked(ctx, name, record)
}

// allowedImageHashed, when set, runs after followAllowedImage has read the
// registered file and before it takes the directory lock again.
var allowedImageHashed func()

// followAllowedImage runs followUpdatedApp for the app registered at
// program, after the person's Allow moved its image pin to image: the
// Connect record, enrollment mark and catalogue host record follow that
// image, as they follow an update Rights accepts at registration. The
// registered file must still carry image.
func (d *applicationDirectory) followAllowedImage(ctx context.Context, program, image string) error {
	if d == nil {
		return nil
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	name, key, path := "", "", ""
	if d.v3 != nil {
		for n, f := range d.v3.files {
			if e, ok := d.v3.entries[n]; ok && e.State == "enabled" && oasetup.SamePrograms(f.Source.Program, program) {
				name, key, path = n, f.Source.FileKey, f.Source.Program
				break
			}
		}
	}
	d.unlock()
	if name == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	sum := sha256.New()
	_, err = io.Copy(sum, file)
	file.Close()
	if err != nil {
		return err
	}
	if !strings.EqualFold(hex.EncodeToString(sum.Sum(nil)), image) {
		log.Printf("applications: %s changed again after the person allowed it; its enrollment waits", name)
		return nil
	}
	if allowedImageHashed != nil {
		allowedImageHashed()
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	var carried *agentHostCarry
	followed := false
	defer func() {
		d.unlock()
		if carried != nil && d.agentHostCarried != nil {
			d.agentHostCarried(ctx, *carried)
		}
		if followed {
			d.endEarlierImagePresences(ctx, name)
		}
	}()
	return d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		f, ok := d.v3.files[name]
		if e, found := d.v3.entries[name]; !ok || !found || e.State != "enabled" || f.Source.FileKey != key {
			return nil
		}
		// Two Allows close together each follow only the image Rights holds
		// pinned now, so the pin and the enrollment mark name one image.
		if pinned, err := d.programPinImage(ctx, f.Source.Program); err != nil {
			return err
		} else if pinned != image {
			log.Printf("applications: %s's pin moved past the allowed image; its enrollment follows the pinned one", name)
			return nil
		}
		carried, err = d.followUpdatedApp(ctx, legacy, name, d.movedAgentEntryLocked(legacy, name), f.Source.Program, f.Source.FileKey, image)
		followed = err == nil
		return err
	})
}

// allowedImageUnfollowedLocked is the image registered for name when Rights
// holds it pinned, the person answered Allow to the changed-program question
// about that image, and the enrollment mark still names another image: a stop
// between the Allow's pin and its mark left them apart. It is "" otherwise.
func (d *applicationDirectory) allowedImageUnfollowedLocked(ctx context.Context, name string, f applicationV3ManifestFile) string {
	image := f.Source.ImageSHA256
	if image == "" {
		image = f.Image
	}
	if image == "" {
		return ""
	}
	marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		return ""
	}
	m, ok := marks[name]
	if !ok || !enrolledMark(m) || m.Agent.ImageHash == image {
		return ""
	}
	pinned, err := d.programPinImage(ctx, f.Source.Program)
	if err != nil || pinned != image {
		return ""
	}
	if d.connectRules == nil || d.connectRules.changedProgramKept == nil || !d.connectRules.changedProgramKept(f.Source.Program, image) {
		return ""
	}
	return image
}

// endEarlierImagePresences ends each idle presence of name that an earlier
// image of its registered program announced, after the person connected or
// allowed the image the enrollment mark names now. A presence that holds a
// live inbox for any of its chats stays: each of those chats ends when a
// process of the current image opens its inbox. Presences of the app's other
// programs stay.
func (d *applicationDirectory) endEarlierImagePresences(ctx context.Context, name string) {
	if !d.lock(ctx) {
		return
	}
	defer d.unlock()
	key, hash, program := "", "", ""
	err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		m := marks[name]
		if m.Agent == nil || m.Agent.State != "enrolled" {
			return nil
		}
		key, hash, program = m.ProgramKey, m.Agent.ImageHash, m.Program
		if d.v3 != nil {
			if f, ok := d.v3.files[name]; ok {
				program = f.Source.Program
			}
		}
		return nil
	})
	if err != nil || key == "" || program == "" {
		return
	}
	ended, kept := false, false
	for id, l := range d.instances {
		if l.application != name || l.agentAdmission == nil || !oasetup.SamePrograms(l.agentAdmission.Image.Program, program) {
			continue
		}
		image := l.agentAdmission.Image
		if image.Key == key && (!applicationAgentBytesChecked || image.Hash == hash) {
			continue
		}
		live := false
		for _, c := range l.value.Contexts {
			if d.messageContextLiveLocked(name, c.Name) {
				live = true
				break
			}
		}
		if live {
			kept = true
			continue
		}
		d.removeInstanceLocked(id)
		ended = true
	}
	if kept {
		log.Printf("applications: a chat of %s's earlier program holds its inbox; it ends when the current program opens that inbox", name)
	}
	if ended {
		log.Printf("applications: the earlier program's idle presence of %s ended at the person's Connect or Allow", name)
		d.expireNativeInboxesLocked()
		d.notifyDirectoryLocked()
		d.recheckMessageReceiverLocked(name)
	}
}
