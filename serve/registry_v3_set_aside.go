package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	store "github.com/openabstractions/abstraction-cas/go/api"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// One unreadable registry record never turns off applications@3 or the
// registry (the 0.9.0 upgrade outage of 2026-11-28, fixed narrowly in
// 46494a39d8). readLocked sets the record aside beside the registrations
// folder (records_set_aside.go), rewrites the index without it and serves
// every other record.
//
// A set-aside record grants nothing: it is out of the index, and no reader
// opens the set-aside folder. A negative fact it held stays in force while it
// is set aside: the name of an entry the person disabled or is removing is
// not taken by a new entry, and the installation's declarations are not
// imported for a program whose record was not plainly enabled, or at all
// while a removal receipt or an index is set aside (registryHolds).

// registryUnreadable is one record a read could not take: an index entry
// with its manifest file, a program record, a removal receipt, or the whole
// index ("store").
type registryUnreadable struct {
	kind  string
	name  string
	entry applicationV3Registration
	ref   registrationProgramFile
	err   error
}

// registryHolds are the negative facts the set-aside records keep in force.
type registryHolds struct {
	names      map[string]bool
	programs   map[string]bool
	imports    bool
	incomplete bool
	// unknown is true while an item's description cannot be read: the
	// reads serve every record that reads whole, and new offers and the
	// host binding adoption wait.
	unknown bool
	// setAside is true while any item is set aside.
	setAside bool
}

const registryStoreName = "applications"

func registryRevisionName(v string) bool {
	if len(v) != 48 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// A nominal read may come across a recovery that needs a durable write.
// Its descriptor transaction acquires and retains write admission before
// the first effect. A writer that already has admission passes nil.
type registryRepairAdmission func() error

func (admit registryRepairAdmission) check() error {
	if admit == nil {
		return nil
	}
	return admit()
}

// readLocked reads the registrations into the state, always while
// descriptors.json's native CAS lock is held. Unreadable records are set
// aside and the read runs again without them. The first read after the
// directory attaches also takes back every set-aside record this version
// reads (restoreLocked).
func (s *applicationV3Registrations) readLocked(ctx context.Context, admit registryRepairAdmission) error {
	s.readStamp, s.readRoles = "", nil
	for range 8 {
		unreadable, err := s.readOnceLocked(ctx)
		if err != nil {
			return err
		}
		if len(unreadable) == 0 {
			if s.restorePending {
				restored, err := s.restoreLocked(ctx, admit)
				if err != nil {
					return err
				}
				s.restorePending = false
				if restored {
					continue
				}
			}
			return s.reclaimLocked(ctx, admit)
		}
		if err := admit.check(); err != nil {
			return err
		}
		if err := s.setAsideLocked(ctx, unreadable); err != nil {
			return err
		}
	}
	return errors.New("applications@3: records still unreadable after setting them aside")
}

func (s *applicationV3Registrations) noteSetAside(record, reason string, restored bool) {
	if s.note != nil {
		s.note(registryStoreName, record, reason, restored)
		return
	}
	setAsideLogLine(registryStoreName, record, reason, restored)
}

// setAsideLocked moves each unreadable record into the set-aside folder and
// writes the index without it. An unreadable index takes every record file
// with it, so none of them is reclaimed as an orphan.
func (s *applicationV3Registrations) setAsideLocked(ctx context.Context, unreadable []registryUnreadable) error {
	folder := setAsideFolder(s.dir)
	for _, u := range unreadable {
		if u.kind != "store" {
			continue
		}
		files := s.recordFiles()
		meta := setAsideMeta{Kind: "store", Reason: u.err.Error(), HoldImports: true, HoldNames: registryLenientHeldNames(filepath.Join(s.dir, "index.json"))}
		// The index's own facts may be lost: every program record and
		// every application its files name is held until it comes back.
		for _, path := range files {
			if filepath.Base(path) == "index.json" {
				continue
			}
			ref := registrationProgramFile{Revision: strings.TrimSuffix(filepath.Base(path), ".json"), Hash: strings.Repeat("0", 64)}
			if key, _, _ := registryLenientProgram(path, ref); key != "" {
				meta.HoldPrograms = append(meta.HoldPrograms, key)
			} else if name := s.lenientManifestName(path); name != "" {
				meta.HoldNames = append(meta.HoldNames, name)
			}
		}
		if _, err := setAsideItem(folder, meta, nil, files); err != nil {
			return err
		}
		s.noteSetAside("index", u.err.Error(), false)
		s.loadHoldsLocked()
		return nil
	}
	remaining := maps.Clone(s.entries)
	for _, u := range unreadable {
		index := registrationProgramIndex{Version: 1, Entries: map[string]applicationV3Registration{}, Programs: []registrationProgramFile{}, Removals: []registrationProgramFile{}}
		revision, err := applicationToken()
		if err != nil {
			return err
		}
		index.Revision = revision
		meta := setAsideMeta{Kind: u.kind, Reason: u.err.Error()}
		var files []string
		record := u.name
		switch u.kind {
		case "entry":
			meta.Name = u.name
			if u.entry.State != "enabled" && u.entry.State != "pending" {
				meta.HoldNames = []string{u.name}
			}
			index.Entries[u.name] = u.entry
			for _, r := range []string{u.entry.FileRevision, u.entry.KeepPending.FileRevision} {
				if registryRevisionName(r) {
					files = append(files, s.filePath(r))
				}
			}
			delete(remaining, u.name)
		case "program":
			key, legacy, held := registryLenientProgram(s.filePath(u.ref.Revision), u.ref)
			meta.Name, record = key, key
			if key == "" {
				meta.Name, record = u.ref.Revision, "program record "+u.ref.Revision
			}
			switch {
			case key == "":
				meta.HoldImports = true
			case held:
				meta.HoldPrograms = []string{key}
			}
			index.Programs = append(index.Programs, u.ref)
			if registrationFileReferenceValid(u.ref) {
				files = append(files, s.filePath(u.ref.Revision))
			}
			for _, ref := range legacy {
				if registrationFileReferenceValid(ref) {
					files = append(files, s.filePath(ref.Revision))
				}
			}
		case "removal":
			meta.Name, record = u.ref.Revision, "removal receipt "+u.ref.Revision
			meta.HoldImports = true
			index.Removals = append(index.Removals, u.ref)
			if registrationFileReferenceValid(u.ref) {
				files = append(files, s.filePath(u.ref.Revision))
			}
		default:
			continue
		}
		b, err := registrationJSON(index)
		if err != nil {
			return err
		}
		if _, err := setAsideItem(folder, meta, map[string][]byte{"index.json": b}, files); err != nil {
			return err
		}
		s.noteSetAside(record, u.err.Error(), false)
	}
	s.loadHoldsLocked()
	// The entries read include the set-aside ones, so the write takes their
	// application facets off the program records too.
	return s.writeIndexLocked(ctx, remaining)
}

// recordFiles lists every record file of the registrations folder: each
// regular, non-lock file. A file the folder cannot list stays behind.
func (s *applicationV3Registrations) recordFiles() []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".lock") || !e.Type().IsRegular() {
			continue
		}
		out = append(out, filepath.Join(s.dir, e.Name()))
	}
	return out
}

// lenientManifestName reads the application name a manifest file names, as
// far as the manifest owner or plain JSON allows, or "".
func (s *applicationV3Registrations) lenientManifestName(path string) string {
	b, err := readBounded(path, applicationV3ManifestFileLimit)
	if err != nil {
		return ""
	}
	var f applicationV3ManifestFile
	if json.Unmarshal(b, &f) != nil || len(f.Raw) == 0 {
		return ""
	}
	if s.decode != nil {
		if v, _, err := s.decode(f.Raw, f.Source.Program, nil); err == nil && providerName.MatchString(v.Name) {
			return v.Name
		}
	}
	raw, _ := oasetup.ApplicationV3RetainedManifest(f.Raw)
	var probe struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &probe) == nil && providerName.MatchString(probe.Name) {
		return probe.Name
	}
	return ""
}

// registryLenientHeldNames reads an unreadable index's entries as far as
// plain JSON allows and answers the names whose state is not enabled or
// pending. An index that is no JSON answers none.
func registryLenientHeldNames(path string) []string {
	b, err := readBounded(path, applicationV3IndexLimit)
	if err != nil {
		return nil
	}
	var probe struct {
		Entries map[string]struct {
			State string `json:"state"`
		} `json:"entries"`
	}
	if json.Unmarshal(b, &probe) != nil {
		var legacy map[string]struct {
			State string `json:"state"`
		}
		if json.Unmarshal(b, &legacy) != nil {
			return nil
		}
		probe.Entries = legacy
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(probe.Entries)) {
		if state := probe.Entries[name].State; state != "enabled" && state != "pending" && providerName.MatchString(name) {
			out = append(out, name)
		}
	}
	return out
}

// registryLenientProgram reads an unreadable program record as far as plain
// JSON allows: its program key, its compatibility files, and whether its
// record was anything but plainly enabled (held). A record that names no key
// answers "".
func registryLenientProgram(path string, ref registrationProgramFile) (string, []registrationProgramFile, bool) {
	if !registrationFileReferenceValid(ref) {
		return "", nil, true
	}
	b, err := readBounded(path, registrationRecordFileLimit)
	if err != nil {
		return "", nil, true
	}
	var probe struct {
		Registration *struct {
			Key   string `json:"key"`
			State string `json:"state"`
		} `json:"registration"`
		Legacy *struct {
			Key   string `json:"key"`
			State string `json:"state"`
		} `json:"legacy"`
		LegacyFiles  []registrationProgramFile `json:"legacy_files"`
		FacetSources []struct {
			Disabled bool `json:"disabled"`
			Pending  bool `json:"pending"`
		} `json:"facet_sources"`
	}
	if json.Unmarshal(b, &probe) != nil {
		return "", nil, true
	}
	key, state := "", ""
	if probe.Registration != nil {
		key, state = probe.Registration.Key, probe.Registration.State
	} else if probe.Legacy != nil {
		key, state = probe.Legacy.Key, probe.Legacy.State
	}
	if !identity.ValidSubjectProgram(key) {
		return "", probe.LegacyFiles, true
	}
	held := state != "enabled"
	for _, f := range probe.FacetSources {
		held = held || f.Disabled || f.Pending
	}
	return identity.NormalizeSubjectProgram(key), probe.LegacyFiles, held
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("record bound")
	}
	return b, err
}

// loadHoldsLocked reads the holds of every set-aside record.
func (s *applicationV3Registrations) loadHoldsLocked() {
	holds := registryHolds{names: map[string]bool{}, programs: map[string]bool{}}
	_, metas, err := readSetAsideItems(setAsideFolder(s.dir))
	// An item holds what its description names: other records read whole
	// and serve. Only an unreadable folder leaves the Registry view
	// incomplete. An item whose description cannot be read holds every
	// import and the names its own index lists.
	holds.incomplete = err != nil
	holds.setAside = len(metas) != 0
	if err != nil {
		complain(fmt.Sprintf("%s: the set-aside folder could not be read; the Registry view is incomplete: %v", registryStoreName, err))
	}
	for _, m := range metas {
		if m.Kind == "unknown" {
			holds.unknown = true
			complain(fmt.Sprintf("%s: a set-aside item's description could not be read; new offers and the host binding adoption wait until it is restored", registryStoreName))
		}
		for _, name := range m.HoldNames {
			holds.names[name] = true
		}
		for _, key := range m.HoldPrograms {
			holds.programs[key] = true
		}
		holds.imports = holds.imports || m.HoldImports
	}
	s.holds = holds
}

// importHeld reports whether a set-aside record holds back the import of
// key's installation declarations: any import while a removal receipt or an
// index is set aside, and key's own while its record is set aside. A current
// record of key does not release it: one projected from an applications@3
// entry alone would take the declarations in with their old conditions.
// Restore releases it.
func (s *applicationV3Registrations) importHeld(key string) bool {
	return s.holds.imports || s.holds.programs[identity.NormalizeSubjectProgram(key)]
}

// holdSetAsideDeclarations disables each declaration no current record
// covers whose program a set-aside record keeps, or every such declaration
// while a removal receipt or an index is set aside. A provider the person
// disabled or removed stays off while its record is set aside.
func holdSetAsideDeclarations(files, canonical []providerFile, holds registryHolds) {
	if !holds.imports && len(holds.programs) == 0 {
		return
	}
	live := map[string]bool{}
	for _, f := range canonical {
		live[f.Declaration.Name] = true
	}
	for i := range files {
		if live[files[i].Declaration.Name] {
			continue
		}
		key, _, err := legacyRegistrationSpec(files[i])
		if holds.imports || err != nil || holds.programs[identity.NormalizeSubjectProgram(key)] {
			files[i].Disabled = true
			files[i].heldAside = true
		}
	}
}

// errRegistrySetAside refuses an edit that would put a new record where a
// set-aside record keeps its place.
var errRegistrySetAside = errors.New("registrations: a set-aside record keeps this place")

// heldCreation answers a program key the edited state holds that before did
// not and a set-aside record keeps: its own key, or any key while a removal
// receipt or an index is set aside. A new record that waits for the
// person's Keep is the person's decision and is not held. "" is none.
func (s *applicationV3Registrations) heldCreation(before []string) string {
	for _, key := range s.programKeys() {
		if slices.Contains(before, key) {
			continue
		}
		if v, _ := s.programRecord(key); v.State == registration.StatePendingApproval {
			continue
		}
		if s.holds.imports || s.holds.programs[identity.NormalizeSubjectProgram(key)] {
			return key
		}
	}
	return ""
}

// registrationImportHeld is importHeld under the directory lock. A directory
// it cannot lock holds the import.
func (d *applicationDirectory) registrationImportHeld(ctx context.Context, key string) bool {
	if !d.lock(ctx) {
		return true
	}
	defer d.unlock()
	return d.v3 != nil && d.v3.importHeld(key)
}

// writeIndexLocked writes the index for entries with no beforeWrite check
// and reads it back. It repairs the index; it changes no entry.
func (s *applicationV3Registrations) writeIndexLocked(ctx context.Context, entries map[string]applicationV3Registration) error {
	b, err := s.encodeProgramIndex(ctx, entries)
	if err != nil || len(b) > applicationV3IndexLimit {
		return errors.Join(errors.New("applications@3: index capacity"), err)
	}
	path := filepath.Join(s.dir, "index.json")
	base, err := (store.BoundedFileStore{MaxBytes: applicationV3IndexLimit}).Read(path)
	if err != nil {
		return err
	}
	if err := s.writeProgramIndex(ctx, path, base, b); err != nil {
		return err
	}
	s.entries = entries
	return nil
}

// namedFiles lists the record files the state was read from: each entry's
// manifest files, and each program record, compatibility file and removal
// receipt.
func (s *applicationV3Registrations) namedFiles() []string {
	names := map[string]bool{}
	for _, e := range s.entries {
		for _, r := range []string{e.FileRevision, e.KeepPending.FileRevision} {
			if registryRevisionName(r) {
				names[r+".json"] = true
			}
		}
	}
	for _, ref := range s.programFiles {
		names[ref.Revision+".json"] = true
	}
	for _, refs := range s.legacyProgramFiles {
		for _, ref := range refs {
			names[ref.Revision+".json"] = true
		}
	}
	for _, ref := range s.removalFiles {
		names[ref.Revision+".json"] = true
	}
	return slices.Sorted(maps.Keys(names))
}

// programFacets lists each program record's facets by key.
func (s *applicationV3Registrations) programFacets(ctx context.Context) map[string]map[registration.FacetReference]bool {
	out := map[string]map[registration.FacetReference]bool{}
	add := func(key string, spec registration.RegistrationSpec) {
		facets := map[registration.FacetReference]bool{}
		for _, f := range registrationReferences(spec) {
			facets[f] = true
		}
		out[key] = facets
	}
	for key, v := range s.programs {
		add(key, v.Spec)
	}
	for key := range s.legacyPrograms {
		if spec, err := s.programSpec(ctx, key, s.entries); err == nil {
			add(key, spec)
		}
	}
	return out
}

// restoreLocked takes back every set-aside record this version reads whose
// name, program and files no current record holds, and answers whether it
// took any. The state is a complete read of the current index. A record that
// is still unreadable, or that a newer record replaced, stays set aside.
// Restore only the indexed Registry files. The adjacent offers record stays
// untouched. Its exact epoch rows were removed before retirement (AF).
func (s *applicationV3Registrations) restoreLocked(ctx context.Context, admit registryRepairAdmission) (bool, error) {
	items, metas := setAsideItems(setAsideFolder(s.dir))
	if len(items) == 0 {
		return false, nil
	}
	var live registrationProgramIndex
	if s.indexRaw == nil {
		live = registrationProgramIndex{Version: 1, Entries: map[string]applicationV3Registration{}, Programs: []registrationProgramFile{}, Removals: []registrationProgramFile{}}
	} else if registrationStrict(s.indexRaw, &live) != nil || live.Version != 1 || live.Entries == nil || live.Programs == nil {
		return false, nil
	}
	if live.Removals == nil {
		live.Removals = []registrationProgramFile{}
	}
	restored := false
	for i, item := range items {
		if ctx.Err() != nil {
			break
		}
		if _, err := os.Lstat(filepath.Join(item, "index.json")); err != nil {
			continue
		}
		scratch := &applicationV3Registrations{dir: item, decode: s.decode}
		if unreadable, err := scratch.readOnceLocked(ctx); err != nil || len(unreadable) > 0 {
			continue
		}
		files := scratch.namedFiles()
		conflict := ""
		for name := range scratch.entries {
			if _, ok := live.Entries[name]; ok {
				conflict = "a newer entry named " + name
			}
		}
		for key := range scratch.programFiles {
			if _, ok := s.programFiles[key]; ok {
				conflict = "a newer record of " + key
			}
		}
		// A provider, host or application name a current program holds
		// stays with it: the write path refuses a second holder too.
		for key, facets := range scratch.programFacets(ctx) {
			for owner, held := range s.programFacets(ctx) {
				for facet := range facets {
					if owner != key && held[facet] {
						conflict = "the " + facet.Name + " name that " + owner + " holds"
					}
				}
			}
		}
		for _, f := range files {
			if _, err := os.Lstat(filepath.Join(s.dir, f)); !errors.Is(err, os.ErrNotExist) {
				conflict = "a current file named " + f
			}
		}
		if len(live.Entries)+len(scratch.entries) > 64 || len(live.Programs)+len(scratch.programFiles) > registrationMaximumPrograms || len(live.Removals)+len(scratch.removalFiles) > 64 {
			conflict = "the registry's capacity"
		}
		record := metas[i].Name
		if record == "" {
			record = filepath.Base(item)
		}
		if conflict != "" {
			complain(registryStoreName + ": kept " + record + " set aside: " + conflict + " holds its place")
			continue
		}
		next := live
		next.Entries = maps.Clone(live.Entries)
		maps.Copy(next.Entries, scratch.entries)
		next.Programs = slices.Clone(live.Programs)
		for _, key := range slices.Sorted(maps.Keys(scratch.programFiles)) {
			next.Programs = append(next.Programs, scratch.programFiles[key])
		}
		next.Removals = append(slices.Clone(live.Removals), scratch.removalFiles...)
		revision, err := applicationToken()
		if err != nil {
			break
		}
		next.Revision = revision
		b, err := registrationJSON(next)
		if err != nil || len(b) > applicationV3IndexLimit {
			continue
		}
		// The index names the files before they move back, so no read
		// reclaims a moved file as an orphan. A file left behind keeps its
		// item; the next read sets the entry aside again.
		path := filepath.Join(s.dir, "index.json")
		base, err := (store.BoundedFileStore{MaxBytes: applicationV3IndexLimit}).Read(path)
		if err != nil {
			break
		}
		if err := admit.check(); err != nil {
			return restored, err
		}
		if s.writeProgramIndex(ctx, path, base, b) != nil {
			break
		}
		live = next
		complete := true
		for _, f := range files {
			if os.Rename(filepath.Join(item, f), filepath.Join(s.dir, f)) != nil {
				complete = false
			}
		}
		if complete {
			closeSetAsideItem(item)
		}
		s.noteSetAside(record, "this version reads it", true)
		restored = true
	}
	if restored {
		s.loadHoldsLocked()
	}
	return restored, nil
}
