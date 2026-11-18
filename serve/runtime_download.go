package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	download "github.com/openabstractions/abstraction-download/go"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

const (
	downloadBackendNative = "native"
	// downloadBackendNAS is the job-folder backend a 0.8 runtime could pin.
	// 0.9.0 has one NAS path, the download archive; a root pinned to it is
	// moved to the built-in service at start (runtime_download_migrate.go).
	downloadBackendNAS   = "nas"
	downloadProviderFile = "download-provider.json"
)

type downloadProviderConfig struct {
	Backend string `json:"backend"`
	Root    string `json:"root,omitempty"`
}

// configuredDownloadExecutor checks an explicit download root before choosing
// or pinning a provider. The default root continues to use STO-L9.
func configuredDownloadExecutor(ctx context.Context, options runtimeFlags, managed bool, report func(error)) (acceptanceprovider.Executor, error) {
	if options.executeDownloads && !managed {
		if err := downloadserve.PrepareExplicitDownloadRoot(ctx, options.jobRoot, report); err != nil {
			return nil, err
		}
	}
	return managedDownloadExecutor(options.jobRoot, report, options.downloadBackend)
}

// managedDownloadExecutor pins the selected provider beside the acceptance
// root. The acceptance profile remains the authority for existing records;
// this file records the operator's provider choice and its binding.
func managedDownloadExecutor(root string, onError func(error), backend string) (acceptanceprovider.Executor, error) {
	if root == "" {
		return nil, errors.New("runtime: managed download root required")
	}
	backend, err := normalizeDownloadProvider(backend)
	if err != nil {
		return nil, err
	}
	profile, owned, err := acceptanceprovider.RecordedExecutionProfile(root)
	if err != nil {
		return nil, err
	}
	if owned && profile == downloadserve.LegacySinkProfile {
		// Legacy roots predate provider binding. Keep them usable without
		// mutating their metadata from this selection path.
		return downloadserve.LegacySinkExecution{HTTPExecution: downloadserve.HTTPExecution{OnError: onError, Archive: archive.Service{}}}, nil
	}
	if expected := (downloadserve.HTTPExecution{}).Profile(); owned && profile != expected {
		return nil, fmt.Errorf("runtime: download provider %q is incompatible with recorded execution profile %q", backend, profile)
	}
	if err := pinDownloadProvider(root, downloadProviderConfig{Backend: backend}); err != nil {
		return nil, err
	}
	return newDownloadExecutor(onError), nil
}

// normalizeDownloadProvider admits the one built-in provider; empty selects it.
func normalizeDownloadProvider(backend string) (string, error) {
	if backend == "" || backend == downloadBackendNative {
		return downloadBackendNative, nil
	}
	return "", fmt.Errorf("runtime: unsupported download backend %q", backend)
}

func pinDownloadProvider(root string, want downloadProviderConfig) error {
	store := casapi.BoundedFileStore{MaxBytes: 4096}
	path := filepath.Join(root, downloadProviderFile)
	got, found, err := readDownloadProviderPin(root)
	if err != nil {
		return err
	}
	if found {
		if got != want {
			return fmt.Errorf("runtime: download provider binding changed from %s to %s", formatDownloadProvider(got), formatDownloadProvider(want))
		}
		return nil
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		return err
	}
	if err := store.WriteContext(context.Background(), path, casapi.Value{}, append(encoded, '\n')); err != nil {
		if errors.Is(err, cas.ErrMoved) {
			got, found, readErr := readDownloadProviderPin(root)
			if readErr != nil {
				return readErr
			}
			if found && got == want {
				return nil
			}
			if found {
				return fmt.Errorf("runtime: download provider binding changed from %s to %s", formatDownloadProvider(got), formatDownloadProvider(want))
			}
		}
		return err
	}
	return nil
}

func readDownloadProviderPin(root string) (downloadProviderConfig, bool, error) {
	data, err := (casapi.BoundedFileStore{MaxBytes: 4096}).Read(filepath.Join(root, downloadProviderFile))
	if err != nil {
		return downloadProviderConfig{}, false, err
	}
	if data.Data == nil {
		return downloadProviderConfig{}, false, nil
	}
	var got downloadProviderConfig
	if err := json.Unmarshal(data.Data, &got); err != nil {
		return downloadProviderConfig{}, false, fmt.Errorf("runtime: unreadable download provider binding: %w", err)
	}
	return got, true, nil
}

func formatDownloadProvider(c downloadProviderConfig) string {
	if c.Root == "" {
		return c.Backend
	}
	return c.Backend + "@" + c.Root
}

// downloadLive is the runtime's live download status: each download's rate,
// ETA and the word naming what holds it, read by observation [DL-R59,
// DL-R60].
var downloadLive = &download.LiveDownloads{}

// downloadRaises are the person's raises until their records carry them,
// kept in the runtime's state folder [DL-O3].
var downloadRaises = &download.Raises{}

// downloadTitles is the applications directory the download operator names
// apps from, once the runtime composed it [DL-O2].
var downloadTitles atomic.Pointer[applicationDirectory]

// downloadPanels is the runtime's rights, whose admitted Panel images read
// as the Panel's product name in the download operator's rows.
var downloadPanels atomic.Pointer[runtimeRights]

// downloadPanelTitle is the Panel's product name.
const downloadPanelTitle = "OpenAbstractions Panel"

// downloadAppTitle is the Panel's product name for an admitted Panel image,
// the directory's title for program, or false before the directory is
// composed or when it does not name the program.
func downloadAppTitle(program string) (string, bool) {
	if kept, ok := downloadTitleCache.Load(program); ok && time.Since(kept.(downloadTitleEntry).at) < 30*time.Second {
		e := kept.(downloadTitleEntry)
		return e.title, e.ok
	}
	if r := downloadPanels.Load(); r != nil && r.isPanel(program) {
		downloadTitleCache.Store(program, downloadTitleEntry{title: downloadPanelTitle, ok: true, at: time.Now()})
		return downloadPanelTitle, true
	}
	d := downloadTitles.Load()
	if d == nil {
		return "", false
	}
	return d.downloadTitle(program)
}

func newDownloadExecutor(onError func(error)) acceptanceprovider.Executor {
	return downloadserve.HTTPExecution{OnError: onError, Archive: archive.Service{}, Live: downloadLive, Raises: downloadRaises, AppTitle: downloadAppTitle,
		CheckWriteSpace: checkLocalDownloadSpace, SpaceAboveFloor: localSpaceAboveFloor}
}

// downloadTitle is the title of the registered app whose program is
// program, for the download operator's rows [DL-O2]. A directory it cannot
// read in a second answers false, and the row falls back to the program's
// file name.
// A title is kept 30 s, so a page of rows and the Panel's reads each second
// ask the directory about a program once in that time, and a listing that
// holds the job inventory's lock never waits more than 50 ms on it.
func (d *applicationDirectory) downloadTitle(program string) (string, bool) {
	if d == nil {
		return "", false
	}
	if kept, ok := downloadTitleCache.Load(program); ok && time.Since(kept.(downloadTitleEntry).at) < 30*time.Second {
		e := kept.(downloadTitleEntry)
		return e.title, e.ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if !d.lock(ctx) {
		return "", false
	}
	title, ok := "", false
	for _, descriptor := range d.descriptors {
		if identity.SameSubjectProgram(descriptor.Program, program) {
			if t := strings.TrimSpace(descriptor.Title); t != "" {
				title, ok = truncateTitle(t), true
				break
			}
		}
	}
	d.unlock()
	downloadTitleCache.Store(program, downloadTitleEntry{title: title, ok: ok, at: time.Now()})
	return title, ok
}

type downloadTitleEntry struct {
	title string
	ok    bool
	at    time.Time
}

// downloadTitleCache keeps the directory's answers by program.
var downloadTitleCache sync.Map
