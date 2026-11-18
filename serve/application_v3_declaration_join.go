package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"path/filepath"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
	store "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The adjacent stage records the authorized next revision and exact
// post-retirement descriptor bytes. It never extends the current index format.
type declarationLegacyJoin struct {
	Predecessor string `json:"predecessor"`
	Descriptor  string `json:"descriptor,omitempty"`
	Commit      string `json:"commit,omitempty"`
}

func (j declarationLegacyJoin) valid(name string, entry applicationV3Registration) bool {
	if j == (declarationLegacyJoin{}) {
		return true
	}
	if entry.Source != "self" || !agentHex(j.Predecessor, 32) {
		return false
	}
	if j.Commit == "" {
		return j.Descriptor == "" && (entry.State == "pending" || entry.State == "removing")
	}
	return entry.State == "pending" && entry.Question != "" && agentHex(j.Descriptor, 32) && registryRevisionName(j.Commit)
}

func (e applicationV3Registration) servesApplication(name string) bool {
	return e.LegacyJoin == (declarationLegacyJoin{})
}

// The synthetic management rows are not published registry members. Both
// the normal replacement and the preparation writer must omit them.
func entriesWithoutDeclarationStages(entries map[string]applicationV3Registration) map[string]applicationV3Registration {
	indexEntries := entries
	for name, entry := range entries {
		if entry.LegacyJoin.Predecessor == "" {
			continue
		}
		if len(indexEntries) == len(entries) {
			indexEntries = maps.Clone(entries)
		}
		delete(indexEntries, name)
	}
	return indexEntries
}

func (d *applicationDirectory) overlappingLegacyRows(legacy map[string]wire.ApplicationDescriptor) int {
	count := 0
	for _, base := range integrations.Helpers() {
		for _, name := range []string{integrations.NameOf(base), base} {
			entry, registered := d.v3.entries[name]
			if _, exists := legacy[name]; exists && registered && !entry.servesApplication(name) {
				count++
			}
		}
	}
	return count
}

// The stage is in the existing private descriptor directory. Older readers
// never interpret it or find the unkept manifest in the registrations folder.
// All stage changes run under descriptors.json's existing CAS lock.
const declarationJoinStageLimit int64 = applicationV3ManifestFileLimit + 4096

type declarationJoinStage struct {
	Entry applicationV3Registration `json:"entry"`
	Join  declarationLegacyJoin     `json:"join"`
	File  applicationV3ManifestFile `json:"file"`
}

// declarationStagePath is name's stage, <name>-declaration-stage.json; a
// stage written before the roster table keeps its file name
// (RULING-2026-12-05-batch-2 7(a)).
func (d *applicationDirectory) declarationStagePath(name string) string {
	return filepath.Join(d.dir, name+"-declaration-stage.json")
}

func (s *applicationV3Registrations) setStageRaw(name string, raw []byte) {
	if s.stageRaw == nil {
		s.stageRaw = map[string][]byte{}
	}
	if raw == nil {
		delete(s.stageRaw, name)
		return
	}
	s.stageRaw[name] = raw
}

func (s *applicationV3Registrations) setStageInvalid(name string, invalid bool) {
	if s.stageInvalid == nil {
		s.stageInvalid = map[string]bool{}
	}
	if !invalid {
		delete(s.stageInvalid, name)
		return
	}
	s.stageInvalid[name] = true
}

func (d *applicationDirectory) writeDeclarationStageLocked(ctx context.Context, name string, stage *declarationJoinStage) error {
	prior := d.v3.stageRaw[name]
	if stage == nil {
		if err := cas.ChangeLimitContext(ctx, d.declarationStagePath(name), declarationJoinStageLimit, func(raw []byte) ([]byte, error) {
			if !bytes.Equal(raw, prior) || (raw == nil) != (prior == nil) {
				return nil, cas.ErrMoved
			}
			return nil, cas.Delete
		}); err != nil {
			return err
		}
		d.v3.setStageRaw(name, nil)
		if d.v3.entries[name].LegacyJoin.Predecessor != "" {
			delete(d.v3.entries, name)
			delete(d.v3.files, name)
		}
	} else {
		b, err := json.Marshal(stage)
		if err != nil {
			return err
		}
		if err := (store.BoundedFileStore{MaxBytes: declarationJoinStageLimit}).WriteContext(ctx, d.declarationStagePath(name), store.Value{Data: prior}, b); err != nil {
			return err
		}
		d.v3.setStageRaw(name, b)
		d.mountDeclarationStageLocked(name, stage)
	}
	d.v3.readStamp = ""
	return nil
}

func (d *applicationDirectory) readDeclarationStageLocked(ctx context.Context, name string) (_ *declarationJoinStage, readErr error) {
	if d.v3.entries[name].LegacyJoin.Predecessor != "" {
		delete(d.v3.entries, name)
		delete(d.v3.files, name)
	}
	d.v3.setStageInvalid(name, false)
	defer func() {
		// Inert staging data cannot make an already published entry or
		// unrelated applications unavailable. Preserve it and fence a
		// subsequent publication of this declaration until it reads correctly.
		if readErr != nil && ctx.Err() == nil {
			d.v3.setStageInvalid(name, true)
			readErr = nil
		}
	}()
	raw, err := cas.ReadLimitContext(ctx, d.declarationStagePath(name), declarationJoinStageLimit)
	if err != nil {
		return nil, err
	}
	d.v3.setStageRaw(name, raw)
	if raw == nil {
		return nil, nil
	}
	var stage declarationJoinStage
	if applicationV3Strict(raw, &stage) != nil || stage.Join.Predecessor == "" ||
		!stage.Join.valid(name, stage.Entry) || !registryRevisionName(stage.Entry.Revision) ||
		!registryRevisionName(stage.Entry.FileRevision) || !stage.File.Source.signed() ||
		len(stage.Entry.Question) > 1024 || !utf8.ValidString(stage.Entry.Question) ||
		stage.Entry.State == "removing" && stage.Entry.Question == "" ||
		stage.Entry.KeepIdentity != "" || stage.Entry.KeepPending != (installerKeepPending{}) ||
		stage.Entry.KeepReceipt != (installerKeepReceipt{}) || stage.Entry.OwnKeep != (ownRegistrationKeep{}) {
		return nil, errors.New("applications: invalid declaration stage")
	}
	b, err := json.Marshal(stage.File)
	if err != nil || len(b) > applicationV3ManifestFileLimit || applicationV3Hash(b) != stage.Entry.FileHash ||
		d.v3.validateApplicationV3RetainedFile(name, stage.File) != nil {
		return nil, errors.New("applications: invalid staged declaration manifest")
	}
	return &stage, nil
}

func (d *applicationDirectory) mountDeclarationStageLocked(name string, stage *declarationJoinStage) {
	entry := stage.Entry
	entry.LegacyJoin = stage.Join
	d.v3.entries[name], d.v3.files[name] = entry, stage.File
}

func (d *applicationDirectory) persistDeclarationStageEntryLocked(ctx context.Context, name string, entry applicationV3Registration) error {
	return d.writeDeclarationStageLocked(ctx, name, &declarationJoinStage{
		Entry: entry, Join: entry.LegacyJoin, File: d.v3.files[name],
	})
}

func legacyDescriptorDigest(descriptor wire.ApplicationDescriptor) (string, error) {
	data, err := json.Marshal(descriptor)
	if err != nil {
		return "", err
	}
	return applicationV3Hash(data), nil
}

type declarationJoinProof struct {
	predecessor, declaration   string
	declaring, desktop, legacy activationImageHold
}

func (p *declarationJoinProof) Recheck(ctx context.Context) error {
	err := errors.Join(p.declaring.Recheck(ctx), p.desktop.Recheck(ctx))
	if p.legacy != nil {
		err = errors.Join(err, p.legacy.Recheck(ctx))
	}
	return err
}

func (p *declarationJoinProof) Close() error {
	err := errors.Join(p.declaring.Close(), p.desktop.Close())
	if p.legacy != nil {
		err = errors.Join(err, p.legacy.Close())
	}
	return err
}

// holdDeclarationJoin proves the dedicated OA connector and its declared
// vendor Desktop outside the descriptor CAS. A rollover also compares the
// held Desktop against the actual legacy image and captures its descriptor.
func (d *applicationDirectory) holdDeclarationJoin(ctx context.Context, file applicationV3ManifestFile, legacy wire.ApplicationDescriptor) (_ *declarationJoinProof, err error) {
	name := legacy.Name
	if name == "" || d.v3 == nil || d.v3.entries[name].LegacyJoin.Predecessor == "" || d.agentExcluded == nil {
		return nil, errors.New("applications: no dedicated declaration join")
	}
	excluded, err := d.agentExcluded(ctx, file.Source.Program, file.Source.FileKey)
	if err != nil {
		return nil, err
	}
	if excluded {
		return nil, errApplicationAgentSharedGateway
	}
	panel, err := parseApplicationPanel(file.Panel, name, file.Raw)
	if err != nil || panel == nil || !pathAgentHost(panel.AgentHost) || !panelHasAgentSection(panel) {
		return nil, errors.New("applications: missing declared agent host")
	}
	data, err := layout.AccountData()
	if err != nil || !filepath.IsAbs(data) {
		return nil, errors.New("applications: missing account data for the declared host")
	}
	declaring, err := holdPanelAdopterImages(ctx, file)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, declaring.Close())
		}
	}()
	desktop, source, err := holdDeclarationJoinHost(ctx, filepath.Join(data, filepath.FromSlash(panel.AgentHost.Program)), panel.AgentHost.Signer)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, desktop.Close())
		}
	}()
	encoded, err := json.Marshal(file)
	if err != nil {
		return nil, err
	}
	proof := &declarationJoinProof{declaration: applicationV3Hash(encoded), declaring: declaring, desktop: desktop}
	if legacy.Name == "" {
		return proof, nil
	}
	predecessor, err := openHeldApplicationImage(ctx, fileid.Self, legacy.Program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, predecessor.Close())
		}
	}()
	if applicationV3HeldKey(predecessor) != source.FileKey || !identity.SameSubjectProgram(legacy.Program, source.Program) {
		return nil, errors.New("applications: the declared host predecessor changed")
	}
	proof.predecessor, err = legacyDescriptorDigest(legacy)
	if err != nil {
		return nil, err
	}
	proof.legacy = predecessor
	return proof, nil
}

func (d *applicationDirectory) captureDeclarationLegacy(ctx context.Context, name string) (wire.ApplicationDescriptor, error) {
	if !d.lock(ctx) {
		return wire.ApplicationDescriptor{}, ctx.Err()
	}
	defer d.unlock()
	var captured wire.ApplicationDescriptor
	err := d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		captured = legacy[name]
		return nil
	})
	return captured, err
}

func (p *declarationJoinProof) matchesDeclaration(ctx context.Context, declaration string) bool {
	return p != nil && p.declaration == declaration && p.Recheck(ctx) == nil
}

func (p *declarationJoinProof) matches(ctx context.Context, legacy wire.ApplicationDescriptor, declaration string) bool {
	if p == nil || p.legacy == nil {
		return false
	}
	hash, err := legacyDescriptorDigest(legacy)
	return err == nil && hash == p.predecessor && p.matchesDeclaration(ctx, declaration)
}

func retireDeclarationLegacy(legacy map[string]wire.ApplicationDescriptor, name string) ([]byte, error) {
	next := maps.Clone(legacy)
	delete(next, name)
	return json.Marshal(next)
}

// Resume only the exact authorized Keep. A replaced predecessor remains
// authoritative. An index that the descriptor CAS has not landed cannot
// enable the new declaration.
// advanceDeclarationJoinsLocked advances the stage of every declaration
// that joins a legacy entry and answers the names whose join committed.
func (d *applicationDirectory) advanceDeclarationJoinsLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, raw, repaired []byte, admit func() error) ([]byte, []string, error) {
	var advanced []string
	for _, name := range d.declarationStageNames() {
		next, joined, err := d.advanceDeclarationJoinLocked(ctx, name, legacy, raw, repaired, admit)
		if err != nil {
			return nil, nil, err
		}
		repaired = next
		if joined {
			advanced = append(advanced, name)
		}
	}
	return repaired, advanced, nil
}

func (d *applicationDirectory) advanceDeclarationJoinLocked(ctx context.Context, name string, legacy map[string]wire.ApplicationDescriptor, raw, repaired []byte, admit func() error) ([]byte, bool, error) {
	stage, err := d.readDeclarationStageLocked(ctx, name)
	if err != nil || stage == nil {
		return repaired, false, err
	}
	entry, join := stage.Entry, stage.Join
	if indexed, exists := d.v3.entries[name]; exists {
		// Dropping the side record after the ordinary index commit cannot
		// undo it. Never replay a side record over a different ordinary row.
		if join.Commit != "" && indexed.State == "enabled" && indexed.Revision == join.Commit &&
			indexed.FileRevision == entry.FileRevision && indexed.FileHash == entry.FileHash &&
			indexed.OwnKeep == (ownRegistrationKeep{Question: entry.Question, RequestedRevision: entry.Revision, CommittedRevision: join.Commit}) {
			if err := admit(); err != nil {
				return nil, false, err
			}
			if err := d.writeDeclarationStageLocked(ctx, name, nil); err != nil {
				return nil, false, err
			}
		}
		return repaired, false, nil
	}

	d.mountDeclarationStageLocked(name, stage)
	if join.Commit == "" {
		return repaired, false, nil
	}
	// The still-present descriptor requires a fresh proof of its image.
	// Startup's existing answered-question owner retries Keep with that
	// proof. A refresh has only the retained descriptor text.
	if _, exists := legacy[name]; exists {
		return repaired, false, nil
	}
	if applicationV3Hash(raw) != join.Descriptor {
		return repaired, false, nil
	}
	if err := admit(); err != nil {
		return nil, false, err
	}
	b, err := json.Marshal(stage.File)
	if err != nil {
		return nil, false, err
	}
	path := d.v3.filePath(entry.FileRevision)
	actual, err := cas.ReadLimitContext(ctx, path, applicationV3ManifestFileLimit)
	if err != nil {
		return nil, false, err
	}
	if actual == nil {
		if err := (store.BoundedFileStore{MaxBytes: applicationV3ManifestFileLimit}).WriteContext(ctx, path, store.Value{}, b); err != nil {
			return nil, false, err
		}
	} else if !bytes.Equal(actual, b) {
		return nil, false, errors.New("applications: staged declaration payload changed")
	}
	entry.OwnKeep = ownRegistrationKeep{Question: entry.Question, RequestedRevision: entry.Revision, CommittedRevision: join.Commit}
	entry.KeepIdentity = entry.FileRevision
	entry.State, entry.Question, entry.Revision = "enabled", "", join.Commit
	entry.LegacyJoin = declarationLegacyJoin{}
	next := maps.Clone(d.v3.entries)
	next[name] = entry
	if err := d.v3.persistLocked(ctx, next); err != nil {
		return nil, false, err
	}
	if err := d.writeDeclarationStageLocked(ctx, name, nil); err != nil {
		return nil, false, err
	}
	return repaired, true, d.projectApplicationV3Locked(legacy)
}

// A committed rollover owns changes to its predecessor. The caller has
// refreshed the stage under the descriptor CAS before checking this name.
func (d *applicationDirectory) checkDeclarationJoinEditLocked(name string) error {
	if d.v3 != nil && d.v3.entries[name].LegacyJoin.Commit != "" {
		return errors.New("applications: declaration Keep retirement pending")
	}
	return nil
}

func (d *applicationDirectory) declarationRetirementUnreservedLocked(ctx context.Context, name string) error {
	marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
	if err != nil {
		return err
	}
	mark := marks[name]
	if mark.Removing || mark.Agent != nil && mark.Agent.UpdateReservation != "" {
		return errors.New("applications: the declaration predecessor has a reserved operation")
	}
	return nil
}

func (d *applicationDirectory) keepDeclarationLegacyLocked(ctx context.Context, name, program, question string, proof *declarationJoinProof) bool {
	programKey := identity.ProgramKey(program)
	if question == "" {
		return false
	}
	err := d.withRegistrationLegacyEditLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		entry := d.v3.entries[name]
		if file := d.v3.files[name]; entry.State == "enabled" && entry.OwnKeep.Question == question && entry.OwnKeep.CommittedRevision == entry.Revision &&
			applicationRegistrationPrograms(file.Source.Program, program, file.Source.FileKey, programKey) {
			return nil
		}
		file := d.v3.files[name]
		join := entry.LegacyJoin
		old, exists := legacy[name]
		if join.Predecessor == "" || entry.State != "pending" || entry.Source != "self" ||
			entry.Question != question || !applicationRegistrationPrograms(file.Source.Program, program, file.Source.FileKey, programKey) {
			return errors.New("applications: stale declaration Keep")
		}
		if !exists || proof == nil || proof.predecessor != join.Predecessor || !proof.matches(ctx, old, entry.FileHash) {
			return errors.New("applications: declaration predecessor changed")
		}
		if err := d.declarationRetirementUnreservedLocked(ctx, name); err != nil {
			return err
		}
		after, err := retireDeclarationLegacy(legacy, name)
		if err != nil {
			return err
		}
		if join.Commit == "" {
			join.Commit, err = applicationToken()
			if err != nil {
				return err
			}
		}
		// A verified retry keeps the original authorized revision. The
		// unrelated legacy records may have legitimately changed before
		// the descriptor CAS, so record the current exact postimage.
		join.Descriptor = applicationV3Hash(after)
		if join != entry.LegacyJoin {
			entry.LegacyJoin = join
			if err := d.persistDeclarationStageEntryLocked(ctx, name, entry); err != nil {
				return err
			}
		}
		delete(legacy, name)
		return nil
	}, nil, false, true)
	if err != nil {
		return false
	}
	if err := d.withRegistrationStorageLocked(ctx, d.projectApplicationV3Locked); err != nil {
		return false
	}
	entry := d.v3.entries[name]
	if entry.State != "enabled" || entry.OwnKeep.Question != question || entry.OwnKeep.CommittedRevision != entry.Revision {
		return false
	}
	return true
}

// declarationStageNames lists, sorted, the names whose declaration still
// joins a legacy entry: stages a 0.9.0 runtime began. No new join starts.
func (d *applicationDirectory) declarationStageNames() []string {
	if d.v3 == nil {
		return nil
	}
	var names []string
	for name, e := range d.v3.entries {
		if e.LegacyJoin.Predecessor != "" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
