package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	archive "github.com/openabstractions/abstraction-download/go/archive"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-watch/go/cursor"
)

// The download archive is a store of the storage inventory (architect
// ruling 2026-11-23, B3): store download-archive lists the models the
// archive's stored listing knows by SHA-256, one object per digest named
// sha256/<hex>, and the folder answers a probe of at most 3 s first. A
// folder that does not answer lists the store offline, with no objects, and
// is asked again a minute later. The inventory reads the archive's listing
// and passes on no file name from the share.
//
// It is a store of the served inventory only. The router's provenance and
// the model host read the declared sources (runtimeProviders), so nothing
// is hosted from the archive in place: a model there reaches an engine
// through a download that copies and verifies it (DL-R44).

// archiveOffline is the detail of the error an offline archive store carries.
const archiveOffline = "offline: the folder did not answer within 3 s"

// archiveProbeBound is the longest the inventory waits for the folder, and
// archiveSilentFor how long a folder that did not answer is not asked again.
const (
	archiveProbeBound = 3 * time.Second
	archiveSilentFor  = time.Minute
)

// archiveObjectLimit bounds the archive's share of a composed inventory, so
// a large archive cannot push the whole served inventory past its record cap.
const archiveObjectLimit = storageservice.MaxInventoryRecords / 8

// archiveSnapshots is how many frozen first pages are kept, so overlapping
// compositions page through their own.
const archiveSnapshots = 8

// archiveInventoryProgram is the holder vocabulary's name of the store's owner.
const archiveInventoryProgram = "openabstractions"

// archiveInventory reads the archive for the inventory. probe and listing
// are the archive's; tests replace them.
type archiveInventory struct {
	folder  func() string
	probe   func(string) bool
	listing func() (archive.Listing, bool)
	now     func() time.Time

	mu           sync.Mutex
	serial       int64
	snapshots    map[string]archiveSnapshot
	silentFolder string
	silentUntil  time.Time
}

// archiveSnapshot is one frozen first page's objects.
type archiveSnapshot struct {
	serial  int64
	objects []content.ObjectHolders
}

func newArchiveInventory() *archiveInventory {
	return &archiveInventory{folder: archive.Folder, probe: archive.Reachable, listing: archive.ReadListing}
}

func (a *archiveInventory) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// source is the archive as a designated inventory source, or false with no
// archive folder set.
func (a *archiveInventory) source() (storageservice.DesignatedSource, bool) {
	if a == nil || a.folder() == "" {
		return storageservice.DesignatedSource{}, false
	}
	return storageservice.DesignatedSource{Program: archiveInventoryProgram, Stores: []string{archive.StoreName}, Reader: a}, true
}

func archiveSourcePage(outcome content.SourcePageOutcome) content.SourcePage {
	return content.SourcePage{Outcome: outcome, Stores: []content.Store{}, Manifests: []content.ManifestHolders{},
		Objects: []content.ObjectHolders{}, Dangling: []content.Dangling{}, Changes: []content.SourceChange{}}
}

// Snapshot answers the store on the first page, then its objects in digest
// order. The first page freezes the listing; a continuation names that
// freeze and an offset, and one no longer kept answers gap.
// archiveContinuation is a snapshot token and an offset.
var archiveContinuation = cursor.Codec{Separator: ":"}

func (a *archiveInventory) Snapshot(continuation string, limit int64) (content.SourcePage, error) {
	if limit < 1 || limit > storageservice.MaxInventoryPage {
		return archiveSourcePage(content.SourcePageOutcomeInvalid), nil
	}
	if continuation == "" {
		return a.first(limit), nil
	}
	envelope, ok := archiveContinuation.Parse(continuation)
	token := envelope.Epoch
	offset, err := strconv.Atoi(envelope.Payload)
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot, kept := a.snapshots[token]
	if !ok || err != nil || !kept || offset < 0 || offset > len(snapshot.objects) {
		return archiveSourcePage(content.SourcePageOutcomeGap), nil
	}
	return archivePage(token, snapshot.objects, offset, limit), nil
}

func (a *archiveInventory) first(limit int64) content.SourcePage {
	folder := a.folder()
	if folder == "" {
		page := archiveSourcePage(content.SourcePageOutcomePage)
		page.Complete = true
		return page
	}
	store := content.Store{Name: archive.StoreName, Program: archiveInventoryProgram, Locator: archive.StoreName,
		Rule: "the person's download archive setting", Present: true, Errors: []content.StoreError{}, Placement: content.PlacementLocal}
	if !a.answers(folder) {
		store.Errors = append(store.Errors, content.StoreError{Kind: content.StoreErrorKindOther, Locator: archive.StoreName, Detail: archiveOffline})
		page := archiveSourcePage(content.SourcePageOutcomePage)
		page.Stores = []content.Store{store}
		page.Complete = true
		return page
	}
	objects, truncated := archiveObjects(a.listing())
	if truncated {
		store.Errors = append(store.Errors, content.StoreError{Kind: content.StoreErrorKindOther, Locator: archive.StoreName,
			Detail: "listed the first " + strconv.Itoa(archiveObjectLimit) + " objects"})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.serial++
	token := strconv.FormatInt(a.clock().UnixNano(), 36) + "-" + strconv.FormatInt(a.serial, 36)
	if a.snapshots == nil {
		a.snapshots = map[string]archiveSnapshot{}
	}
	a.snapshots[token] = archiveSnapshot{serial: a.serial, objects: objects}
	for len(a.snapshots) > archiveSnapshots {
		oldest := ""
		for t, s := range a.snapshots {
			if oldest == "" || s.serial < a.snapshots[oldest].serial {
				oldest = t
			}
		}
		delete(a.snapshots, oldest)
	}
	page := archivePage(token, objects, 0, limit)
	page.Stores = []content.Store{store}
	return page
}

// answers probes the folder, bounded by archiveProbeBound whatever the
// probe does. A folder that did not answer is offline without a probe for
// archiveSilentFor, so a sleeping share costs one 3 s wait a minute.
func (a *archiveInventory) answers(folder string) bool {
	a.mu.Lock()
	silent := a.silentFolder == folder && a.clock().Before(a.silentUntil)
	a.mu.Unlock()
	if silent {
		return false
	}
	done := make(chan bool, 1)
	go func() { done <- a.probe(folder) }()
	timer := time.NewTimer(archiveProbeBound)
	defer timer.Stop()
	answered := false
	select {
	case answered = <-done:
	case <-timer.C:
	}
	if !answered {
		a.mu.Lock()
		a.silentFolder, a.silentUntil = folder, a.clock().Add(archiveSilentFor)
		a.mu.Unlock()
	}
	return answered
}

func archivePage(token string, objects []content.ObjectHolders, offset int, limit int64) content.SourcePage {
	page := archiveSourcePage(content.SourcePageOutcomePage)
	end := min(offset+int(limit), len(objects))
	page.Objects = slices.Clone(objects[offset:end])
	if end < len(objects) {
		page.Continuation = archiveContinuation.Encode(cursor.Envelope{Epoch: token, Payload: strconv.Itoa(end)})
	} else {
		page.Complete = true
	}
	return page
}

// Verify answers the store's current page for any target: the archive
// holds no index entry a hold could rest on.
func (a *archiveInventory) Verify(string) (content.SourcePage, error) {
	page := archiveSourcePage(content.SourcePageOutcomePage)
	page.Complete = true
	return page, nil
}

// archiveObjects is one object per SHA-256 the archive's listing knows:
// one OA hashed (hashed), or one the file's name or the share's own sums
// file states (named). Its locator is OA's content name for the digest,
// sha256/<hex>. It answers whether archiveObjectLimit cut the list.
func archiveObjects(listing archive.Listing, ok bool) ([]content.ObjectHolders, bool) {
	if !ok {
		return nil, false
	}
	seen := map[string]int{}
	objects := make([]content.ObjectHolders, 0, min(len(listing.Files), archiveObjectLimit))
	truncated := false
	for _, file := range listing.Files {
		hex, evidence := "", content.EvidenceNone
		if name, named := strings.CutPrefix(file.Path, "sha256/"); named && validArchiveHex(name) {
			hex, evidence = name, content.EvidenceNamed
		}
		if validArchiveHex(file.SHA256) {
			hex, evidence = file.SHA256, content.EvidenceHashed
			if file.Stated {
				evidence = content.EvidenceNamed
			}
		}
		if hex == "" || file.Size < 0 {
			continue
		}
		if i, dup := seen[hex]; dup {
			if evidence == content.EvidenceHashed {
				objects[i].Object.Evidence = evidence
			}
			continue
		}
		if len(objects) >= archiveObjectLimit {
			truncated = true
			break
		}
		seen[hex] = len(objects)
		objects = append(objects, content.ObjectHolders{Store: archive.StoreName, Holds: []content.Hold{}, Object: content.Object{
			Locator: "sha256/" + hex, Size: file.Size, Modified: time.Unix(0, file.Modified).UTC().Format(time.RFC3339Nano),
			Digest: "sha256:" + hex, Evidence: evidence,
		}})
	}
	slices.SortFunc(objects, func(x, y content.ObjectHolders) int { return strings.Compare(x.Object.Locator, y.Object.Locator) })
	return objects, truncated
}

func validArchiveHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// withArchiveSource adds the archive to the served inventory's sources.
func withArchiveSource(sources storageservice.Sources, a *archiveInventory) storageservice.Sources {
	return func(ctx context.Context) []storageservice.DesignatedSource {
		var out []storageservice.DesignatedSource
		if sources != nil {
			out = sources(ctx)
		}
		if source, ok := a.source(); ok {
			out = append(out, source)
		}
		return out
	}
}
