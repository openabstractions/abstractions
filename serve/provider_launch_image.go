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
	"runtime"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	watch "github.com/openabstractions/abstraction-watch/go"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

const programUnverifiedReason = "program:unverified"

type savedProviderLaunch struct {
	source   applicationV3Source
	revision string
}

type heldProviderImage struct {
	directory *applicationDirectory
	saved     savedProviderLaunch
	image     activationImageHold
}

func (p *runtimeProviders) followReturnedProviderImages(ctx context.Context) {
	if runtime.GOOS == "windows" {
		p.returnedImageReview.Store(watch.NewRecheck(ctx, 0, p.reviewReturnedProviderImages))
	}
}

func (s *providerSupervisor) blockImageActivation(why string) {
	if why == programChangedReason {
		why = programUnverifiedReason
		if review := s.p.returnedImageReview.Load(); review != nil {
			review.Request()
		}
	}
	s.mu.Lock()
	s.imageActivationWait = true
	changed := s.imageWhy != why
	s.imageWhy = why
	changed = s.finishActivationLocked(why) || changed
	s.mu.Unlock()
	if changed {
		s.p.notify("provider launch image changed")
	}
}

func (s *providerSupervisor) recheckSavedProvider(ctx context.Context) (changed, needsReview bool) {
	defer s.imageChecked.Store(true)
	if !checksSavedProviderImage(s.file) || s.unavailableReason() != "" || s.pid() != 0 {
		return false, false
	}
	_, why := s.withSavedImage(ctx, false, func() { changed = s.setImageWhy("") })
	if why == programChangedReason {
		// The review owner independently admits only images within its tools
		// boundary. Until it publishes a changed registration, hold this row.
		return s.setImageWhy(programUnverifiedReason), true
	}
	if why != "" {
		return s.setImageWhy(why), false
	}
	return changed, false
}

func (s *providerSupervisor) checkRouteImage(ctx context.Context) string {
	// Router refresh and mediated Start can already own locks needed by
	// provider watchers. Check current proof here and leave publication and
	// durable review to the joined image worker.
	s.p.mu.Lock()
	name := s.file.Declaration.Name
	current := !s.p.closingLocked() && s.p.retiring[name] == nil &&
		s.p.registrationBindingCurrentLockedContext(hostSurveyRegistryContext(ctx), name, s.file.bindingID())
	s.p.mu.Unlock()
	if !current || ctx.Err() != nil {
		return programUnverifiedReason
	}
	if why := s.unavailableReason(); why != "" {
		return why
	}
	if state, replaced := s.unsignedPackageImageState(); replaced {
		// The running program's file was replaced by an update. Calls stop
		// choosing it and wait for the installation pass that reads the new
		// file and projects its binding. Each file state asks for one pass;
		// a file that stays away or unchanged after it is refused at once.
		if s.firstAskFor(state) {
			slog.Info("provider: a running unsigned engine package program's file was replaced; calls wait for the installation pass", "provider", s.file.Declaration.Name, "pid", s.pid(), "file", state)
			s.p.requestPackagePass()
		}
		return programUnverifiedReason
	}
	presenceChanged := s.recheckProgram()
	imageChanged, needsReview := s.recheckSavedProvider(ctx)
	if review := s.p.returnedImageReview.Load(); review != nil {
		changed := presenceChanged || imageChanged
		if changed {
			s.p.imageReadingsChanged.Store(true)
		}
		if changed || needsReview {
			review.Request()
		}
	}
	return s.imageBlockReason()
}

// An attached provider has no OA-owned child. Recheck its returned file
// and registration before using an endpoint or a cached ready reading.
func (s *providerSupervisor) attachedImageReason(ctx context.Context) string {
	if !checksAttachedProviderImage(s.file) {
		return ""
	}
	return s.checkRouteImage(ctx)
}

func (s *providerSupervisor) openAttachedImage(ctx context.Context) (heldProviderImage, string) {
	s.recheckProgram()
	proof, why := s.openSavedImage(ctx)
	if why == "" {
		why = s.checkHeldProviderImage(ctx, proof, true, nil)
		if why == "" {
			return proof, ""
		}
		_ = proof.image.Close()
	}
	if why == programChangedReason {
		why = programUnverifiedReason
		if worker := s.p.returnedImageReview.Load(); worker != nil {
			worker.Request()
		}
	}
	s.setImageWhy(why)
	return heldProviderImage{}, why
}

// unsignedPackageImageReplaced reports a running child started from an
// unsigned image of an engine package program in the administrator-only
// engines folder whose file is now another file. One image pin per program
// path means such a child loses its permits once the pin moves to the new
// file, so it is ended rather than drained.
func (s *providerSupervisor) unsignedPackageImageReplaced() bool {
	_, replaced := s.unsignedPackageImageState()
	return replaced
}

// unsignedPackageImageState is unsignedPackageImageReplaced with the file
// state found: the new file's key, size and last write time, or "missing".
// A file an installer goes on writing after a pass refused it is a new
// state, and the next call asks again. A file that cannot be read for
// another reason, such as a scanner holding it, is not replaced.
func (s *providerSupervisor) unsignedPackageImageState() (string, bool) {
	s.mu.Lock()
	running, source := s.child != nil, s.launchedSource
	s.mu.Unlock()
	if !running || source.Proof != identity.ProofUnsigned || source.FileKey == "" || !s.p.protectedPackageProgram(s.file.Declaration.Program) {
		return "", false
	}
	key, err := identity.FileKey(s.file.Declaration.Program)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "missing", true
	case err != nil:
		return "", false
	}
	if key == source.FileKey {
		return "", false
	}
	info, err := os.Stat(s.file.Declaration.Program)
	if err != nil {
		return key, true
	}
	return fmt.Sprintf("%s %d %d", key, info.Size(), info.ModTime().UnixNano()), true
}

// firstAskFor reports whether state is a file state this child has not yet
// asked an installation pass for, and records it.
func (s *providerSupervisor) firstAskFor(state string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.passAskedFor == state {
		return false
	}
	s.passAskedFor = state
	return true
}

// requestPackagePass asks the installation pass to read the engine package
// folders again, and has calls wait until a pass begun after the first
// unanswered request ends.
func (p *runtimeProviders) requestPackagePass() {
	worker := p.installationDiscovery.Load()
	if worker == nil {
		return
	}
	p.mu.Lock()
	if p.packagePassDue == p.packagePassDone {
		p.packagePassDue++
	}
	p.mu.Unlock()
	worker.Request()
}

func (p *runtimeProviders) reviewReturnedProviderImages(ctx context.Context) {
	if p.imageReadingsChanged.Swap(false) {
		p.notify("provider image reading changed")
	}
	for _, s := range p.sorted() {
		if ctx.Err() != nil {
			return
		}
		if !checksSavedProviderImage(s.file) || s.unavailableReason() != "" || s.pid() != 0 {
			continue
		}
		saved, why := s.withSavedImage(ctx, false, func() {})
		if why != programChangedReason || saved.revision == "" {
			continue
		}
		p.reviewReturnedProviderImage(ctx, s.launchFile(), saved, false, func() bool { return s.pid() != 0 })
	}
	for _, file := range p.returnedMissingProviders() {
		if ctx.Err() != nil {
			return
		}
		p.recheckMissingProviderImage(ctx, file)
	}
}

func (p *runtimeProviders) reviewReturnedProviderImage(ctx context.Context, file providerFile, saved savedProviderLaunch, wasMissing bool, running func() bool) {
	held, digest, err := captureReturnedProviderImage(ctx, saved.source.Program)
	if err != nil {
		return
	}
	defer held.Close()
	reason := observedProviderChangeReason(held, digest, saved.source)
	if reason == "" || p.rebindReturnedEngineImage(ctx, file) {
		return
	}
	p.writeProviderImageReading(ctx, file, saved, held, wasMissing, registration.VerificationChanged, reason, running)
}

// rebindReturnedEngineImage gives a returned image of a program an
// installation declaration with product standing names the startup re-check,
// which rebinds it by folder and signer without a question
// (RULING-2026-12-06-engine-image-continuity). It reports whether the
// registration now holds the returned image.
func (p *runtimeProviders) rebindReturnedEngineImage(ctx context.Context, file providerFile) bool {
	if p.registrationDirectory == nil || !p.installedWithStanding(file.Declaration.Program) {
		return false
	}
	d := p.registrationDirectory()
	if d == nil {
		return false
	}
	rebound := false
	err := p.observeRetainedShippedPrograms(ctx, d, func(key string) bool { return key != file.RegistrationKey }, func(key, _, _ string) {
		if p.programReviewNeed != nil {
			p.programReviewNeed(key)
		}
	}, func() { rebound = true })
	if err != nil {
		p.report(err)
	}
	if rebound {
		if p.shippedImageUpdated != nil {
			p.shippedImageUpdated()
		}
		p.refreshProgramRegistrations(ctx)
	}
	return rebound
}

func observedProviderChangeReason(held *oasetup.HeldApplicationManifest, digest string, source applicationV3Source) string {
	if applicationV3HeldKey(held) != source.FileKey || held.Proof != source.Proof || held.Code != source.Code {
		return "identity:changed"
	}
	if source.Proof == identity.ProofUnsigned && source.ImageSHA256 == "" {
		return "identity:unpinned"
	}
	if source.ImageSHA256 != "" && source.ImageSHA256 != digest {
		return "identity:changed"
	}
	return ""
}

func captureReturnedProviderImage(ctx context.Context, program string) (_ *oasetup.HeldApplicationManifest, _ string, err error) {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			_ = held.Close()
		}
	}()
	key, code, proof, err := observeRegistryLegacyImage(ctx, program)
	if err != nil {
		return nil, "", err
	}
	if applicationV3HeldKey(held) != key || !registrationProgramCodeAccepted(code, proof) && proof != identity.ProofInvalid {
		return nil, "", errors.New("returned provider image has no supported native reading")
	}
	held.Code, held.Proof = code, proof
	digest, err := oasetup.RegistryHeldImageSHA256(ctx, held)
	if err != nil {
		return nil, "", err
	}
	return held, digest, nil
}

func (p *runtimeProviders) returnedMissingProviders() []providerFile {
	if p.registrationDirectory == nil || p.registrationDirectory() == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	files, _, _, err := p.readWithDisabled(true)
	if p.closed || err != nil {
		return nil
	}
	return slices.DeleteFunc(files, func(file providerFile) bool {
		return !checksSavedProviderImage(file) || file.disabledWhy != programMissingReason || programImageMissing(file.Declaration.Program)
	})
}

func (p *runtimeProviders) recheckMissingProviderImage(ctx context.Context, file providerFile) {
	d := p.registrationDirectory()
	if d == nil {
		return
	}
	source, revision, err := d.programImage(ctx, file.RegistrationKey)
	if err != nil || source == nil || revision == "" {
		return
	}
	saved := savedProviderLaunch{source: *source, revision: revision}
	held, why := d.holdSavedProviderImage(ctx, saved.source)
	if why == programChangedReason {
		p.reviewReturnedProviderImage(ctx, file, saved, true, nil)
		return
	}
	if why != "" {
		return
	}
	defer held.Close()
	verification := registration.VerificationVerified
	reason := ""
	if !source.signed() {
		verification = registration.VerificationUnverified
		reason = "identity:unsigned"
	}
	p.writeProviderImageReading(ctx, file, saved, held, true, verification, reason, nil)
}

func (p *runtimeProviders) writeProviderImageReading(ctx context.Context, file providerFile, saved savedProviderLaunch, held activationImageHold, wasMissing bool, verification registration.Verification, reason string, running func() bool) registration.Change {
	d := p.registrationDirectory()
	if d == nil {
		return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "registration_owner"}
	}
	p.mu.Lock()
	blocked := ""
	if wasMissing {
		blocked = programMissingReason
	}
	if p.closingLocked() {
		p.mu.Unlock()
		return registration.Change{Outcome: registration.OutcomeUnavailable, Reason: "provider_owner"}
	}
	if !p.providerImageReadingCurrent(file, blocked) {
		p.mu.Unlock()
		return registration.Change{Outcome: registration.OutcomeConflict}
	}
	key, source := file.RegistrationKey, saved.source
	return d.editProgramRegistrationWithFence(ctx, p.mu.Unlock, func(rows *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		row, found := rows.programRecord(key)
		condition := registrationConditionOf(rows, key, legacyProviderFacet(file))
		if !found || row.Revision != saved.revision || row.Epoch != file.Generation || row.Spec.Program != source.Program ||
			row.State != registration.StateEnabled || rows.programPending(key, row) || rows.programSources[key] != source ||
			condition.Disabled || condition.Pending || row.Verification == registration.VerificationChanged ||
			(row.Verification == registration.VerificationMissing) != wasMissing || running != nil && running() || held.Recheck(ctx) != nil {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		spec, err := rows.programSpec(ctx, key, rows.entries)
		if err != nil {
			return registration.Change{}, err
		}
		row.IdentityEvidence = registration.IdentityEvidenceProgram
		row.Verification, row.VerificationReason, row.Verified = verification, reason, registrationTime(d.now())
		rows.keepProgramShape(key, row, spec)
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: row.Revision}, nil
	})
}

func (p *runtimeProviders) providerImageReadingCurrent(file providerFile, blocked string) bool {
	files, _, _, err := p.readWithDisabled(true)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(files, func(current providerFile) bool {
		if !current.sameLaunch(file) || current.offListHeld {
			return false
		}
		if blocked != "" {
			return current.Disabled && current.disabledWhy == blocked
		}
		return !current.Disabled
	})
}

// lockProgramReviewMask orders question admission or its durable answer with
// the legacy off switches, whose writer owns this same provider lock.
func (p *runtimeProviders) lockProgramReviewMask(ctx context.Context, keys []string) (func(), bool) {
	p.mu.Lock()
	files, _, _, err := p.readWithDisabled(true)
	if ctx.Err() != nil || p.closingLocked() || err != nil {
		p.mu.Unlock()
		return nil, false
	}
	for _, key := range keys {
		found := false
		for _, file := range files {
			if file.RegistrationKey != key {
				continue
			}
			found = true
			if file.disabledWhy == registrationDisabledReason || file.offListHeld {
				p.mu.Unlock()
				return nil, false
			}
		}
		if !found {
			p.mu.Unlock()
			return nil, false
		}
	}
	return p.mu.Unlock, true
}

func (p *runtimeProviders) retainedProviderStateCurrent(ctx context.Context, file providerFile, reason string, verification registration.Verification) bool {
	// The projected read may drain a retired question. Read it before the
	// provider fence, then check effective off intent and the exact canonical
	// registration under that fence.
	if ctx.Err() != nil || p.registrationDirectory == nil || !p.providerImageReadingCurrent(file, reason) {
		return false
	}
	intent, release, err := p.lockProgramReviewIntent(ctx)
	if err != nil {
		return false
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	name := file.Declaration.Name
	if intent.retiring[name] || intent.off[name] {
		return false
	}
	d := p.registrationDirectory()
	if d == nil || !d.lock(ctx) {
		return false
	}
	defer func() {
		d.unlockWithProviderFence(release)
		release = nil
	}()
	if d.v3 == nil {
		return false
	}
	valid := false
	err = d.withRegistrationReadLocked(ctx, func(_ map[string]legacy.ApplicationDescriptor) error {
		key := file.RegistrationKey
		row, exists := d.v3.programRecord(key)
		_, saved := d.v3.programSources[key]
		condition := registrationConditionOf(d.v3, key, legacyProviderFacet(file))
		valid = exists && (saved || verification == registration.VerificationMissing) && row.Epoch == file.Generation && row.State == registration.StateEnabled &&
			row.Verification == verification && !d.v3.programPending(key, row) &&
			!condition.Disabled && !condition.Pending
		return nil
	})
	return err == nil && valid
}

func (s *providerSupervisor) startWithSavedImage(ctx context.Context, start func() (providerChild, error)) (providerChild, error, string) {
	var child providerChild
	var err error
	if !checksSavedProviderImage(s.file) {
		_, why := s.withSavedImage(ctx, true, func() { child, err = start() })
		return child, err, why
	}
	proof, why := s.openSavedImage(ctx)
	if why != "" {
		return nil, nil, why
	}
	var witness *providerLaunchWitness
	defer func() {
		if proof.image.Close() == nil && witness != nil {
			witness.recordRelease()
		}
	}()
	var opening *providerLaunchWitness
	observe := s.observeSavedProviderStart(proof)
	why = s.checkHeldProviderImage(ctx, proof, true, func() {
		if observe {
			opening = s.beginHeldProviderStart(proof)
		}
		child, err = start()
		if err == nil {
			s.mu.Lock()
			s.launchedSource = proof.saved.source
			s.mu.Unlock()
		}
	})
	if opening != nil && why == "" && err == nil && opening.observeChild(ctx, proof, child) {
		witness = opening
	}
	return child, err, why
}

func checksSavedProviderImage(f providerFile) bool {
	activation := f.Declaration.Activation
	return f.RegistrationKey != "" && windowsLocalProviderProgram(f.Declaration) &&
		(activation == legacy.ActivationOnDemand.String() || activation == legacy.ActivationAttach.String())
}

func checksAttachedProviderImage(f providerFile) bool {
	return f.Declaration.Activation == legacy.ActivationAttach.String() && checksSavedProviderImage(f)
}

func windowsLocalProviderProgram(d providerDeclaration) bool {
	return runtime.GOOS == "windows" && d.Transport == transportNative && d.Program != ""
}

func (s *providerSupervisor) withSavedImage(ctx context.Context, launch bool, use func()) (savedProviderLaunch, string) {
	name := s.file.Declaration.Name
	if !checksSavedProviderImage(s.file) {
		if launch {
			s.p.mu.Lock()
			defer s.p.mu.Unlock()
			if s.p.closingLocked() || s.p.retiring[name] != nil || ctx.Err() != nil {
				return savedProviderLaunch{}, programUnverifiedReason
			}
		}
		use()
		return savedProviderLaunch{}, ""
	}
	proof, why := s.openSavedImage(ctx)
	if why != "" {
		return proof.saved, why
	}
	defer proof.image.Close()
	return proof.saved, s.checkHeldProviderImage(ctx, proof, launch, use)
}

// openSavedImage releases registry locks before reading image bytes. The
// caller keeps the returned hold until the bounded use and final check end.
func (s *providerSupervisor) openSavedImage(ctx context.Context) (heldProviderImage, string) {
	if s.p.registrationDirectory == nil {
		return heldProviderImage{}, programUnverifiedReason
	}
	d := s.p.registrationDirectory()
	if d == nil || !d.lock(ctx) {
		return heldProviderImage{}, programUnverifiedReason
	}
	saved, why, detail := d.savedProviderLaunchDetailLocked(ctx, s.launchFile())
	d.unlock()
	s.noteStuckCheck(why, detail)
	proof := heldProviderImage{directory: d, saved: saved}
	if why != "" {
		return proof, why
	}
	proof.image, why = d.holdSavedProviderImage(ctx, saved.source)
	return proof, why
}

func (s *providerSupervisor) checkHeldProviderImage(ctx context.Context, proof heldProviderImage, requireOpen bool, publish func()) string {
	// The provider view includes installation off choices outside the PROGRAM
	// store. The fence covers the final check and publication, never IPC.
	s.p.mu.Lock()
	name := s.file.Declaration.Name
	if ctx.Err() != nil || s.p.closed || requireOpen && (s.p.closingLocked() || s.p.retiring[name] != nil) ||
		s.p.registrationDirectory() != proof.directory ||
		!s.p.registrationBindingCurrentLockedContext(hostSurveyRegistryContext(ctx), name, s.file.bindingID()) {
		s.p.mu.Unlock()
		return programUnverifiedReason
	}
	d := proof.directory
	if !d.lock(ctx) {
		s.p.mu.Unlock()
		return programUnverifiedReason
	}
	defer d.unlockWithProviderFence(s.p.mu.Unlock)
	current, why := d.savedProviderLaunchLocked(ctx, s.launchFile())
	if why != "" {
		return why
	}
	if current != proof.saved || proof.image.Recheck(ctx) != nil {
		return programUnverifiedReason
	}
	if publish != nil {
		publish()
	}
	return ""
}

// keptImageVerdictKey prefixes a kept program image's entry among the
// retained verifications; agent entries are keyed by program and binding.
const keptImageVerdictKey = "kept\x00"

// recaptureKeptImage is recaptureProgramKeepImage for a saved provider launch
// and its route checks. Under a new hold it answers from the retained
// verification of the same kept source while that verification is current
// for the image's stamp (applicationAgentImages.current); the hold excludes
// writers, so the stamp read under it describes the bytes the hold reads.
// Otherwise it verifies the image again, with the watch on its folder armed
// first, and retains that verification with the stamp read under its hold.
// An image whose stamp lacks the change journal's sequence number is verified
// in full on every call and retains nothing: on such a volume a write through
// a mapped view, or one with its time updates suppressed, leaves the stamp as
// it was and raises no folder notification. A machine core image is always
// verified again: its verdict also depends on the running runtime's roster
// and installation custody.
func (d *applicationDirectory) recaptureKeptImage(ctx context.Context, source applicationV3Source) (activationImageHold, error) {
	if source.MachineCore {
		return recaptureProgramKeepImage(ctx, source)
	}
	probe := d.agentStamp
	if probe == nil {
		probe = readApplicationAgentStamp
	}
	key := keptImageVerdictKey + source.Program
	journaled := false
	if held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, source.Program); err == nil {
		stamp, err := probe(source.Program)
		journaled = err == nil && stamp.witnessesEveryWrite()
		v, current := d.agentImages.current(key, stamp, d.now())
		if err == nil && current && v.kept == source && stamp.Key == source.FileKey && applicationV3HeldKey(held) == source.FileKey {
			held.Code, held.Proof = source.Code, source.Proof
			return held, nil
		}
		closeHeldManifest(held, "kept image recapture")
	}
	if !journaled {
		return recaptureProgramKeepImage(ctx, source)
	}
	now := d.now()
	watched, watchErr := watchAgentImage(source.Program, nil)
	if watchErr != nil {
		runtimeDiagnostic(logstore.LevelInfo, "provider image: "+filepath.Dir(source.Program)+" cannot be watched; its image verdict follows the stamp: "+watchErr.Error())
	}
	held, err := recaptureProgramKeepImage(ctx, source)
	if err != nil {
		watched.close()
		return nil, err
	}
	stamp, err := probe(source.Program)
	if err != nil || stamp.Key != source.FileKey {
		watched.close()
		return held, nil
	}
	d.agentImages.retain(key, applicationAgentVerified{stamp: stamp, kept: source, at: now, watch: watched})
	return held, nil
}

func (d *applicationDirectory) holdSavedProviderImage(ctx context.Context, source applicationV3Source) (activationImageHold, string) {
	held, err := d.recaptureKeptImage(ctx, source)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, programMissingReason
		case errors.Is(err, errKeptProgramImageChanged), errors.Is(err, errRegistryProgramInvalidSignature):
			return nil, programChangedReason
		default:
			return nil, programUnverifiedReason
		}
	}
	// An unsigned program can be rewritten without changing its file key.
	// A new decision for the held bytes is required when the old approval
	// lacks a digest.
	if source.Proof == identity.ProofUnsigned && source.ImageSHA256 == "" {
		_ = held.Close()
		return nil, programChangedReason
	}
	return held, ""
}

func (d *applicationDirectory) savedProviderLaunchLocked(ctx context.Context, f providerFile) (savedProviderLaunch, string) {
	saved, why, _ := d.savedProviderLaunchDetailLocked(ctx, f)
	return saved, why
}

// savedProviderLaunchDetailLocked is savedProviderLaunchLocked with what
// keeps a program:unverified reading: the names of the parts that differ or
// are missing, never their values.
func (d *applicationDirectory) savedProviderLaunchDetailLocked(ctx context.Context, f providerFile) (savedProviderLaunch, string, string) {
	files, _, _, err := d.programProviderSnapshotLocked(ctx)
	if err != nil || d.v3 == nil {
		return savedProviderLaunch{}, programUnverifiedReason, "the registrations could not be read"
	}
	row, found := d.v3.programRecord(f.RegistrationKey)
	if !found {
		return savedProviderLaunch{}, programUnverifiedReason, "no registration record"
	}
	switch row.Verification {
	case registration.VerificationChanged:
		return savedProviderLaunch{}, programChangedReason, ""
	case registration.VerificationMissing:
		if d.v3.programSources[f.RegistrationKey].FileKey == "" && !programImageMissing(f.Declaration.Program) {
			return savedProviderLaunch{}, programUnverifiedReason, "no saved program image"
		}
		return savedProviderLaunch{}, programMissingReason, ""
	}
	source := d.v3.programSources[f.RegistrationKey]
	if source.FileKey == "" {
		if programImageMissing(f.Declaration.Program) {
			return savedProviderLaunch{}, programMissingReason, ""
		}
		return savedProviderLaunch{}, programUnverifiedReason, "no saved program image"
	}
	// An already running child keeps its own proven image. A new process
	// needs current, enabled intent independently of an old serving projection.
	switch {
	case row.Revision == "" || row.State != registration.StateEnabled:
		return savedProviderLaunch{}, programUnverifiedReason, "registration not enabled"
	case source.Program != f.Declaration.Program:
		return savedProviderLaunch{}, programUnverifiedReason, "program path"
	case d.v3.programPending(f.RegistrationKey, row):
		return savedProviderLaunch{}, programUnverifiedReason, "a change waits for the person"
	}
	served := servingView(files)
	if slices.ContainsFunc(served, func(current providerFile) bool { return !current.Disabled && current.sameLaunch(f) }) {
		return savedProviderLaunch{source: source, revision: row.Revision}, "", ""
	}
	for _, current := range served {
		if current.Disabled || current.Declaration.Name != f.Declaration.Name {
			continue
		}
		differ := current.launchFieldsDiffer(f)
		if current.bindingID() != f.bindingID() {
			differ = append([]string{"binding"}, differ...)
		}
		return savedProviderLaunch{}, programUnverifiedReason, "the supervisor's copy differs from the registration in " + strings.Join(differ, ", ")
	}
	return savedProviderLaunch{}, programUnverifiedReason, "the registration is not served"
}
