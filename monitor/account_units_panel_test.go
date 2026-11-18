package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	job "github.com/openabstractions/abstraction-job/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// heldDownloads prepares downloads as the runtime does and never starts one:
// the test moves each job itself, and nothing reaches the network.
type heldDownloads struct{ downloadserve.HTTPExecution }

func (heldDownloads) Serve(ctx context.Context, _ job.Store) error { <-ctx.Done(); return nil }
func (heldDownloads) ServeWithSubjectLookup(ctx context.Context, _ job.Store, _ acceptanceprovider.SubjectLookup) error {
	<-ctx.Done()
	return nil
}

// unitsRuntime starts a runtime whose operator profile is permitted, binds the
// Panel to it, and returns its job folder.
func unitsRuntime(t *testing.T) string {
	t.Helper()
	return unitsRuntimeWith(t, heldDownloads{})
}

// unitsRuntimeWith is unitsRuntime with the runtime's job executor.
func unitsRuntimeWith(t *testing.T, executor acceptanceprovider.Executor) string {
	t.Helper()
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	dir := t.TempDir()
	prefix := fixtureName("panel-units")
	o := host.Options{Endpoint: listen.Endpoint(prefix), LogEndpoint: listen.Endpoint(prefix + "l"), ConfigEndpoint: listen.Endpoint(prefix + "c"), JobEndpoint: listen.Endpoint(prefix + "j"),
		JobRoot: filepath.Join(dir, "jobs"), JobOwner: "panel-units-owner", JobExecutor: executor,
		// The person granted the Panel abstraction.job/inventory.read and
		// acceptance.cancel; the rights decision itself is tested in the
		// runtime (TestAccountUnitReadsAreDecidedPerCall).
		JobMethodPolicy: func(context.Context, *identity.Peer, string, string) error { return nil }}
	onFixtureNamespace(t, &o)
	h, err := host.Listen(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		h.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runtime failed to stop")
		}
	})
	t.Setenv("ABSTRACTION_RUNTIME_ENDPOINT", o.Endpoint)
	trustPanelRuntime(t, o.Endpoint)
	return o.JobRoot
}

// submitSetupInstall submits a four-file model through Setup's own group
// transfer and returns each file's operation id, the first file first.
func submitSetupInstall(t *testing.T, ctx context.Context, name string) []string {
	t.Helper()
	transfer := setup.PublicTransfer{Machine: panelMachine(), LocalOnly: true}
	var pins []setup.PinnedDownload
	var works []setup.WorkIdentity
	for i, file := range []string{"Diffusion model", "Text encoder", "Image decoder", "Tokenizer"} {
		sum := sha256.Sum256([]byte(name + file))
		pin := setup.PinnedDownload{URL: "https://huggingface.co/fixture/" + name + "/resolve/" + strings.Repeat("0", 40) + "/" + strings.ReplaceAll(file, " ", "-"),
			SHA256: hex.EncodeToString(sum[:]), Bytes: int64(400 - 100*i), Label: file}
		work, err := transfer.Reserve(ctx, pin, fmt.Sprintf("%s-%d", name, i))
		if err != nil {
			t.Fatal(err)
		}
		pins, works = append(pins, pin), append(works, work)
	}
	if err := transfer.SubmitGroup(ctx, name, pins, works); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, w := range works {
		jobs, err := panelMachine().RestoreJobs(ctx, w.OperationsBinding)
		if err != nil {
			t.Fatal(err)
		}
		v, err := jobs.ObserveWork(ctx, api.RequestIdentity{Key: w.Key, HistoryEpoch: w.HistoryEpoch})
		if err != nil || v.Snapshot == nil {
			t.Fatalf("observe %s: %+v %v", w.Key, v, err)
		}
		ids = append(ids, v.Snapshot.Receipt.OperationID)
	}
	return ids
}

// progress moves one job as the download executor would.
func progress(t *testing.T, root, id string, done, total int64) {
	t.Helper()
	store, err := job.NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	held, err := store.Claim(id, "panel-units-test", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(id, held.Lease.Epoch, func(r *job.Record) error {
		r.Progress.Done, r.Progress.Total = done, total
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestActivityShowsASetupInstallAsOneUnit(t *testing.T) {
	own(t)
	root := unitsRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ids := submitSetupInstall(t, ctx, "Z-Image-Turbo")
	for i, done := range []int64{300, 100, 0, 0} {
		progress(t, root, ids[i], done, int64(400-100*i))
	}
	p := &servicePanel{}
	h := p.handler("test-key")
	r := panelRequest(t, h, "/account-work", nil)
	var page api.WorkUnitPage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
		t.Fatalf("listing: %d %s", r.Code, r.Body.String())
	}
	if page.Outcome != api.InventoryOutcomePage || len(page.Units) != 1 {
		t.Fatalf("a Setup install listed as %s", r.Body.String())
	}
	u := page.Units[0]
	if u.Head != ids[0] || !u.Group || u.Operations != 4 || u.Label != "Z-Image-Turbo" || u.State != api.WorkStateRunning || u.Progress != (api.WorkProgress{Done: 400, Total: 1000}) {
		t.Fatalf("the install's row %+v", u)
	}
	r = panelRequest(t, h, "/account-work?unit="+ids[2], nil)
	var tree api.WorkTree
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &tree) != nil || tree.Outcome != api.ObservationOutcomeObserved || len(tree.Nodes) != 4 || tree.Nodes[0].Snapshot.Receipt.OperationID != ids[0] {
		t.Fatalf("expanding the install: %d %s", r.Code, r.Body.String())
	}
	for i, n := range tree.Nodes {
		if want := int64(min(i, 1)); n.Depth != want {
			t.Fatalf("file %d at depth %d", i, n.Depth)
		}
	}
	// Cancel on the row cancels every file.
	r = panelRequest(t, h, "/account-work", map[string]string{"operation": u.Head})
	if r.Code != 200 || !strings.Contains(r.Body.String(), "requested") {
		t.Fatalf("cancel: %d %s", r.Code, r.Body.String())
	}
	r = panelRequest(t, h, "/account-work?unit="+u.Head, nil)
	_ = json.Unmarshal(r.Body.Bytes(), &tree)
	for _, n := range tree.Nodes {
		if !n.Snapshot.CancellationRequested {
			t.Fatalf("a file kept running after Cancel: %s", r.Body.String())
		}
	}
}

// olderRuntime is a runtime from before units of work: ListAccountUnits
// answers unknown_method, as the generated dispatcher does for a method it
// does not serve.
type olderRuntime struct{ *client.JobOperatorClient }

func (olderRuntime) ListAccountUnits(context.Context, string, int64) (api.WorkUnitPage, error) {
	return api.WorkUnitPage{}, &api.ServiceError{Code: api.ServiceErrorCodeUnknownMethod, Message: "unknown method"}
}

func TestActivityFallsBackToJobsOnAnOlderRuntime(t *testing.T) {
	own(t)
	unitsRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ids := submitSetupInstall(t, ctx, "Older-Runtime-Model")
	operator, err := panelMachine().ResolveJobOperator(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	accountUnitsFallbackLogged.Store(false)
	for range 2 {
		page, err := accountUnits(ctx, olderRuntime{operator}, "")
		if err != nil || page.Outcome != api.InventoryOutcomePage || len(page.Units) != len(ids) {
			t.Fatalf("fallback page %+v %v", page, err)
		}
		for _, u := range page.Units {
			if u.Operations != 1 || u.Group || u.Label == "" {
				t.Fatalf("a job of an older runtime %+v", u)
			}
		}
	}
	if n := strings.Count(logged.String(), "ListAccountUnits answered unknown_method"); n != 1 {
		t.Fatalf("%d log lines: %q", n, logged.String())
	}
}

// TestServeActivityUnitsForScreenshots serves the Panel against a fixture
// runtime holding one Setup install mid-download, for
// scripts/panel_screenshots.py --panel-url. It runs only when
// OA_PANEL_SHOT_DIR names a folder: it writes the Panel's URL to url.txt
// there and serves until a file named stop appears, or ten minutes pass.
// TestMain keeps the Panel's per-user folders in a fresh temporary home.
func TestServeActivityUnitsForScreenshots(t *testing.T) {
	dir := os.Getenv("OA_PANEL_SHOT_DIR")
	if dir == "" {
		t.Skip("OA_PANEL_SHOT_DIR is not set")
	}
	root := unitsRuntime(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ids := submitSetupInstall(t, ctx, "Z-Image-Turbo")
	for i, done := range []int64{3 << 30, 1 << 30, 120 << 20, 0} {
		progress(t, root, ids[i], done, []int64{6 << 30, 2 << 30, 160 << 20, 2 << 20}[i])
	}
	transfer := setup.PublicTransfer{Machine: panelMachine(), LocalOnly: true}
	sum := sha256.Sum256([]byte("llama-server"))
	pin := setup.PinnedDownload{URL: "https://github.com/fixture/llama.cpp/releases/download/b1/llama-server.zip", SHA256: hex.EncodeToString(sum[:]), Bytes: 40 << 20, Label: "llama.cpp engine"}
	work, err := transfer.Reserve(ctx, pin, "engine")
	if err != nil {
		t.Fatal(err)
	}
	if err := transfer.Submit(ctx, pin, work); err != nil {
		t.Fatal(err)
	}
	const key = "shot-key"
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &servicePanel{}
	server := &http.Server{Handler: p.handler(key)}
	go server.Serve(listener)
	defer server.Close()
	if err := os.WriteFile(filepath.Join(dir, "url.txt"), []byte("http://"+listener.Addr().String()+"/?k="+key), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
