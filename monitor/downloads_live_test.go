package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	operators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// patterned is a file of size bytes whose byte at offset i is a function of
// i and seed, read without holding it in memory.
type patterned struct {
	size, offset int64
	seed         byte
}

func (p *patterned) Read(b []byte) (int, error) {
	if p.offset >= p.size {
		return 0, io.EOF
	}
	n := int64(len(b))
	if left := p.size - p.offset; n > left {
		n = left
	}
	for i := int64(0); i < n; i++ {
		at := p.offset + i
		b[i] = byte(at*31>>3) ^ p.seed ^ byte(at>>16)
	}
	p.offset += n
	return int(n), nil
}

func (p *patterned) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		offset += p.offset
	case io.SeekEnd:
		offset += p.size
	}
	if offset < 0 {
		return 0, errors.New("negative offset")
	}
	p.offset = offset
	return offset, nil
}

var patternedSums sync.Map

// patternedSum is the SHA-256 of a patterned file, in hex.
func patternedSum(size int64, seed byte) string {
	key := fmt.Sprintf("%d/%d", size, seed)
	if sum, ok := patternedSums.Load(key); ok {
		return sum.(string)
	}
	h := sha256.New()
	_, _ = io.Copy(h, &patterned{size: size, seed: seed})
	sum := hex.EncodeToString(h.Sum(nil))
	patternedSums.Store(key, sum)
	return sum
}

// throttled writes at most rate bytes per second to its response and stops
// when the request ends.
type throttled struct {
	http.ResponseWriter
	ctx  context.Context
	rate int64
}

func (w throttled) Write(b []byte) (int, error) {
	written := 0
	for len(b) > 0 {
		chunk := min(len(b), 32<<10)
		select {
		case <-w.ctx.Done():
			return written, w.ctx.Err()
		case <-time.After(time.Duration(int64(chunk) * int64(time.Second) / w.rate)):
		}
		n, err := w.ResponseWriter.Write(b[:chunk])
		written += n
		if err != nil {
			return written, err
		}
		b = b[n:]
	}
	return written, nil
}

// throttledOrigin serves /file/<size>/<seed> as a patterned file at rate
// bytes per second, with ranges, and /local as a redirect to an address on
// the local network, which the download service refuses (DL-G5).
func throttledOrigin(t *testing.T, rate int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/file/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/file/"), "/")
		size, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil || len(parts) < 2 {
			http.NotFound(w, r)
			return
		}
		seed, _ := strconv.Atoi(parts[1])
		http.ServeContent(throttled{w, r.Context(), rate}, r, "file", time.Unix(0, 0), &patterned{size: size, seed: byte(seed)})
	})
	mux.Handle("/local", http.RedirectHandler("http://10.255.255.1/local", http.StatusFound))
	server := httptest.NewServer(mux)
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	return server
}

// liveExecution is the runtime's download executor as serve composes it, with
// the operator's live figures and raises, naming every program
// OpenAbstractions as the runtime names its own.
func liveExecution() downloadserve.HTTPExecution {
	return downloadserve.HTTPExecution{Live: &download.LiveDownloads{}, Raises: &download.Raises{}, Classes: &download.Classes{},
		AppTitle: func(string) (string, bool) { return "OpenAbstractions", true }}
}

// liveFile is one download from the throttled origin.
type liveFile struct {
	label string
	size  int64
	seed  byte
	class string
	path  string
}

func (f liveFile) submission(origin, key, epoch string) api.Submission {
	path := f.path
	if path == "" {
		path = fmt.Sprintf("/file/%d/%d", f.size, f.seed)
	}
	return api.Submission{Identity: api.RequestIdentity{Key: key, HistoryEpoch: epoch}, Kind: download.Kind, RequiredGuarantees: api.AdmissionGuarantees, Label: f.label,
		Spec: request.Encode(&request.Request{Artifact: request.Artifact{Digest: "sha256:" + patternedSum(f.size, f.seed), Size: f.size},
			Sources: []request.Source{{Scheme: "http", Locator: origin + path}}})}
}

func (f liveFile) extensions() map[string]api.Raw {
	if f.class == "" {
		return nil
	}
	return map[string]api.Raw{download.ScheduleExtension: api.Raw(`{"class":"` + f.class + `"}`)}
}

// liveJobs is the Panel's job acceptance on the test runtime.
func liveJobs(t *testing.T, ctx context.Context) (*client.JobsClient, string) {
	t.Helper()
	jobs, err := panelMachine().ResolveJobAcceptance(ctx, client.Requirements{Guarantees: api.AdmissionGuarantees, Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	window, err := jobs.GetHistoryWindow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return jobs, window.HistoryEpoch
}

// submitLive submits one download and returns its operation id.
func submitLive(t *testing.T, ctx context.Context, origin string, f liveFile, key string) string {
	t.Helper()
	jobs, epoch := liveJobs(t, ctx)
	result, err := jobs.SubmitWithExtensions(ctx, api.SubmissionWithExtensions{Submission: f.submission(origin, key, epoch), Extensions: f.extensions()})
	if err != nil || result.Outcome != api.AcceptanceOutcomeAccepted || result.Receipt == nil {
		t.Fatalf("submit %s: %+v %v", f.label, result, err)
	}
	return result.Receipt.OperationID
}

// submitLiveGroup submits files as one labelled group, the first file the
// others' parent, the shape Setup's SubmitGroup gives an install, and
// returns the head's operation id.
func submitLiveGroup(t *testing.T, ctx context.Context, origin, label string, files []liveFile, key string) string {
	t.Helper()
	jobs, epoch := liveJobs(t, ctx)
	set := api.JobSet{Group: true, Label: label}
	for i, f := range files {
		member := api.SetMember{Submission: f.submission(origin, fmt.Sprintf("%s-%d", key, i), epoch), Extensions: f.extensions()}
		if i > 0 {
			member.Parent = "member:1"
		}
		set.Members = append(set.Members, member)
	}
	result, err := jobs.SubmitSet(ctx, set)
	if err != nil || result.Outcome != api.AcceptanceOutcomeAccepted || len(result.Receipts) != len(files) {
		t.Fatalf("submit %s: %+v %v", label, result, err)
	}
	return result.Receipts[0].OperationID
}

// liveRows reads the Downloads page's first page through the Panel.
func liveRows(t *testing.T, h http.Handler) []operators.DownloadRow {
	t.Helper()
	r := downloadsRequest(t, h, "GET", "/downloads/rows", "")
	var view struct {
		Outcome  string
		Rows     []json.RawMessage
		Activity bool
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &view) != nil || view.Outcome != "page" || view.Activity {
		t.Fatalf("listing: %d %s", r.Code, r.Body.String())
	}
	rows := make([]operators.DownloadRow, 0, len(view.Rows))
	for _, raw := range view.Rows {
		var row operators.DownloadRow
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatalf("row %s: %v", raw, err)
		}
		rows = append(rows, row)
	}
	return rows
}

// waitRow rereads the list until the row headed head meets want.
func waitRow(t *testing.T, h http.Handler, head, what string, want func(operators.DownloadRow) bool) operators.DownloadRow {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last []operators.DownloadRow
	for time.Now().Before(deadline) {
		last = liveRows(t, h)
		for _, row := range last {
			if row.Head == head && want(row) {
				return row
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no row %s reads %s: %+v", head, what, last)
	return operators.DownloadRow{}
}

// waitAny rereads the list until one of the rows headed by heads meets want.
func waitAny(t *testing.T, h http.Handler, heads []string, what string, want func(operators.DownloadRow) bool) operators.DownloadRow {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var last []operators.DownloadRow
	for time.Now().Before(deadline) {
		last = liveRows(t, h)
		for _, row := range last {
			if slices.Contains(heads, row.Head) && want(row) {
				return row
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no row reads %s: %+v", what, last)
	return operators.DownloadRow{}
}

// liveEngines submits n downloads of size bytes, each from its own throttled
// origin at rate, the last in the background class, and returns their ids.
func liveEngines(t *testing.T, ctx context.Context, n int, size, rate int64) []string {
	t.Helper()
	names := []string{"llama.cpp engine", "Whisper model", "Embedding model", "Reranker model", "Vision encoder", "Speech voice", "Upscaler", "Tokenizer pack"}
	var ids []string
	for i := range n {
		f := liveFile{label: names[i%len(names)], size: size, seed: byte(10 + i)}
		if i == n-1 {
			f.class = "background"
		}
		ids = append(ids, submitLive(t, ctx, throttledOrigin(t, rate).URL, f, fmt.Sprintf("engine-%d", i)))
	}
	return ids
}

// press posts one row button and returns its outcome word.
func press(t *testing.T, h http.Handler, head, action string) string {
	t.Helper()
	r := downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"`+head+`","action":"`+action+`"}`)
	var answer struct{ Outcome string }
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &answer) != nil {
		t.Fatalf("%s: %d %s", action, r.Code, r.Body.String())
	}
	return answer.Outcome
}

// TestDownloadsReachTheLiveRuntime runs the page's reads and buttons against
// an isolated runtime whose download executor serves the download operator
// and fetches from a throttled local origin.
func TestDownloadsReachTheLiveRuntime(t *testing.T) {
	own(t)
	unitsRuntimeWith(t, liveExecution())
	origin := throttledOrigin(t, 1<<20).URL
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	flux := submitLive(t, ctx, origin, liveFile{label: "FLUX.1 schnell", size: 128 << 20, seed: 1}, "flux")
	refused := submitLive(t, ctx, origin, liveFile{label: "Local file", size: 5, seed: 9, path: "/local"}, "local")
	install := submitLiveGroup(t, ctx, origin, "Z-Image-Turbo", []liveFile{{label: "Diffusion model", size: 96 << 20, seed: 2}, {label: "Text encoder", size: 64 << 20, seed: 3}, {label: "Image decoder", size: 48 << 20, seed: 4}}, "install")
	// More downloads than the pool's largest size, each from its own server
	// so no server's connection limit holds them, and the last of them in
	// the background class.
	waiting := liveEngines(t, ctx, download.PoolMax, 16<<20, 1<<20)
	h := (&servicePanel{}).handler("test-key")

	// A moving row names its app and class, with its rate and time left.
	row := waitRow(t, h, flux, "a rate and time left", func(r operators.DownloadRow) bool { return r.BytesPerSecond > 0 && r.SecondsLeft > 0 })
	if row.ApplicationTitle != "OpenAbstractions" || row.ScheduleClass != "normal" || row.Label != "FLUX.1 schnell" || row.State != api.WorkStateRunning || row.Group || row.Operations != 1 {
		t.Fatalf("the moving row %+v", row)
	}
	// The install is one row of three files, and no label carries a locator.
	rows := liveRows(t, h)
	installs := 0
	for _, r := range rows {
		if r.Label == "Z-Image-Turbo" {
			installs++
			if r.Head != install || !r.Group || r.Operations != 3 {
				t.Fatalf("the install's row %+v", r)
			}
		}
		if strings.Contains(r.Label, "/") || strings.Contains(r.Label, "127.0.0.1") {
			t.Fatalf("a label carries a locator: %+v", r)
		}
	}
	if installs != 1 {
		t.Fatalf("the install shows as %d rows: %+v", installs, rows)
	}
	// A download the pool holds reads the count ahead of it in full, with
	// the service's reason.
	ahead := waitAny(t, h, waiting, "a count ahead", func(r operators.DownloadRow) bool { return strings.HasPrefix(r.Waiting, "pool:ahead:") })
	n := strings.TrimPrefix(ahead.Waiting, "pool:ahead:")
	if want := n + " downloads ahead"; n == "1" && ahead.Reason != "1 download ahead" || n != "1" && ahead.Reason != want || ahead.BytesPerSecond != 0 {
		t.Fatalf("the waiting row %+v", ahead)
	}

	// Pause, Resume, Download now and Cancel reach the runtime.
	if got := press(t, h, install, "pause"); got != "requested" {
		t.Fatalf("pause: %s", got)
	}
	waitRow(t, h, install, "paused", func(r operators.DownloadRow) bool { return r.Paused && r.Reason == "Paused" })
	if got := press(t, h, install, "resume"); got != "requested" {
		t.Fatalf("resume: %s", got)
	}
	waitRow(t, h, install, "resumed", func(r operators.DownloadRow) bool { return !r.Paused && r.Reason != "Paused" })
	if got := press(t, h, ahead.Head, "raise"); got != "requested" {
		t.Fatalf("raise: %s", got)
	}
	waitRow(t, h, ahead.Head, "raised", func(r operators.DownloadRow) bool { return r.Raised && r.ScheduleClass == "interactive" })
	if got := press(t, h, flux, "cancel"); got != "requested" {
		t.Fatalf("cancel: %s", got)
	}
	waitRow(t, h, flux, "cancelled", func(r operators.DownloadRow) bool { return r.State == api.WorkStateCancelled })
	// A finished row answers already_terminal.
	if got := press(t, h, flux, "pause"); got != "already_terminal" {
		t.Fatalf("pause after cancel: %s", got)
	}

	// A download refused on the local network names the rule, and its
	// message carries the plain reason the page shows. The service retries
	// it with backoff, so the row may still be live.
	failed := waitRow(t, h, refused, "its refusal", func(r operators.DownloadRow) bool { return r.Refusal != "" })
	if failed.Refusal != "local_network" || failed.Failure == nil || !strings.Contains(failed.Failure.Message, "Refused: address is on your local network") {
		t.Fatalf("the refused row %+v %+v", failed, failed.Failure)
	}
	t.Logf("the refused row: state %s waiting %q reason %q message %q", failed.State, failed.Waiting, failed.Reason, failed.Failure.Message)
}

// TestServeDownloadsForScreenshots serves the Panel against an isolated
// runtime whose downloads fetch from a throttled local origin, for
// scripts/panel_screenshots.py --panel-url: one moving download, a raised
// one, a paused install of three files, background downloads waiting in the
// pool and one refused on the local network. It runs only when
// OA_PANEL_SHOT_DIR names a folder: it writes the Panel's URL to url.txt there
// once the rows read so, and serves until a file named stop appears, or ten
// minutes pass.
func TestServeDownloadsForScreenshots(t *testing.T) {
	dir := os.Getenv("OA_PANEL_SHOT_DIR")
	if dir == "" {
		t.Skip("OA_PANEL_SHOT_DIR is not set")
	}
	own(t)
	unitsRuntimeWith(t, liveExecution())
	// Slow enough that every row keeps its state for the minutes a capture takes.
	origin := throttledOrigin(t, 1<<20).URL
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p := &servicePanel{}
	h := p.handler("test-key")
	flux := submitLive(t, ctx, origin, liveFile{label: "FLUX.1 schnell", size: 400 << 20, seed: 1}, "flux")
	refused := submitLive(t, ctx, origin, liveFile{label: "Shared model", size: 5, seed: 9, path: "/local"}, "local")
	install := submitLiveGroup(t, ctx, origin, "Z-Image-Turbo", []liveFile{{label: "Diffusion model", size: 300 << 20, seed: 2}, {label: "Text encoder", size: 200 << 20, seed: 3}, {label: "Image decoder", size: 100 << 20, seed: 4}}, "install")
	engines := liveEngines(t, ctx, download.PoolMax, 300<<20, 1<<20)
	waitRow(t, h, flux, "a rate and time left", func(r operators.DownloadRow) bool { return r.BytesPerSecond > 0 && r.SecondsLeft > 0 })
	waitRow(t, h, refused, "its refusal", func(r operators.DownloadRow) bool { return r.Refusal != "" })
	if press(t, h, install, "pause") != "requested" {
		t.Fatal("pause refused")
	}
	waitRow(t, h, install, "paused", func(r operators.DownloadRow) bool { return r.Paused })
	raised := waitAny(t, h, engines, "a count ahead", func(r operators.DownloadRow) bool { return strings.HasPrefix(r.Waiting, "pool:ahead:") })
	if press(t, h, raised.Head, "raise") != "requested" {
		t.Fatal("raise refused")
	}
	waitRow(t, h, raised.Head, "raised", func(r operators.DownloadRow) bool { return r.Raised })
	waitAny(t, h, engines, "a count ahead", func(r operators.DownloadRow) bool { return strings.HasPrefix(r.Waiting, "pool:ahead:") })
	for _, r := range liveRows(t, h) {
		t.Logf("row %s: state %s class %s raised %v paused %v rate %d left %d waiting %q reason %q refusal %q", r.Label, r.State, r.ScheduleClass, r.Raised, r.Paused, r.BytesPerSecond, r.SecondsLeft, r.Waiting, r.Reason, r.Refusal)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: p.handler("shot-key")}
	go server.Serve(listener)
	defer server.Close()
	if err := os.WriteFile(filepath.Join(dir, "url.txt"), []byte("http://"+listener.Addr().String()+"/?k=shot-key"), 0o600); err != nil {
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
