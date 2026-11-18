package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Keeping an OA integration lets its program hold the card and memory, as the
// runtime lets a provider hold the card it declares (owner ruling 2026-11-12,
// architect R35). An OA integration is identified by its image: its current
// image is OA's release pin for it, the connector SHA-256 the Panel's build
// carries from the release's integration manifest (adopter_assets.json
// connector_sha256). The runtime holds no release manifest; the Panel, the
// one operator ExpectConnect admits, names the pin, and the runtime records
// it only when the registering image hashes to it (connect-kept.json): on
// the person's Connect click (panel_connect, APPLICATIONS.md "Connect is the
// Keep") and on the installing operator's re-pin of an entry the person kept
// by any route (installer_update, matchInstallerUpdate). A registration's
// manifest declares nothing that counts here.

// keptHoldWhy is the provenance of the hold rules a kept integration gets.
const keptHoldWhy = "integration keep"

// keptHoldResources are the resources a kept integration holds: the card its
// host app's models load into and the system memory they spill to.
var keptHoldResources = []string{instrument.Card0, instrument.Memory}

var errKeptHoldReceiptsUnavailable = errors.New("integration holds: automatic permission receipts unavailable")

// keptIntegrationImage reports that the application file f is OA's release
// pin for the app: a panel_connect or installer_update record for it, of the
// same program, whose pin is f's image (its unsigned SHA-256, or the file
// identity of the image that hashed to the pin). A later image at the same
// path stays kept when stands answers that it stands for the kept one, as an
// installer update does (keptImageStands). Any other image, such as one the
// person changed or an Undo restored, is no kept integration.
func keptIntegrationImage(f applicationV3ManifestFile, kept connectKept, stands func(applicationV3ManifestFile) bool) bool {
	if kept.Decision != connectDecisionSource && kept.Decision != installerUpdateSource || f.Source.Program == "" || !identity.SameSubjectProgram(kept.Program, f.Source.Program) {
		return false
	}
	if f.Image != "" {
		return strings.EqualFold(f.Image, kept.SHA256) || stands != nil && stands(f)
	}
	return kept.FileKey != "" && kept.FileKey == f.Source.FileKey || stands != nil && stands(f)
}

// keptImageStands asks rights whether f's image stands for the image kept
// records at the same path. The pin is the publisher the record names. A
// record without one pins an unsigned image by its digest and a signed image
// not at all, and the next Connect writes a new record; a record with no
// digest either pins no image.
// publisher is the publisher the image stands for, empty when none.
func (d *applicationDirectory) keptImageStands(ctx context.Context, name string, f applicationV3ManifestFile, kept connectKept) (stands bool, publisher string) {
	if d.imageStanding == nil {
		return false, ""
	}
	pin := rights.ImagePin{Publisher: kept.Publisher}
	if pin.Publisher == "" {
		if f.Image == "" || kept.SHA256 == "" {
			return false, ""
		}
		pin.Digest = kept.SHA256
	}
	ev := identity.ImageEvidence{Program: f.Source.Program, FileKey: f.Source.FileKey,
		Code: f.Source.Code, Proof: f.Source.Proof, SHA256: f.Image, Size: f.ImageSize}
	if f.Image != "" {
		ev.Proof = identity.ProofUnsigned
	}
	standing := d.imageStanding(ctx, ev, pin)
	return standing.Outcome != rights.ImageRefused, standing.Publisher
}

func keptPublisher(source applicationV3Source) string {
	publisher, _ := identity.PublisherSubject(source.Program, source.Code, source.Proof)
	return publisher
}

// permitKeptHolds writes abstraction.resource/hold on card:0 and memory for a
// kept integration's program. An existing rule, a deny included, stays as it
// is.
func (r *runtimeRights) permitKeptHolds(program string) error {
	if r == nil || r.policy == nil {
		return errors.New("integration holds: rights unavailable")
	}
	rules := r.permissionRules(program, keptHoldRules())
	ctx := context.Background()
	available, err := r.ensureAutomaticPermissionState(ctx, rules, rights.RuleEdit{By: r.self(), Why: keptHoldWhy}, ctx.Err)
	if err == nil && !available {
		return errKeptHoldReceiptsUnavailable
	}
	return err
}

func keptHoldRules() []installationRule {
	rules := make([]installationRule, 0, len(keptHoldResources))
	for _, resource := range keptHoldResources {
		rules = append(rules, installationRule{resourceservice.ActionHold, resource})
	}
	return rules
}

func (r *runtimeRights) adoptKeptHoldReceipts(ctx context.Context, program string) {
	receipts := make([]appliedRule, 0, len(keptHoldResources))
	for _, resource := range keptHoldResources {
		receipts = append(receipts, appliedRule{program, resourceservice.ActionHold, resource})
	}
	r.rememberAutomaticReceipts(receipts)
	r.flushAutomaticReceipts(ctx)
	r.reportAutomaticReceiptFailure()
}

func (r *runtimeRights) grantKeptHolds(ctx context.Context, program string, authorize func() error) error {
	rules := r.permissionRules(program, keptHoldRules())
	done, err := r.policy.EnsureRules(ctx, rules, rights.RuleEdit{By: r.self(), Why: keptHoldWhy}, authorize)
	r.savePermissionResults(ctx, rules, done, nil)
	r.reportAutomaticReceiptFailure()
	return err
}

// retireKeptHolds removes the hold rules permitKeptHolds wrote for programs
// that are no longer a kept integration: the app was removed, its Keep was
// withdrawn, or its image is no longer OA's release pin. Only a permit this
// runtime wrote with keptHoldWhy goes; a person's own rule, a deny included,
// stays.
func (r *runtimeRights) retireKeptHolds(ctx context.Context, keep []string) error {
	if r == nil || r.policy == nil {
		return errors.New("integration holds: rights unavailable")
	}
	snapshot, err := r.policy.OperatorSnapshot()
	if err != nil {
		return err
	}
	var errs []error
	for _, rule := range snapshot.Rules {
		if !rule.Permit || rule.Action != resourceservice.ActionHold || !slices.Contains(keptHoldResources, rule.Resource) ||
			slices.ContainsFunc(keep, func(program string) bool { return identity.SameSubjectProgram(program, rule.Subject.Program) }) {
			continue
		}
		errs = append(errs, r.retireKeptHold(ctx, rule.Subject, rule.Resource))
	}
	return errors.Join(errs...)
}

func (r *runtimeRights) retireKeptHold(ctx context.Context, subject rwire.Subject, resource string) error {
	for attempt := 0; attempt < installationAttempts; attempt++ {
		current := r.policy.ReadRule(subject, resourceservice.ActionHold, resource)
		if current.Outcome != rwire.RuleReadOutcomeFound || current.Record == nil || !current.Record.Rule.Permit || current.Record.SetBy != r.self() || current.Record.Why != keptHoldWhy {
			return nil
		}
		edit, err := r.policy.ChangeRuleContext(ctx, current.Revision, subject, resourceservice.ActionHold, resource, rights.RuleEdit{By: r.self(), Exact: true}, ctx.Err)
		if err != nil {
			return err
		}
		switch edit.Outcome {
		case rwire.PolicyEditOutcomeApplied:
			return nil
		case rwire.PolicyEditOutcomeConflict:
			continue
		}
		return fmt.Errorf("integration holds: retire %s for %s: %s", resource, subject.Program, edit.Outcome)
	}
	return fmt.Errorf("integration holds: retire %s for %s: the policy kept changing", resource, subject.Program)
}

// keptIntegrations lists the program of each enabled registration with an
// application the person kept, an entry the app registered itself (source
// self) in state enabled, whose current image is OA's recorded release pin
// for it (keptIntegrationImage). An installer's re-pin keeps the person's
// Keep of the entry and starts a new registration generation, so the entry's
// own state, not the generation, is the Keep here. known is false when the
// list could not be read, so no hold is retired on a failed read.
func (d *applicationDirectory) keptIntegrations(ctx context.Context) (out []keptIntegration, fence keptHoldFence, known bool) {
	if d == nil || !d.lock(ctx) {
		return nil, fence, false
	}
	defer d.unlock()
	if d.v3 == nil {
		return nil, fence, false
	}
	connected := map[string]connectKept{}
	raw, err := cas.ReadLimitContext(ctx, filepath.Join(d.dir, connectKeptFile), connectKeptLimit)
	if errors.Is(err, os.ErrNotExist) || err == nil && raw == nil {
		return nil, fence, true
	}
	if err != nil || json.Unmarshal(raw, &connected) != nil {
		return nil, fence, false
	}
	err = d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		for _, key := range d.v3.programKeys() {
			record, ok := d.v3.programRecord(key)
			source, has := d.v3.programSources[key]
			approval := d.v3.programApprovals[key]
			if !ok || !has || source.Program == "" || approval.Pending || approval.Removing || record.State != registration.StateEnabled ||
				record.Verification == registration.VerificationChanged || record.Verification == registration.VerificationMissing {
				continue
			}
			for name, f := range d.v3.files {
				e, listed := d.v3.entries[name]
				kept, recorded := connected[name]
				if listed && recorded && e.servesApplication(name) && e.State == "enabled" && e.Source == "self" && (f.Source == source || f.programImage() == source) && keptIntegrationImage(f, kept, func(f applicationV3ManifestFile) bool {
					stands, publisher := d.keptImageStands(ctx, name, f, kept)
					if stands && kept.Publisher == "" {
						kept.Publisher = publisher
					}
					return stands
				}) {
					question := ""
					if currentKeep := approval.OwnKeep.forRevision(record.Revision); currentKeep != nil {
						question = currentKeep.Question
					}
					out = append(out, keptIntegration{Name: name, Program: source.Program, Record: kept,
						Key: key, Revision: record.Revision, Question: question,
						Manifest: e, Payload: d.v3.programFiles[key], Source: source})
					break
				}
			}
		}
		fence = keptHoldFence{dir: d.v3.dir, index: bytes.Clone(d.v3.indexRaw),
			keepPath: filepath.Join(d.dir, connectKeptFile), keep: bytes.Clone(raw)}
		return nil
	})
	if err != nil {
		return nil, fence, false
	}
	return out, fence, true
}

// keptIntegration is one kept OA integration: its app name, its program and
// the connect-kept record that makes its image the release pin.
type keptIntegration struct {
	Name, Program           string
	Record                  connectKept
	Key, Revision, Question string
	Manifest                applicationV3Registration
	Payload                 registrationProgramFile
	Source                  applicationV3Source
}

// keptHoldFence binds the registry index and Keep record observed by the
// registration owner. Its bounded recheck takes no directory or registry lock.
type keptHoldFence struct {
	dir, keepPath string
	index, keep   []byte
}

func (f keptHoldFence) current(ctx context.Context, kept keptIntegration) error {
	stale := errors.New("integration holds: the Keep changed before its grants")
	if len(f.index) == 0 || len(f.keep) == 0 || !registrationFileReferenceValid(kept.Payload) ||
		!registryRevisionName(kept.Manifest.FileRevision) {
		return stale
	}
	ctx, cancel := context.WithTimeout(ctx, rights.DecisionReadBudget)
	defer cancel()
	indexPath := filepath.Join(f.dir, "index.json")
	index, err := cas.ReadLimitContext(ctx, indexPath, applicationV3IndexLimit)
	if err != nil || !bytes.Equal(index, f.index) {
		return stale
	}
	keep, err := cas.ReadLimitContext(ctx, f.keepPath, connectKeptLimit)
	if err != nil || !bytes.Equal(keep, f.keep) {
		return stale
	}
	store := applicationV3Registrations{dir: f.dir}
	if _, err := store.readProgramFile(ctx, kept.Payload); err != nil {
		return stale
	}
	manifest, err := cas.ReadLimitContext(ctx, store.filePath(kept.Manifest.FileRevision), applicationV3ManifestFileLimit)
	if err != nil || manifest == nil || applicationV3Hash(manifest) != kept.Manifest.FileHash {
		return stale
	}
	keep, err = cas.ReadLimitContext(ctx, f.keepPath, connectKeptLimit)
	if err != nil || !bytes.Equal(keep, f.keep) {
		return stale
	}
	index, err = cas.ReadLimitContext(ctx, indexPath, applicationV3IndexLimit)
	if err != nil || !bytes.Equal(index, f.index) {
		return stale
	}
	return ctx.Err()
}

func (d *applicationDirectory) grantCurrentKeptHolds(ctx context.Context, kept keptIntegration, fence keptHoldFence) error {
	unavailable := errors.New("integration holds: current Keep image unavailable")
	source := kept.Source
	if source.ImageSHA256 == "" {
		source.ImageSHA256 = kept.Record.SHA256
	}
	open := d.programKeepImage
	if open == nil {
		open = recaptureProgramKeepImage
	}
	held, err := open(ctx, source)
	if held == nil {
		return unavailable
	}
	defer held.Close()
	if err != nil {
		return unavailable
	}
	return d.programHoldGrant(ctx, kept.Program, func() error {
		if err := fence.current(ctx, kept); err != nil {
			return err
		}
		if err := held.Recheck(ctx); err != nil {
			return unavailable
		}
		return nil
	})
}

// writeKeptHolds writes the hold rules of every kept integration once per
// connect-kept record and retires those of a program that is no longer one.
// It runs after a Keep, after the Keep a Connect click records, after a
// Remove, and at start, which covers a Keep given before these rules
// existed, a write that failed and an image that changed while OA was
// stopped. Prior records contribute their receipts. A pin update preserves
// those receipts, and retirement keeps them after it removes a permit.
func (d *applicationDirectory) writeKeptHolds(ctx context.Context) {
	d.writeKeptHoldsAfterKeep(ctx, nil)
}

func (d *applicationDirectory) writeKeptHoldsAfterKeep(ctx context.Context, freshlyKept func(keptIntegration) bool) {
	if d == nil {
		return
	}
	if err := d.reconcileInstallerKeepReceipts(ctx); err != nil && d.connectReport != nil {
		d.connectReport(err)
	}
	if d.programHoldKeep == nil {
		return
	}
	kept, fence, known := d.keptIntegrations(ctx)
	programs := make([]string, 0, len(kept))
	written := map[string]connectKept{}
	for _, k := range kept {
		programs = append(programs, k.Program)
		if freshlyKept != nil && freshlyKept(k) && d.programHoldGrant != nil {
			err := d.grantCurrentKeptHolds(ctx, k, fence)
			if err == nil || k.Record.HoldsWritten {
				written[k.Name] = k.Record
			}
			if err != nil && d.programConfigReport != nil {
				d.programConfigReport(err)
			}
			continue
		}
		if k.Record.HoldsWritten {
			if d.programHoldReceipt != nil {
				d.programHoldReceipt(ctx, k.Program)
			}
			written[k.Name] = k.Record
			continue
		}
		if err := d.programHoldKeep(k.Program); err != nil {
			if d.programConfigReport != nil && !errors.Is(err, errKeptHoldReceiptsUnavailable) {
				d.programConfigReport(fmt.Errorf("registration: hold rules for kept integration %s: %w", k.Program, err))
			}
			continue
		}
		written[k.Name] = k.Record
	}
	if !known {
		return
	}
	if d.programHoldRetire != nil {
		if err := d.programHoldRetire(ctx, programs); err != nil && d.programConfigReport != nil {
			d.programConfigReport(fmt.Errorf("registration: retire hold rules of integrations no longer kept: %w", err))
		}
	}
	if err := d.markHoldsWritten(ctx, written); err != nil && d.programConfigReport != nil {
		d.programConfigReport(fmt.Errorf("registration: hold rules record: %w", err))
	}
}

// markHoldsWritten sets HoldsWritten on the records in written, each only
// while it is still the record the holds were written for, and clears it on
// every other record, whose Keep ended. A record without a publisher takes
// the publisher its image stood for.
func (d *applicationDirectory) markHoldsWritten(ctx context.Context, written map[string]connectKept) error {
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	err := cas.ChangeLimitContext(ctx, filepath.Join(d.dir, connectKeptFile), connectKeptLimit, func(current []byte) ([]byte, error) {
		kept := map[string]connectKept{}
		if current == nil || json.Unmarshal(current, &kept) != nil {
			return current, nil
		}
		changed := false
		for name, record := range kept {
			was, ok := written[name]
			want := ok && was.Decision == record.Decision && was.At.Equal(record.At) && was.Program == record.Program && was.SHA256 == record.SHA256 && was.FileKey == record.FileKey
			if record.HoldsWritten != want {
				record.HoldsWritten = want
				kept[name] = record
				changed = true
			}
			if want && record.Publisher == "" && was.Publisher != "" {
				record.Publisher = was.Publisher
				kept[name] = record
				changed = true
			}
		}
		if !changed {
			return current, nil
		}
		return json.Marshal(kept)
	})
	if errors.Is(err, cas.ErrNoValue) {
		return nil
	}
	return err
}
