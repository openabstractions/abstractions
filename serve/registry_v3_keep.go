package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"maps"
	"runtime"
	"slices"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// This is registration intent and a reference to the existing Asks answer.
// The Asks book remains the sole authority for the person's decision.
type registrationProgramApproval struct {
	Pending        bool                `json:"pending,omitempty"`
	Question       string              `json:"question,omitempty"`
	Revision       string              `json:"revision,omitempty"`
	Removing       bool                `json:"removing,omitempty"`
	KeptGeneration string              `json:"kept_generation,omitempty"`
	OwnKeep        ownRegistrationKeep `json:"own_keep,omitzero"`
	// Review is the revision a grouped program review asked the person
	// about. That review carries across a restart; a registration nobody
	// asked about waits in the Panel (pendingProgramReviewCandidates).
	Review string `json:"review,omitempty"`
	// Served is the program's last registration that served, encoded, and
	// ServedImage the program image it served with. While a changed
	// registration of that same image waits for the person's Keep, the
	// runtime keeps serving Served unchanged and only the change waits
	// (fail open: a model host re-declared with video keeps answering chat).
	Served      string `json:"served,omitempty"`
	ServedImage string `json:"served_image,omitempty"`
	ServedBy    string `json:"served_by,omitempty"`
}

// A group may have marked this revision before the local review owner starts.
func (a registrationProgramApproval) groupedReviewFor(revision string) bool {
	return a.Review != "" && (a.Review == revision || strings.HasPrefix(a.Review, revision+":"))
}

// lastServed is what serves key while a change waits: the registration,
// its image and who declared it (Served, ServedImage, ServedBy). It is the
// one an earlier pending change carries, else the current record when it
// serves now: enabled, with a verified or unsigned image, and nothing of it
// pending or being removed. The zero value serves nothing.
func (s *applicationV3Registrations) lastServed(key string, old registration.Registration, exists bool) registrationProgramApproval {
	none := registrationProgramApproval{}
	if !exists {
		return none
	}
	approval := s.programApprovals[key]
	if approval.Removing {
		return none
	}
	if approval.Served != "" && s.programPending(key, old) {
		return registrationProgramApproval{Served: approval.Served, ServedImage: approval.ServedImage, ServedBy: approval.ServedBy}
	}
	if approval.Pending || old.State != registration.StateEnabled || old.IdentityEvidence != registration.IdentityEvidenceProgram ||
		old.Verification == registration.VerificationChanged || old.Verification == registration.VerificationMissing {
		return none
	}
	for _, condition := range s.programFacetConditions[key] {
		if condition.Pending {
			return none
		}
	}
	source, ok := s.programSources[key]
	if _, opaque := s.legacyPrograms[key]; opaque || !ok || source.FileKey == "" {
		return none
	}
	raw, err := registrationEncoded(registration.EncodeRegistration, &old)
	if err != nil {
		return none
	}
	return registrationProgramApproval{Served: string(raw), ServedImage: source.FileKey, ServedBy: s.programDeclarers[key]}
}

// servedFiles projects the registration served while a change waits: its
// declarations unchanged and enabled unless the person turned a facet off.
// Each carries the models the waiting change adds to it (pending), which
// answer approval:pending until the person keeps the change.
func (s *applicationV3Registrations) servedFiles(key string, served registration.Registration, pending []providerFile) []providerFile {
	files := registrationProviderFiles(served)
	for i := range files {
		files[i].DeclaredBy = s.programApprovals[key].ServedBy
		kind := registration.FacetKindProvider
		if files[i].Declaration.host() {
			kind = registration.FacetKindHost
		}
		if files[i].Declaration.remote() {
			kind = registration.FacetKindRemote
		}
		ref := registration.FacetReference{Kind: kind, Name: files[i].Declaration.Name}
		files[i].registrationSource = registrationFacetSourceOf(s, key, ref)
		files[i].Source = registrationSourceWord(files[i].registrationSource)
		files[i].Disabled = files[i].Disabled || registrationConditionOf(s, key, ref).Disabled
		for _, change := range pending {
			if change.Declaration.Name != files[i].Declaration.Name {
				continue
			}
			for _, model := range change.Declaration.Models {
				if !slices.Contains(files[i].Declaration.Models, model) {
					files[i].waiting = append(files[i].waiting, model)
				}
			}
		}
	}
	return files
}

// canRebindShippedProgram applies D11 after the installer image verifier proved
// containment and the embedded digest. Installation admission by itself carries
// no person's Keep. An existing or waiting Keep crosses only to the same signer.
// A Remove stays bound to its original image.
func (s *applicationV3Registrations) canRebindShippedProgram(key string, record registration.Registration, image applicationV3Source) bool {
	approval := s.programApprovals[key]
	if approval.Removing {
		return false
	}
	if approval.KeptGeneration == "" && !s.programPending(key, record) {
		return true
	}
	old := s.programSources[key]
	return old.signed() && image.signed() && sameShippedPublisher(old.Code, image.Code)
}

// rebindShippedProgram moves a served registration and keeps its pending
// question. A grouped review about the replaced bytes ends.
func (s *applicationV3Registrations) rebindShippedProgram(key string, image applicationV3Source) {
	previous := s.programSources[key].FileKey
	s.keepProgramSource(key, image)
	approval, ok := s.programApprovals[key]
	if !ok {
		return
	}
	if approval.Served != "" && previous != "" && approval.ServedImage == previous {
		approval.ServedImage = image.FileKey
	}
	approval.Review = ""
	s.programApprovals[key] = approval
}

// servedWhilePending is the registration of key the runtime keeps serving
// while record's change waits for Keep: Served, when the image it served
// with is the image held now.
func (s *applicationV3Registrations) servedWhilePending(key string, record registration.Registration) (registration.Registration, bool) {
	approval := s.programApprovals[key]
	if record.State == registration.StateDisabled || approval.Served == "" || approval.Removing || !s.programPending(key, record) || s.programSources[key].FileKey != approval.ServedImage ||
		record.Verification == registration.VerificationChanged || record.Verification == registration.VerificationMissing {
		return registration.Registration{}, false
	}
	served, err := registration.DecodeRegistration([]byte(approval.Served))
	if err != nil {
		return registration.Registration{}, false
	}
	return *served, true
}

// A supported unsigned verdict proves no signer. It may enter ordinary PROGRAM
// intent under person Keep; invalid signatures and verifier errors never do.
func registrationProgramCodeAccepted(code identity.Code, proof identity.Proof) bool {
	return code.Trusted && proof == identity.ProofBound || !code.Trusted && proof == identity.ProofUnsigned
}

var errKeptProgramImageChanged = errors.New("registration: captured image changed")
var errRegistryProgramInvalidSignature = errors.New("registration image: invalid signature")

func recaptureProgramKeepImage(ctx context.Context, source applicationV3Source) (activationImageHold, error) {
	held, err := openRegistryProgramImage(ctx, fileid.Self, source.Program)
	if err != nil {
		return nil, err
	}
	if applicationV3HeldKey(held) != source.FileKey || held.Proof != source.Proof || held.Code != source.Code {
		return nil, errors.Join(errKeptProgramImageChanged, held.Close())
	}
	if source.MachineCore {
		if err := validateRetainedMachineCoreImage(ctx, held, source.ImageSHA256); err != nil {
			return nil, errors.Join(err, held.Close())
		}
	} else if source.ImageSHA256 != "" {
		hash, err := oasetup.RegistryHeldImageSHA256(ctx, held)
		if err != nil {
			return nil, errors.Join(err, held.Close())
		}
		if hash != source.ImageSHA256 {
			return nil, errors.Join(errKeptProgramImageChanged, held.Close())
		}
	}
	return held, nil
}

func (s *applicationV3Registrations) programPending(key string, record registration.Registration) bool {
	if s.programApprovals[key].Pending || s.programApprovals[key].Removing || record.State == registration.StatePendingApproval {
		return true
	}
	for _, condition := range s.programFacetConditions[key] {
		if condition.Pending {
			return true
		}
	}
	for name, e := range s.entries {
		if e.State == "pending" && s.programSources[key].sameProgram(s.files[name].Source) {
			return true
		}
	}
	return false
}

func (s *applicationV3Registrations) programSelfEntryLocked(key string) (registration.Registration, applicationV3Source, selfMark, bool) {
	record, ok := s.programRecord(key)
	source, hasImage := s.programSources[key]
	for _, app := range record.Spec.Applications {
		if s.entries[app.Name].LegacyJoin.Predecessor != "" {
			return registration.Registration{}, applicationV3Source{}, selfMark{}, false
		}
	}
	if !ok || !hasImage || !registrationProgramCodeAccepted(source.Code, source.Proof) || source.FileKey == "" || record.IdentityEvidence != registration.IdentityEvidenceProgram || !s.programPending(key, record) {
		return registration.Registration{}, applicationV3Source{}, selfMark{}, false
	}
	approval := s.programApprovals[key]
	mark := newSelfMark(source.Program, asks.Publisher{Subject: source.Code.Subject, Trusted: source.Code.Trusted, Description: source.Code.Description, OriginalName: source.Code.OriginalName})
	mark.ProgramKey = source.FileKey
	mark.V3Revision = record.Revision
	mark.Removing = approval.Removing
	if approval.Revision == record.Revision {
		mark.Question = approval.Question
	}
	return record, source, mark, true
}

// reaskKeep raises the Keep question of program key again at a need for it:
// a registration that waits for approval always has a question the person
// can answer. The question asked for it is followed while pending; one that
// expired (15 minutes, asks DefaultPendingLifetime) or is gone is asked
// anew, once. A registration nobody asked about yet waits for the person's
// review in the Panel, and a Remove in progress asks nothing.
func (d *applicationDirectory) reaskKeep(key string) {
	if d == nil || d.askKeep == nil || key == "" {
		return
	}
	_, _, mark, ok := d.programSelfEntry(key)
	if !ok || mark.Question == "" || mark.Removing {
		return
	}
	if err := d.askKeep(selfRegisteredProgramName(key)); err != nil && d.programConfigReport != nil {
		d.programConfigReport(fmt.Errorf("registration: asking again to keep %s: %w", key, err))
	}
}

func (d *applicationDirectory) programSelfEntry(key string) (registration.Registration, applicationV3Source, selfMark, bool) {
	return d.programSelfEntryContext(context.Background(), key)
}

func (d *applicationDirectory) programSelfEntryContext(ctx context.Context, key string) (registration.Registration, applicationV3Source, selfMark, bool) {
	if d == nil || !d.lock(ctx) {
		return registration.Registration{}, applicationV3Source{}, selfMark{}, false
	}
	defer d.unlock()
	if d.v3 == nil {
		return registration.Registration{}, applicationV3Source{}, selfMark{}, false
	}
	var record registration.Registration
	var source applicationV3Source
	var mark selfMark
	var found bool
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		record, source, mark, found = d.v3.programSelfEntryLocked(key)
		if found {
			if _, opaque := d.v3.legacyPrograms[key]; !opaque {
				raw, err := registrationEncoded(registration.EncodeRegistration, &record)
				if err != nil {
					return err
				}
				copy, err := registration.DecodeRegistration(raw)
				if err != nil {
					return err
				}
				record = *copy
			}
		}
		return nil
	})
	return record, source, mark, found && err == nil
}

func (d *applicationDirectory) ordinaryProgramReviewCurrent(ctx context.Context, reviewed programReviewQuestion) bool {
	if d == nil || !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	if d.v3 == nil {
		return false
	}
	current := false
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		record, source, mark, found := d.v3.programSelfEntryLocked(reviewed.key)
		approval := d.v3.programApprovals[reviewed.key]
		current = found && reviewed.matches(record, source) && !mark.Removing && !approval.groupedReviewFor(reviewed.revision)
		return nil
	})
	return err == nil && current
}

func (d *applicationDirectory) programSelfEntries() map[string]selfMark {
	out := map[string]selfMark{}
	ctx := context.Background()
	if d == nil || !d.lock(ctx) {
		return out
	}
	defer d.unlock()
	if d.v3 == nil {
		return out
	}
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		for _, key := range d.v3.programKeys() {
			_, _, mark, ok := d.v3.programSelfEntryLocked(key)
			if ok {
				out[key] = mark
			}
		}
		return nil
	})
	if err != nil {
		return map[string]selfMark{}
	}
	return out
}

func (d *applicationDirectory) programSelfName(name string) (string, bool) {
	ctx := context.Background()
	if d == nil || !d.lock(ctx) {
		return "", false
	}
	defer d.unlock()
	if d.v3 == nil {
		return "", false
	}
	key := ""
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		f, ok := d.v3.files[name]
		if !ok || !d.v3.entries[name].servesApplication(name) {
			return nil
		}
		for _, candidate := range d.v3.programKeys() {
			source, has := d.v3.programSources[candidate]
			if has && registrationProgramCodeAccepted(source.Code, source.Proof) && source.sameProgram(f.Source) {
				key = candidate
				break
			}
		}
		return nil
	})
	return key, key != "" && err == nil
}

// The program a question, Keep or Remove names is compared with the retained
// image provenance as subject programs compare: a caller may name it by
// another spelling of the same file, such as an 8.3 alias. The caller's file
// key is read before the edit, and the retained source keeps its own
// (FileKey), so the comparison under CAS reads no file
// (applicationRegistrationPrograms).
func (d *applicationDirectory) setProgramQuestion(ctx context.Context, key, program, question, revision string) bool {
	return d.setProgramQuestionForReview(ctx, key, program, question, revision, nil)
}

func (d *applicationDirectory) setProgramQuestionForReview(ctx context.Context, key, program, question, revision string, reviewed *programReviewQuestion) bool {
	if !validProgramQuestionID(question) {
		return false
	}
	programKey := identity.ProgramKey(program)
	out := d.editProgramRegistration(ctx, func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		record, source, mark, ok := s.programSelfEntryLocked(key)
		if !ok || !applicationRegistrationPrograms(source.Program, program, source.FileKey, programKey) || record.Revision != revision || s.programApprovals[key].Removing {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		approval := s.programApprovals[key]
		if reviewed != nil && (!reviewed.matches(record, source) ||
			approval.groupedReviewFor(revision) || mark.Question != "" && mark.Question != question) {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		approval.Question = question
		approval.Revision = revision
		s.programApprovals[key] = approval
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	return out.Outcome == registration.OutcomeApplied
}

func validProgramQuestionID(question string) bool {
	return question != "" && len(question) <= 1024 && !strings.ContainsAny(question, "\x00\r\n")
}

func (d *applicationDirectory) keepProgramOwned(ctx context.Context, key, program, question string) bool {
	// Capture outside CAS, then retain this exact image through the conditional
	// answer. A replacement of the locator never consumes the original Keep.
	programKey := identity.ProgramKey(program)
	before, capturedSource, mark, found := d.programSelfEntry(key)
	if !found || !applicationRegistrationPrograms(capturedSource.Program, program, capturedSource.FileKey, programKey) || mark.Question != question {
		return false
	}
	// An unsigned program record without a pin keeps the pin its own
	// registration captured: the held image must hash to it, and the Keep
	// records it with the program.
	keptSource, pin := capturedSource, ""
	if unpinnedUnsignedProgram(capturedSource) {
		pin = d.programRegisteredPin(ctx, key, capturedSource)
		keptSource.ImageSHA256 = pin
	}
	open := d.programKeepImage
	if open == nil {
		open = recaptureProgramKeepImage
	}
	held, err := open(ctx, keptSource)
	if err != nil || held == nil {
		return false
	}
	defer held.Close()
	if held.Recheck(ctx) != nil {
		return false
	}
	keys, err := providerConfigKeys(before.Spec, d.programConfigKeyKnown)
	if err != nil {
		return false
	}
	// Until the conditional registry commit below, these rules cannot pass the
	// kept-generation proof. A failed grant resumes through this same retained
	// Keep answer and the Rights owner's existing one-shot installation marker.
	if len(keys) > 0 {
		defer d.reconcileProviderConfigAttempt(ctx)
		if d.programConfigKeep == nil || d.programConfigKeep(ctx, program, keys) != nil || held.Recheck(ctx) != nil {
			return false
		}
	}
	p := d.hostBindingOwner.Load()
	release, openEdit := p.lockRegistrationEdit(ctx)
	if !openEdit {
		return false
	}
	var keptRevision string
	out := d.editProgramRegistrationWithEffects(ctx, release, programRegistrationEffects{hostCarryKey: key}, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		record, exists := s.programRecord(key)
		source := s.programSources[key]
		approval := s.programApprovals[key]
		if !exists || record.Revision != before.Revision || source != capturedSource ||
			pin != "" && s.registeredImagePin(record, source) != pin {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		if pin != "" && record.Verification == registration.VerificationChanged && record.VerificationReason == "identity:unpinned" {
			// The observer read the image as changed only for want of a pin;
			// the held image hashes to the registration's own pin.
			record.Verification, record.VerificationReason, record.Verified = registration.VerificationUnverified, "identity:unsigned", registrationTime(d.now())
		}
		if !programKeepCurrent(record, source, approval, program, programKey, question) {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		if held.Recheck(ctx) != nil {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		if !p.hostFacetsAvailableLocked(record.Spec) {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "retiring"}, nil
		}
		if approval.KeptGeneration == record.Epoch {
			return registration.Change{Outcome: registration.OutcomeApplied, Revision: record.Revision}, nil
		}
		spec, err := s.programSpec(ctx, key, next)
		if err != nil {
			return registration.Change{}, err
		}
		if _, opaque := s.legacyPrograms[key]; opaque && !p.hostFacetsAvailableLocked(spec) {
			return registration.Change{Outcome: registration.OutcomeConflict, Reason: "retiring"}, nil
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		s.applyProgramKeepLocked(next, record, spec, record.Revision, revision)
		if pin != "" {
			s.programSources[key] = keptSource
		}
		keptRevision = revision
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		return false
	}
	if strings.HasPrefix(question, connectQuestionPrefix) {
		// Connect applies its hold grants after publishing the exact image
		// receipt for this one-time Keep token.
		return true
	}
	// A kept OA integration image holds the card and memory (owner ruling
	// 2026-11-12, architect R35). A failed write leaves the Keep standing.
	d.writeKeptHoldsAfterKeep(ctx, func(current keptIntegration) bool {
		return keptRevision != "" && current.Key == key && current.Revision == keptRevision
	})
	return true
}

func programKeepCurrent(record registration.Registration, source applicationV3Source, approval registrationProgramApproval, program, programKey, question string) bool {
	return validProgramQuestionID(question) && approval.Question == question && approval.Revision == record.Revision && !approval.Removing &&
		applicationRegistrationPrograms(source.Program, program, source.FileKey, programKey) &&
		registrationProgramCodeAccepted(source.Code, source.Proof) && source.FileKey != "" &&
		record.Verification != registration.VerificationChanged && record.Verification != registration.VerificationMissing
}

// unpinnedUnsignedProgram is a Windows unsigned program source recorded
// without its image's SHA-256. The program record of a self-registered
// applications@3 entry is such a source: the entry's file holds the pin
// (applicationV3ManifestFile.Image), and the observer then reads the program
// as identity:unpinned.
func unpinnedUnsignedProgram(source applicationV3Source) bool {
	return runtime.GOOS == "windows" && !source.Code.Trusted && source.Proof == identity.ProofUnsigned && source.ImageSHA256 == "" && !source.MachineCore
}

// registeredImagePin is the image SHA-256 that record's own applications@3
// files captured for source's exact image, or "" when they hold none or
// disagree.
func (s *applicationV3Registrations) registeredImagePin(record registration.Registration, source applicationV3Source) string {
	pin := ""
	for _, application := range record.Spec.Applications {
		f, ok := s.files[application.Name]
		if !ok || !f.Source.sameProgram(source) || f.Source.FileKey != source.FileKey || f.Source.Code != source.Code || f.Source.Proof != source.Proof {
			continue
		}
		if !applicationImageDigest(f.Image) || pin != "" && pin != f.Image {
			return ""
		}
		pin = f.Image
	}
	return pin
}

func (d *applicationDirectory) programRegisteredPin(ctx context.Context, key string, source applicationV3Source) string {
	if d == nil || !d.lock(ctx) {
		return ""
	}
	defer d.unlock()
	if d.v3 == nil {
		return ""
	}
	pin := ""
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		if record, ok := d.v3.programRecord(key); ok && d.v3.programSources[key] == source {
			pin = d.v3.registeredImagePin(record, source)
		}
		return nil
	})
	if err != nil {
		return ""
	}
	return pin
}

// applyProgramKeepLocked publishes the common final Keep shape within its
// caller's registry transaction after the bound answer and image were checked.
func (s *applicationV3Registrations) applyProgramKeepLocked(next map[string]applicationV3Registration, record registration.Registration, spec registration.RegistrationSpec, requested, revision string) {
	key := record.Key
	approval := s.programApprovals[key]
	conditions := maps.Clone(s.programFacetConditions[key])
	if conditions == nil {
		conditions = map[registration.FacetReference]registrationFacetCondition{}
	}
	for _, facet := range registrationReferences(spec) {
		if facet.Kind == registration.FacetKindApplication && !next[facet.Name].servesApplication(facet.Name) {
			continue
		}
		condition := registrationConditionOf(s, key, facet)
		if condition.Pending || record.State == registration.StatePendingApproval {
			condition.Pending = false
		}
		conditions[facet] = condition
		if facet.Kind == registration.FacetKindApplication {
			if e, ok := next[facet.Name]; ok && e.State == "pending" {
				if e.KeepIdentity == "" {
					e.KeepIdentity = e.FileRevision
				}
				e.State = "enabled"
				if condition.Disabled {
					e.State = "disabled"
				}
				e.Question = ""
				e.Revision = revision
				next[facet.Name] = e
			}
		}
	}
	s.programFacetConditions[key] = conditions
	record.State = registrationIntent(spec, conditions, registration.StateEnabled)
	approval.OwnKeep = ownRegistrationKeep{Question: approval.Question, RequestedRevision: requested, CommittedRevision: revision}
	record.Revision = revision
	approval.Revision = revision
	approval.KeptGeneration = record.Epoch
	approval.Pending = false
	approval.Served, approval.ServedImage, approval.ServedBy = "", "", ""
	s.programApprovals[key] = approval
	s.keepProgramShape(key, record, spec)
}

func (d *applicationDirectory) removeProgramSelfRegistered(ctx context.Context, key, program, question string, admit func(context.Context) error, block func() error) error {
	defer d.settleAgentAdmissionChange(ctx)()
	if admit == nil || block == nil {
		return errors.New("registration: Rights owner unavailable")
	}
	programKey := identity.ProgramKey(program)
	before, source, mark, found := d.programSelfEntry(key)
	if !found || !validProgramQuestionID(question) || mark.Question != question ||
		!applicationRegistrationPrograms(source.Program, program, source.FileKey, programKey) {
		return errors.New("registration: stale Remove answer")
	}
	removal := selfProgramRemoval{key: key, question: question, revision: before.Revision, source: source, removing: mark.Removing}
	if d.allowsRemoved != nil {
		if err := d.allowsRemoved("", source.Program); err != nil {
			return fmt.Errorf("registration: the removed app's waiting Allows were not released: %w", err)
		}
	}
	p := d.hostBindingOwner.Load()
	held, err := d.markProgramRemoving(ctx, p, &removal, admit)
	owners := make(map[string]*hostRemoval, len(held))
	for _, reservation := range held {
		owners[reservation.old.Declaration.Name] = reservation
		defer reservation.finish()
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.programConfigRemove != nil {
		if err := d.programConfigRemove(ctx, program); err != nil {
			return err
		}
	} else {
		for _, facet := range before.Spec.Providers {
			if len(facet.ConfigKeys) > 0 {
				return errors.New("registration: configuration Rights owner unavailable")
			}
		}
	}
	if err := block(); err != nil {
		return err
	}
	release, open := p.lockRegistrationEdit(ctx)
	if !open {
		return errors.New("registration: host permission owner unavailable")
	}
	from := map[string]string{}
	if current, err := p.servingProgramHosts(key); err == nil {
		for name, file := range current {
			from[name] = file.bindingID()
		}
	}
	effects := programRegistrationEffects{hostCarryKey: key, hostCarryFrom: from}
	removed := d.editProgramRegistrationWithEffects(ctx, release, effects, func(s *applicationV3Registrations, next map[string]applicationV3Registration) (registration.Change, error) {
		record, ok := s.programRecord(key)
		approval := s.programApprovals[key]
		if !ok || !approval.Removing || approval.Question != question || approval.Revision != record.Revision || record.Revision != removal.revision ||
			s.programSources[key] != source || p != d.hostBindingOwner.Load() {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		spec, err := s.programSpec(ctx, key, next)
		if err != nil {
			return registration.Change{}, err
		}
		facets := registrationReferences(spec)
		for _, facet := range facets {
			if !p.admitsHostRemovalOwnerLocked(facet.Name, owners[facet.Name]) {
				return registration.Change{Outcome: registration.OutcomeConflict, Reason: "retiring"}, nil
			}
		}
		for _, facet := range facets {
			condition := registrationConditionOf(s, key, facet)
			if !condition.Pending && record.State != registration.StatePendingApproval {
				continue
			}
			if registrationProtectedSource(registrationFacetSourceOf(s, key, facet)) {
				condition.Pending = false
				condition.Disabled = true
				s.programFacetConditions[key][facet] = condition
				continue
			}
			spec = registrationWithoutFacet(spec, facet)
			if facet.Kind == registration.FacetKindApplication {
				delete(next, facet.Name)
			}
		}
		if registrationFacetCount(spec) == 0 {
			delete(s.programs, key)
			delete(s.legacyPrograms, key)
			delete(s.programApprovals, key)
		} else {
			revision, err := applicationToken()
			if err != nil {
				return registration.Change{}, err
			}
			record.Revision = revision
			record.Epoch = revision
			record.State = registrationIntent(spec, s.programFacetConditions[key], registration.StateDisabled)
			s.programApprovals[key] = registrationProgramApproval{}
			s.keepProgramShape(key, record, spec)
		}
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: record.Revision}, nil
	})
	if removed.Outcome != registration.OutcomeApplied {
		return errors.New("registration: Remove persistence")
	}
	// A removed integration no longer holds the card and memory.
	d.writeKeptHolds(ctx)
	return nil
}

type selfProgramRemoval struct {
	key, question, revision string
	source                  applicationV3Source
	removing                bool
}

func (r selfProgramRemoval) read(s *applicationV3Registrations) (registration.Registration, error) {
	record, source, mark, found := s.programSelfEntryLocked(r.key)
	if !found || source != r.source || record.Revision != r.revision || mark.Question != r.question || mark.Removing != r.removing {
		return registration.Registration{}, errors.New("registration: stale Remove answer")
	}
	return record, nil
}

// markProgramRemoving makes every selected binding's retirement durable
// before the Registry can stop serving this Program's predecessors.
func (d *applicationDirectory) markProgramRemoving(ctx context.Context, p *runtimeProviders, removal *selfProgramRemoval, admit func(context.Context) error) ([]*hostRemoval, error) {
	if err := admit(ctx); err != nil {
		return nil, err
	}
	if p != nil {
		if p.hostBindings == nil || p.registrationDirectory == nil || p.registrationDirectory() != d {
			return nil, errors.New("registration: host permission owner unavailable")
		}
		publication := p.hostBindings.current.Load()
		if publication == nil || !publication.adopted {
			return nil, errors.New("registration: host permission adoption incomplete")
		}
	}
	ctx, finish := p.beginHostRemovalEdit(ctx, "")
	if finish == nil {
		return nil, errors.New("registration: host permission owner unavailable")
	}
	defer finish()
	owners := map[string]*hostRemoval{}
	var continuing map[string]string
	check := func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Registration, error) {
		record, err := removal.read(s)
		if err != nil {
			return record, err
		}
		if p != d.hostBindingOwner.Load() {
			return record, errors.New("registration: host permission owner changed")
		}
		spec, err := s.programSpec(ctx, removal.key, entries)
		if err != nil {
			return record, err
		}
		for _, facet := range registrationReferences(spec) {
			if !p.admitsHostRemovalOwnerLocked(facet.Name, owners[facet.Name]) {
				return record, errors.New("registration: host retirement in progress")
			}
		}
		if p == nil {
			if removal.removing && len(spec.Providers)+len(spec.Servers)+len(spec.Remotes) != 0 {
				return record, errors.New("registration: host permission owner unavailable")
			}
			projected, err := s.projectProgramProviders(ctx, removal.key)
			if err != nil || slices.ContainsFunc(servingView(projected), func(f providerFile) bool {
				return !f.Disabled && hostRightsDeclaration(f)
			}) {
				return record, errors.New("registration: host permission owner unavailable")
			}
			if served := s.programApprovals[removal.key].Served; removal.removing && served != "" {
				prior, err := registration.DecodeRegistration([]byte(served))
				if err != nil || prior == nil || len(prior.Spec.Providers)+len(prior.Spec.Servers)+len(prior.Spec.Remotes) != 0 {
					return record, errors.New("registration: host permission owner unavailable")
				}
			}
		}
		if p != nil && !removal.removing {
			observed, err := s.continuingProgramHosts(ctx, record)
			if err != nil {
				return record, err
			}
			if continuing == nil {
				continuing = observed
			} else if !maps.Equal(continuing, observed) {
				return record, errors.New("registration: surviving Program hosts changed")
			}
		}
		return record, nil
	}

	release, open := p.lockRegistrationEdit(ctx)
	if !open {
		return nil, errors.New("registration: host permission owner unavailable")
	}
	if err := d.checkProgramRemoval(ctx, check); err != nil {
		if release != nil {
			release()
		}
		return nil, err
	}
	if removal.removing {
		if release != nil {
			release()
		}
		return nil, nil
	}
	selected, err := p.servingProgramHosts(removal.key)
	if err != nil {
		release()
		return nil, err
	}
	for name := range selected {
		if p.hostRemovalPendingLocked(name) {
			release()
			return nil, errors.New("registration: host retirement in progress")
		}
	}
	var held, retired []*hostRemoval
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		receipt := p.newHostRemoval()
		if !receipt.reserveLocked(selected[name]) {
			release()
			return held, errors.New("registration: host retirement in progress")
		}
		owners[name] = receipt
		held = append(held, receipt)
		if continuing[name] != selected[name].bindingID() {
			retired = append(retired, receipt)
		}
	}
	if release != nil {
		release()
	}
	for _, receipt := range retired {
		if err := receipt.retire(ctx); err != nil {
			return held, err
		}
	}
	if err := admit(ctx); err != nil {
		return held, err
	}
	release, open = p.lockRegistrationEdit(ctx)
	if !open {
		return held, errors.New("registration: host permission owner unavailable")
	}
	current, err := p.servingProgramHosts(removal.key)
	if err != nil || len(current) != len(held) {
		if release != nil {
			release()
		}
		return held, errors.Join(errors.New("registration: serving Program changed"), err)
	}
	for name, receipt := range owners {
		if !p.admitsHostRemovalOwnerLocked(name, receipt) || !receipt.matches(current[name]) {
			release()
			return held, errors.New("registration: serving Program changed")
		}
	}
	reserved := d.editProgramRegistrationWithEffects(ctx, release, programRegistrationEffects{hostRemovals: retired}, func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, err := check(s, entries)
		if err != nil {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		approval := s.programApprovals[removal.key]
		record.Revision, approval.Revision, approval.Removing = revision, revision, true
		s.programApprovals[removal.key] = approval
		if _, opaque := s.legacyPrograms[removal.key]; opaque {
			s.legacyPrograms[removal.key] = record
		} else {
			s.programs[removal.key] = record
		}
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: revision}, nil
	})
	for _, receipt := range retired {
		receipt.confirm()
	}
	if reserved.Outcome != registration.OutcomeApplied {
		return held, errors.New("registration: could not mark the exact Program for removal")
	}
	removal.revision = reserved.Revision
	return held, nil
}

// A retained facet may keep serving through Removing when the existing
// declaration would serve independently of the pending predecessor.
func (s *applicationV3Registrations) continuingProgramHosts(ctx context.Context, record registration.Registration) (map[string]string, error) {
	files, err := s.programProviderProjection(ctx, record.Key, false)
	if err != nil {
		return nil, err
	}
	continuing := map[string]string{}
	for name, file := range selectedHostFiles(files) {
		facet := legacyProviderFacet(file)
		if !file.Disabled && hostRightsDeclaration(file) && record.State != registration.StatePendingApproval &&
			!registrationConditionOf(s, record.Key, facet).Pending {
			continuing[name] = file.bindingID()
		}
	}
	return continuing, nil
}

func (d *applicationDirectory) checkProgramRemoval(ctx context.Context, check func(*applicationV3Registrations, map[string]applicationV3Registration) (registration.Registration, error)) error {
	if !d.lock(ctx) {
		return errors.New("registration: could not read current Program")
	}
	defer d.releaseDirectoryLock()
	if d.v3 == nil {
		return errors.New("registration: could not read current Program")
	}
	return d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		_, err := check(d.v3, d.v3.entries)
		return err
	})
}

func (p *runtimeProviders) servingProgramHosts(key string) (map[string]providerFile, error) {
	if p == nil {
		return nil, nil
	}
	files, err := p.selectedHostDeclarations()
	if err != nil {
		return nil, err
	}
	selected := map[string]providerFile{}
	for name, file := range selectedHostFiles(files) {
		if file.RegistrationKey == key && !file.Disabled && hostRightsDeclaration(file) {
			selected[name] = file
		}
	}
	return selected, nil
}
