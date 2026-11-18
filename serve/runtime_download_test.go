package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

// The built-in provider is the one download provider; the job-folder NAS
// backend is refused as a selection (architect ruling 2026-11-23, B2).
func TestManagedDownloadExecutorAdmitsOnlyTheBuiltInProvider(t *testing.T) {
	root := privatetest.Dir(t)
	if _, err := managedDownloadExecutor(root, nil, "nas"); err == nil {
		t.Fatal("the job-folder NAS backend was accepted")
	}
	if _, found, err := readDownloadProviderPin(root); err != nil || found {
		t.Fatalf("a refused backend was pinned: found=%v err=%v", found, err)
	}
	if _, err := managedDownloadExecutor(root, nil, ""); err != nil {
		t.Fatal(err)
	}
	binding, found, err := readDownloadProviderPin(root)
	if err != nil || !found || binding.Backend != downloadBackendNative {
		t.Fatalf("binding = %+v found=%v err=%v", binding, found, err)
	}
	if _, err := normalizeDownloadProvider("motrix"); err == nil {
		t.Fatal("an unknown backend was accepted")
	}
}

func TestManagedDownloadExecutorConcurrentSelectionInstallsOneBinding(t *testing.T) {
	root := privatetest.Dir(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := managedDownloadExecutor(root, nil, "native")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if b, found, err := readDownloadProviderPin(root); err != nil || !found || b.Backend != downloadBackendNative {
		t.Fatalf("binding after concurrent selection: %+v found=%v err=%v", b, found, err)
	}
}

// stalledNASDelegate stands in for 0.8's job-folder delegate: it accepts
// every handoff and never finishes, as a folder nobody watches did.
type stalledNASDelegate struct{}

func (stalledNASDelegate) Close() error      { return nil }
func (stalledNASDelegate) System() string    { return downloadBackendNAS }
func (stalledNASDelegate) Schemes() []string { return []string{"http", "https"} }
func (stalledNASDelegate) Capabilities() []download.Capability {
	return []download.Capability{download.CapSurvivesProcessExit, download.CapRecoverableSubmission, download.CapVerifies, download.CapDelegates}
}
func (stalledNASDelegate) Start(context.Context, download.Spec, int64) (string, error) {
	return "far-side", nil
}
func (stalledNASDelegate) Locate(context.Context, string) (string, error) { return "", nil }
func (stalledNASDelegate) Poll(context.Context, string) (download.Status, error) {
	return download.Status{State: download.DelegateRunning}, nil
}
func (stalledNASDelegate) Finalize(context.Context, string, string) error { return nil }
func (stalledNASDelegate) Abandon(context.Context, string) error          { return nil }

// nasRoot08 builds the managed job root a 0.8 runtime left when it ran with
// --jobs-download-backend nas: the delegated execution profile, the pin, and
// the given unfinished submissions of caller under their keys.
func nasRoot08(t *testing.T, root string, submissions map[string][]byte) {
	t.Helper()
	provider, err := acceptanceprovider.OpenManaged(root, downloadserve.DelegatedExecution{Delegators: []download.Delegator{stalledNASDelegate{}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.EnableCanonicalSubjects(); err != nil {
		t.Fatal(err)
	}
	history, err := provider.Bind("caller").GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	for key, spec := range submissions {
		accepted, err := provider.Bind("caller").Submit(api.Submission{Identity: api.RequestIdentity{Key: key, HistoryEpoch: history.HistoryEpoch},
			Kind: download.Kind, Spec: spec, RequiredGuarantees: []string{acceptanceprovider.GuaranteeReconciliation}})
		if err != nil || accepted.Outcome != api.AcceptanceOutcomeAccepted {
			t.Fatalf("0.8 submit %s = %+v err=%v", key, accepted, err)
		}
	}
	if err := pinDownloadProvider(root, downloadProviderConfig{Backend: downloadBackendNAS, Root: filepath.Join(filepath.Dir(root), "job-folder")}); err != nil {
		t.Fatal(err)
	}
}

func nasUpstream(t *testing.T, body []byte) (*httptest.Server, *int) {
	t.Helper()
	requests := new(int)
	var mu sync.Mutex
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		*requests++
		mu.Unlock()
		_, _ = w.Write(body)
	}))
	t.Cleanup(upstream.Close)
	oldTransport := http.DefaultTransport
	transport := oldTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // controlled httptest certificate
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
	return upstream, requests
}

// B4: the first 0.9.0 start finds a root pinned to the job-folder backend,
// keeps it aside, resubmits its pending download to the built-in service
// under the app's original key, removes the binding and writes one record.
// The resubmitted download then finishes and the app reads its result under
// the key it used in 0.8.
func TestNASBindingMigrationResubmitsPendingDownloadsUnderTheirKeys(t *testing.T) {
	body := []byte("bytes a 0.8 runtime handed to its network job folder")
	upstream, requests := nasUpstream(t, body)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	root := filepath.Join(privatetest.Dir(t), "jobs")
	nasRoot08(t, root, map[string][]byte{
		"app-original-key": request.Encode(&request.Request{Artifact: request.Artifact{Digest: digest, Size: int64(len(body))}, Sources: []request.Source{{Scheme: "https", Locator: upstream.URL + "/model.gguf"}}}),
		"no-digest":        request.Encode(&request.Request{Sources: []request.Source{{Scheme: "https", Locator: upstream.URL + "/other"}}}),
	})
	var lines []string
	if err := migrateNASBinding(root, func(err error) { lines = append(lines, err.Error()) }); err != nil {
		t.Fatal(err)
	}
	record, found, err := readNASMigration(nasMigrationPath(root))
	if err != nil || !found || !record.Done || record.Resubmitted != 1 || record.NotMoved != 1 {
		t.Fatalf("migration record = %+v found=%v err=%v", record, found, err)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "1 unfinished downloads moved") {
		t.Fatalf("migration lines = %q", lines)
	}
	if kept, found, err := readDownloadProviderPin(record.Moved); err != nil || !found || kept.Backend != downloadBackendNAS {
		t.Fatalf("the kept 0.8 root lost its binding: %+v found=%v err=%v", kept, found, err)
	}
	if _, found, err := readDownloadProviderPin(root); err != nil || found {
		t.Fatalf("the binding stayed on the job root: found=%v err=%v", found, err)
	}
	// The runtime's own selection now starts the built-in service on it.
	executor, err := managedDownloadExecutor(root, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := acceptanceprovider.OpenManaged(root, executor)
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.EnableCanonicalSubjects(); err != nil {
		t.Fatal(err)
	}
	history, err := provider.Bind("caller").GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	identity := api.RequestIdentity{Key: "app-original-key", HistoryEpoch: history.HistoryEpoch}
	deadline := time.Now().Add(20 * time.Second)
	for {
		runDownloadExecutorPass(t, provider)
		observed, err := provider.BindOperations("caller").ObserveWork(identity)
		if err == nil && observed.Snapshot != nil && observed.Snapshot.State.String() == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the resubmitted download did not finish: %+v err=%v", observed, err)
		}
	}
	chunk, err := provider.BindOperations("caller").ReadResult(identity, 0, 1024)
	if err != nil || chunk.Chunk == nil || string(chunk.Chunk.Data) != string(body) {
		t.Fatalf("result = %+v err=%v", chunk, err)
	}
	if *requests != 1 {
		t.Fatalf("upstream requests = %d", *requests)
	}
	// A later start finds nothing to move.
	if err := migrateNASBinding(root, func(err error) { t.Errorf("second start: %v", err) }); err != nil {
		t.Fatal(err)
	}
}

// A start that stopped after keeping the 0.8 root and before resubmitting
// finishes the move on the next start.
func TestNASBindingMigrationFinishesAfterAnInterruptedStart(t *testing.T) {
	root := filepath.Join(privatetest.Dir(t), "jobs")
	spec := request.Encode(&request.Request{Artifact: request.Artifact{Digest: "sha256:" + strings.Repeat("ab", 32), Size: 7},
		Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/inert"}}})
	nasRoot08(t, root, map[string][]byte{"interrupted": spec})
	moved := root + ".nas-interrupted"
	if err := writeNASMigration(nasMigrationPath(root), nasMigration{Moved: moved}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := migrateNASBinding(root, nil); err != nil {
		t.Fatal(err)
	}
	record, _, err := readNASMigration(nasMigrationPath(root))
	if err != nil || !record.Done || record.Resubmitted != 1 || record.Moved != moved {
		t.Fatalf("record = %+v err=%v", record, err)
	}
	works, _, err := acceptanceprovider.ListUnfinished(root, downloadserve.HTTPExecution{})
	if err != nil || len(works) != 1 || works[0].Submission.Identity.Key != "interrupted" || works[0].Binding.Scope != "caller" {
		t.Fatalf("resubmitted work = %+v err=%v", works, err)
	}
}

// A root the built-in service owns, or one with no pin, is left as it is.
func TestNASBindingMigrationLeavesOtherRootsAlone(t *testing.T) {
	root := filepath.Join(privatetest.Dir(t), "jobs")
	if err := migrateNASBinding(root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := managedDownloadExecutor(root, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := migrateNASBinding(root, nil); err != nil {
		t.Fatal(err)
	}
	if _, found, err := readNASMigration(nasMigrationPath(root)); err != nil || found {
		t.Fatalf("a record was written: found=%v err=%v", found, err)
	}
}

func runDownloadExecutorPass(t *testing.T, provider *acceptanceprovider.Provider) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	err := provider.Execute(ctx)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// A record naming any folder but the root's own kept sibling moves nothing:
// the migration reads only the root it set aside (security review).
func TestNASBindingMigrationReadsOnlyItsKeptRoot(t *testing.T) {
	state := privatetest.Dir(t)
	root := filepath.Join(state, "jobs")
	elsewhere := filepath.Join(state, "elsewhere")
	spec := request.Encode(&request.Request{Artifact: request.Artifact{Digest: "sha256:" + strings.Repeat("ef", 32), Size: 7},
		Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/inert"}}})
	nasRoot08(t, elsewhere, map[string][]byte{"forged": spec})
	if err := writeNASMigration(nasMigrationPath(root), nasMigration{Moved: elsewhere}); err != nil {
		t.Fatal(err)
	}
	if err := migrateNASBinding(root, nil); err != nil {
		t.Fatal(err)
	}
	if works, _, err := acceptanceprovider.ListUnfinished(root, downloadserve.HTTPExecution{}); err != nil || len(works) != 0 {
		t.Fatalf("a forged record moved work: %+v err=%v", works, err)
	}
	if kept, _, err := acceptanceprovider.ListUnfinished(elsewhere, downloadserve.DelegatedExecution{}); err != nil || len(kept) != 1 {
		t.Fatalf("the named folder changed: %+v err=%v", kept, err)
	}
}

// A kept root that cannot be read finishes the move without its work, and
// the runtime starts on the built-in provider: the kept root stays.
func TestNASBindingMigrationFinishesOverAnUnreadableKeptRoot(t *testing.T) {
	root := filepath.Join(privatetest.Dir(t), "jobs")
	nasRoot08(t, root, nil)
	moved := root + ".nas-unreadable"
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moved, "acceptance", "owner.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeNASMigration(nasMigrationPath(root), nasMigration{Moved: moved}); err != nil {
		t.Fatal(err)
	}
	var lines []string
	if err := migrateNASBinding(root, func(err error) { lines = append(lines, err.Error()) }); err != nil {
		t.Fatal(err)
	}
	record, _, err := readNASMigration(nasMigrationPath(root))
	if err != nil || !record.Done || !record.Unread {
		t.Fatalf("record = %+v err=%v lines=%q", record, err, lines)
	}
	if _, err := managedDownloadExecutor(root, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, "acceptance")); err != nil {
		t.Fatalf("the kept root went: %v", err)
	}
}
