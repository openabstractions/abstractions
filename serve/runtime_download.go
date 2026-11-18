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
	downloadoperators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	resclient "github.com/openabstractions/abstraction-resource/go/client"
	"github.com/openabstractions/abstraction-resource/go/wake"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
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
	leases := &runtimeLeases{options: options, report: report}
	return managedDownloadExecutorWaking(options.jobRoot, report, options.downloadBackend, leases)
}

// downloadLeases is every lease ability wake.Holder uses: the plain calls,
// the acquire for an enforcer's authenticated subject and the label.
type downloadLeases interface {
	wake.Leases
	AcquireForContext(context.Context, rwire.Subject, string, int64, time.Duration) (resclient.AcquireResult, error)
	LabelContext(context.Context, string, string) (resclient.LeaseChange, error)
}

var (
	_ downloadLeases = (*runtimeLeases)(nil)
	_ downloadLeases = (*resclient.Client)(nil)
	_ downloadLeases = absentLeases{}
)

// runtimeLeases names this runtime's resource service at a download's first
// lease call, so configuring downloads looks up no endpoint.
type runtimeLeases struct {
	options runtimeFlags
	report  func(error)
	once    sync.Once
	leases  downloadLeases
}

func (r *runtimeLeases) bound() downloadLeases {
	r.once.Do(func() {
		endpoint, err := resourceTableEndpoint(r.options)
		var transport listen.FrameClient
		if err == nil {
			transport, err = runtimeSelfTransport(endpoint)
		}
		if err != nil {
			if r.report != nil {
				r.report(err)
			}
			r.leases = absentLeases{err: err}
			return
		}
		r.leases = resclient.NewWithTransport(transport)
	})
	return r.leases
}

func (r *runtimeLeases) AcquireContext(ctx context.Context, resource string, amount int64, d time.Duration) (resclient.AcquireResult, error) {
	return r.bound().AcquireContext(ctx, resource, amount, d)
}

func (r *runtimeLeases) AcquireForContext(ctx context.Context, subject rwire.Subject, resource string, amount int64, d time.Duration) (resclient.AcquireResult, error) {
	return r.bound().AcquireForContext(ctx, subject, resource, amount, d)
}

func (r *runtimeLeases) LabelContext(ctx context.Context, lease, text string) (resclient.LeaseChange, error) {
	return r.bound().LabelContext(ctx, lease, text)
}

func (r *runtimeLeases) RenewContext(ctx context.Context, lease string) (resclient.LeaseChange, error) {
	return r.bound().RenewContext(ctx, lease)
}

func (r *runtimeLeases) ReleaseContext(ctx context.Context, lease string) (resclient.LeaseChange, error) {
	return r.bound().ReleaseContext(ctx, lease)
}

// managedDownloadExecutor pins the selected provider beside the acceptance
// root. The acceptance profile remains the authority for existing records;
// this file records the operator's provider choice and its binding.
func managedDownloadExecutor(root string, onError func(error), backend string) (acceptanceprovider.Executor, error) {
	return managedDownloadExecutorWaking(root, onError, backend, nil)
}

// managedDownloadExecutorWaking is managedDownloadExecutor whose jobs hold
// the machine awake through leases, this runtime's resource service.
func managedDownloadExecutorWaking(root string, onError func(error), backend string, leases wake.Leases) (acceptanceprovider.Executor, error) {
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
	return newWakingDownloadExecutor(onError, leases), nil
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

// downloadConfirm holds Delete partial file for the person on the caller's
// route through the runtime's one gate. The
// error is the sentence the caller reads.
func downloadConfirm(ctx context.Context, peer *identity.Peer, caller *acceptanceprovider.AuthenticatedSubject, act downloadserve.HeldAct, perform func(context.Context) any) (any, error) {
	return downloadPanels.Load().operatorChanges().confirmDownload(ctx, peer, caller, act, perform)
}

func (c *rightsChanges) confirmDownload(ctx context.Context, peer *identity.Peer, caller *acceptanceprovider.AuthenticatedSubject, act downloadserve.HeldAct, perform func(context.Context) any) (any, error) {
	if caller == nil {
		return nil, errors.New("Not deleted: the caller is not known.")
	}
	done, err := c.operatorRoute(ctx, peer, rwire.Subject{Account: caller.Account, Program: caller.Program},
		heldAct{key: act.Key, words: act.Words, detail: act.Detail, action: act.Action, resource: act.Resource, panelAsked: true,
			outcome: func(result any) string {
				if r, ok := result.(downloadoperators.DeletePartialResult); ok && r.Outcome != downloadoperators.DeletePartialOutcomeDeleted {
					return string(r.Outcome)
				}
				return ""
			}},
		func(ctx context.Context, _ changeRoute) any { return perform(ctx) })
	switch {
	case err == nil:
		return done, nil
	case errors.Is(err, errHeldNoPresenter):
		return nil, err
	}
	if errors.Is(err, errHeldUnavailable) && err != errHeldUnavailable {
		return nil, errors.New("Not deleted: " + err.Error())
	}
	return nil, errors.New("Not deleted: " + err.Error() + ".")
}

func newDownloadExecutor(onError func(error)) acceptanceprovider.Executor {
	return newWakingDownloadExecutor(onError, nil)
}

// newWakingDownloadExecutor's jobs hold the machine awake through leases,
// the resource service of the runtime that runs them.
func newWakingDownloadExecutor(onError func(error), leases wake.Leases) acceptanceprovider.Executor {
	return downloadserve.HTTPExecution{OnError: onError, Archive: archive.Service{}, Live: downloadLive, Raises: downloadRaises, AppTitle: downloadAppTitle, Confirm: downloadConfirm,
		CheckWriteSpace: checkLocalDownloadSpace, SpaceAboveFloor: localSpaceAboveFloor, WakeLeases: leases}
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

// absentLeases stands in for a resource service this runtime could not name:
// every lease call fails, so a download holds nothing and never reaches
// another runtime's service.
type absentLeases struct{ err error }

func (a absentLeases) AcquireContext(context.Context, string, int64, time.Duration) (resclient.AcquireResult, error) {
	return resclient.AcquireResult{}, a.err
}

func (a absentLeases) AcquireForContext(context.Context, rwire.Subject, string, int64, time.Duration) (resclient.AcquireResult, error) {
	return resclient.AcquireResult{}, a.err
}

func (a absentLeases) LabelContext(context.Context, string, string) (resclient.LeaseChange, error) {
	return resclient.LeaseChange{}, a.err
}

func (a absentLeases) RenewContext(context.Context, string) (resclient.LeaseChange, error) {
	return resclient.LeaseChange{}, a.err
}

func (a absentLeases) ReleaseContext(context.Context, string) (resclient.LeaseChange, error) {
	return resclient.LeaseChange{}, a.err
}
