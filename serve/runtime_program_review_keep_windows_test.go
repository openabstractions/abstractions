//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
)

func TestGroupedProgramKeepWritesOnlyAfterConfigPreflight(t *testing.T) {
	for _, mode := range []string{"configuration refused before commit", "registry write refused", "canceled after commit", "provider wake retry", "late receipt settlement", "blocked provider wake", "close seals fresh work", "close after the projector recovers", "close while the projector is unavailable", "one commit"} {
		t.Run(mode, func(t *testing.T) {
			failConfig := mode == "configuration refused before commit"
			failWrite := mode == "registry write refused"
			closeAdmission := mode == "close seals fresh work"
			canceledAtCommit := mode == "canceled after commit"
			projectorUnavailableAtClose := mode == "close while the projector is unavailable"
			closeWithPendingWake := mode == "close after the projector recovers" || projectorUnavailableAtClose
			failWake := mode == "provider wake retry" || closeWithPendingWake
			lateReceipt := mode == "late receipt settlement"
			blockWake := mode == "blocked provider wake"
			run := newSelfRegisteredRun(t)
			if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
				t.Fatal(err)
			}
			run.d.askKeep = nil
			if lateReceipt {
				registration1459Publish(t, run.d, "role-read-witness", run.f.comfy.Program, "Fixture role", "operator", "")
			}
			self := testProgram(t)
			temp, err := os.CreateTemp(filepath.Dir(self), "grouped-kept-image-*.exe")
			if err != nil {
				t.Fatal(err)
			}
			path := temp.Name()
			t.Cleanup(func() { os.Remove(path) })
			if _, err := temp.Write([]byte("initial inert image")); err != nil {
				temp.Close()
				t.Fatal(err)
			}
			if err := temp.Close(); err != nil {
				t.Fatal(err)
			}
			key := identity.NormalizeSubjectProgram(path)
			held, err := openRegistryProgramImage(run.ctx, fileid.Self, key)
			if err != nil {
				t.Fatal(err)
			}
			digest, digestErr := oasetup.RegistryHeldImageSHA256(run.ctx, held)
			prior := applicationV3Source{Program: key, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof, ImageSHA256: digest}
			if err := errors.Join(digestErr, held.Close()); err != nil {
				t.Fatal(err)
			}
			const newImage = "different inert image after previous Keep"
			if err := os.WriteFile(path, []byte(newImage), 0600); err != nil {
				t.Fatal(err)
			}
			candidate := registry3Candidate(t, "atomic-keep")
			candidate.Key, candidate.Spec.Program = key, key
			candidate.Source = registration.SourceInstallation
			candidate.State = registration.StateEnabled
			candidate.IdentityEvidence = registration.IdentityEvidenceProgram
			candidate.Verification, candidate.VerificationReason = registration.VerificationChanged, "identity:changed"
			candidate.Spec.Providers[0].ConfigKeys = []string{"logging.enabled"}
			registered := run.d.publishProgramRegistration(run.ctx, "", true, candidate, &prior, "fixture-owner")
			if registered.Outcome != registration.OutcomeApplied {
				t.Fatal(registered)
			}

			p, _, _ := registry3LegacyFixture(t)
			t.Cleanup(func() { p.Close() })
			preflight := make(chan error, 1)
			run.d.programConfigKeyKnown = func(key string) bool { return key == "logging.enabled" }
			run.d.programConfigKeep = func(ctx context.Context, program string, keys []string) error {
				got, revision, err := run.d.programImage(ctx, key)
				if err == nil && (got == nil || *got != prior || revision != registered.Revision) {
					err = errors.New("a pending image or question revision was already persisted")
				}
				preflight <- err
				if failConfig {
					p.mu.Lock()
					err := p.disable(candidate.Spec.Providers[0].Name)
					p.mu.Unlock()
					return errors.Join(err, errors.New("fixture declined a configuration grant"))
				}
				return nil
			}
			failures := make(chan error, 4)
			wakeReported := make(chan struct{}, 1)
			wakeFailureRelease := make(chan struct{})
			var wakeFailureOnce sync.Once
			releaseWakeFailure := func() { wakeFailureOnce.Do(func() { close(wakeFailureRelease) }) }
			defer releaseWakeFailure()
			readError := errors.New("fixture could not project roles after the index was written")
			readReported := make(chan struct{}, 1)
			var readRestored atomic.Bool
			group := &shippedProgramReview{report: func(err error) {
				var pathError *os.PathError
				if failWake && errors.As(err, &pathError) && pathError.Path == p.disabledPath {
					select {
					case wakeReported <- struct{}{}:
					default:
					}
					if closeWithPendingWake {
						<-wakeFailureRelease
					}
					return
				}
				if canceledAtCommit && errors.Is(err, context.Canceled) {
					return
				}
				if lateReceipt && errors.Is(err, readError) {
					select {
					case readReported <- struct{}{}:
					default:
					}
					return
				}
				if lateReceipt && err.Error() == "program review: could not confirm the grouped Keep" {
					return
				}
				failures <- err
			}}
			group.snapshot(run.ctx, []shippedImageReviewCandidate{{key, registered.Revision, "approval:pending"}})
			group.attach(run.k)
			t.Cleanup(group.stop)
			closeStarted := make(chan struct{})
			if closeAdmission || closeWithPendingWake {
				p.stopProgramReview = func() error {
					close(closeStarted)
					return group.closeReview()
				}
			}
			id := group.question
			if id == "" {
				select {
				case err := <-failures:
					t.Fatal(err)
				default:
					t.Fatal("fixture has no native grouped question")
				}
			}
			var writes atomic.Int32
			providerWake := make(chan struct{}, 1)
			var providerAttempts atomic.Int32
			providerEntered := make(chan struct{})
			providerRelease := make(chan struct{})
			var enteredOnce, releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(providerRelease) }) }
			defer release()
			if blockWake || closeAdmission {
				// Use the real provider projection and Watch callback with
				// supervision idle, so no fixture image can be started.
				p.registrationDirectory = func() *applicationDirectory { return run.d }
				p.Watch(func() {
					first := false
					enteredOnce.Do(func() {
						first = true
						close(providerEntered)
					})
					if first {
						<-providerRelease
					}
				})
			}
			if failWake {
				// The private provider owner never serves this fixture. A
				// directory at the off-list filename forces its real refresh
				// to fail until the fixture removes that directory.
				if err := os.Mkdir(p.disabledPath, 0700); err != nil {
					t.Fatal(err)
				}
				p.registrationDirectory = func() *applicationDirectory { return run.d }
				p.Watch(func() {
					select {
					case providerWake <- struct{}{}:
					default:
					}
				})
			}
			if !run.d.lock(run.ctx) {
				t.Fatal("fixture registry lock unavailable")
			}
			wake := run.d.changed
			settled := make(chan struct{}, 1)
			if lateReceipt {
				run.d.programHoldKeep = func(string) error {
					return errors.New("fixture has no eligible integration to grant Holds")
				}
				run.d.programHoldRetire = func(context.Context, []string) error {
					settled <- struct{}{}
					return nil
				}
			}
			if failWake || blockWake || closeAdmission {
				run.d.wakeProgramObservers = func() error {
					providerAttempts.Add(1)
					return p.refreshProgramRegistrationsChecked()
				}
			}
			var wokeBeforeCancel atomic.Bool
			run.d.v3.written = func() {
				writes.Add(1)
				if lateReceipt {
					// The index is already durable. Make the normal role
					// projection and the first exact read fail together.
					run.d.roleDecode = func([]byte, string) (bool, error) {
						if !readRestored.Load() {
							return false, readError
						}
						return false, nil
					}
				}
				if canceledAtCommit {
					select {
					case <-wake:
						wokeBeforeCancel.Store(true)
					default:
					}
					run.cancel()
				}
			}
			if failWrite {
				run.d.v3.beforeWrite = func(context.Context, map[string]applicationV3Registration) error {
					return errors.New("fixture refused persistence before the index commit")
				}
			}
			run.d.unlock()
			answer(t, run.f, id, "keep")
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			select {
			case err := <-preflight:
				if err != nil {
					t.Error(err)
				}
			case err := <-failures:
				t.Fatal("Keep refused before the configuration test point", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			assertReceipt := func(d *applicationDirectory) bool {
				row, image, _, found := d.programSelfEntry(key)
				if found && image != prior {
					t.Fatal("half-published image survived the grouped answer", row)
				}
				got, revision, err := d.programImage(ctx, key)
				return err == nil && got != nil && *got == prior && revision == registered.Revision
			}
			if failConfig || failWrite {
				select {
				case <-failures:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				var attempts int32
				if failWrite {
					attempts = 1
				}
				if writes.Load() != attempts || !assertReceipt(run.d) {
					t.Error("failed Keep wrote part of the new approval")
				}
				if failConfig {
					off, _, err := p.disabledDeclarations()
					if err != nil || !off[candidate.Spec.Providers[0].Name] {
						t.Fatal("fixture did not persist the off choice", err)
					}
				}
				reopened := registration1459Directory(t, filepath.Dir(run.d.dir))
				if !assertReceipt(reopened) {
					t.Fatal("restart changed the original unapproved reading")
				}
				return
			}
			wait, stopWait := context.WithTimeout(ctx, registry3Stall)
			defer stopWait()
			if lateReceipt {
				select {
				case <-readReported:
				case err := <-failures:
					t.Fatal("fixture could not reach the failed first receipt read", err)
				case <-wait.Done():
					t.Fatal("the first receipt read did not report its failure", wait.Err())
				}
				select {
				case <-wake:
					t.Fatal("observers woke before the exact receipt was readable")
				case <-settled:
					t.Fatal("Keep Holds settled before the exact receipt was readable")
				default:
				}
				readRestored.Store(true)
			}
			if canceledAtCommit {
				select {
				case <-group.ctx.Done():
				case err := <-failures:
					t.Fatal("grouped answer failed before the commit cancelled its owner", err)
				case <-wait.Done():
					t.Fatal("the commit did not cancel its owner", wait.Err())
				}
				if err := group.closeReview(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-wake:
					t.Fatal("the cancelled owner notified its outgoing directory observer")
				default:
				}
			} else {
				select {
				case <-wake:
				case err := <-failures:
					t.Fatal("committed group answer was reported as refused", err)
				case <-wait.Done():
					t.Fatal("the directory observer subscribed before the answer did not wake", wait.Err())
				}
			}
			if wokeBeforeCancel.Load() {
				t.Fatal("the fixture observer woke before commit recovery")
			}
			startClose := func() <-chan error {
				t.Helper()
				done := make(chan error, 1)
				go func() { done <- p.Close() }()
				select {
				case <-closeStarted:
				case <-wait.Done():
					t.Fatal("the provider did not enter its real Close", wait.Err())
				}
				select {
				case <-group.ctx.Done():
				case <-wait.Done():
					t.Fatal("provider Close did not seal the grouped owner", wait.Err())
				}
				return done
			}
			joinClose := func(done <-chan error) error {
				t.Helper()
				select {
				case err := <-done:
					return err
				case <-wait.Done():
					t.Fatal("the provider did not finish its real Close", wait.Err())
				}
				return nil
			}
			if closeAdmission {
				select {
				case <-providerEntered:
				case <-wait.Done():
					t.Fatal("the committed provider wake did not reach its watcher", wait.Err())
				}
				if writes.Load() != 1 {
					t.Fatal("admitted wake was not reached after one registry write", writes.Load())
				}
				done := startClose()
				assertNoFreshProviderWorkWhileClosing(t, ctx, p, run, candidate.Spec.Providers[0].Name, self)
				release()
				if err := joinClose(done); err != nil {
					t.Fatal(err)
				}
			}
			if blockWake {
				select {
				case <-providerEntered:
				case err := <-failures:
					t.Fatal("the real provider watcher was not reached", err)
				case <-wait.Done():
					t.Fatal("the real provider watcher was not reached", wait.Err())
				}
				reopened := registration1459Directory(t, filepath.Dir(run.d.dir))
				reading, found := reopened.programReviewReading(ctx, key)
				receipt := ownRegistrationKeep{Question: id, RequestedRevision: registered.Revision, CommittedRevision: reading.record.Revision}
				if !found || writes.Load() != 1 || reading.record.State != registration.StateEnabled ||
					reading.approval.OwnKeep != receipt || reading.approval.KeptGeneration != reading.record.Epoch ||
					reading.source.ImageSHA256 == "" || reading.source.ImageSHA256 == prior.ImageSHA256 {
					t.Fatal("provider wake did not follow one exact durable Keep", reading, writes.Load())
				}
				run.cancel()
				if !group.effectMu.TryLock() {
					t.Fatal("blocked provider watcher still owns the grouped decision lock after cancellation")
				}
				group.effectMu.Unlock()
				release()
			}
			if lateReceipt {
				select {
				case <-settled:
				case <-wait.Done():
					t.Fatal("late exact Keep receipt woke observers but did not settle its Holds", wait.Err())
				}
			}
			if failWake {
				select {
				case <-wakeReported:
				case <-wait.Done():
					t.Fatal("the provider wake failure was not reported", wait.Err())
				}
				select {
				case <-providerWake:
					t.Fatal("the provider observer woke before the publication recovered")
				default:
				}
				if writes.Load() != 1 || !run.d.lock(ctx) {
					t.Fatal("expected exactly one Keep write before retry", writes.Load())
				}
				nextDirectoryWake := run.d.changed
				run.d.unlock()
				var closing <-chan error
				if closeWithPendingWake {
					// Hold the first failed wake until Close owns the shutdown,
					// so the active runtime's retry cannot race this check.
					closing = startClose()
					select {
					case err := <-closing:
						t.Fatal("provider Close returned before the in-flight answer finished", err)
					default:
					}
				}
				if !projectorUnavailableAtClose {
					if err := os.Remove(p.disabledPath); err != nil {
						t.Fatal(err)
					}
				}
				if closeWithPendingWake {
					releaseWakeFailure()
					if err := joinClose(closing); err != nil {
						t.Fatal("provider Close returned the old wake's error", err)
					}
					if attempts := providerAttempts.Load(); attempts != 1 {
						t.Fatal("provider Close retried the outgoing wake", attempts)
					}
					select {
					case <-providerWake:
						t.Fatal("provider Close notified the outgoing observer")
					default:
					}
				} else {
					select {
					case <-providerWake:
					case <-wait.Done():
						t.Fatal("the pre-armed provider observer did not wake on retry", wait.Err())
					}
				}
				select {
				case <-nextDirectoryWake:
					t.Fatal("provider retry also repeated the directory wake")
				default:
				}
				if !closeWithPendingWake && providerAttempts.Load() < 2 {
					t.Fatal("provider observer woke without a distinct retry")
				}
			}
			group.effectMu.Lock()
			keeping := group.keeping
			group.effectMu.Unlock()
			if keeping != nil {
				select {
				case <-keeping:
				case <-wait.Done():
					t.Fatal("the admitted Keep did not finish", wait.Err())
				}
			}
			select {
			case err := <-failures:
				t.Fatal("committed group answer was reported as refused", err)
			default:
			}
			directory := run.d
			if canceledAtCommit || failWake || lateReceipt || closeAdmission {
				directory = registration1459Directory(t, filepath.Dir(run.d.dir))
			}
			if !directory.lock(ctx) {
				t.Fatal("fixture registry lock unavailable")
			}
			record, found := directory.v3.programRecord(key)
			source := directory.v3.programSources[key]
			approval := directory.v3.programApprovals[key]
			directory.unlock()
			newDigest := sha256.Sum256([]byte(newImage))
			if !found || writes.Load() != 1 || record.State != registration.StateEnabled ||
				record.Verification != registration.VerificationUnverified || source.ImageSHA256 != hex.EncodeToString(newDigest[:]) ||
				approval.Question != id || approval.KeptGeneration != record.Epoch ||
				approval.OwnKeep != (ownRegistrationKeep{Question: id, RequestedRevision: registered.Revision, CommittedRevision: record.Revision}) {
				t.Fatal("one commit did not store the whole exact answer", record, approval, writes.Load())
			}
		})
	}
}

func assertNoFreshProviderWorkWhileClosing(t *testing.T, ctx context.Context, p *runtimeProviders, run *selfRegisteredRun, name, self string) {
	t.Helper()
	p.mu.Lock()
	s := p.supervisors[name]
	p.mu.Unlock()
	if s == nil || !checksSavedProviderImage(s.file) {
		t.Fatal("fixture did not project the exact kept local provider before its wake")
	}
	start := errors.New("fixture start boundary reached without executing anything")
	child, err, why := s.startWithSavedImage(ctx, func() (providerChild, error) { return nil, start })
	if child != nil || err != nil || why == "" {
		t.Error("provider Close still admitted a fresh native start", child, err, why)
	}

	rights := run.f.a.rights
	rights.applications = run.d
	if err := rights.policy.RegisterAction(ActionProviderManage); err != nil {
		t.Fatal(err)
	}
	if err := rights.policy.Set(run.f.panel, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	registry := &runtimeRegistry{providers: p, operator: &inferenceOperator{providers: p, credentials: &runtimeCredentials{runtimeRights: rights}}}
	caller := inference.Subject{Account: run.f.panel.Account, Program: run.f.panel.Program}
	if outcome, detail := registry.registrationGate(ctx, caller); outcome != 0 {
		t.Fatal("fixture caller lacks the ordinary native registration authority", outcome, detail)
	}
	file, err := os.CreateTemp(filepath.Dir(self), "grouped-after-close-*.exe")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	t.Cleanup(func() { os.Remove(path) })
	_, writeErr := file.Write([]byte("inert fresh provider, never executed"))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	spec := registry3Candidate(t, "fresh-during-close").Spec
	spec.Program = path
	out := registry.registerProgram(ctx, caller, "", true, spec, fileid.Self)
	if out.Outcome != registration.OutcomeUnavailable {
		t.Error("provider Close did not refuse an authorized fresh native registry edit", out)
	}
	if _, found := programRegistrationNow(run.d, identity.NormalizeSubjectProgram(path)); found {
		t.Error("fresh registry edit was persisted while the admitted wake was still draining")
	}
}
