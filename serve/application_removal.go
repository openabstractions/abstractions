package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// applicationRemovalsFile holds the person's removals beside the registration
// index. The registration folder's readers never read it.
const (
	applicationRemovalsFile = "removed.json"
	// applicationRemovalsDamagedSuffix names the copy of an unreadable
	// removed.json kept before it is rewritten.
	applicationRemovalsDamagedSuffix = ".damaged"
	applicationRemovalsLimit         = 4 << 20
	applicationRemovalsBound         = 1024
	applicationRemovalsWarn          = 900
)

var errRemovalsBound = errors.New("applications: removal bound reached")

// applicationRemoval is one app the person removed. Application, Publisher,
// Program, FileKey and Image are the keys a later registration is compared
// with; Title and RemovedAt are display data.
type applicationRemoval struct {
	Application string    `json:"application"`
	Title       string    `json:"title"`
	Program     string    `json:"program"`
	Publisher   string    `json:"publisher,omitempty"`
	FileKey     string    `json:"file_key,omitempty"`
	Image       string    `json:"image,omitempty"`
	Revision    string    `json:"revision"`
	RemovedAt   time.Time `json:"removed_at"`
	// Install names the install of an installed integration this Turn off
	// applies to. Repairs and upgrades keep it.
	Install string `json:"install,omitempty"`
}

type applicationRemovals struct {
	Removals []applicationRemoval `json:"removals"`
	// Facets are the program facets the person turned off. Only the
	// turned-off check and the registry read them.
	Facets []facetTurnOff `json:"facets,omitempty"`
}

func applicationRemovalsPath(registrations string) string {
	return filepath.Join(filepath.Dir(registrations), applicationRemovalsFile)
}

func decodeApplicationRemovals(raw []byte) (applicationRemovals, error) {
	var r applicationRemovals
	if len(raw) == 0 {
		return r, nil
	}
	err := json.Unmarshal(raw, &r)
	return r, err
}

// readApplicationRemovals reads the records. An unreadable file reads as the
// error, and the create check refuses on it: a removal fails closed.
func (s *applicationV3Registrations) readRemovals(ctx context.Context) (applicationRemovals, error) {
	raw, err := cas.ReadLimitContext(ctx, applicationRemovalsPath(s.dir), applicationRemovalsLimit)
	if errors.Is(err, fs.ErrNotExist) {
		return applicationRemovals{}, nil
	}
	if err != nil {
		return applicationRemovals{}, err
	}
	return decodeApplicationRemovals(raw)
}

func (s *applicationV3Registrations) editRemovals(ctx context.Context, edit func(*applicationRemovals) error) error {
	return cas.ChangeLimitContext(ctx, applicationRemovalsPath(s.dir), applicationRemovalsLimit, func(cur []byte) ([]byte, error) {
		r, err := decodeApplicationRemovals(cur)
		if err != nil {
			return nil, err
		}
		if err := edit(&r); err != nil {
			return nil, err
		}
		return json.MarshalIndent(r, "", " ")
	})
}

// removalFor builds the record for the registration of name from the program
// the runtime holds for it.
func (s *applicationV3Registrations) removalFor(name, revision string, at time.Time) applicationRemoval {
	f := s.files[name]
	title := name
	if s.decode != nil {
		if v, _, err := s.decode(f.Raw, f.Source.Program, nil); err == nil && v.Title != "" {
			title = v.Title
		}
	}
	r := applicationRemoval{Application: name, Title: title, Program: identity.NormalizeSubjectProgram(f.Source.Program),
		FileKey: f.Source.FileKey, Image: f.Image, Revision: revision, RemovedAt: at.UTC()}
	r.Publisher = removalAddress(f)
	return r
}

// recordRemoval stores r, replacing the name's earlier record.
func (s *applicationV3Registrations) recordRemoval(ctx context.Context, r applicationRemoval) error {
	return s.editRemovals(ctx, func(all *applicationRemovals) error {
		kept := all.Removals[:0]
		for _, old := range all.Removals {
			if old.Application != r.Application {
				kept = append(kept, old)
			}
		}
		if len(kept) >= applicationRemovalsBound {
			return errRemovalsBound
		}
		all.Removals = append(kept, r)
		if len(all.Removals) >= applicationRemovalsWarn {
			log.Printf("WARN applications: %d removal records of %d", len(all.Removals), applicationRemovalsBound)
		}
		return nil
	})
}

// dropRemoval deletes the name's record. With revision set, only the record
// of that revision goes, and found reports whether it existed.
//
// An unreadable record file is kept as removed.json.<UTC time>.damaged, so a
// later damaged file keeps its own copy, and is replaced with an
// empty one, logged, and found reads true: the person's Connect is never
// locked out by a damaged file.
func (s *applicationV3Registrations) dropRemoval(ctx context.Context, name, revision string) (found bool, err error) {
	path := applicationRemovalsPath(s.dir)
	err = cas.ChangeLimitContext(ctx, path, applicationRemovalsLimit, func(cur []byte) ([]byte, error) {
		if _, err := decodeApplicationRemovals(cur); err != nil {
			kept := applicationRemovalsDamagedName(time.Now())
			if keepErr := cas.ReplaceLimit(filepath.Join(filepath.Dir(path), kept), applicationRemovalsLimit, cur); keepErr != nil {
				return nil, errors.Join(err, keepErr)
			}
			log.Printf("applications: removal records unreadable, kept as %s and rewritten empty for %s: %v",
				kept, name, err)
			found = true
			return json.Marshal(applicationRemovals{Removals: []applicationRemoval{}})
		}
		return cur, nil
	})
	if err != nil || found {
		return found, err
	}
	err = s.editRemovals(ctx, func(all *applicationRemovals) error {
		kept := all.Removals[:0]
		for _, old := range all.Removals {
			if old.Application == name && (revision == "" || old.Revision == revision) {
				found = true
				continue
			}
			kept = append(kept, old)
		}
		all.Removals = kept
		return nil
	})
	return found, err
}

// removalMatch reports the record a new registration of name from the held
// source f matches. A signed program matches by its publisher subject; any
// other by its path, file key or image SHA-256.
func removalMatch(all applicationRemovals, name string, f applicationV3ManifestFile) (applicationRemoval, bool) {
	publisher := removalAddress(f)
	program := identity.NormalizeSubjectProgram(f.Source.Program)
	for _, r := range all.Removals {
		if r.Application == name {
			return r, true
		}
		if r.Publisher != "" {
			if publisher != "" && publisher == r.Publisher {
				return r, true
			}
			continue
		}
		if identity.IsPublisherSubject(publisher) {
			continue
		}
		if r.Program != "" && oasetup.SamePrograms(r.Program, program) ||
			r.FileKey != "" && r.FileKey == f.Source.FileKey ||
			r.Image != "" && r.Image == f.Image {
			return r, true
		}
	}
	return applicationRemoval{}, false
}

// refuseRemovedLocked answers whether a registration that would create name
// from f is refused because the person removed that name or that program.
// It logs one line per refusal.
// An unreadable record file refuses the automatic registration and logs it;
// the person's Connect rewrites the file (dropRemoval).
func (d *applicationDirectory) refuseRemovedLocked(ctx context.Context, name, title string, f applicationV3ManifestFile) bool {
	all, err := d.v3.readRemovals(ctx)
	if err != nil {
		log.Printf("applications: removal records unreadable, refusing %s: %v", name, err)
		return true
	}
	r, ok := removalMatch(all, name, f)
	if !ok {
		return false
	}
	log.Printf("INFO applications: %s refused, the person removed %s", name, r.Application)
	if d.activity != nil && !d.removalsAnnounced[r.Revision] {
		if d.removalsAnnounced == nil {
			d.removalsAnnounced = map[string]bool{}
		}
		d.removalsAnnounced[r.Revision] = true
		text := r.Title + " tried to add itself again. It stays removed."
		if r.Application != name {
			text = r.Title + " tried to add itself again as " + title + ". It stays removed."
		}
		d.activity("application.removed_refused", text, map[string]string{"app": name, "removed": r.Application})
	}
	return true
}

// drop discards the name's live ExpectConnect pin.
func (c *connectExpectations) drop(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, name)
}

// clearRemoval is the person's Connect of a removed name with no current
// registration. ok is false when name has a registration, and the Connect
// goes on to that registration.
func (d *applicationDirectory) clearRemoval(ctx context.Context, name, revision string) (applications.ConnectResult, bool) {
	if !d.lock(ctx) {
		return applications.ConnectResult{Outcome: applications.ConnectOutcomeUnavailable, Reason: "registration"}, true
	}
	defer d.unlock()
	if d.v3 == nil {
		return applications.ConnectResult{}, false
	}
	if _, exists := d.v3.entries[name]; exists {
		return applications.ConnectResult{}, false
	}
	found, err := d.v3.dropRemoval(ctx, name, revision)
	switch {
	case err != nil:
		return applications.ConnectResult{Outcome: applications.ConnectOutcomeUnavailable, Reason: "registration"}, true
	case !found:
		return applications.ConnectResult{Outcome: applications.ConnectOutcomeConflict, Revision: revision, Reason: "revision"}, true
	}
	log.Printf("INFO applications: the person connected %s again", name)
	return applications.ConnectResult{Outcome: applications.ConnectOutcomeApplied}, true
}

// answerStands reports whether the person's earlier Allow on name may still
// be carried out: name is registered and no removal record names it. A
// Remove after the Allow stays; the person's own Connect takes it back.
func (d *applicationDirectory) answerStands(ctx context.Context, name string) bool {
	if !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	if d.v3 == nil {
		return false
	}
	if _, ok := d.v3.entries[name]; !ok {
		log.Printf("applications: an Allow on %s connects nothing: the app is not registered", name)
		return false
	}
	all, err := d.v3.readRemovals(ctx)
	if err != nil {
		log.Printf("applications: an Allow on %s waits: the removal records do not read: %v", name, err)
		return false
	}
	if slices.ContainsFunc(all.Removals, func(r applicationRemoval) bool { return r.Application == name }) {
		log.Printf("applications: an Allow on %s connects nothing: the person removed it", name)
		return false
	}
	return true
}

// refuseRemovedLegacyLocked is the removal check of the applications@2 and
// legacy descriptor create path. An existing entry is an update and passes.
func (d *applicationDirectory) refuseRemovedLegacyLocked(ctx context.Context, v wire.ApplicationDescriptor, pin *applicationLegacyPin) bool {
	if d.v3 == nil {
		return false
	}
	if _, ok := d.descriptors[v.Name]; ok {
		return false
	}
	if _, ok := d.v3.entries[v.Name]; ok {
		return false
	}
	f := applicationV3ManifestFile{Source: applicationV3Source{Program: v.Program}}
	if pin != nil {
		f = pin.file()
	}
	return d.refuseRemovedLocked(ctx, v.Name, v.Title, f)
}

// removalsForPerson is RemovalsForPerson after the caller's Program proof;
// authorize proves the bound Panel. Damaged records read unavailable with
// reason damaged and a log line.
func (d *applicationDirectory) removalsForPerson(ctx context.Context, who rwire.Subject, cursor string, authorize func() error) applications.RemovalPage {
	if who.Account != d.owner || authorize == nil || authorize() != nil {
		return applications.RemovalPage{Outcome: applications.OutcomeForbidden, Removals: []applications.Removal{}, Reason: "caller"}
	}
	if !d.lock(ctx) {
		return applications.RemovalPage{Outcome: applications.OutcomeUnavailable, Removals: []applications.Removal{}, Reason: "registration"}
	}
	defer d.unlock()
	if d.v3 == nil {
		return applications.RemovalPage{Outcome: applications.OutcomeUnavailable, Removals: []applications.Removal{}, Reason: "registration"}
	}
	all, err := d.v3.readRemovals(ctx)
	if err != nil {
		log.Printf("applications: removal records unreadable: %v", err)
		return applications.RemovalPage{Outcome: applications.OutcomeUnavailable, Removals: []applications.Removal{}, Reason: "damaged"}
	}
	sorted := slices.Clone(all.Removals)
	slices.SortFunc(sorted, func(a, b applicationRemoval) int { return strings.Compare(a.Application, b.Application) })
	if cursor != "" && !slices.ContainsFunc(sorted, func(r applicationRemoval) bool { return r.Application == cursor }) {
		return applications.RemovalPage{Outcome: applications.OutcomeStale, Removals: []applications.Removal{}, Reason: "cursor"}
	}
	page := applications.RemovalPage{Outcome: applications.OutcomePage, Removals: []applications.Removal{}}
	for _, r := range sorted {
		if cursor != "" && r.Application <= cursor {
			continue
		}
		if len(page.Removals) == 64 {
			page.Cursor = page.Removals[63].Application
			break
		}
		page.Removals = append(page.Removals, applications.Removal{Application: r.Application, Title: r.Title, Program: r.Program,
			Revision: r.Revision, RemovedAt: r.RemovedAt.UTC().Format(time.RFC3339), Publisher: r.Publisher})
	}
	return page
}

// removedBeforeName reports, under the directory lock, whether a new
// applications@3 entry name is one the person removed. Registration checks
// it before the name check, so a removed app is never asked its name again.
func (d *applicationDirectory) removedBeforeName(ctx context.Context, name, title string, f applicationV3ManifestFile) bool {
	if !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	if d.v3 == nil {
		return false
	}
	if _, exists := d.v3.entries[name]; exists {
		return false
	}
	return d.refuseRemovedLocked(ctx, name, title, f)
}

// removedLegacyBeforeName is removedBeforeName for an applications@2
// descriptor.
func (d *applicationDirectory) removedLegacyBeforeName(ctx context.Context, v wire.ApplicationDescriptor, pin *applicationLegacyPin) bool {
	if !d.lock(ctx) {
		return false
	}
	defer d.unlock()
	return d.refuseRemovedLegacyLocked(ctx, v, pin)
}

// applicationRemovalsDamagedName names the kept copy of an unreadable record
// file by the time it was found.
func applicationRemovalsDamagedName(at time.Time) string {
	return applicationRemovalsFile + "." + at.UTC().Format("20060102T150405.000000000Z") + applicationRemovalsDamagedSuffix
}

// removalAddress is the address a removal record names a source by: its
// publisher subject or its package family, "" for a program its path names.
// A record that names a path matches a package program by its path, file
// key or image as well.
func removalAddress(f applicationV3ManifestFile) string {
	if !f.Source.signed() {
		return ""
	}
	address := heldAddress(f.Source.Program, f.Source.Code, f.Source.Proof)
	if identity.IsPublisherSubject(address) || strings.HasPrefix(address, identity.PackagedProgramPrefix) {
		return address
	}
	return ""
}
