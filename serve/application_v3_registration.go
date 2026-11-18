package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	asks "github.com/openabstractions/abstraction-asks/go"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
	store "github.com/openabstractions/abstraction-cas/go/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Private receiving shape; the reviewed @3 wire adapter remains a later join.
type applicationV3RegistrationChange struct {
	wire.ApplicationChange
	Revision             string
	messageReserved      bool
	installerExpectation string
}

func applicationV3Change(outcome wire.ApplicationOutcome, reason string) applicationV3RegistrationChange {
	return applicationV3RegistrationChange{ApplicationChange: appChange(outcome, reason)}
}

const applicationV3ManifestFileLimit = 512 << 10
const applicationV3LegacyIndexLimit = 64 << 10
const applicationV3IndexLimit = registrationIndexLimit

// The index is the publication point. Manifest files are immutable, selected
// by a random revision and checked against their exact encoded digest. An
// interrupted pre-publication file has no authority and can be reclaimed later.
type applicationV3Registration struct {
	Revision     string                `json:"revision"`
	FileRevision string                `json:"file_revision"`
	FileHash     string                `json:"file_hash"`
	Source       string                `json:"source"`
	State        string                `json:"state"`
	Question     string                `json:"question,omitempty"`
	KeepReceipt  installerKeepReceipt  `json:"keep_receipt,omitzero"`
	KeepIdentity string                `json:"keep_identity,omitempty"`
	KeepPending  installerKeepPending  `json:"keep_pending,omitzero"`
	OwnKeep      ownRegistrationKeep   `json:"own_keep,omitzero"`
	LegacyJoin   declarationLegacyJoin `json:"-"` // adjacent staging projection only
}

type applicationV3Source struct {
	Program     string         `json:"program"`
	FileKey     string         `json:"file_key"`
	Code        identity.Code  `json:"code"`
	Proof       identity.Proof `json:"proof"`
	ImageSHA256 string         `json:"image_sha256,omitempty"`
	MachineCore bool           `json:"machine_core,omitempty"`
}

type applicationV3ManifestFile struct {
	Raw    []byte `json:"raw"`
	Digest string `json:"digest"`
	// Panel is the kept Panel manifest beside Raw, absent when the image
	// declares none (ruling 2026-11-27 panel-declarations, ruling 0).
	Panel    []byte              `json:"panel,omitempty"`
	Source   applicationV3Source `json:"source"`
	Accepted string              `json:"accepted,omitempty"`
	Verified string              `json:"verified,omitempty"`
	// Image and ImageSize pin an unsigned program: the SHA-256 and size of the
	// image the person kept. A signed program carries neither.
	Image     string `json:"image_sha256,omitempty"`
	ImageSize int64  `json:"image_size,omitempty"`
	// continues is the SHA-256 of this image when Rights accepted it as an
	// update of the app the entry names. It is never stored.
	continues string
}

// decode is a private composition seam for the strict manifest owner. It must
// validate the complete closed manifest and canonical bound, and return only
// the safe legacy display projection and canonical digest. A nil owner refuses
// registration and loading; no wire caller supplies this function.
// held is nonnil only for the independently opened native registration read.
// Nil selects retained display/provenance validation and supplies no live proof.
// The callback performs pure checks of captured evidence; it never opens files.
type applicationV3ManifestDecoder func([]byte, string, *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error)

type applicationV3Registrations struct {
	describe    registrationProgramDescriptions
	dir         string
	entries     map[string]applicationV3Registration
	files       map[string]applicationV3ManifestFile
	decode      applicationV3ManifestDecoder
	beforeWrite func(context.Context, map[string]applicationV3Registration) error
	// written runs after every index write attempt (agentAdmissionChanged).
	written func()
	// removed is called, under the directory lock, for each name a
	// committed write no longer holds.
	removed              func(releasedReceiver)
	invalidateInventory  func()
	programs             map[string]registration.Registration
	removals             []registration.RemovalReceipt
	revision             string
	programFiles         map[string]registrationProgramFile
	removalFiles         []registrationProgramFile
	programSources       map[string]applicationV3Source
	programDeclarers     map[string]string
	programCompatibility map[string][]providerFile
	programInputDigests  map[string]string
	// programRulesFrom names, per package program, the earlier programs
	// whose rules a takeover moved to it.
	programRulesFrom map[string][]string
	// programHostBindingsFrom names, per package program, the host binding
	// each provider name had before a takeover moved that name to it.
	programHostBindingsFrom map[string]map[string]string
	// programHostBindingsReplaced names, per program and host name, the
	// bindings an edit replaced whose permits wait for the next complete
	// host reconcile (carryReplacedHosts).
	programHostBindingsReplaced map[string]map[string][]replacedHostBinding
	// persistedHostFiles is hostFilesSnapshot of the state last read;
	// persistedSources and persistedDeclarers are its images and declarers.
	persistedHostFiles map[string]map[string]providerFile
	persistedSources   map[string]applicationV3Source
	persistedDeclarers map[string]string
	// hostStanding reports a host declaration's product standing, as the
	// runtime's providers read it; nil reads none.
	hostStanding           func(providerFile) bool
	programFacetSources    map[string]map[registration.FacetReference]registration.Source
	programFacetDigests    map[string]map[registration.FacetReference]string
	programFacetConditions map[string]map[registration.FacetReference]registrationFacetCondition
	legacyPrograms         map[string]registration.Registration
	legacyProgramFiles     map[string][]registrationProgramFile
	preparedFiles          []registrationProgramFile
	indexRaw               []byte
	// stageRaw and stageInvalid are each roster declaration's join stage
	// bytes and whether they read invalid.
	stageRaw         map[string][]byte
	stageInvalid     map[string]bool
	programApprovals map[string]registrationProgramApproval
	// readStamp is the registrations directory listing a read-only
	// transaction's readLocked observed, or "" when the in-memory state may
	// differ from the files (registry_v3_read_stamp.go).
	readStamp string
	// readRoles is the role projection of the state readStamp names.
	readRoles *applicationRoles
	// note reports each set-aside or restored record; restorePending asks
	// the next read to take back set-aside records; holds are the negative
	// facts set-aside records keep (registry_v3_set_aside.go).
	note           setAsideNote
	restorePending bool
	holds          registryHolds
}

func applicationV3Hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func applicationV3Strict(b []byte, v any) error {
	return retainedStrict(b, v, json.Marshal, errors.New("applications@3: invalid retained encoding"))
}

// retainedStrict decodes a retained record and requires it to be encode's
// canonical encoding. A record that keeps a code signing identity in an
// earlier identity.Code layout is read as its completed form
// (retainedCodeMembers), so a record an earlier release wrote stays readable.
// retainedEarlierLayouts is off only in a test that reads records as a
// runtime without retainedCodeMembers did.
var retainedEarlierLayouts = true

func retainedStrict(b []byte, v any, encode func(any) ([]byte, error), invalid error) error {
	err := retainedExact(b, v, encode, invalid)
	if err == nil {
		return nil
	}
	if !retainedEarlierLayouts {
		return err
	}
	if completed, ok := retainedCodeMembers(b); ok {
		reflect.ValueOf(v).Elem().SetZero()
		if retainedExact(completed, v, encode, invalid) == nil {
			return nil
		}
	}
	return err
}

func retainedExact(b []byte, v any, encode func(any) ([]byte, error), invalid error) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	canonical, err := encode(v)
	if err != nil || !bytes.Equal(b, canonical) {
		return invalid
	}
	return nil
}

func (v applicationV3Source) valid() bool {
	return identity.ValidSubjectProgram(v.Program) && utf8.ValidString(v.Program) && v.FileKey != "" && len(v.FileKey) <= 1024 &&
		(v.signed() || oasetup.ApplicationImageUnsigned(v.Code, v.Proof)) &&
		(v.ImageSHA256 == "" || applicationImageDigest(v.ImageSHA256)) &&
		(!v.MachineCore || v.ImageSHA256 != "")
}

// signed reports a trusted signature captured at registration. Any other
// accepted source is an unsigned program kept by its image pin.
func (v applicationV3Source) signed() bool {
	return v.Code.Trusted && v.Proof == identity.ProofBound
}

// programImage is the file's source as its program record keeps it: an
// unsigned image carries the file's pin, so the program's observation
// compares the image bytes (identity:unpinned otherwise).
func (f applicationV3ManifestFile) programImage() applicationV3Source {
	image := f.Source
	if !image.signed() && image.ImageSHA256 == "" && applicationImageDigest(f.Image) {
		image.ImageSHA256 = f.Image
	}
	return image
}

// valid requires exactly one continuity owner: a trusted signature, or the
// pin of an unsigned image.
func (f applicationV3ManifestFile) valid() bool {
	if !f.Source.valid() {
		return false
	}
	if f.Source.signed() {
		return f.Image == "" && f.ImageSize == 0
	}
	return applicationImageDigest(f.Image) && f.ImageSize > 0
}

// Retained comparisons use captured identity and the existing identity owner's
// missing-key name rule. They perform no filesystem or signature reads under CAS.
// registrationChanged runs registrationsChanged after a registration is
// written or removed, outside the lock.
func (d *applicationDirectory) registrationChanged(ctx context.Context) {
	if d.registrationsChanged != nil {
		d.registrationsChanged(ctx)
	}
}

func applicationRegistrationPrograms(a, b, keyA, keyB string) bool {
	return fileid.SubjectPlace(a).SameSubject(fileid.SubjectPlace(b), func() string { return keyA }, func() string { return keyB })
}

func (v applicationV3Source) sameProgram(other applicationV3Source) bool {
	return applicationRegistrationPrograms(v.Program, other.Program, v.FileKey, other.FileKey)
}

// sameApplicationV3Continuity reports that next keeps old's continuity owner:
// the same trusted signer, or the same unsigned image pin. A signer is its
// subject, issuer and team, as the registry's shipped-image continuity
// compares it (shippedPublisherContinuous).
func sameApplicationV3Continuity(old, next applicationV3ManifestFile) bool {
	if old.Source.signed() || next.Source.signed() {
		a, b := old.Source.Code, next.Source.Code
		return old.Source.signed() && next.Source.signed() && a.Subject == b.Subject && a.Issuer == b.Issuer && a.TeamID == b.TeamID
	}
	return old.Image == next.Image && old.ImageSize == next.ImageSize
}

// documentsWaitQuestion marks an entry whose unsigned program changed the
// documents beside it: the entry waits on its program registration's
// question, across restarts, until the person keeps the program.
const documentsWaitQuestion = "documents-changed:"

func waitsForChangedDocuments(e applicationV3Registration) bool {
	return e.State == "pending" && strings.HasPrefix(e.Question, documentsWaitQuestion)
}

// unsignedDocumentsChanged reports that old and next are the same unsigned
// image with another application or Panel manifest beside it. A Windows
// image carries its documents inside the pinned image.
func unsignedDocumentsChanged(old, next applicationV3ManifestFile) bool {
	return runtime.GOOS != "windows" && !old.Source.signed() && !next.Source.signed() && sameApplicationV3Continuity(old, next) &&
		(!bytes.Equal(old.Raw, next.Raw) || !bytes.Equal(old.Panel, next.Panel))
}

func (s *applicationV3Registrations) filePath(revision string) string {
	return filepath.Join(s.dir, revision+".json")
}

// setupModalityLocked projects only the confirmed signature-covered declaration
// already admitted by the registration owner. It conveys no live signer proof
// or service permission. The caller holds the directory lock and refreshed CAS.
func (s *applicationV3Registrations) setupModalityLocked(name, program, modality string) bool {
	e, exists := s.entries[name]
	f, held := s.files[name]
	if !exists || !held || !e.servesApplication(name) || (e.State != "enabled" && e.State != "disabled") || !f.valid() ||
		!identity.SameSubjectProgram(f.Source.Program, program) {
		return false
	}
	raw, _ := oasetup.ApplicationV3RetainedManifest(f.Raw)
	m, err := registration.DecodeManifest(raw)
	if err != nil || m.Name != name {
		return false
	}
	for _, need := range m.Needs.Models {
		if need.Modality == modality {
			return true
		}
	}
	return false
}

// chooserLocked reports whether app name's confirmed declaration, run by
// program, names a chooser called policy of modality. Only an enabled
// registration counts. Like setupModalityLocked it conveys no live signer
// proof or permission. The caller holds the directory lock and refreshed CAS.
func (s *applicationV3Registrations) chooserLocked(name, program, policy, modality string) bool {
	e, exists := s.entries[name]
	f, held := s.files[name]
	if !exists || !held || !e.servesApplication(name) || e.State != "enabled" || !f.valid() ||
		!identity.SameSubjectProgram(f.Source.Program, program) {
		return false
	}
	raw, _ := oasetup.ApplicationV3RetainedManifest(f.Raw)
	m, err := registration.DecodeManifest(raw)
	if err != nil || m.Name != name || m.Choosers == nil {
		return false
	}
	for _, chooser := range m.Choosers.Entries {
		if chooser.Name == policy && chooser.Modality == modality {
			return true
		}
	}
	return false
}

// readOnceLocked reads the index and every record it names into the state,
// always while descriptors.json's native CAS lock is held. A stored signature
// is provenance. Reading it never grants dispatch authority. A record that
// cannot be read is left out of the state and answered in unreadable; an
// index that cannot be read as a whole is one unreadable "store" record.
func (s *applicationV3Registrations) readOnceLocked(ctx context.Context) ([]registryUnreadable, error) {
	index, err := cas.ReadLimitContext(ctx, filepath.Join(s.dir, "index.json"), applicationV3IndexLimit)
	if err != nil {
		return nil, err
	}
	entries, unreadable, err := s.readProgramIndexTolerant(ctx, index)
	if err == nil && (entries == nil || len(entries) > 64) {
		err = errors.New("applications@3: index capacity")
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		s.entries, s.files = map[string]applicationV3Registration{}, map[string]applicationV3ManifestFile{}
		return []registryUnreadable{{kind: "store", err: err}}, nil
	}
	if s.decode == nil && len(entries) > 0 {
		return nil, errors.New("applications@3: manifest owner unavailable")
	}
	files := map[string]applicationV3ManifestFile{}
	good := map[string]applicationV3Registration{}
	pendingPrograms := []applicationV3Source{}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := entries[name]
		f, err := s.readEntryLocked(ctx, name, entry)
		if err == nil && entry.servesApplication(name) && entry.Source == "self" && (entry.State == "pending" || entry.State == "removing") {
			for _, p := range pendingPrograms {
				if p.sameProgram(f.Source) {
					err = errors.New("applications@3: duplicate pending program")
				}
			}
			if err == nil {
				pendingPrograms = append(pendingPrograms, f.Source)
			}
		}
		if err != nil {
			unreadable = append(unreadable, registryUnreadable{kind: "entry", name: name, entry: entry, err: err})
			continue
		}
		good[name] = entry
		files[name] = f
	}
	s.entries, s.files = good, files
	if len(unreadable) > 0 {
		// Each set-aside entry's own read error is reported; the uncovered
		// projection runs on the next read, without them.
		for _, u := range unreadable {
			if u.kind == "entry" {
				s.entries[u.name] = u.entry
			}
		}
		return unreadable, nil
	}
	name, err := s.projectUncoveredNamedLocked(ctx)
	if err != nil && name != "" {
		s.entries[name] = entries[name]
		return []registryUnreadable{{kind: "entry", name: name, entry: entries[name], err: err}}, nil
	}
	return nil, err
}

// readEntryLocked reads and checks one index entry's manifest file.
func (s *applicationV3Registrations) readEntryLocked(ctx context.Context, name string, entry applicationV3Registration) (applicationV3ManifestFile, error) {
	var f applicationV3ManifestFile
	if !providerName.MatchString(name) || len(entry.Revision) != 48 || len(entry.FileRevision) != 48 || len(entry.FileHash) != 64 ||
		(entry.Source != "self" && entry.Source != "operator" && entry.Source != "installation") ||
		(entry.State != "pending" && entry.State != "enabled" && entry.State != "disabled" && entry.State != "removing") ||
		len(entry.Question) > 1024 || !utf8.ValidString(entry.Question) ||
		entry.State == "pending" && entry.Source != "self" ||
		entry.State != "pending" && entry.State != "removing" && entry.Question != "" || entry.State == "removing" && entry.Question == "" ||
		entry.State == "removing" && entry.Source != "self" && !strings.HasPrefix(entry.Question, messageRemovalQuestion) {
		return f, errors.New("applications@3: invalid index entry")
	}
	if !registryRevisionName(entry.Revision) || !registryRevisionName(entry.FileRevision) {
		return f, errors.New("applications@3: invalid index entry")
	}
	if !entry.KeepPending.valid(entry) || !validInstallerKeepToken(entry.KeepIdentity) || !entry.KeepReceipt.valid(entry) {
		return f, errors.New("applications@3: invalid keep lineage")
	}
	if _, err := hex.DecodeString(entry.FileHash); err != nil {
		return f, err
	}
	if s.decode == nil {
		return f, errors.New("applications@3: manifest owner unavailable")
	}
	b, err := cas.ReadLimitContext(ctx, s.filePath(entry.FileRevision), applicationV3ManifestFileLimit)
	if err != nil {
		return f, err
	}
	if b == nil || applicationV3Hash(b) != entry.FileHash || applicationV3Strict(b, &f) != nil {
		return applicationV3ManifestFile{}, errors.New("applications@3: corrupt manifest file")
	}
	return f, s.validateApplicationV3RetainedFile(name, f)
}

func (s *applicationV3Registrations) validateApplicationV3RetainedFile(name string, f applicationV3ManifestFile) error {
	if s.decode == nil || len(f.Raw) == 0 || len(f.Raw) > manifest.MaxApplicationManifestBytes || !f.valid() || len(f.Digest) != 64 {
		return errors.New("applications@3: corrupt manifest file")
	}
	projection, digest, err := s.decode(f.Raw, f.Source.Program, nil)
	if err != nil || !validApplicationDescriptor(projection) || appservice.ReservedApplicationTitle(projection.Title) || projection.Name != name || projection.Program != f.Source.Program || digest != f.Digest {
		return errors.New("applications@3: invalid retained manifest")
	}
	return nil
}

// The same descriptors CAS excludes all registration readers and writers.
// Readers capture manifest bytes before releasing it. At most 64 published
// files and one interrupted publication candidate may exist, each with its CAS
// lock, plus the index and its lock. Failed cleanup prevents another allocation.
func (s *applicationV3Registrations) reclaimLocked(ctx context.Context, admit registryRepairAdmission) error {
	root, err := fileid.Open(ctx, fileid.Self, s.dir, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return err
	}
	defer root.Close()
	names, err := root.File().Readdirnames(registrationDirectoryEntryLimit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(names) > registrationDirectoryEntryLimit {
		return errors.New("applications@3: retained directory capacity")
	}
	referenced := map[string]bool{"index.json": true, "index.json.lock": true}
	bounds := map[string]int64{"index.json": applicationV3IndexLimit}
	prepared := map[string]registrationProgramFile{}
	for _, e := range s.entries {
		referenced[e.FileRevision+".json"] = true
		referenced[e.FileRevision+".json.lock"] = true
		bounds[e.FileRevision+".json"] = applicationV3ManifestFileLimit
		if prior := e.KeepPending.FileRevision; prior != "" {
			referenced[prior+".json"], referenced[prior+".json.lock"] = true, true
			bounds[prior+".json"] = applicationV3ManifestFileLimit
		}
	}
	for _, f := range s.programFiles {
		referenced[f.Revision+".json"] = true
		referenced[f.Revision+".json.lock"] = true
		bounds[f.Revision+".json"] = registrationRecordFileLimit
	}
	for _, f := range s.removalFiles {
		referenced[f.Revision+".json"] = true
		referenced[f.Revision+".json.lock"] = true
		bounds[f.Revision+".json"] = registrationRecordFileLimit
	}
	for _, files := range s.legacyProgramFiles {
		for _, f := range files {
			referenced[f.Revision+".json"] = true
			referenced[f.Revision+".json.lock"] = true
			bounds[f.Revision+".json"] = f.Bytes
		}
	}
	for _, f := range s.preparedFiles {
		bounds[f.Revision+".json"] = f.Bytes
		prepared[f.Revision+".json"] = f
	}
	orphans := []string{}
	files := 0
	// A file the folder may not hold, or an orphan no reader recognizes, is
	// set aside rather than deleted or refused (registry_v3_set_aside.go).
	aside := map[string]string{}
	// Validate the complete bounded inventory before deleting anything.
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		lock := strings.HasSuffix(name, ".lock")
		base := strings.TrimSuffix(name, ".lock")
		if base != "index.json" {
			revision := strings.TrimSuffix(base, ".json")
			decoded, decodeErr := hex.DecodeString(revision)
			if len(revision) != 48 || len(decoded) != 24 || decodeErr != nil || hex.EncodeToString(decoded) != revision || base != revision+".json" {
				if removeStageLeftover(registryStoreName, s.dir, name) {
					continue
				}
				aside[name] = "applications@3: unexpected retained entry"
				continue
			}
		}
		h, err := root.Beneath(name, fileid.Options{Links: fileid.RefuseLinks, Read: true})
		if err != nil {
			aside[name] = "applications@3: unsafe retained entry: " + err.Error()
			continue
		}
		info, statErr := h.File().Stat()
		limit := int64(registrationRecordFileLimit)
		if observed, ok := bounds[name]; ok {
			limit = observed
		}
		if statErr != nil || h.FileID().IsDir() || h.FileID().Links() != 1 || !info.Mode().IsRegular() || info.Size() > limit || lock && info.Size() != 0 {
			h.Close()
			aside[name] = errors.Join(errors.New("applications@3: unsafe retained entry"), statErr).Error()
			continue
		}
		if !referenced[name] && !lock {
			b, readErr := io.ReadAll(io.LimitReader(h.File(), limit+1))
			var f applicationV3ManifestFile
			if readErr != nil || int64(len(b)) > limit {
				h.Close()
				aside[name] = errors.Join(errors.New("applications@3: unrecognized orphan"), readErr).Error()
				continue
			}
			if allocation, ok := prepared[name]; ok {
				h.Close()
				if int64(len(b)) != allocation.Bytes || applicationV3Hash(b) != allocation.Hash {
					aside[name] = "registrations: interrupted payload changed"
					continue
				}
				orphans = append(orphans, name)
				continue
			}
			if _, _, err := decodeProgramPayload(b); err == nil {
				h.Close()
				orphans = append(orphans, name)
				continue
			}
			if _, err := registration.DecodeRemovalReceipt(b); err == nil {
				h.Close()
				orphans = append(orphans, name)
				continue
			}
			if _, err := decodeLegacyFacetPayload(b); err == nil {
				h.Close()
				orphans = append(orphans, name)
				continue
			}
			if applicationV3Strict(b, &f) != nil || !f.valid() || len(f.Raw) == 0 || len(f.Raw) > manifest.MaxApplicationManifestBytes || len(f.Digest) != 64 {
				h.Close()
				aside[name] = "applications@3: unrecognized orphan"
				continue
			}
			v, digest, decodeErr := s.decode(f.Raw, f.Source.Program, nil)
			if decodeErr != nil || !validApplicationDescriptor(v) || v.Program != f.Source.Program || digest != f.Digest {
				h.Close()
				aside[name] = "applications@3: invalid orphan manifest"
				continue
			}
		}
		if err := h.Close(); err != nil {
			return err
		}
		if base != "index.json" && !lock {
			files++
		}
		if !referenced[name] {
			orphans = append(orphans, name)
		}
	}
	if len(aside)+len(orphans)+len(s.preparedFiles) != 0 {
		if err := admit.check(); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(aside)) {
		if _, err := setAsideItem(setAsideFolder(s.dir), setAsideMeta{Kind: "file", Name: name, Reason: aside[name]}, nil, []string{filepath.Join(s.dir, name)}); err != nil {
			complain(fmt.Sprintf("%s: left %s in place (%s); it could not be set aside: %v", registryStoreName, name, aside[name], err))
			continue
		}
		s.noteSetAside(name, aside[name], false)
	}
	if files > registrationDirectoryPayloadLimit {
		return errors.New("applications@3: retained manifest capacity")
	}
	for _, name := range orphans {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil {
			return err
		}
	}
	return s.clearProgramPreparations(ctx)
}

func (s *applicationV3Registrations) persistLocked(ctx context.Context, entries map[string]applicationV3Registration) error {
	_, err := s.persistWithIndexReceiptLocked(ctx, entries)
	return err
}

// The receipt records success of the exact index replacement. A later
// readback error still belongs to the caller's ordinary transaction result.
func (s *applicationV3Registrations) persistWithIndexReceiptLocked(ctx context.Context, entries map[string]applicationV3Registration) (bool, error) {
	if s.written != nil {
		defer s.written()
	}
	for name := range entries {
		if _, kept := s.entries[name]; !kept && s.holds.names[name] {
			// A set-aside entry the person disabled or is removing keeps
			// its name (registry_v3_set_aside.go).
			return false, errors.New("applications@3: the name belongs to a set-aside entry")
		}
	}
	if s.beforeWrite != nil {
		if err := s.beforeWrite(ctx, entries); err != nil {
			return false, err
		}
	}
	var removed []releasedReceiver
	for name := range s.entries {
		if _, kept := entries[name]; !kept {
			removed = append(removed, releasedReceiver{ctx: context.WithoutCancel(ctx), name: name, program: s.files[name].Source.Program})
		}
	}
	defer func() {
		if s.removed != nil && len(removed) != 0 && s.entries != nil {
			for _, r := range removed {
				if _, back := s.entries[r.name]; !back {
					s.removed(r)
				}
			}
		}
	}()
	restoreReplaced := s.recordReplacedHostBindings(ctx)
	written := false
	defer func() {
		if !written {
			restoreReplaced()
		}
	}()
	indexEntries := entriesWithoutDeclarationStages(entries)
	b, err := s.encodeProgramIndex(ctx, indexEntries)
	if err != nil || len(b) > applicationV3IndexLimit {
		return false, errors.New("applications@3: index capacity")
	}
	index := filepath.Join(s.dir, "index.json")
	base, err := cas.ReadLimitContext(ctx, index, applicationV3IndexLimit)
	if err != nil {
		return false, err
	}
	// AF binds offer retirement to this authoritative index replacement.
	// Use the encoded index because application edits can also move an epoch.
	retirement, err := s.retireProviderOffers(ctx, base, b)
	if err != nil {
		return false, errors.Join(err, retirement.restoreKnownFailure(index, base))
	}
	if err := s.writeProgramIndex(ctx, index, store.Value{Data: base}, b); err != nil {
		return false, errors.Join(err, retirement.restoreKnownFailure(index, base))
	}
	written = true
	if _, err := s.readProgramIndex(ctx, b); err != nil {
		return true, err
	}
	for name, entry := range entries {
		if entry.LegacyJoin.Predecessor != "" {
			indexEntries[name] = entry
		}
	}
	s.entries = indexEntries
	return true, nil
}

func decodeLegacyApplications(b []byte) (map[string]wire.ApplicationDescriptor, error) {
	v := map[string]wire.ApplicationDescriptor{}
	if b != nil && json.Unmarshal(b, &v) != nil || v == nil || len(v) > 64 {
		return nil, errors.New("applications: invalid descriptors")
	}
	for name, descriptor := range v {
		if name != descriptor.Name || !validApplicationDescriptor(descriptor) {
			return nil, errors.New("applications: invalid descriptor")
		}
	}
	return v, nil
}

// withRegistrationDescriptorLocked is the existing descriptor CAS owner for
// Registry edits and its adjacent offers record. The caller holds d.mu.
func (d *applicationDirectory) withRegistrationDescriptorLocked(ctx context.Context, edit func([]byte) ([]byte, error)) error {
	return cas.ChangeLimitContext(ctx, filepath.Join(d.dir, "descriptors.json"), 600<<10, edit)
}

// withRegistrationStorageLocked reuses the legacy descriptor CAS lock. Policy,
// questions, signature verification and mediation callbacks run outside it.
func (d *applicationDirectory) withRegistrationStorageLocked(ctx context.Context, edit func(map[string]wire.ApplicationDescriptor) error) error {
	return d.withRegistrationRoleFactsLocked(ctx, edit, nil, false)
}

// Read-only owner callbacks retain an unchanged complete projection while
// refreshing it, so concurrent requests do not manufacture metadata outages.
func (d *applicationDirectory) withRegistrationReadLocked(ctx context.Context, read func(map[string]wire.ApplicationDescriptor) error) error {
	return d.withRegistrationRoleFactsLocked(ctx, read, nil, true)
}

// withRegistrationMessageFactsLocked publishes prepared messaging facts only
// against the same exact registration/enrollment inputs under the existing CAS.
func (d *applicationDirectory) withRegistrationMessageFactsLocked(ctx context.Context, edit func(map[string]wire.ApplicationDescriptor) error, messaging *messagePartyFacts) error {
	return d.withRegistrationRoleFactsLocked(ctx, edit, messaging, true)
}

func (d *applicationDirectory) withRegistrationRoleFactsLocked(ctx context.Context, edit func(map[string]wire.ApplicationDescriptor) error, messaging *messagePartyFacts, readOnly bool) error {
	if d.pendingEnds != nil {
		if err := d.finishRefusalsLocked(ctx, d.pendingEnds); err != nil {
			return err
		}
	}
	return d.withRegistrationLegacyEditLocked(ctx, edit, messaging, readOnly, false)
}

// rewriteLegacy is used only by the conditional activation owner. The same
// descriptor CAS serializes its journal and the existing enrollment writers.
func (d *applicationDirectory) withRegistrationLegacyEditLocked(ctx context.Context, edit func(map[string]wire.ApplicationDescriptor) error, messaging *messagePartyFacts, readOnly, rewriteLegacy bool) error {
	return d.withRegistrationAtBaseLocked(ctx, edit, messaging, readOnly, rewriteLegacy, nil)
}

func (d *applicationDirectory) withRegistrationAtBaseLocked(ctx context.Context, edit func(map[string]wire.ApplicationDescriptor) error, messaging *messagePartyFacts, readOnly, rewriteLegacy bool, expected *store.Value) error {
	provider := d.hostBindingOwner.Load()
	var finishRepair func()
	admitRepair := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if finishRepair == nil {
			finishRepair = provider.reserveStartupHostMutation()
			if finishRepair == nil {
				return errHostAdoptionActive
			}
			d.invalidateOfferViewLocked()
		}
		return ctx.Err()
	}
	defer func() {
		if finishRepair != nil {
			finishRepair()
		}
	}()
	if !readOnly || rewriteLegacy {
		if err := admitRepair(); err != nil {
			return err
		}
		provider.recordDirectHostWrite(ctx)
		// The write withdrew the host binding view. Once it ends, committed
		// or not, the view is read and published again.
		defer provider.republishHostBindings()
		// A writing transaction, committed or not, can alter an agent
		// admission; the bump lands inside the caller's directory lock.
		defer d.agentAdmissionChanged()
	}
	// Invalidate before a read or mutation can discover a different kept state.
	// A failed transaction never leaves an old allow-looking projection.
	prior := d.roles.Load()
	var peers *messagePeerFacts
	if prior != nil {
		peers = prior.messagePeers
	}
	if !readOnly || prior == nil || prior.messaging == nil || prior.messaging.current(ctx) != nil {
		d.roles.Store(nil)
		prior = nil
	}
	var roles *applicationRoles
	var changedLegacy map[string]wire.ApplicationDescriptor
	var advancedJoins []string
	// reused is a read-only transaction whose registrations directory still
	// lists what the in-memory state was read from (refreshLocked).
	reused := false
	err := d.withRegistrationDescriptorLocked(ctx, func(b []byte) ([]byte, error) {
		// Removal selected the program from the previous snapshot. Check
		// that snapshot under the descriptor CAS before ending enrollment
		// or adopting a different writer's bytes as the new base.
		if expected != nil && ((b == nil) != (expected.Data == nil) || !bytes.Equal(b, expected.Data)) {
			return nil, cas.ErrMoved
		}
		original := b
		// An unreadable descriptor is set aside, and a descriptor an
		// applications@3 entry replaced too; the rest serve
		// (applications_set_aside.go).
		legacy, repaired, _, err := d.repairLegacyDescriptors(b, admitRepair)
		if err != nil {
			return nil, err
		}
		b = repaired
		if d.v3 != nil {
			if readOnly {
				reused, err = d.v3.refreshLocked(ctx, admitRepair)
			} else {
				err = d.v3.readLocked(ctx, nil)
			}
			if err != nil {
				return nil, err
			}
			b, advancedJoins, err = d.advanceDeclarationJoinsLocked(ctx, legacy, original, b, admitRepair)
			if err != nil {
				return nil, err
			}
			if len(advancedJoins) != 0 {
				reused = false
			}
			collided := false
			for _, name := range slices.Sorted(maps.Keys(d.v3.entries)) {
				if !d.v3.entries[name].servesApplication(name) {
					continue
				}
				if raw, exists := legacy[name]; exists {
					if err := admitRepair(); err != nil {
						return nil, err
					}
					one, _ := json.Marshal(map[string]wire.ApplicationDescriptor{name: raw})
					if err := d.setAsideDescriptors("descriptor-replaced", name, one, "applications@3: an applications@3 entry has its name"); err != nil {
						return nil, err
					}
					delete(legacy, name)
					collided = true
				}
			}
			if collided {
				if b, err = json.Marshal(legacy); err != nil {
					return nil, err
				}
			}
			if len(legacy)+len(d.v3.entries)-d.overlappingLegacyRows(legacy) > 64 {
				return nil, errors.New("applications@3: shared capacity")
			}
		} else {
			b, err := cas.ReadLimitContext(ctx, filepath.Join(filepath.Dir(d.dir), "applications-v3", "registrations", "index.json"), applicationV3IndexLimit)
			if err != nil {
				return nil, err
			}
			if b != nil {
				return nil, errors.New("applications@3: manifest owner unavailable")
			}
		}
		beforeLegacy := maps.Clone(legacy)
		if err := edit(legacy); err != nil {
			return nil, err
		}
		if rewriteLegacy {
			marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return nil, err
			}
			for name, m := range marks {
				if m.Agent != nil && m.Agent.UpdateReservation != "" && !reflect.DeepEqual(beforeLegacy[name], legacy[name]) {
					return nil, errors.New("applications: connection update reserved")
				}
			}
		}
		if rewriteLegacy {
			b, err = json.Marshal(legacy)
			if err != nil {
				return nil, err
			}
			changedLegacy = maps.Clone(legacy)
		}
		if d.v3 != nil && d.roleDecode != nil {
			if reused && d.v3.readRoles != nil {
				roles = &applicationRoles{hosts: d.v3.readRoles.hosts}
			} else {
				roles, err = d.projectRolesLocked()
				if err != nil {
					return nil, err
				}
				if readOnly && d.v3.readStamp != "" {
					d.v3.readRoles = &applicationRoles{hosts: roles.hosts}
				}
			}
		}
		if messaging != nil {
			if roles == nil {
				return nil, errors.New("applications: messaging role owner unavailable")
			}
			if err := messaging.current(ctx); err != nil {
				return nil, err
			}
			roles.messaging = messaging
		}
		d.base = store.Value{Data: bytes.Clone(b)}
		return b, nil
	})
	if err == nil {
		if rewriteLegacy {
			if err = d.projectRegistrationsLocked(changedLegacy); err != nil {
				d.roles.Store(nil)
				return err
			}
		}
		if len(advancedJoins) != 0 {
			d.agentAdmissionChanged()
			for _, name := range advancedJoins {
				d.generations[name]++
			}
			d.notifyLocked()
		}
		if prior != nil && roles != nil && slices.Equal(prior.hosts, roles.hosts) && prior.messaging.current(ctx) == nil && (messaging == nil || prior.messaging.same(messaging)) {
			d.publishRoles(prior, peers)
		} else {
			d.publishRoles(roles, peers)
		}
	} else {
		d.roles.Store(nil)
		if d.v3 != nil {
			d.v3.readStamp, d.v3.readRoles = "", nil
		}
	}
	return err
}

// applicationRoles is an immutable, at-most-64-entry read index of the kept
// manifest truth. Nil is unknown; a successful empty directory has an empty list.
type applicationRoles struct {
	hosts        []asks.DeclaredHost
	messaging    *messagePartyFacts
	messagePeers *messagePeerFacts
}

// Registration owns hosts/messaging; pairing owns the independent peer metadata.
// Retain a concurrent pairing publication when rebuilding registration facts.
func (d *applicationDirectory) publishRoles(roles *applicationRoles, peers *messagePeerFacts) {
	if roles != nil && roles.messaging != nil {
		d.agentClass.Store(roles.messaging)
	}
	for {
		current := d.roles.Load()
		if current != nil {
			peers = current.messagePeers
		}
		next := roles
		if roles != nil && roles.messagePeers != peers {
			copy := *roles
			copy.messagePeers = peers
			next = &copy
		}
		if d.roles.CompareAndSwap(current, next) {
			return
		}
	}
}

func (d *applicationDirectory) projectRolesLocked() (*applicationRoles, error) {
	if d.v3 == nil || d.roleDecode == nil {
		return nil, nil
	}
	roles := &applicationRoles{}
	for name, f := range d.v3.files {
		if !d.v3.entries[name].servesApplication(name) {
			continue
		}
		host, err := d.roleDecode(f.Raw, f.Source.Program)
		if err != nil {
			return nil, err
		}
		if host {
			roles.hosts = append(roles.hosts, asks.DeclaredHost{Program: f.Source.Program, FileKey: f.Source.FileKey})
		}
	}
	return roles, nil
}

func (d *applicationDirectory) refreshRoles(ctx context.Context) (err error) {
	// The caller's context ending says nothing of the facts, so the
	// published roles stay for the next caller.
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
			return
		}
		if err != nil {
			d.roles.Store(nil)
		}
	}()
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	return d.withRegistrationReadLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		if d.v3 == nil {
			return errors.New("applications@3: role owner unavailable")
		}
		return d.projectApplicationV3Locked(legacy)
	})
}

func nativeRegistrationPath(state string) string {
	return filepath.Join(state, "applications-v3", "registrations")
}

// attachApplicationV3 installs the strict private decoder before serving. The
// runtime route join supplies it; its absence keeps this family unavailable.
func (d *applicationDirectory) attachApplicationV3(ctx context.Context, decode applicationV3ManifestDecoder) error {
	if decode == nil {
		return errors.New("applications@3: manifest owner unavailable")
	}
	attached := false
	defer func() {
		if attached {
			d.readAgentHostVerdicts(ctx)
		}
		if attached && d.v3Attached != nil {
			d.v3Attached(ctx)
		}
	}()
	d.connections.open(filepath.Join(d.dir, appConnectionsFile))
	if !d.lock(ctx) {
		return ctx.Err()
	}
	defer d.unlock()
	s := &applicationV3Registrations{dir: nativeRegistrationPath(filepath.Dir(d.dir)), decode: decode,
		written: func() { d.agentAdmissionChanged(); d.connections.wake() }, invalidateInventory: d.invalidateInventoryRegistry}
	s.beforeWrite = func(ctx context.Context, next map[string]applicationV3Registration) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		for name, m := range marks {
			if m.Agent != nil && m.Agent.UpdateReservation != "" && !reflect.DeepEqual(s.entries[name], next[name]) {
				return errors.New("applications: connection update reserved")
			}
		}
		return nil
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	s.note, s.restorePending = d.setAside.note, true
	healStageLeftovers(registryStoreName, s.dir, setAsideFolder(s.dir))
	s.loadHoldsLocked()
	s.removed = func(r releasedReceiver) { d.releasedNames = append(d.releasedNames, r) }
	d.v3 = s
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		if err := d.registerWaitingApplicationsV3Locked(ctx); err != nil {
			return err
		}
		return d.projectApplicationV3Locked(legacy)
	})
	if err != nil {
		d.v3 = nil
	}
	attached = err == nil
	return err
}

// registerWaitingApplicationsV3Locked repairs the entries an earlier version
// left waiting for the person's Keep: each one an app registered itself,
// signed or unsigned, becomes registered with the image it pinned, with its rules unchanged, and its open question is
// retired when the asks service starts (retireKeepQuestions). A declaration
// joining a legacy entry keeps its own stage. The repair writes no rule.
func (d *applicationDirectory) registerWaitingApplicationsV3Locked(ctx context.Context) error {
	next := maps.Clone(d.v3.entries)
	var names []string
	for name, e := range next {
		if e.State != "pending" || e.Source != "self" || !e.servesApplication(name) || waitsForChangedDocuments(e) {
			continue
		}
		if e.Question != "" {
			d.keepRetired = append(d.keepRetired, e.Question)
		}
		if e.KeepIdentity == "" {
			e.KeepIdentity = e.FileRevision
		}
		e.State, e.Question = "enabled", ""
		key := identity.NormalizeSubjectProgram(d.v3.files[name].Source.Program)
		if d.v3.programFacetConditions[key][registration.FacetReference{Kind: registration.FacetKindApplication, Name: name}].Disabled {
			// The app the person turned off stays off.
			e.State = "disabled"
		}
		next[name] = e
		names = append(names, name)
		d.noteWaitedAtOpen(name)
	}
	if len(names) == 0 {
		return nil
	}
	if err := d.v3.persistLocked(ctx, next); err != nil {
		return err
	}
	slices.Sort(names)
	log.Printf("applications@3: registered %s, which waited for a Keep before 0.9.1", strings.Join(names, ", "))
	return nil
}

func (d *applicationDirectory) projectApplicationV3Locked(legacy map[string]wire.ApplicationDescriptor) error {
	next := maps.Clone(legacy)
	for name, f := range d.v3.files {
		if !d.v3.entries[name].servesApplication(name) {
			continue
		}
		v, _, err := d.v3.decode(f.Raw, f.Source.Program, nil)
		if err != nil {
			return err
		}
		// Activation through @2 is explicitly fenced; these are display values.
		v.Activation = nil
		v.StartGuidance = ""
		next[name] = v
	}
	d.descriptors = next
	return nil
}

// registerApplicationV3 independently opens the native source. No request
// frame supplies a trusted manifest, publisher, provenance or file key. An
// unsigned image registers only over its own connection, pinned by its held
// SHA-256 and size, and stays pending until the person keeps it.
func (d *applicationDirectory) registerApplicationV3(ctx context.Context, subject rights.Subject, peer fileid.Peer, program, expected string) applicationV3RegistrationChange {
	out, connect := d.registerApplicationV3Held(ctx, subject, peer, program, expected)
	if connect != nil {
		// The person's Connect click in the Panel is the Keep when this image
		// is the one it installed (application_connect_expectation.go). An
		// unchanged re-registration of a waiting entry matches the same way.
		// It runs once the registration's hold on the image is released.
		connect()
	}
	return out
}

// registerApplicationV3Held is registerApplicationV3 under the hold on the
// program's image. connect, when not nil, matches an applied own
// registration against the Panel's Connect click.
func (d *applicationDirectory) registerApplicationV3Held(ctx context.Context, subject rights.Subject, peer fileid.Peer, program, expected string) (applicationV3RegistrationChange, func()) {
	return d.registerApplicationV3Checked(ctx, subject, peer, program, expected, nil)
}

// registerApplicationV3Checked is registerApplicationV3Held. When pending is
// set, the registration applies a request held while its name waited for the
// person: the image read again must be the one that request proved, with the
// same manifest digest and name, by the same caller and source.
func (d *applicationDirectory) registerApplicationV3Checked(ctx context.Context, subject rights.Subject, peer fileid.Peer, program, expected string, pending *pendingNameRegistration) (applicationV3RegistrationChange, func()) {
	if d.v3 == nil {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "manifest_owner"), nil
	}
	held, err := oasetup.OpenSignedApplicationManifest(ctx, peer, program)
	if err != nil && ctx.Err() != nil {
		// A read the caller stopped waiting for has no answer: the image is
		// not known, so it is unavailable and nothing is granted.
		slog.WarnContext(context.WithoutCancel(ctx), "applications: "+program+"'s image could not be read before its caller stopped waiting; it registers at the next try", "cause", err)
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "image_unread"), nil
	}
	if err != nil {
		if errors.Is(err, oasetup.ErrImageUntrusted) {
			d.noteRegistrationRefused("", "", identity.NormalizeSubjectProgram(program), errImageWithoutTrustedSignature)
		}
		return applicationV3Change(wire.ApplicationOutcomeForbidden, registrationImageRefusal(ctx, program, err)), nil
	}
	defer held.Close()
	program = identity.NormalizeSubjectProgram(applicationV3HeldProgram(held))
	if !oasetup.HeldSigned(held) && (!oasetup.ApplicationImageUnsigned(held.Code, held.Proof) || !applicationImageDigest(held.ImageSHA256) || held.ImageSize <= 0) {
		d.noteRegistrationRefused("", "", program, errImageWithoutTrustedSignature)
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "signed_source"), nil
	}
	if identity.ScriptHostProgram(program, held.Code) {
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "script_host"), nil
	}
	v, digest, err := d.v3.decode(held.Bytes, program, held)
	if errors.Is(err, errManifestRequestLooser) {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "manifest:request:looser"), nil
	}
	if err != nil || len(held.Bytes) > manifest.MaxApplicationManifestBytes || len(digest) != 64 || !validApplicationDescriptor(v) || v.Program != program {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "manifest"), nil
	}
	// A protected name registers only from an image this runtime trusts,
	// wherever it lies, and no question is shown for it otherwise.
	if err := d.protectedNameAdmits(ctx, held, program, v.Name); err != nil {
		d.noteRegistrationRefused(v.Name, v.Title, program, err)
		return applicationV3Change(protectedNameRefusal(err)), nil
	}
	// OA's shared gateway image serves many apps and registers as none.
	if gateway, refused := d.sharedGatewayImage(ctx, program, applicationV3HeldKey(held), held.Code, held.Proof); refused {
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "signed_source"), nil
	} else if gateway {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "shared_gateway"), nil
	}
	own := oasetup.SamePrograms(subject.Program, program)
	if pending != nil && (own != (pending.via == "self") || !pending.sameImage(held, v.Name, digest)) {
		slog.Info("applications: the held registration was dropped: the program's image, manifest or name changed", "app", pending.name, "program", program)
		return applicationV3Change(wire.ApplicationOutcomeConflict, "changed"), nil
	}
	action, source := ActionApplicationRegisterSelf, "self"
	if !own {
		action, source = ActionApplicationManage, "operator"
		if d.operator == nil || !d.operator(subject.Program) {
			return applicationV3Change(wire.ApplicationOutcomeForbidden, "source"), nil
		}
		if !oasetup.HeldSigned(held) && expected == "" {
			// The person keeps an unsigned program that registered itself.
			// An operator only re-pins an entry the person kept, by its
			// revision (applicationV3Repin).
			return applicationV3Change(wire.ApplicationOutcomeForbidden, "unsigned_source"), nil
		}
	}
	if out := d.authorized(ctx, subject, action, "account"); out != wire.ApplicationOutcomeApplied {
		return applicationV3Change(out, ""), nil
	}
	if held.Recheck(ctx) != nil {
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "signed_source"), nil
	}
	if _, err := oasetup.ParseApplicationPanel(held.Panel, v.Name, held.Bytes); err != nil {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "panel"), nil
	}
	f := applicationV3ManifestFile{Raw: bytes.Clone(held.Bytes), Panel: bytes.Clone(held.Panel), Digest: digest, Source: applicationV3Source{Program: program, FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}, Accepted: registrationTime(d.now()), Verified: registrationTime(d.now())}
	if !oasetup.HeldSigned(held) {
		f.Image, f.ImageSize = held.ImageSHA256, held.ImageSize
	}
	if !f.valid() {
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "signed_source"), nil
	}
	if d.removedBeforeName(ctx, v.Name, v.Title, f) {
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "removed"), nil
	}
	live, _ := peer.(*identity.Peer)
	connectAnswered, connectTitle := "", ""
	if d.receiveGrant != nil {
		// The operator path checks the registered program's name the same
		// way; the question names that program, not the operator.
		named, publisher := subject, requesterPublisher(live)
		if source != "self" {
			named, publisher = rights.Subject{Account: subject.Account, Program: program}, func() asks.Publisher { return asks.Publisher{} }
		}
		grant := func(ctx context.Context, s rights.Subject, publisher func() asks.Publisher, name string, code identity.Code, proof identity.Proof) (string, string) {
			return d.receiveGrant(ctx, s, publisher, name, code, proof), ""
		}
		if d.receiveGrantAsked != nil {
			grant = d.receiveGrantAsked
		}
		grantCtx := withDeclaredHostCaller(rightspolicy.WithBoundPeer(ctx, live), source == "self")
		if source == "self" {
			// An installed copy registering before discovery's pass takes
			// its name through the same admission.
			if err := d.installedNameForSelf(ctx, v.Name, program); err != nil {
				slog.Warn("applications: an installed integration's registration waits for its name", "app", v.Name, "program", program, "error", err)
				return applicationV3Change(wire.ApplicationOutcomeUnavailable, "name_unread"), nil
			}
			// Only the program's own registration takes the admin answer.
			grantCtx = withAdminConnectPath(grantCtx, held)
			grantCtx = withPlacedCopy(grantCtx, held, d.turnedOff)
		}
		if facts, ok := d.connectFactsFor(ctx, v, program, held.Bytes, digest); ok {
			facts.answered = &connectAnswered
			facts.nameAfter = d.connectAllowed != nil
			connectTitle = facts.title
			grantCtx = withConnectFacts(grantCtx, facts)
		}
		if refusal, question := grant(grantCtx, named, publisher, v.Name, held.Code, held.Proof); refusal != "" {
			if refusal == receiveAsksClosed {
				return applicationV3Change(wire.ApplicationOutcomeUnavailable, refusal), nil
			}
			if refusal == receiveNamePending && pending == nil {
				d.holdNamePending(subject, named, source, question, program, expected, v.Name, digest, f.Source, f.Image, f.ImageSize)
				if held := d.pending.get(program, v.Name); held != nil {
					held.title = connectTitle
				}
			}
			return applicationV3Change(wire.ApplicationOutcomeForbidden, refusal), nil
		}
	}
	if source == "self" {
		f.continues = d.acceptedUpdate(ctx, v.Name, f, held)
	}
	out := d.publishApplicationV3WithJoin(ctx, v, f, source, expected, d.panelForConnect(ctx, live, subject.Program), nil)
	if out.Outcome != wire.ApplicationOutcomeApplied {
		return out, nil
	}
	if pending == nil {
		d.pending.withdraw(program, v.Name)
	}
	if source == "self" {
		d.pending.registered(program)
	}
	name, revision, sha256, fileKey := v.Name, out.Revision, held.ImageSHA256, f.Source.FileKey
	if connectAnswered != "" && d.connectAllowed != nil {
		// The person's Allow on the connect question writes the name and
		// the requests it listed once the held registration applied.
		allowed, question := d.connectAllowed, connectAnswered
		return out, func() { allowed(context.WithoutCancel(ctx), name, revision, question) }
	}
	if applicationV3Repin(source, f) {
		// The installing operator's re-pin of a kept entry to OA's release
		// pin records it as a kept integration (matchInstallerUpdate).
		return out, func() { d.matchInstallerUpdate(ctx, name, program, sha256, out.installerExpectation) }
	}
	if source != "self" {
		return out, nil
	}
	publisher := heldPublisherAddress(f.Source.Program, f.Source.Code, f.Source.Proof)
	adminCtx := withAdminConnectPath(ctx, held)
	return out, func() { d.matchConnect(adminCtx, name, revision, program, sha256, fileKey, publisher) }
}

// publishApplicationV3 receives only the native reader/strict decoder's result.
// Tests use this private seam for inert persistence and crash counterexamples.
func (d *applicationDirectory) publishApplicationV3(ctx context.Context, v wire.ApplicationDescriptor, f applicationV3ManifestFile, source, expected string) applicationV3RegistrationChange {
	return d.publishApplicationV3WithKeep(ctx, v, f, source, expected, false)
}

func (d *applicationDirectory) publishApplicationV3WithKeep(ctx context.Context, v wire.ApplicationDescriptor, f applicationV3ManifestFile, source, expected string, panel bool) applicationV3RegistrationChange {
	return d.publishApplicationV3WithJoin(ctx, v, f, source, expected, panel, nil)
}

func (d *applicationDirectory) publishApplicationV3WithJoin(ctx context.Context, v wire.ApplicationDescriptor, f applicationV3ManifestFile, source, expected string, panel bool, join *declarationJoinProof) applicationV3RegistrationChange {
	out := d.publishApplicationV3Candidate(ctx, v, f, source, expected, panel, join)
	if out.Outcome != wire.ApplicationOutcomeApplied || !out.messageReserved {
		return out
	}
	if err := d.messageBlock(ctx, v.Name); err != nil {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "message_binding")
	}
	if !d.lock(ctx) {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "")
	}
	oldRevision := out.Revision
	expectedFile, _ := json.Marshal(f)
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		entry, ok := d.v3.entries[v.Name]
		if !ok || entry.Revision != oldRevision || entry.State != "removing" || (entry.Question != messageRemovalQuestion+expected && !(panel && expected == oldRevision && entry.KeepPending.FileRevision != "")) || !(entry.FileHash == applicationV3Hash(expectedFile) || applicationV3Repin(source, f) && sameApplicationV3Candidate(d.v3.files[v.Name], f)) || entry.Source != applicationV3StoredSource(source, f) {
			return errors.New("applications: message reservation changed")
		}
		pending := entry.KeepPending
		installerExpectation := ""
		if pending.FileRevision != "" {
			d.connects.mu.Lock()
			defer d.connects.mu.Unlock()
			expectation := d.connects.pending[v.Name]
			now := d.clock()
			if !panel || !pending.matches(expectation, f, now) {
				return errors.New("applications: installer expectation changed")
			}
			if _, err := d.v3.readInstallerKeepPredecessor(ctx, pending); err != nil {
				return err
			}
			installerExpectation = expectation.id
			entry.KeepIdentity = pending.Identity
			entry.KeepReceipt = newInstallerKeepReceipt(expectation, now)
			entry.KeepPending = installerKeepPending{}
		}
		if entry.Source == "self" && entry.KeepIdentity == "" {
			// A registered entry starts its own lineage.
			entry.KeepIdentity = entry.FileRevision
		}
		entry.State, entry.Question = "enabled", ""
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		entry.Revision = revision
		next := maps.Clone(d.v3.entries)
		next[v.Name] = entry
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		out.Revision = revision
		out.installerExpectation = installerExpectation
		if pending.FileRevision != "" {
			_ = os.Remove(d.v3.filePath(pending.FileRevision))
		}
		return d.projectApplicationV3Locked(legacy)
	})
	if err == nil {
		d.generations[v.Name]++
		d.notifyLocked()
	}
	d.unlock()
	if err != nil {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "message_binding")
	}
	if d.v3Changed != nil {
		d.v3Changed(v.Name, oldRevision)
	}
	d.registrationChanged(ctx)
	if source == "self" && d.registeredSelf != nil {
		// Registration asks nothing; the person acts on the entry in Apps.
		d.registeredSelf(v.Name)
	}
	out.messageReserved = false
	return out
}

// applicationV3Repin reports an operator's registration of an unsigned image:
// the installing operator re-pinning an entry the person kept to the image it
// installed, such as Setup after an update of an unsigned preview (architect
// ruling 2026-11-10). It names the entry's revision, applies only to an
// enabled entry the app registered itself, and keeps that entry's source and
// state, so the app's own republish of the same image then updates it
// silently (sameApplicationV3Continuity). A stale revision meets conflict and
// changes nothing; a pending or disabled entry, or one an operator
// registered, meets conflict "state".
func applicationV3Repin(source string, f applicationV3ManifestFile) bool {
	return source == "operator" && !f.Source.signed()
}

// applicationV3StoredSource is the source an entry records for a publication:
// the call's source, and for a re-pin the entry's own "self".
func applicationV3StoredSource(source string, f applicationV3ManifestFile) string {
	if applicationV3Repin(source, f) {
		return "self"
	}
	return source
}

func (d *applicationDirectory) publishApplicationV3Candidate(ctx context.Context, v wire.ApplicationDescriptor, f applicationV3ManifestFile, source, expected string, panel bool, join *declarationJoinProof) (out applicationV3RegistrationChange) {
	repin, stored := applicationV3Repin(source, f), applicationV3StoredSource(source, f)
	if !f.valid() || len(f.Raw) == 0 || len(f.Raw) > manifest.MaxApplicationManifestBytes || !validApplicationDescriptor(v) || appservice.ReservedApplicationTitle(v.Title) || (source != "self" && source != "operator") || repin && expected == "" {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "manifest")
	}
	if source == "self" && !catalogueReadable() {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "name")
	}
	if d.v3 == nil || d.v3.decode == nil {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "manifest_owner")
	}
	checked, digest, decodeErr := d.v3.decode(f.Raw, f.Source.Program, nil)
	if decodeErr != nil || checked.Name != v.Name || checked.Program != v.Program || checked.Title != v.Title || digest != f.Digest {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "manifest")
	}
	encoded, err := json.Marshal(f)
	if err != nil || len(encoded) > applicationV3ManifestFileLimit {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "manifest")
	}
	d.readAgentHostVerdictAgain(v.Name, f)
	if !d.lock(ctx) {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "")
	}
	applied, published, obsolete := false, false, ""
	reservedPublish := false
	repinned := false
	allowedImage := ""
	var carried *agentHostCarry
	defer func() {
		d.unlock()
		if carried != nil && d.agentHostCarried != nil {
			d.agentHostCarried(ctx, *carried)
		}
		if allowedImage != "" {
			if err := d.followAllowedImage(ctx, f.Source.Program, allowedImage); err != nil {
				log.Printf("applications: %s's enrollment did not follow its allowed image: %v", v.Name, err)
			}
		}
		if repinned && out.Outcome == wire.ApplicationOutcomeApplied && d.activity != nil {
			shown := d.displayTitleOf(v)
			if shown == "" {
				shown = v.Name
			}
			d.activity("application.repinned", shown+" changed; OpenAbstractions now runs the new file at the same place.",
				map[string]string{"app": v.Name, "program": f.Source.Program, "image": f.Image})
		}
		if published {
			d.registrationChanged(ctx)
			if obsolete != "" && d.v3Changed != nil {
				d.v3Changed(v.Name, obsolete)
			}
			// Registration asks nothing; the person acts on the entry in
			// Apps (AskConfirmation).
			if applied && source == "self" && !reservedPublish && d.registeredSelf != nil {
				d.registeredSelf(v.Name)
			}
		}
	}()
	if d.v3 == nil {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "manifest_owner")
	}
	out = applicationV3Change(wire.ApplicationOutcomeUnavailable, "persistence")
	err = d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		if d.v3.stageInvalid[v.Name] {
			return errors.New("applications: declaration stage unavailable")
		}
		old, exists := d.v3.entries[v.Name]
		repinned = false
		if !exists && d.refuseRemovedLocked(ctx, v.Name, v.Title, f) {
			out = applicationV3Change(wire.ApplicationOutcomeForbidden, "removed")
			return nil
		}
		if exists {
			obsolete = old.Revision
		}
		legacyJoin := declarationLegacyJoin{}
		if predecessor, collision := legacy[v.Name]; collision {
			if join == nil || source != "self" || !f.Source.signed() || !join.matches(ctx, predecessor, applicationV3Hash(encoded)) ||
				exists && old.LegacyJoin.Predecessor != join.predecessor {
				log.Printf("applications@3: legacy name conflict for %s", v.Name)
				out = applicationV3Change(wire.ApplicationOutcomeConflict, "name")
				return nil
			}
			legacyJoin.Predecessor = join.predecessor
		}
		if old.LegacyJoin.Commit != "" || old.LegacyJoin.Predecessor != "" && legacyJoin != old.LegacyJoin {
			out = applicationV3Change(wire.ApplicationOutcomeConflict, "name")
			return nil
		}
		// OA's own tool that OA's installer moved continues its entry
		// (ruling R5.1): the install-move rule proves the old file is gone
		// and the new one has product standing in the running tools folder.
		moved := exists && source == "self" && (d.installMovedSource(d.v3.files[v.Name].Source, f.Source) ||
			integrationTookOver(ctx, v.Name, d.v3.files[v.Name].Source.Program, f.Source.Program))
		sameProgram := exists && (d.v3.files[v.Name].Source.sameProgram(f.Source) || moved)
		// Another program registering an entry's name itself reads
		// conflict "program" whatever the entry's source, state or revision,
		// so the answer tells the caller nothing about the entry. A move to
		// another copy waits for its install-root check and Undo.
		if exists && source == "self" && !sameProgram {
			out = applicationV3Change(wire.ApplicationOutcomeConflict, "program")
			return nil
		}
		if exists && old.State == "removing" {
			resumePinned := panel && repin && expected == old.Revision && old.KeepPending.FileRevision != ""
			if resumePinned && d.clock().UnixNano() >= old.KeepPending.Expires {
				out = applicationV3Change(wire.ApplicationOutcomeConflict, "installer_expectation_expired")
				return nil
			}
			if d.messageBlock != nil && (old.Question == messageRemovalQuestion+expected || resumePinned) && old.Source == stored && (old.FileHash == applicationV3Hash(encoded) || repin && sameApplicationV3Candidate(d.v3.files[v.Name], f)) {
				out = applicationV3Change(wire.ApplicationOutcomeApplied, "")
				out.Revision, out.messageReserved = old.Revision, true
				obsolete = ""
			} else {
				out = applicationV3Change(wire.ApplicationOutcomeConflict, "removing")
			}
			return nil
		}
		if !exists && expected != "" {
			out = applicationV3Change(wire.ApplicationOutcomeUnknown, "")
			return nil
		}
		// Register is create-only. The same program registering its name
		// again from the same source updates it silently, keeping the entry's
		// state, when it carries the recorded signer or unsigned image pin.
		// An unsigned image at the same path re-pins the name with one
		// Activity line. Any other identity
		// at the same path is a different program: conflict, and the entry
		// stays as it is.
		// A program's own registration keeps the state the person chose,
		// whether or not it names the entry's revision.
		current, silent, documentsChanged := expected, false, false
		if exists && (expected == "" || source == "self") && old.Source == source && sameProgram {
			if expected != "" && expected != old.Revision {
				out = applicationV3Change(wire.ApplicationOutcomeConflict, "revision")
				return nil
			}
			repinned = !d.v3.files[v.Name].Source.signed() && !f.Source.signed() && !sameApplicationV3Continuity(d.v3.files[v.Name], f)
			if !repinned && !sameApplicationV3Continuity(d.v3.files[v.Name], f) {
				out = applicationV3Change(wire.ApplicationOutcomeConflict, "identity")
				return nil
			}
			if commandRestrictionsDropped(d.v3.files[v.Name].Raw, f.Raw) {
				// Dropping a starter-only declaration widens who may call
				// that command; the person keeps such a revision.
				out = applicationV3Change(wire.ApplicationOutcomeConflict, "declaration")
				return nil
			}
			current, silent = old.Revision, true
			documentsChanged = unsignedDocumentsChanged(d.v3.files[v.Name], f)
			if (old.State == "enabled" || old.State == "disabled") && sameApplicationV3Candidate(d.v3.files[v.Name], f) {
				// The same image registering again applies without a write: the entry
				// keeps its revision, so enrollments bound to it hold.
				out = applicationV3Change(wire.ApplicationOutcomeApplied, "")
				out.Revision = old.Revision
				carried = d.finishLegacyCarryLocked(ctx, legacy, v.Name, f)
				allowedImage = d.allowedImageUnfollowedLocked(ctx, v.Name, f)
				return nil
			}
			if waitsForChangedDocuments(old) && sameApplicationV3Candidate(d.v3.files[v.Name], f) {
				// The same image registering again while it waits for the
				// person keeps its revision and its one question.
				out = applicationV3Change(wire.ApplicationOutcomeApplied, "")
				out.Revision = old.Revision
				return nil
			}
		}
		if exists && current != old.Revision {
			out = applicationV3Change(wire.ApplicationOutcomeConflict, "revision")
			return nil
		}
		if repin && (old.Source != "self" || old.State != "enabled") {
			out = applicationV3Change(wire.ApplicationOutcomeConflict, "state")
			return nil
		}
		if repin && d.descriptors[v.Name].Title != v.Title {
			// The person kept the app by its title; an image declaring
			// another title is no continuation (as in its review).
			out = applicationV3Change(wire.ApplicationOutcomeConflict, "identity")
			return nil
		}
		if exists && source == "self" && old.Source != "self" {
			out = applicationV3Change(wire.ApplicationOutcomeForbidden, "source")
			return nil
		}
		if !exists && (len(d.v3.entries) >= 64 ||
			legacyJoin.Predecessor == "" && len(legacy)+len(d.v3.entries)-d.overlappingLegacyRows(legacy) >= 64) {
			out = applicationV3Change(wire.ApplicationOutcomeUnavailable, "capacity")
			return nil
		}
		if source == "self" {
			selfBytes, err := cas.ReadLimitContext(ctx, filepath.Join(d.dir, selfRegisteredFile), 600<<10)
			if err != nil {
				return err
			}
			marks := map[string]selfMark{}
			if selfBytes != nil && decodeApplicationSelfMarks(selfBytes, &marks) != nil || marks == nil {
				return errors.New("applications: invalid self registrations")
			}
			for name, e := range d.v3.entries {
				if name != v.Name && e.servesApplication(name) && (e.State == "pending" || e.State == "removing") && d.v3.files[name].Source.sameProgram(f.Source) {
					out = applicationV3Change(wire.ApplicationOutcomeConflict, "unconfirmed")
					return nil
				}
			}
			for name, mark := range marks {
				if descriptor, ok := legacy[name]; ok && mark.pendingOwnership() && applicationRegistrationPrograms(mark.boundProgram(descriptor), f.Source.Program, mark.ProgramKey, f.Source.FileKey) {
					out = applicationV3Change(wire.ApplicationOutcomeConflict, "unconfirmed")
					return nil
				}
			}
		}
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		b, err := json.Marshal(f)
		if err != nil || len(b) > applicationV3ManifestFileLimit {
			return errors.New("applications@3: manifest file capacity")
		}
		// An exact installer migration can retain the same manifest bytes
		// while committing its first Keep receipt.
		if exists && old.Source == stored && old.FileHash == applicationV3Hash(b) {
			out = applicationV3Change(wire.ApplicationOutcomeApplied, "")
			out.Revision = old.Revision
			obsolete = ""
			if err := d.projectApplicationV3Locked(legacy); err != nil {
				return err
			}
			if old.State == "enabled" {
				carried = d.finishLegacyCarryLocked(ctx, legacy, v.Name, f)
			}
			return nil
		}
		if legacyJoin.Predecessor != "" {
			entry := applicationV3Registration{
				Revision: revision, FileRevision: revision, FileHash: applicationV3Hash(b), Source: "self", State: "pending",
			}
			if err := d.writeDeclarationStageLocked(ctx, v.Name, &declarationJoinStage{Entry: entry, Join: legacyJoin, File: f}); err != nil {
				return err
			}
			published = true
			out = applicationV3Change(wire.ApplicationOutcomeApplied, "")
			out.Revision = revision
			return d.projectApplicationV3Locked(legacy)
		}
		if err := d.carryMovedChatsLocked(ctx, v.Name, moved, exists, source, f); err != nil {
			return err
		}
		if err := (store.BoundedFileStore{MaxBytes: applicationV3ManifestFileLimit}).WriteContext(ctx, d.v3.filePath(revision), store.Value{}, b); err != nil {
			return err
		}
		state := "enabled"
		question := ""
		if silent && (old.State == "enabled" || old.State == "disabled") {
			state = old.State
		}
		if silent && waitsForChangedDocuments(old) {
			state, question = "pending", old.Question
		}
		// The installed integration that took over the legacy entry of its
		// name continues it: no message reservation stands between them.
		_, carriedLegacy := legacyEnrollmentFor(ctx, v.Name, f.Source.Program)
		carriedLegacy = (carriedLegacy || integrationNameCarried(ctx, v.Name)) && !exists && source == "self"
		reservedPublish = legacyJoin.Predecessor == "" && d.messageBlock != nil && !sameProgram && !carriedLegacy
		if reservedPublish {
			state, question = "removing", messageRemovalQuestion+expected
		}
		var before movedAgentEntry
		if documentsChanged {
			// The person's Keep of an unsigned program covers its image and
			// both documents: changed documents wait for the person, and
			// the app's permissions stay recorded for that Keep.
			state, question = "pending", documentsWaitQuestion+old.Revision
			log.Printf("applications: %s's unsigned program changed its manifest documents; it waits for the person to keep it", v.Name)
		}
		if silent && !documentsChanged && !waitsForChangedDocuments(old) && (moved || old.State == "enabled") {
			before = d.movedAgentEntryLocked(legacy, v.Name)
			registrationEntryRead(v.Name, &before)
		}
		next := maps.Clone(d.v3.entries)
		entry := applicationV3Registration{Revision: revision, FileRevision: revision, FileHash: applicationV3Hash(b), Source: stored, State: state, Question: question}
		if silent && sameApplicationV3Candidate(d.v3.files[v.Name], f) {
			entry.KeepIdentity = old.KeepIdentity
			entry.KeepReceipt = old.KeepReceipt
		} else if silent && f.continues != "" {
			// Rights accepts this image as the app the person kept. The
			// Keep rests on what identifies and grants; a new title or
			// another word a person reads leaves it as it was.
			entry.KeepIdentity = old.KeepIdentity
		}
		if source == "self" && state == "enabled" && entry.KeepIdentity == "" {
			// A registered entry starts its own lineage.
			entry.KeepIdentity = revision
		}
		next[v.Name] = entry
		previous, previousFile := d.v3.entries, d.v3.files[v.Name]
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		accepted := f.continues
		f.continues = ""
		d.v3.files[v.Name] = f
		if err := d.projectApplicationV3Locked(legacy); err != nil {
			published = true
			return err
		}
		e, ok := legacyEnrollmentFor(ctx, v.Name, f.Source.Program)
		// A registration that saved before its carry did is finished by the
		// next pass: its entry already names the installed program.
		resumed := ok && exists && e.noted && oasetup.SamePrograms(previousFile.Source.Program, f.Source.Program)
		if ok && (exists && !resumed || source != "self" || state != "enabled") {
			log.Printf("applications: %s's legacy enrollment was not carried: registered %v, source %s, state %s", v.Name, exists, source, state)
		}
		if ok && (!exists || resumed) && source == "self" && state == "enabled" {
			if err := takeoverStep("registered"); err != nil {
				return err
			}
			carried = d.restoreLegacyEnrollmentLocked(ctx, legacy, e, f)
		} else if before.ok && moved {
			carried = d.followMovedEnrollmentLocked(ctx, legacy, v.Name, before)
		} else if before.ok || accepted != "" {
			var err error
			if carried, err = d.followUpdatedApp(ctx, legacy, v.Name, before, f.Source.Program, f.Source.FileKey, accepted); err != nil {
				// The old entry returns, so the program's next registration
				// makes the whole change again.
				if back := d.v3.persistLocked(ctx, previous); back != nil {
					published = true
					return errors.Join(err, back)
				}
				d.v3.files[v.Name] = previousFile
				_ = os.Remove(d.v3.filePath(revision))
				return errors.Join(err, d.projectApplicationV3Locked(legacy))
			}
		}
		published = true
		if exists && entry.KeepPending.FileRevision == "" {
			// Publication is durable. A failed cleanup leaves inert unindexed
			// provenance; it cannot restore the old revision's authority.
			_ = os.Remove(d.v3.filePath(old.FileRevision))
		}
		out = applicationV3Change(wire.ApplicationOutcomeApplied, "")
		out.Revision = revision
		out.messageReserved = reservedPublish
		return nil
	})
	if published {
		d.generations[v.Name]++
		d.notifyLocked()
	}
	if err != nil {
		log.Printf("applications: %s's registration was not kept: %v", v.Name, err)
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "persistence")
	}
	applied = out.Outcome == wire.ApplicationOutcomeApplied
	return out
}

func (d *applicationDirectory) applicationV3SelfEntryLocked(name string, e applicationV3Registration) (wire.ApplicationDescriptor, selfMark, bool) {
	f := d.v3.files[name]
	m := newSelfMark(f.Source.Program, asks.Publisher{Subject: f.Source.Code.Subject, Trusted: f.Source.Code.Trusted, Description: f.Source.Code.Description, OriginalName: f.Source.Code.OriginalName})
	m.Question, m.V3Revision, m.ProgramKey = e.Question, e.Revision, f.Source.FileKey
	if strings.HasPrefix(m.Question, messageRemovalQuestion) || strings.HasPrefix(m.Question, documentsWaitQuestion) {
		m.Question = ""
	}
	m.Removing = e.State == "removing"
	view := d.descriptors[name]
	if e.LegacyJoin.Predecessor != "" {
		view.Name, view.Program = name, f.Source.Program
	}
	return view, m, (e.State == "pending" || e.State == "removing") && e.Source == "self"
}

func (d *applicationDirectory) changeApplicationV3QuestionLocked(ctx context.Context, name, program, expected, question, state string) bool {
	programKey := identity.ProgramKey(program)
	changed := false
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		e, ok := d.v3.entries[name]
		if !ok || e.State != "pending" || e.Source != "self" || !applicationRegistrationPrograms(d.v3.files[name].Source.Program, program, d.v3.files[name].Source.FileKey, programKey) || expected != "" && e.Question != expected {
			return nil
		}
		if e.LegacyJoin.Predecessor != "" && (state != "pending" || e.LegacyJoin.Commit != "") {
			return nil
		}
		e.State, e.Question = state, question
		if state == "enabled" && e.KeepIdentity == "" {
			e.KeepIdentity = e.FileRevision
		}
		if state != "pending" {
			revision, err := applicationToken()
			if err != nil {
				return err
			}
			if state == "enabled" && expected != "" {
				e.OwnKeep = ownRegistrationKeep{Question: expected, RequestedRevision: e.Revision, CommittedRevision: revision}
			}
			e.Revision = revision
		}
		next := maps.Clone(d.v3.entries)
		next[name] = e
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		changed = true
		return d.projectApplicationV3Locked(legacy)
	})
	if err != nil {
		return false
	}
	if changed {
		d.generations[name]++
		d.notifyLocked()
	}
	return changed
}

func (d *applicationDirectory) setQuestionForRevision(ctx context.Context, name, program, question, revision string) bool {
	programKey := identity.ProgramKey(program)
	if revision == "" {
		return d.setQuestion(ctx, name, program, question)
	}
	changed := false
	err := d.afterStartupAdoption(ctx, func() error {
		var err error
		changed, err = d.setQuestionForRevisionOnce(ctx, name, programKey, program, question, revision)
		return err
	})
	return err == nil && changed
}

// setQuestionForRevisionOnce is one pass of setQuestionForRevision under the
// directory lock.
func (d *applicationDirectory) setQuestionForRevisionOnce(ctx context.Context, name, programKey, program, question, revision string) (bool, error) {
	if !d.lock(ctx) {
		return false, ctx.Err()
	}
	defer d.unlock()
	changed := false
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		if d.v3 == nil || d.v3.entries[name].Revision == "" {
			marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return err
			}
			v, active := legacy[name]
			m, pending := marks[name]
			if !active || !pending || !m.genericPending() || m.Removing || m.RegistrationRevision != revision || !applicationRegistrationPrograms(m.boundProgram(v), program, m.ProgramKey, programKey) {
				return nil
			}
			m.Question = question
			next := maps.Clone(marks)
			next[name] = m
			d.selfBase = base
			if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
				return err
			}
			changed = true
			return d.projectRegistrationsLocked(legacy)
		}
		e, ok := d.v3.entries[name]
		if !ok || e.Revision != revision || e.State != "pending" || e.Source != "self" || e.LegacyJoin.Commit != "" ||
			!applicationRegistrationPrograms(d.v3.files[name].Source.Program, program, d.v3.files[name].Source.FileKey, programKey) {
			return nil
		}
		e.Question = question
		if e.LegacyJoin.Predecessor != "" {
			if err := d.persistDeclarationStageEntryLocked(ctx, name, e); err != nil {
				return err
			}
			changed = true
			return nil
		}
		next := maps.Clone(d.v3.entries)
		next[name] = e
		if err := d.v3.persistLocked(ctx, next); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// changeApplicationV3Locked requires the current revision and an actual owner
// decision. Its callback fences mediation ownership; it never kills a process.
func (d *applicationDirectory) changeApplicationV3Locked(ctx context.Context, name, revision, program, question, state, removal string, messageReserved bool) bool {
	programKey := identity.ProgramKey(program)
	changed := false
	recorded, indexWritten := false, false
	heldAt := int64(0)
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		e, ok := d.v3.entries[name]
		if !ok || e.Revision != revision || e.State == "removing" && !messageReserved ||
			!e.servesApplication(name) && state != "remove" && state != "remove_person" || e.LegacyJoin.Commit != "" {
			return nil
		}
		if question != "" && (e.State != "pending" || e.Question != question || !applicationRegistrationPrograms(d.v3.files[name].Source.Program, program, d.v3.files[name].Source.FileKey, programKey)) {
			return nil
		}
		person := state == "remove_person"
		if person {
			state = "remove"
			record := d.v3.removalFor(name, removal, d.now())
			record.Install = d.integrationInstallOf(name).Install
			// The removal record comes first, then the app's connection
			// mark goes; endProgramLocked below writes self-registered.json.
			if err := d.clearConnectionMarks(ctx, &record, func(app string, r *connectionRecord) bool {
				if app != name || r.Mark == nil {
					return false
				}
				r.Mark, r.AtMs = nil, 0
				return true
			}); err != nil {
				return err
			}
			recorded = true
			// The person's Turn off holds the app place's identity for Turn
			// on; every other removal drops it.
			heldAt = record.RemovedAt.UnixMilli()
			if err := d.holdEnrollmentPlacesLocked(ctx, name, heldAt, record.Install); err != nil {
				return err
			}
		}
		if state == "remove" && d.connectRules != nil {
			// Revoke while this revision still owns the entry. If the
			// subsequent registry write fails, retrying revocation is safe.
			// The person's removal must stick: without its record the
			// admin entry would connect the app again, so the removal waits.
			// The record comes first, so a revoked app is never reconnected.
			if err := d.declineAdminConnect(ctx, d.v3.files[name].Source.Program); err != nil {
				return err
			}
			if err := d.connectRules.retireAppConnectRules(ctx, name, d.v3.files[name].Source.Program); err != nil {
				return err
			}
		}
		if state == "remove" && d.forgetUpgradeConnect != nil {
			if err := d.forgetUpgradeConnect(ctx, name); err != nil {
				return err
			}
		}
		if state == "remove" {
			if err := d.endProgramLocked(ctx, d.v3.files[name].Source.Program, legacy); err != nil {
				return err
			}
			if !person {
				if err := d.removeEnrollmentPlacesLocked(ctx, name); err != nil {
					return err
				}
			}
		}
		if state == "remove" && e.LegacyJoin.Predecessor != "" {
			if err := d.writeDeclarationStageLocked(ctx, name, nil); err != nil {
				return err
			}
			changed = true
			return d.projectApplicationV3Locked(legacy)
		}
		next := maps.Clone(d.v3.entries)
		if state == "remove" {
			if e.servesApplication(name) {
				if err := d.retireAgentUpdateMemberLocked(ctx, name, legacy); err != nil {
					return err
				}
			}
			delete(next, name)
		} else {
			e.State, e.Question = state, ""
			revision, err := applicationToken()
			if err != nil {
				return err
			}
			e.Revision = revision
			next[name] = e
		}
		written, err := d.v3.persistWithIndexReceiptLocked(ctx, next)
		indexWritten = written
		if err != nil {
			return err
		}
		if state == "remove" && !person {
			if _, err := d.v3.dropRemoval(ctx, name, ""); err != nil {
				log.Printf("applications: stale removal of %s stays: %v", name, err)
			}
		}
		if state == "remove" && !person {
			if err := d.removeEnrollmentPlacesLocked(ctx, name); err != nil {
				log.Printf("applications: enrollment place of removed application %s stays void: %v", name, err)
			}
		}
		if state == "remove" {

			delete(d.v3.files, name)
			_ = os.Remove(d.v3.filePath(e.FileRevision))
		}
		changed = true
		return d.projectApplicationV3Locked(legacy)
	})
	if err != nil {
		// The entry stays when its index write failed, and the person's
		// Remove then keeps no record: the record would refuse the entry's
		// program under every other name.
		if recorded && !indexWritten {
			if _, dropErr := d.v3.dropRemoval(ctx, name, removal); dropErr != nil {
				log.Printf("applications: removal of %s failed and its record stays: %v", name, dropErr)
			}
			if heldAt != 0 {
				if releaseErr := d.releaseHeldEnrollmentPlacesLocked(ctx, name, heldAt); releaseErr != nil {
					log.Printf("applications: removal of %s failed and its enrollment place stays held: %v", name, releaseErr)
				}
			}

		}
		return false
	}
	if changed {
		if state == "remove" {
			// A removed or turned-off app's presences end with it, held
			// ones included: their helpers admit again and learn why.
			ended := false
			for key, l := range d.instances {
				if l.application == name {
					d.recordPresenceEndLocked(l, applicationPresenceWithdrawn)
					d.removeInstanceLocked(key)
					ended = true
				}
			}
			if ended {
				d.expireNativeInboxesLocked()
				d.recheckMessageReceiverLocked(name)
			}
		}
		d.generations[name]++
		d.notifyLocked()
	}
	return changed
}

func (d *applicationDirectory) changeApplicationV3(ctx context.Context, subject rights.Subject, name, revision, state string) applicationV3RegistrationChange {
	if state != "enabled" && state != "disabled" && state != "remove" && state != "remove_person" {
		return applicationV3Change(wire.ApplicationOutcomeInvalid, "state")
	}
	removal := ""
	if state == "remove_person" {
		token, err := applicationToken()
		if err != nil {
			return applicationV3Change(wire.ApplicationOutcomeUnavailable, "")
		}
		removal = token
	}
	remove := state == "remove" || state == "remove_person"
	if out := d.authorized(ctx, subject, ActionApplicationManage, "account"); out != wire.ApplicationOutcomeApplied {
		return applicationV3Change(out, "")
	}
	if d.operator == nil || !d.operator(subject.Program) {
		return applicationV3Change(wire.ApplicationOutcomeForbidden, "source")
	}
	if remove {
		if _, err := d.releaseAllowsBeforeRemoval(ctx, name, func() string {
			if d.v3 == nil {
				return ""
			}
			if e, ok := d.v3.entries[name]; !ok || e.Revision != revision {
				return ""
			}
			return d.v3.files[name].Source.Program
		}); err != nil {
			return applicationV3Change(wire.ApplicationOutcomeUnavailable, "asks")
		}
	}
	messageReserved := false
	if remove && d.messageBlock != nil {
		var err error
		messageReserved, err = d.reserveMessageV3(ctx, name, revision, "", nil)
		if errors.Is(err, errRegistrationChanged) {
			// The caller reads the registration again and removes that one.
			return applicationV3Change(wire.ApplicationOutcomeConflict, "revision_or_persistence")
		}
		if err != nil {
			return applicationV3Change(wire.ApplicationOutcomeUnavailable, "message_binding")
		}
	}
	if remove && d.connectRules != nil {
		var report func() error
		ctx, report = d.connectRules.policy.DeferOnChange(ctx)
		defer func() {
			if err := report(); err != nil && d.connectReport != nil {
				d.connectReport(err)
			}
		}()
	}
	if !d.lock(ctx) {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "")
	}
	changed := false
	defer func() {
		d.unlock()
		if changed && d.v3Changed != nil {
			d.v3Changed(name, revision)
		}
		if changed && state == "remove_person" && d.stopTrees != nil {
			d.stopTrees(name)
		}
		if changed && (state == "remove" || state == "remove_person") {
			// The program's Turn off records leave with its registration.
			d.dropWithdrawnFacetRecords(ctx)
		}
		if changed {
			d.registrationChanged(ctx)
		}
	}()
	if d.v3 == nil {
		return applicationV3Change(wire.ApplicationOutcomeUnavailable, "manifest_owner")
	}
	if d.changeApplicationV3Locked(ctx, name, revision, "", "", state, removal, messageReserved) {
		changed = true
		out := applicationV3Change(wire.ApplicationOutcomeApplied, "")
		if removal != "" {
			out.Revision = removal
			d.connects.drop(name)
			return out
		}
		if entry, ok := d.v3.entries[name]; ok {
			out.Revision = entry.Revision
		}
		return out
	}
	return applicationV3Change(wire.ApplicationOutcomeConflict, "revision_or_persistence")
}

// Revalidation is deliberately a fresh native read. The retained code and file
// identity are compared as provenance; the new held result owns current proof.
func (d *applicationDirectory) revalidateApplicationV3(ctx context.Context, peer fileid.Peer, name, revision string) (*oasetup.HeldApplicationManifest, error) {
	if !d.lock(ctx) {
		return nil, ctx.Err()
	}
	if d.v3 == nil {
		d.unlock()
		return nil, errors.New("applications@3: unavailable")
	}
	e, exists := d.v3.entries[name]
	f := d.v3.files[name]
	d.unlock()
	if !exists || e.Revision != revision || e.State != "enabled" || !e.servesApplication(name) {
		return nil, errors.New("applications@3: stale or disabled")
	}
	held, err := oasetup.OpenSignedApplicationManifest(ctx, peer, f.Source.Program)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, helperBlocked(msg.WakeBlockedHelperMissing, err)
		}
		return nil, err
	}
	if identity.ScriptHostProgram(f.Source.Program, held.Code) {
		held.Close()
		return nil, fmt.Errorf("applications@3: signed source changed")
	}
	if f.Source.signed() {
		if !oasetup.HeldSigned(held) || applicationV3HeldKey(held) != f.Source.FileKey || !bytes.Equal(held.Bytes, f.Raw) || !bytes.Equal(held.Panel, f.Panel) {
			changed := fmt.Errorf("applications@3: signed source changed")
			if lost := signedStandingLost(oasetup.HeldSigned(held), held.Code, f.Source.Code); lost != "" {
				changed = helperBlocked(lost, changed)
			}
			held.Close()
			return nil, changed
		}
	} else {
		// An unsigned program starts as the image it registered with. Its
		// manifest stays the one it registered.
		image, size, err := d.heldPin(ctx, held)
		if err != nil {
			held.Close()
			return nil, err
		}
		same := image == f.Image && size == f.ImageSize
		if !same || !bytes.Equal(held.Bytes, f.Raw) || !bytes.Equal(held.Panel, f.Panel) {
			held.Close()
			return nil, errApplicationV3ImageChanged
		}
		held.Pinned = true
	}
	if err := d.storedProtectedNameBinds(ctx, held, f, name); err != nil {
		held.Close()
		return nil, err
	}
	if !d.lock(ctx) {
		held.Close()
		return nil, ctx.Err()
	}
	current, found := false, ""
	err = d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		e, ok := d.v3.entries[name]
		current = ok && e.Revision == revision && e.State == "enabled" && e.servesApplication(name)
		if ok {
			found = fmt.Sprintf("revision %.12s, state %s", e.Revision, e.State)
		}
		return nil
	})
	d.unlock()
	if err != nil || !current {
		held.Close()
		return nil, fmt.Errorf("applications@3: registration changed during revalidation (asked revision %.12s; held %s): %w", revision, found, errors.Join(err, errApplicationV3RegistrationChanged))
	}
	return held, nil
}

var errApplicationV3RegistrationChanged = errors.New("registration changed")

// signedStandingLost says which standing a signed registration's image lost,
// from the held image's own signature read: no trusted signature, or another
// signer (subject, issuer and team, as sameApplicationV3Continuity compares
// them). Empty means it kept its signer.
func signedStandingLost(signed bool, held, kept identity.Code) msg.WakeBlocked {
	switch {
	case !signed:
		return msg.WakeBlockedHelperUnsigned
	case held.Subject != kept.Subject || held.Issuer != kept.Issuer || held.TeamID != kept.TeamID:
		return msg.WakeBlockedHelperOtherPublisher
	}
	return ""
}

func legacyApplicationRemovalRevision(v wire.ApplicationDescriptor, m selfMark) (string, error) {
	b, err := json.Marshal(struct {
		Descriptor                      wire.ApplicationDescriptor
		Program, Question, Registration string
	}{v, m.boundProgram(v), m.Question, m.RegistrationRevision})
	if err != nil {
		return "", err
	}
	return applicationV3Hash(b), nil
}

func (d *applicationDirectory) readSelfMarksAtDescriptorLocked(ctx context.Context) (map[string]selfMark, store.Value, error) {
	b, err := cas.ReadLimitContext(ctx, filepath.Join(d.dir, selfRegisteredFile), 600<<10)
	if err != nil {
		return nil, store.Value{}, err
	}
	// An entry that cannot be read reads as no mark for its app, and the
	// connection records join by the person's newest act.
	return d.viewMarks(ctx, b).marks, store.Value{Data: b}, nil
}

func (d *applicationDirectory) projectRegistrationsLocked(legacy map[string]wire.ApplicationDescriptor) error {
	if d.v3 != nil {
		return d.projectApplicationV3Locked(legacy)
	}
	d.descriptors = maps.Clone(legacy)
	return nil
}

// removeSelfRegistered consumes only the existing authenticated question owner.
// Both families reserve current metadata under descriptors CAS before Rights.
// An uncertain Rights result retains the reservation for authoritative replay.
func (d *applicationDirectory) removeSelfRegistered(ctx context.Context, name, program, question string, block func() error) error {
	return d.afterStartupAdoption(ctx, func() error { return d.removeSelfRegisteredOnce(ctx, name, program, question, block) })
}

func (d *applicationDirectory) removeSelfRegisteredOnce(ctx context.Context, name, program, question string, block func() error) error {
	programKey := identity.ProgramKey(program)
	if block == nil {
		return errors.New("applications: Rights owner unavailable")
	}
	defer d.settleAgentAdmissionChange(ctx)()
	if _, err := d.releaseAllowsBeforeRemoval(ctx, name, func() string {
		if m, ok := d.unconfirmed[name]; ok && m.Question == question {
			return program
		}
		return ""
	}); err != nil {
		return err
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	kind, intent, obsolete := "", "", ""
	reserved, completed, blocksV3Messages := false, false, false
	legacyTargets := map[string]string{}
	err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		d.unconfirmed, d.selfBase = marks, base
		// A descriptor removed after an authoritative Block can leave its mark if
		// cleanup was interrupted. Its actual retained answer may clean it without
		// reapplying a Block that the person might subsequently have lifted.
		if m, ok := marks[name]; ok && m.Removing && m.Question == question && applicationRegistrationPrograms(m.Program, program, m.ProgramKey, programKey) {
			if _, active := legacy[name]; !active {
				next := maps.Clone(marks)
				delete(next, name)
				if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
					return err
				}
				completed = true
				return d.projectRegistrationsLocked(legacy)
			}
		}
		if d.v3 != nil {
			if e, exists := d.v3.entries[name]; exists {
				blocksV3Messages = e.servesApplication(name)
				if err := d.checkDeclarationJoinEditLocked(name); err != nil {
					return err
				}
				kind = "v3"
				if e.Source != "self" || (e.State != "pending" && e.State != "removing") || question == "" || e.Question != question || !applicationRegistrationPrograms(d.v3.files[name].Source.Program, program, d.v3.files[name].Source.FileKey, programKey) {
					return errors.New("applications@3: stale Remove answer")
				}
				if e.State == "pending" {
					obsolete = e.Revision
					revision, err := applicationToken()
					if err != nil {
						return err
					}
					e.Revision, e.State = revision, "removing"
					if e.LegacyJoin.Predecessor != "" {
						if err := d.persistDeclarationStageEntryLocked(ctx, name, e); err != nil {
							return err
						}
					} else {
						next := maps.Clone(d.v3.entries)
						next[name] = e
						if err := d.v3.persistLocked(ctx, next); err != nil {
							return err
						}
					}
					reserved = true
				}
				intent = e.Revision
				return d.projectRegistrationsLocked(legacy)
			}
		}
		descriptor, active := legacy[name]
		mark, pending := marks[name]
		if !active || !pending || !mark.genericPending() || question == "" || mark.Question != question || mark.RegistrationRevision == "" || !applicationRegistrationPrograms(descriptor.Program, program, mark.ProgramKey, programKey) || !applicationRegistrationPrograms(mark.boundProgram(descriptor), program, mark.ProgramKey, programKey) {
			return errors.New("applications: stale Remove answer")
		}
		kind = "legacy"
		next := maps.Clone(marks)
		for target, m := range marks {
			v, exists := legacy[target]
			if !exists || !m.genericPending() {
				continue
			}
			// An entry kept before marks carried a file key compares by its
			// normalized name, the identity owner's missing-key rule, which
			// already reads an 8.3 alias in its long form; nothing is read
			// under CAS.
			if !applicationRegistrationPrograms(v.Program, program, m.ProgramKey, programKey) {
				continue
			}
			if err := d.checkDeclarationJoinEditLocked(target); err != nil {
				return err
			}
			if m.Removing && m.Question != question {
				return errors.New("applications: another Remove intent owns the program")
			}
			if m.RegistrationRevision == "" {
				return errors.New("applications: registration revision unavailable")
			}
			if !m.Removing {
				m.Program = program
				m.Question = question
				m.Removing = true
				revision, err := legacyApplicationRemovalRevision(v, m)
				if err != nil {
					return err
				}
				m.RemovalRevision = revision
				next[target] = m
				reserved = true
			}
			revision, err := legacyApplicationRemovalRevision(v, m)
			if err != nil || revision != m.RemovalRevision {
				return errors.New("applications: Remove intent changed")
			}
			legacyTargets[target] = revision
		}
		if len(legacyTargets) == 0 {
			return errors.New("applications: current Remove target unavailable")
		}
		if reserved {
			if err := d.persistUnconfirmedAtDescriptorLocked(ctx, next, legacy); err != nil {
				return err
			}
		}
		intent = next[name].RemovalRevision
		return d.projectRegistrationsLocked(legacy)
	})
	if reserved || completed {
		d.generations[name]++
		d.notifyLocked()
	}
	d.unlock()
	if reserved && obsolete != "" && d.v3Changed != nil {
		d.v3Changed(name, obsolete)
	}
	if err != nil {
		return err
	}
	if completed {
		return nil
	}
	if d.messageBlock != nil {
		if kind == "legacy" {
			for target := range legacyTargets {
				if err := d.messageBlock(ctx, target); err != nil {
					return err
				}
			}
		} else if blocksV3Messages {
			if err := d.messageBlock(ctx, name); err != nil {
				return err
			}
		}
	}
	// The existing Rights implementation reads an existing Block or writes one
	// with its finite CAS retry bound. An error never authorizes finalization.
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := block(); err != nil {
		return err
	}
	if !d.lock(ctx) {
		return ctx.Err()
	}
	finalized := false
	if kind == "v3" {
		err = d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			e, exists := d.v3.entries[name]
			if !exists || e.State != "removing" || e.Revision != intent || e.Question != question || !applicationRegistrationPrograms(d.v3.files[name].Source.Program, program, d.v3.files[name].Source.FileKey, programKey) {
				return errors.New("applications@3: Remove intent changed")
			}
			if e.LegacyJoin.Predecessor != "" {
				if err := d.writeDeclarationStageLocked(ctx, name, nil); err != nil {
					return err
				}
				finalized = true
				return d.projectRegistrationsLocked(legacy)
			}
			next := maps.Clone(d.v3.entries)
			delete(next, name)
			if err := d.v3.persistLocked(ctx, next); err != nil {
				return err
			}
			finalized = true
			delete(d.v3.files, name)
			_ = os.Remove(d.v3.filePath(e.FileRevision))
			return d.projectRegistrationsLocked(legacy)
		})
	} else {
		err = d.withRegistrationLegacyEditLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
			marks, base, err := d.readSelfMarksAtDescriptorLocked(ctx)
			if err != nil {
				return err
			}
			for target, revision := range legacyTargets {
				if err := d.checkDeclarationJoinEditLocked(target); err != nil {
					return err
				}
				v, active := legacy[target]
				m, pending := marks[target]
				if !active || !pending || !m.Removing || m.Question != question || m.RemovalRevision != revision || !applicationRegistrationPrograms(m.boundProgram(v), program, m.ProgramKey, programKey) {
					return errors.New("applications: Remove intent changed")
				}
				actual, e := legacyApplicationRemovalRevision(v, m)
				if e != nil || actual != revision {
					return errors.New("applications: Remove intent changed")
				}
				delete(legacy, target)
			}
			d.unconfirmed, d.selfBase = marks, base
			return nil
		}, nil, false, true)
		if err == nil {
			finalized = true
			nextMarks := maps.Clone(d.unconfirmed)
			for target := range legacyTargets {
				delete(nextMarks, target)
			}
			err = d.persistUnconfirmedLocked(ctx, nextMarks)
		}
	}
	if finalized {
		d.generations[name]++
		d.notifyLocked()
	}
	d.unlock()
	if finalized && kind == "v3" && d.v3Changed != nil {
		d.v3Changed(name, intent)
	}
	if finalized {
		d.registrationChanged(ctx)
	}
	return err
}

// These are copied declaration/provenance views for the native adapter. Source
// Code/Proof are retained history; live admission uses revalidateApplicationV3.
type applicationV3RegistrationView struct {
	Name, Revision, ManifestDigest, Source, State string
	KeepIdentity                                  string
	Program                                       string
	Raw                                           []byte
	Instances                                     []wire.ApplicationInstance
	heldExpiries                                  heldApplicationExpiries
}

// applicationV3Snapshot reuses the directory's actual subject/read and lease
// owners. Native framing, whole-record packing and caller-filtered epoch cursor
// encoding belong to the @3 receiver. No parsed-manifest cache is introduced.
func (d *applicationDirectory) applicationV3Snapshot(ctx context.Context, subject rights.Subject, application string) ([]applicationV3RegistrationView, <-chan struct{}, time.Time, wire.ApplicationOutcome) {
	return d.applicationV3SnapshotForAction(ctx, subject, application, ActionApplicationRead)
}

// applicationV3Declarations lists every kept declaration with its live
// instances for the gateway's oa_applications_describe, which decides each
// application's command.read itself (FAC-M22) and names to a kept agent the
// applications it may open (FAC-M32). Nothing here reaches a caller unfiltered.
func (d *applicationDirectory) applicationV3Declarations(ctx context.Context, subject rights.Subject) ([]applicationV3RegistrationView, <-chan struct{}, time.Time, wire.ApplicationOutcome) {
	return d.applicationV3SnapshotWhere(ctx, subject, "", true, func(string) wire.ApplicationOutcome { return wire.ApplicationOutcomeApplied })
}

func (d *applicationDirectory) applicationV3SnapshotForAction(ctx context.Context, subject rights.Subject, application, action string) ([]applicationV3RegistrationView, <-chan struct{}, time.Time, wire.ApplicationOutcome) {
	if action != ActionApplicationRead && action != "abstraction.facade/command.read" {
		return nil, nil, time.Time{}, wire.ApplicationOutcomeForbidden
	}
	return d.applicationV3SnapshotWhere(ctx, subject, application, action != ActionApplicationRead, func(name string) wire.ApplicationOutcome {
		// A read of one app logs its refusal; a listing hides the apps the
		// caller may not read without a line for each.
		if application != "" {
			return d.authorized(ctx, subject, action, "app:"+name)
		}
		out, _ := d.permitted(ctx, subject, action, "app:"+name)
		return out
	})
}

func (d *applicationDirectory) applicationV3SnapshotWhere(ctx context.Context, subject rights.Subject, application string, showPredecessor bool, authorized func(string) wire.ApplicationOutcome) ([]applicationV3RegistrationView, <-chan struct{}, time.Time, wire.ApplicationOutcome) {
	if application != "" && !providerName.MatchString(application) {
		return nil, nil, time.Time{}, wire.ApplicationOutcomeInvalid
	}
	// A read that meets the start's adoption of host permissions reads again
	// after it ends.
	var views []applicationV3RegistrationView
	var changed <-chan struct{}
	var expiry time.Time
	var outcome wire.ApplicationOutcome
	_ = d.afterStartupAdoption(ctx, func() error {
		var err error
		views, changed, expiry, outcome, err = d.applicationV3SnapshotOnce(ctx, subject, application, showPredecessor, authorized)
		return err
	})
	return views, changed, expiry, outcome
}

// applicationV3SnapshotOnce is one read of applicationV3SnapshotWhere; err is
// the registration storage's error when it answers unavailable for it.
func (d *applicationDirectory) applicationV3SnapshotOnce(ctx context.Context, subject rights.Subject, application string, showPredecessor bool, authorized func(string) wire.ApplicationOutcome) ([]applicationV3RegistrationView, <-chan struct{}, time.Time, wire.ApplicationOutcome, error) {
	if !d.lock(ctx) {
		return nil, nil, time.Time{}, wire.ApplicationOutcomeUnavailable, nil
	}
	defer d.unlock()
	if d.v3 == nil {
		return nil, d.changed, time.Time{}, wire.ApplicationOutcomeUnavailable, nil
	}
	if subject.Account != d.owner || subject.Program == "" {
		return nil, d.changed, time.Time{}, wire.ApplicationOutcomeForbidden, nil
	}
	if err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error { return d.projectApplicationV3Locked(legacy) }); err != nil {
		return nil, d.changed, time.Time{}, wire.ApplicationOutcomeUnavailable, err
	}
	asOf := d.now()
	d.expireLockedAt(asOf)
	var expiry time.Time
	views := []applicationV3RegistrationView{}
	for name, e := range d.v3.entries {
		if application != "" && name != application {
			continue
		}
		out := authorized(name)
		if out == wire.ApplicationOutcomeUnavailable {
			return nil, d.changed, expiry, out, nil
		}
		if out != wire.ApplicationOutcomeApplied {
			continue
		}
		f := d.v3.files[name]
		if showPredecessor && !e.servesApplication(name) {
			continue
		}
		if showPredecessor && e.KeepPending.FileRevision != "" {
			prior, err := d.v3.readInstallerKeepPredecessor(ctx, e.KeepPending)
			if err != nil {
				return nil, d.changed, expiry, wire.ApplicationOutcomeUnavailable, nil
			}
			f = prior
			e.Revision = e.KeepPending.Revision
		}
		v := applicationV3RegistrationView{Name: name, Revision: e.Revision, ManifestDigest: f.Digest, Source: e.Source, State: e.State, KeepIdentity: e.KeepIdentity, Program: f.Source.Program, Raw: bytes.Clone(f.Raw)}
		var next time.Time
		v.Instances, v.heldExpiries, next = d.applicationV3InstancesLocked(name, asOf)
		expiry = earlierApplicationDeadline(expiry, next)
		views = append(views, v)
	}
	if ctx.Err() != nil {
		return nil, d.changed, expiry, wire.ApplicationOutcomeUnavailable, nil
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	return views, d.changed, expiry, wire.ApplicationOutcomePage, nil
}

// applicationV3InstancesLocked copies the unexpired leases of one application,
// sorted by instance, with their held display expiries and earliest timed deadline.
// The caller holds the directory lock and has expired leases at asOf.
func (d *applicationDirectory) applicationV3InstancesLocked(name string, asOf time.Time) ([]wire.ApplicationInstance, heldApplicationExpiries, time.Time) {
	var expiry time.Time
	var heldExpiries heldApplicationExpiries
	instances := []wire.ApplicationInstance{}
	for _, lease := range d.instances {
		if lease.application != name {
			continue
		}
		copy := lease.value
		copy.Interfaces = append([]wire.ApplicationInterface{}, copy.Interfaces...)
		copy.Contexts = append([]wire.ApplicationContext{}, copy.Contexts...)
		instances = append(instances, copy)
		if lease.hold == nil {
			expiry = earlierApplicationDeadline(expiry, lease.deadline)
		} else {
			heldExpiries = heldExpiries.with(lease, asOf)
		}
	}
	sort.Slice(instances, func(i, j int) bool { return instances[i].Instance < instances[j].Instance })
	return instances, heldExpiries, expiry
}

// applicationV3Declaration is internal FAC-M32 declaration-before-rights input
// for the gateway's single-application load (Describe of one name, Commands,
// Call, Activate, Announce). It carries the application's live instances, as
// the listing snapshot does: the gateway's Commands and Call admit only an
// instance listed here, and Describe of one name lists them. It supplies no
// response permission, live signer proof or process authority.
var applicationV3LookupName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func (d *applicationDirectory) applicationV3Declaration(ctx context.Context, name string) (applicationV3RegistrationView, bool, error) {
	// Registered names are lowercase ASCII identifiers. Fold only ASCII case
	// on lookup, so titles and Unicode lookalikes cannot become aliases.
	if !applicationV3LookupName.MatchString(name) {
		return applicationV3RegistrationView{}, false, errors.New("applications@3: invalid name")
	}
	name = strings.ToLower(name)
	if !d.lock(ctx) {
		return applicationV3RegistrationView{}, false, ctx.Err()
	}
	defer d.unlock()
	if d.v3 == nil {
		return applicationV3RegistrationView{}, false, errors.New("applications@3: manifest owner unavailable")
	}
	if err := d.withRegistrationStorageLocked(ctx, func(legacy map[string]wire.ApplicationDescriptor) error { return d.projectRegistrationsLocked(legacy) }); err != nil {
		return applicationV3RegistrationView{}, false, err
	}
	e, exists := d.v3.entries[name]
	if !exists || !e.servesApplication(name) {
		return applicationV3RegistrationView{}, false, nil
	}
	f := d.v3.files[name]
	asOf := d.now()
	d.expireLockedAt(asOf)
	instances, heldExpiries, _ := d.applicationV3InstancesLocked(name, asOf)
	heldExpiries.apply(instances)
	return applicationV3RegistrationView{Name: name, Revision: e.Revision, ManifestDigest: f.Digest, Source: e.Source, State: e.State, KeepIdentity: e.KeepIdentity, Program: f.Source.Program, Raw: bytes.Clone(f.Raw), Instances: instances}, true, nil
}

// finishLegacyCarryLocked carries a noted takeover's legacy enrollment to
// name's registration when that registration saved before the carry did.
func (d *applicationDirectory) finishLegacyCarryLocked(ctx context.Context, legacy map[string]wire.ApplicationDescriptor, name string, f applicationV3ManifestFile) *agentHostCarry {
	e, ok := legacyEnrollmentFor(ctx, name, f.Source.Program)
	if !ok || !e.noted {
		return nil
	}
	return d.restoreLegacyEnrollmentLocked(ctx, legacy, e, f)
}

// registrationImageRefusal is the reason a self-registration answers when its
// program image was not admitted: signed_source. The cause is logged once
// per refusal.
func registrationImageRefusal(ctx context.Context, program string, err error) string {
	slog.WarnContext(ctx, "applications: "+program+" was refused: its image has no trusted signature", "cause", err)
	return "signed_source"
}

// registrationRefusedEvent is the runtime's Activity record of a
// registration refused for its name: the app, its program and the cause.
const registrationRefusedEvent = "application.registration.refused"

// errImageWithoutTrustedSignature is the Activity cause of a registration
// whose program image carries no signature this OpenAbstractions trusts.
var errImageWithoutTrustedSignature = errors.New("its program has no signature this OpenAbstractions trusts")

// noteRegistrationRefused writes the Activity record of a registration
// refused for its program: a known untrusted image or another publisher's
// image claiming a protected name, or an image without a trusted signature.
// name and title are what the registration claimed, empty when its manifest
// was not read. Each program and cause is recorded once per runtime start. A
// trust not known yet writes nothing; that registration is answered again
// later.
func (d *applicationDirectory) noteRegistrationRefused(name, title, program string, err error) {
	if d.activity == nil || !errors.Is(err, errProtectedNameUntrusted) && !errors.Is(err, errImageWithoutTrustedSignature) {
		return
	}
	if _, noted := d.refusalsNoted.LoadOrStore(program+"\x00"+err.Error(), true); noted {
		return
	}
	d.activity(registrationRefusedEvent, program+" is not connected: "+err.Error(),
		map[string]string{"app": name, "title": title, "program": program, "cause": err.Error()})
}

// registrationEntryRead runs when a registration has read the entry of the
// app it updates, before the update follows it. It does nothing in the
// product; tests change the entry here.
var registrationEntryRead = func(name string, before *movedAgentEntry) {}
