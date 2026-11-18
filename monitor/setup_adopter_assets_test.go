package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// standInZIP is a ZIP of the named files, with the digest a pin names.
func standInZIP(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0o600)
		member, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(member, files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(out.Bytes())
	return out.Bytes(), hex.EncodeToString(sum[:])
}

// standInApps builds a ComfyUI app ZIP with a source ZIP its provenance
// names, and the pins document for it in adopter_assets.json's schema. It
// returns the pins and the app's bytes.
func standInApps(t *testing.T) ([]byte, map[setup.AppID][]byte) {
	t.Helper()
	// The existing canonical producer exports this inert native-row fixture.
	raw, err := os.ReadFile("internal/setup/testdata/native_producer_catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var exported struct {
		Row map[string]any `json:"row"`
	}
	if err := json.Unmarshal(raw, &exported); err != nil {
		t.Fatal(err)
	}
	row := exported.Row
	delete(row, "release_tag")
	data, sha := standInZIP(t, map[string]string{"launch-helper.exe": "inert native image", "archive-tool/7zr.exe": "inert decoder", "oa-control/control.py": "inert control", "OA-PROVENANCE.json": "{}"})
	row["binary_sha256"], row["binary_bytes"] = sha, len(data)
	row["peak_bytes"] = 4 << 20
	// ComfyUI runs its torch from the PyTorch component, whose row the
	// native document carries beside it.
	inputs, inputsSHA := standInZIP(t, map[string]string{"python/python.exe": "inert interpreter"})
	pytorch := map[string]any{"id": "pytorch", "binary_zip": "pytorch-inputs.zip", "binary_sha256": inputsSHA, "binary_bytes": len(inputs),
		"source_zip": "pytorch-source.zip", "source_sha256": strings.Repeat("d", 64), "source_bytes": 10,
		"source_commit": strings.Repeat("e", 40), "source_url": "https://github.com/openabstractions/abstractions/commit/" + strings.Repeat("e", 40),
		"signer": "unsigned", "version": "2.11.0", "platform": "windows/amd64", "peak_bytes": 4 << 20, "license": "BSD-3-Clause",
		"publisher": "openabstractions", "install_identity": "pt", "action": "archive_per_user"}
	pins, err := json.Marshal(map[string]any{"schema": 2, "release_tag": "v0.8.0", "apps": []any{row, pytorch}})
	if err != nil {
		t.Fatal(err)
	}
	return pins, map[setup.AppID][]byte{setup.ComfyUI: data}
}

// standInJournal is a Setup journal in a temporary folder whose catalog
// carries the stand-in pins.
func standInJournal(t *testing.T, pins []byte) setup.Journal {
	t.Helper()
	journal, err := setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}.WithAdopterAssets(pins)
	if err != nil {
		t.Fatalf("the stand-in pins document is not in the release schema: %v", err)
	}
	return journal
}

func requirePinnedPlatform(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("the OA app builds are pinned for windows/amd64")
	}
}

// Setup installs no ComfyUI (owner, 2026-11-11): a pins document's ComfyUI
// row offers no package, a plan naming ComfyUI is blocked, and the picture
// engine stays offered without it.
func TestSetupOffersNoComfyBuild(t *testing.T) {
	requirePinnedPlatform(t)
	pins, _ := standInApps(t)
	journal := standInJournal(t, pins)
	call := installHandler(t, &journal)
	stubOverviewMachine(t)
	overview := call("GET", "/setup/overview", "")
	var offered setupOverview
	if overview.Code != 200 || json.Unmarshal(overview.Body.Bytes(), &offered) != nil || slices.Contains(offered.Offered, setup.ComfyUI) {
		t.Fatalf("the Setup page is offered the OA build of ComfyUI: %d %s", overview.Code, overview.Body.String())
	}
	if engine := journal.Catalog().PictureEngine(setup.ComfyUI); slices.Contains(offered.Offered, engine) && offered.PictureEngine != engine {
		t.Fatalf("picture engine %q, want %q", offered.PictureEngine, engine)
	}
	got := call("POST", "/setup/plan", `{"selected":["comfyui"]}`)
	var review setupPlanReview
	if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &review) != nil || review.Preparable || len(review.Blockers) == 0 {
		t.Fatalf("a plan naming ComfyUI is not blocked: %d %s", got.Code, got.Body.String())
	}
}

// panelTreeDigest names every file and folder under root with its digest.
func panelTreeDigest(t *testing.T, root string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			tree[rel] = "dir"
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		tree[rel] = hex.EncodeToString(sum[:])
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return tree
}

func writePanelFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fixture"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func maps2Equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if other, ok := b[key]; !ok || other != value {
			return false
		}
	}
	return true
}

// panelTransfer hands Setup's runner the stand-in bytes as a completed
// public download.
type panelTransfer struct {
	data []byte
	work setup.WorkIdentity
}

func (f *panelTransfer) Reserve(_ context.Context, _ setup.PinnedDownload, key string) (setup.WorkIdentity, error) {
	f.work = setup.WorkIdentity{Key: key, HistoryEpoch: "epoch",
		Binding:           client.JobsBinding{Endpoint: "accept", LogicalOwner: "owner"},
		OperationsBinding: client.JobsBinding{Endpoint: "operations", LogicalOwner: "owner"}}
	return f.work, nil
}
func (f *panelTransfer) Submit(context.Context, setup.PinnedDownload, setup.WorkIdentity) error {
	return nil
}
func (f *panelTransfer) Observe(context.Context, setup.WorkIdentity) (setup.TransferObservation, error) {
	return setup.TransferObservation{State: "complete", Done: int64(len(f.data)), Total: int64(len(f.data))}, nil
}
func (f *panelTransfer) Copy(_ context.Context, _ setup.WorkIdentity, dst io.Writer) (int64, error) {
	return io.Copy(dst, bytes.NewReader(f.data))
}

func installHandlerFor(handler http.Handler) func(method, path, body string) *httptest.ResponseRecorder {
	return func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("X-Panel-Key", "setup-test-key")
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, req)
		return got
	}
}

func (f *panelTransfer) Follow(ctx context.Context, work setup.WorkIdentity, _ string, _ int64) (setup.TransferObservation, string, error) {
	observation, err := f.Observe(ctx, work)
	return observation, "next", err
}
