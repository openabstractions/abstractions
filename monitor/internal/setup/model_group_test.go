package setup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// groupFixture is a three-file model plan whose pinned files a local origin
// serves, and the in-process runtime host Setup's public transfer reaches.
type groupFixture struct {
	t        *testing.T
	plan     ModelPlan
	files    map[string][]byte // by SHA-256
	names    map[string]string // SHA-256 to file name
	origin   *httptest.Server
	mu       sync.Mutex
	ranges   map[string][]string // file name to the Range of each request
	hold     atomic.Value        // file name whose first answer stops after prefix
	held     chan struct{}
	options  host.Options
	stopHost func()
	machine  *client.Machine
	transfer PublicTransfer
	catalog  []string // the fake provider's model list
}

const groupPrefix = 32768

// mirrorHost is a local-network address the download service may reach;
// the fixture dials it on the origin's loopback listener.
const groupMirrorHost = "192.168.56.11"

func newGroupFixture(t *testing.T) *groupFixture {
	t.Helper()
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	f := &groupFixture{t: t, files: map[string][]byte{}, names: map[string]string{}, ranges: map[string][]string{}, held: make(chan struct{})}
	f.hold.Store("")
	f.origin = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sum := filepath.Base(r.URL.Path)
		body, ok := f.files[sum]
		if !ok {
			http.NotFound(w, r)
			return
		}
		name := f.names[sum]
		f.mu.Lock()
		first := len(f.ranges[name]) == 0
		f.ranges[name] = append(f.ranges[name], r.Header.Get("Range"))
		f.mu.Unlock()
		w.Header().Set("ETag", `"`+sum[:16]+`"`)
		if name == f.hold.Load().(string) && first {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			//unchecked: the client disconnecting is what this response waits for
			_, _ = w.Write(body[:groupPrefix])
			w.(http.Flusher).Flush()
			close(f.held)
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(f.origin.Close)
	port := f.origin.Listener.Addr().(*net.TCPAddr).Port
	previous := http.DefaultClient
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != net.JoinHostPort(groupMirrorHost, strconv.Itoa(port)) {
			return nil, errors.New("fixture refuses every non-owned HTTP origin")
		}
		return (&net.Dialer{}).DialContext(ctx, network, f.origin.Listener.Addr().String())
	}
	http.DefaultClient = &http.Client{Transport: transport}
	t.Cleanup(func() { http.DefaultClient = previous; transport.CloseIdleConnections() })
	if err := download.DefaultLocalHosts().Add(groupMirrorHost, "model group fixture origin"); err != nil {
		t.Fatal(err)
	}
	if err := download.DefaultRefusals().Refuse("huggingface.co", "model group fixture stays offline"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = download.DefaultLocalHosts().Remove(groupMirrorHost)
		_ = download.DefaultRefusals().Allow("huggingface.co")
	})
	mirrors := map[qualificationPin]string{}
	f.plan = ModelPlan{ID: "group-fixture-plan", Model: "group-fixture-model", Licenses: []string{"apache-2.0"}}
	for i, name := range []string{"model.safetensors", "text_encoder.safetensors", "vae.safetensors"} {
		body := bytes.Repeat([]byte(fmt.Sprintf("file %d of the fixture model\n", i)), 4096+1024*i)
		digest := sha256.Sum256(body)
		sum := hex.EncodeToString(digest[:])
		f.files[sum], f.names[sum] = body, name
		pin := PinnedDownload{URL: "https://huggingface.co/fixture/model/resolve/" + strings.Repeat("0", 40) + "/" + name,
			SHA256: sum, Bytes: int64(len(body)), Label: "Install fixture " + name}
		mirrors[qualificationPin{pin.URL, pin.SHA256, pin.Bytes}] = "http://" + net.JoinHostPort(groupMirrorHost, strconv.Itoa(port)) + "/native-qualification/" + strings.Repeat("a", 32) + "/" + sum
		f.plan.Assets = append(f.plan.Assets, ModelAsset{ID: []string{"main", "encoder", "vae"}[i], Path: name, License: "apache-2.0", Download: pin})
		f.plan.DownloadBytes += pin.Bytes
	}
	f.plan.PeakBytes = 2 * f.plan.DownloadBytes
	root := t.TempDir()
	var n atomic.Uint64
	endpoint := func(name string) string {
		return listen.Endpoint(fmt.Sprintf("oa-model-group-%d-%d-%s", os.Getpid(), n.Add(1), name))
	}
	f.options = host.Options{Endpoint: endpoint("resolver"), LogEndpoint: endpoint("log"), ConfigEndpoint: endpoint("config"), JobEndpoint: endpoint("job"),
		JobRoot: filepath.Join(root, "jobs"), JobOwner: "model-group-fixture", JobExecutor: downloadserve.HTTPExecution{}, Sink: qualificationSink{}}
	onFixtureNamespace(t, &f.options)
	f.start()
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.machine = client.NewVerified(f.options.Endpoint, listen.ServerExpectation{Principal: self, Program: identity.CanonicalProgramPath(program)})
	f.transfer = PublicTransfer{Machine: f.machine, LocalOnly: true, qualification: &qualificationSources{expires: time.Now().Add(10 * time.Minute), mirrors: mirrors}}
	return f
}

// start listens on the fixture's endpoints over its one job root, as the
// runtime does at each start.
func (f *groupFixture) start() {
	f.t.Helper()
	h, err := host.Listen(f.options)
	if err != nil {
		f.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	stopped := false
	f.stopHost = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		_ = h.Close()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			f.t.Error(err)
		}
	}
	f.t.Cleanup(f.stopHost)
}

func (f *groupFixture) controller() ModelController {
	dir := f.t.TempDir()
	plan := f.plan
	return ModelController{
		LocalResults: true,
		JournalPath:  filepath.Join(dir, "model.json"),
		StageDir:     filepath.Join(dir, "stage"),
		ProviderRoot: filepath.Join(dir, "provider"),
		Transfer:     f.transfer,
		Plan:         &plan,
		FreeBytes:    func(string) (uint64, error) { return 1 << 40, nil },
		StagedModels: func(context.Context) ([]string, error) { return slices.Clone(f.catalog), nil },
		StageModel: func(ctx context.Context, root, model string, files map[string]string, _ func(int64, int64) error) error {
			for _, a := range f.plan.Assets {
				role := assetRoles[a.ID]
				got, err := os.ReadFile(files[role])
				if err != nil || !bytes.Equal(got, f.files[a.Download.SHA256]) {
					return fmt.Errorf("the provider was handed %s incomplete: %v", a.ID, err)
				}
			}
			f.catalog = append(f.catalog, model)
			return nil
		},
	}
}

func (f *groupFixture) approval() ModelApproval {
	return ModelApproval{PlanID: f.plan.ID, DownloadBytes: f.plan.DownloadBytes, PeakBytes: f.plan.PeakBytes, Licenses: f.plan.Licenses}
}

// works reads the saved identity of each file from the controller's journal.
func (f *groupFixture) works(ctx context.Context, c ModelController) []WorkIdentity {
	f.t.Helper()
	state, err := c.load(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []WorkIdentity
	for _, a := range f.plan.Assets {
		e := state.Effects[a.ID]
		if e.Work == nil {
			f.t.Fatalf("%s has no saved identity: %+v", a.ID, e)
		}
		out = append(out, *e.Work)
	}
	return out
}

func (f *groupFixture) jobs(ctx context.Context, work WorkIdentity) *api.OperationControlClient {
	f.t.Helper()
	jobs, err := PublicTransfer{Machine: f.machine}.restore(ctx, work, work.OperationsBinding)
	if err != nil {
		f.t.Fatal(err)
	}
	return api.NewOperationControlClient(jobs.Transport()).WithContext(ctx)
}

func (f *groupFixture) observe(ctx context.Context, work WorkIdentity) api.OperationSnapshot {
	f.t.Helper()
	v, err := f.jobs(ctx, work).ObserveWork(api.RequestIdentity{Key: work.Key, HistoryEpoch: work.HistoryEpoch, Attempt: work.Attempt})
	if err != nil || v.Outcome != api.ObservationOutcomeObserved || v.Snapshot == nil {
		f.t.Fatalf("observe %s: %+v %v", work.Key, v, err)
	}
	return *v.Snapshot
}

// advanceAll runs one Advance on each unverified file, as Setup's download
// step does each round.
func advanceAll(ctx context.Context, t *testing.T, c ModelController) ModelStatus {
	t.Helper()
	status, err := c.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range status.Assets {
		if a.Phase == Verified || a.Phase == Failed {
			continue
		}
		if status, err = c.Advance(ctx, a.ID); err != nil {
			t.Fatalf("advance %s: %v", a.ID, err)
		}
	}
	return status
}

func phases(status ModelStatus) map[Phase]int {
	out := map[Phase]int{}
	for _, a := range status.Assets {
		out[a.Phase]++
	}
	return out
}

// Setup's three-file model install is one download group whose first file
// is the others' parent (job CONTRACT.md JOB-Y2, JOB-Y5, JOB-Y7). Killed with
// one file mid-transfer and resumed after the runtime starts again, it
// resumes that file from its proven prefix, appears complete all at once,
// and the provider's catalogue lists the model once and complete.
func TestThreeFileModelInstallKilledAndResumedAppearsOnceAndComplete(t *testing.T) {
	f := newGroupFixture(t)
	slow := f.plan.Assets[2].Path
	f.hold.Store(slow)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := f.controller()
	if _, err := c.StartAccepted(ctx, f.approval()); err != nil {
		t.Fatal(err)
	}
	works := f.works(ctx, c)
	root := works[0]
	tree, err := f.jobs(ctx, root).Tree(api.RequestIdentity{Key: root.Key, HistoryEpoch: root.HistoryEpoch})
	if err != nil || tree.Outcome != api.ObservationOutcomeObserved || len(tree.Nodes) != 3 || tree.Nodes[0].Group == "" {
		t.Fatalf("the install is not one group under its first file: %+v %v", tree, err)
	}
	for _, n := range tree.Nodes {
		if n.Group != tree.Nodes[0].Group {
			t.Fatalf("a file is outside the install's group: %+v", tree.Nodes)
		}
	}
	select {
	case <-f.held:
	case <-ctx.Done():
		t.Fatal("the slow file never started")
	}
	// Two files finish and stay staged while the third is mid-transfer.
	for staged := 0; staged < 2; {
		staged = 0
		for _, w := range works[:2] {
			if f.observe(ctx, w).Waiting == "group:staged" {
				staged++
			}
		}
		if ctx.Err() != nil {
			t.Fatal("two files never staged")
		}
		time.Sleep(50 * time.Millisecond)
	}
	status := advanceAll(ctx, t, c)
	if p := phases(status); p[Verified] != 0 || p[Requested] != 3 {
		t.Fatalf("Setup took a file of a partial install: %+v", status.Assets)
	}
	if _, err := c.Configure(ctx, false, nil); err == nil || len(f.catalog) != 0 {
		t.Fatalf("a partial install reached the catalogue: %v %v", err, f.catalog)
	}
	// The kill: the runtime stops with the third file mid-transfer, and
	// Setup resumes the install after the runtime starts again.
	f.stopHost()
	f.start()
	c.Transfer = f.transfer
	if _, err := c.StartAccepted(ctx, f.approval()); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if again := f.works(ctx, c); !slices.EqualFunc(again, works, func(a, b WorkIdentity) bool { return a.Key == b.Key && a.Attempt == b.Attempt }) {
		t.Fatalf("the resumed install saved other identities: %+v", again)
	}
	for {
		status = advanceAll(ctx, t, c)
		p := phases(status)
		if p[Failed] != 0 {
			t.Fatalf("the resumed install failed: %+v", status.Assets)
		}
		if p[Verified] == 3 {
			break
		}
		if p[Verified] != 0 {
			// A commit is one visible effect: once a file is complete,
			// every file is.
			for _, w := range works {
				if s := f.observe(ctx, w); s.State != api.WorkStateComplete {
					t.Fatalf("the install appeared part by part: %+v", s)
				}
			}
		}
		if ctx.Err() != nil {
			t.Fatalf("the resumed install never completed: %+v", status.Assets)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := c.Configure(ctx, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Configure(ctx, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartAccepted(ctx, f.approval()); err != nil {
		t.Fatalf("a finished install started again: %v", err)
	}
	if !slices.Equal(f.catalog, []string{f.plan.Model}) {
		t.Fatalf("catalogue after the install: %v", f.catalog)
	}
	tree, err = f.jobs(ctx, root).Tree(api.RequestIdentity{Key: root.Key, HistoryEpoch: root.HistoryEpoch})
	if err != nil || len(tree.Nodes) != 3 || tree.Progress.Total != f.plan.DownloadBytes || tree.Progress.Done != tree.Progress.Total {
		t.Fatalf("the install's combined progress: %+v %v", tree, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := f.ranges[slow]; len(got) != 2 || got[1] != fmt.Sprintf("bytes=%d-", groupPrefix) {
		t.Fatalf("the interrupted file did not resume from its proven prefix: %q", got)
	}
	for _, a := range f.plan.Assets[:2] {
		if got := f.ranges[a.Path]; len(got) != 1 {
			t.Fatalf("%s fetched %d times", a.Path, len(got))
		}
	}
}

// Cancelling one file of Setup's model install cancels the whole install
// (JOB-Y9): every file ends, Setup takes none of them, and the provider's
// catalogue never lists the model.
func TestCancellingSetupModelInstallLeavesNoPartialModel(t *testing.T) {
	f := newGroupFixture(t)
	f.hold.Store(f.plan.Assets[2].Path)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := f.controller()
	if _, err := c.StartAccepted(ctx, f.approval()); err != nil {
		t.Fatal(err)
	}
	works := f.works(ctx, c)
	select {
	case <-f.held:
	case <-ctx.Done():
		t.Fatal("the slow file never started")
	}
	for f.observe(ctx, works[0]).Waiting != "group:staged" {
		if ctx.Err() != nil {
			t.Fatal("the first file never staged")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The person cancels one file's row in Activity.
	if err := f.transfer.Cancel(ctx, works[1]); err != nil {
		t.Fatal(err)
	}
	var status ModelStatus
	for {
		status = advanceAll(ctx, t, c)
		if phases(status)[Failed] == 3 {
			break
		}
		if phases(status)[Verified] != 0 {
			t.Fatalf("Setup took a file of a cancelled install: %+v", status.Assets)
		}
		if ctx.Err() != nil {
			t.Fatalf("the cancelled install never ended: %+v", status.Assets)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, w := range works {
		if s := f.observe(ctx, w); s.State == api.WorkStateComplete || s.State == api.WorkStateRunning {
			t.Fatalf("a file of the cancelled install reads %s", s.State)
		}
		if _, err := f.transfer.Copy(ctx, w, &bytes.Buffer{}); err == nil {
			t.Fatalf("a file of the cancelled install is readable: %s", w.Key)
		}
	}
	if _, err := c.Configure(ctx, false, nil); err == nil || len(f.catalog) != 0 {
		t.Fatalf("a cancelled install reached the catalogue: %v %v", err, f.catalog)
	}
	entries, err := os.ReadDir(c.StageDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("a cancelled install left files in the stage: %v", entries)
	}
}

// groupRefusingTransfer refuses group submission, as a runtime without
// SubmitSet does, and records any file submitted one by one.
type groupRefusingTransfer struct {
	choiceTransferFake
	submitted []string
	label     string
}

func (g *groupRefusingTransfer) SubmitGroup(_ context.Context, label string, _ []PinnedDownload, _ []WorkIdentity) error {
	g.label = label
	return errors.New("unknown_method: SubmitSet")
}

func (g *groupRefusingTransfer) Submit(_ context.Context, _ PinnedDownload, work WorkIdentity) error {
	g.submitted = append(g.submitted, work.Key)
	return nil
}

// A refused group submission reaches the caller with its cause, and no file
// is submitted on its own.
func TestRefusedModelGroupReachesTheCaller(t *testing.T) {
	f := &groupFixture{t: t, files: map[string][]byte{}}
	f.plan = ModelPlan{ID: "fallback-plan", Model: "fallback-model", Title: "Fallback Model", Licenses: []string{"apache-2.0"}}
	for i, name := range []string{"a.safetensors", "b.safetensors", "c.safetensors"} {
		pin := PinnedDownload{URL: "https://huggingface.co/fixture/model/resolve/" + strings.Repeat("0", 40) + "/" + name,
			SHA256: strings.Repeat(strconv.Itoa(i+1), 64), Bytes: 10, Label: "Install " + name}
		f.plan.Assets = append(f.plan.Assets, ModelAsset{ID: []string{"main", "encoder", "vae"}[i], Path: name, Download: pin})
		f.plan.DownloadBytes += 10
	}
	f.plan.PeakBytes = 20
	transfer := &groupRefusingTransfer{}
	c := f.controller()
	c.Transfer = transfer
	if _, err := c.StartAccepted(context.Background(), f.approval()); err == nil || !strings.Contains(err.Error(), "unknown_method: SubmitSet") {
		t.Fatalf("the refused group did not reach the caller: %v", err)
	}
	if len(transfer.submitted) != 0 {
		t.Fatalf("files submitted one by one after the refusal: %v", transfer.submitted)
	}
	// The group carries the model's name, the one row Activity shows (JOB-Y11).
	if transfer.label != "Fallback Model" {
		t.Fatalf("the group was labelled %q", transfer.label)
	}
}
