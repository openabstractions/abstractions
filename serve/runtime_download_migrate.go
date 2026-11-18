package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	download "github.com/openabstractions/abstraction-download/go"
	"github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	contentdigest "github.com/openabstractions/abstraction-storage/go/digest"
)

// A 0.8 runtime could pin its managed job root to the job-folder NAS backend
// (download-provider.json with backend nas). 0.9.0 has one NAS path, the
// download archive (architect ruling 2026-11-23, B4). At the first start
// that finds such a pin, the runtime moves the root aside whole, keeps it,
// and resubmits each unfinished download to the built-in download service
// in a fresh root under its original caller binding and idempotency key. The
// journals and records are parsed by the job provider's strict decoders and
// the generated job and request codecs. A resubmitted request carries only
// the artifact's digest and size and its sources; the built-in service
// derives the result from them. Download reuse by digest (DL-R28) makes a
// later submission of the same artifact free. One record beside the root
// states the count moved, and the runtime writes one log line.

// nasMigrationFile is the record beside the managed job root.
const nasMigrationFile = "download-migration.json"

// nasMigrationRecordBytes bounds the record.
const nasMigrationRecordBytes = 4096

type nasMigration struct {
	// Moved is the kept 0.8 root the unfinished work is read from.
	Moved string `json:"moved"`
	Done  bool   `json:"done"`
	// Resubmitted and NotMoved count the unfinished downloads.
	Resubmitted int `json:"resubmitted"`
	NotMoved    int `json:"not_moved"`
	// Unread is whether the kept root could not be read; its work stays there.
	Unread bool      `json:"unread,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

func nasMigrationPath(root string) string {
	return filepath.Join(filepath.Dir(filepath.Clean(root)), nasMigrationFile)
}

func readNASMigration(path string) (nasMigration, bool, error) {
	data, err := (casapi.BoundedFileStore{MaxBytes: nasMigrationRecordBytes}).Read(path)
	if err != nil || data.Data == nil {
		return nasMigration{}, false, err
	}
	var m nasMigration
	if err := json.Unmarshal(data.Data, &m); err != nil {
		return nasMigration{}, false, fmt.Errorf("runtime downloads: unreadable migration record: %w", err)
	}
	return m, true, nil
}

func writeNASMigration(path string, m nasMigration) error {
	encoded, err := json.Marshal(m)
	if err != nil {
		return err
	}
	store := casapi.BoundedFileStore{MaxBytes: nasMigrationRecordBytes}
	current, err := store.Read(path)
	if err != nil {
		return err
	}
	return store.WriteContext(context.Background(), path, current, append(encoded, '\n'))
}

// migrateNASBinding moves a root pinned to the job-folder backend to the
// built-in service, or finishes a move an earlier start began. A root with
// no such pin is left as it is.
func migrateNASBinding(root string, report func(error)) error {
	if root == "" {
		return nil
	}
	if report == nil {
		report = func(error) {}
	}
	root = filepath.Clean(root)
	recordPath := nasMigrationPath(root)
	record, found, err := readNASMigration(recordPath)
	if err != nil {
		// The record is the runtime's own; an unreadable one is decided
		// again from the pin.
		report(err)
		found = false
	}
	if found && !record.Done && record.Moved != "" {
		if keptRoot(root, record.Moved) {
			return resubmitNASWork(root, recordPath, record, report)
		}
		// The move never happened, or the record names no kept root; the
		// pin below decides again.
	}
	pin, pinned, err := readDownloadProviderPin(root)
	if err != nil || !pinned || pin.Backend != downloadBackendNAS {
		return err
	}
	lease, err := acceptanceprovider.AcquireHost(root)
	if err != nil {
		return fmt.Errorf("runtime downloads: the job root is in use: %w", err)
	}
	//unchecked: the lease only proves no other host serves the root before the move
	lease.Close()
	record = nasMigration{Moved: root + ".nas-" + time.Now().UTC().Format("20060102T150405Z")}
	if err := writeNASMigration(recordPath, record); err != nil {
		return err
	}
	if err := os.Rename(root, record.Moved); err != nil {
		return fmt.Errorf("runtime downloads: keep the network job folder's root: %w", err)
	}
	return resubmitNASWork(root, recordPath, record, report)
}

// keptRoot reports whether moved is the aside name migrateNASBinding gives
// root: a plain directory beside it, never a link.
func keptRoot(root, moved string) bool {
	moved = filepath.Clean(moved)
	if filepath.Dir(moved) != filepath.Dir(root) || !strings.HasPrefix(filepath.Base(moved), filepath.Base(root)+".nas-") {
		return false
	}
	info, err := os.Lstat(moved)
	return err == nil && info.IsDir() && info.Mode()&(os.ModeSymlink|os.ModeIrregular) == 0
}

// resubmitNASWork resubmits the kept root's unfinished downloads into a
// fresh root at root and marks the record done.
func resubmitNASWork(root, recordPath string, record nasMigration, report func(error)) error {
	works, unreadable, err := listKept(record.Moved)
	if err != nil {
		// The kept root stays as it is; the move finishes without its work.
		report(fmt.Errorf("downloads: the kept job root at %s was not read, so its unfinished downloads were not moved: %v", record.Moved, err))
		works, record.Unread = nil, true
	}
	lease, err := acceptanceprovider.AcquireHost(root)
	if err != nil {
		return fmt.Errorf("runtime downloads: the job root is in use: %w", err)
	}
	defer lease.Close()
	provider, err := acceptanceprovider.OpenManaged(root, newDownloadExecutor(report))
	if err != nil {
		return fmt.Errorf("runtime downloads: open the built-in download root: %w", err)
	}
	if err := provider.EnableCanonicalSubjects(); err != nil {
		return err
	}
	resubmitted, notMoved := 0, unreadable
	for _, work := range works {
		if resubmitMovedDownload(provider, work) {
			resubmitted++
		} else {
			notMoved++
		}
	}
	record.Done, record.Resubmitted, record.NotMoved, record.At = true, resubmitted, notMoved, time.Now().UTC()
	if err := writeNASMigration(recordPath, record); err != nil {
		return err
	}
	report(fmt.Errorf("downloads: the network job folder binding is removed; %d unfinished downloads moved to the built-in download service, %d not moved; the old job root is kept at %s", resubmitted, notMoved, record.Moved))
	return nil
}

// listKept reads the kept root's unfinished work under the execution its
// recorded profile names.
func listKept(moved string) ([]acceptanceprovider.UnfinishedWork, int, error) {
	profile, _, err := acceptanceprovider.RecordedExecutionProfile(moved)
	if err != nil {
		return nil, 0, err
	}
	var kept acceptanceprovider.Executor = downloadserve.DelegatedExecution{}
	if profile == (downloadserve.HTTPExecution{}).Profile() {
		kept = downloadserve.HTTPExecution{}
	}
	return acceptanceprovider.ListUnfinished(moved, kept)
}

// resubmitMovedDownload submits one unfinished download under its original
// binding and key, and answers whether the built-in service accepted it.
func resubmitMovedDownload(provider *acceptanceprovider.Provider, work acceptanceprovider.UnfinishedWork) bool {
	// Work a remote peer submitted stays with the kept root: its receiver's
	// admission is that peer's boundary, which this move does not repeat.
	if work.Submission.Kind != download.Kind || work.Binding.Origin == "remote" {
		return false
	}
	spec, ok := nasResubmittedRequest(work.Submission.Spec)
	if !ok {
		return false
	}
	bound := provider.BindBinding(work.Binding)
	window, err := bound.GetHistoryWindow()
	if err != nil || window.HistoryEpoch == "" {
		return false
	}
	result, err := bound.Submit(api.Submission{
		Identity:           api.RequestIdentity{Key: work.Submission.Identity.Key, HistoryEpoch: window.HistoryEpoch},
		Kind:               download.Kind,
		Spec:               spec,
		RequiredGuarantees: work.Submission.RequiredGuarantees,
	})
	return err == nil && result.Outcome == api.AcceptanceOutcomeAccepted
}

// nasResubmittedRequest is the request a resubmission carries: the stored
// payload decoded by the generated request codec, which admits no path, with
// a canonical SHA-256 digest required. A request without one is not moved:
// its result has no digest to derive from.
func nasResubmittedRequest(spec []byte) ([]byte, bool) {
	decoded, err := request.DecodeRequest(spec)
	if err != nil {
		decoded, err = request.DecodeRequest(append([]byte(strings.TrimRight(string(spec), "\n")), '\n'))
	}
	if err != nil || decoded == nil {
		return nil, false
	}
	if !strings.HasPrefix(decoded.Artifact.Digest, "sha256:") || !contentdigest.Valid(decoded.Artifact.Digest) || len(decoded.Sources) == 0 {
		return nil, false
	}
	return request.EncodeRequest(decoded), true
}
