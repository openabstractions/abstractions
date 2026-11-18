package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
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
	"github.com/openabstractions/abstraction-facade/go/client"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// startGroupRuntime starts the isolated runtime and returns its stop.
func startGroupRuntime(t *testing.T, options runtimeFlags) func() {
	t.Helper()
	skipWithoutScreenSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("runtime startup: %v", err)
	case <-time.After(runtimeWait):
		cancel()
		t.Fatal("runtime startup timeout")
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := awaitStopped(t, done, "group runtime"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return stop
}

func groupJobs(t *testing.T, endpoint string) client.Binding {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	jobs, err := fixtureMachine(t, endpoint).ResolveService(ctx, client.JobAcceptanceContract, client.Requirements{Guarantees: api.AdmissionGuarantees})
	if err != nil {
		t.Fatal(err)
	}
	return jobs
}

func downloadMember(t *testing.T, epoch, key, url string, body []byte) api.SetMember {
	t.Helper()
	sum := sha256.Sum256(body)
	payload := request.Encode(&request.Request{
		Artifact: request.Artifact{Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(body))},
		Sources:  []request.Source{{Scheme: "http", Locator: url}},
	})
	return api.SetMember{Submission: api.Submission{
		Identity: api.RequestIdentity{Key: key, HistoryEpoch: epoch}, Kind: download.Kind, Spec: payload,
		RequiredGuarantees: append([]string(nil), api.AdmissionGuarantees...), Label: key,
	}}
}

// groupRecords reads the runtime's group records from its private state.
func groupRecords(t *testing.T, state string) []map[string]any {
	t.Helper()
	var out []map[string]any
	//unchecked: a walk error leaves out empty, which the caller's assertion reports
	_ = filepath.WalkDir(state, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(filepath.Dir(path)) != "groups" || filepath.Base(filepath.Dir(filepath.Dir(path))) != "acceptance" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		var g map[string]any
		if json.Unmarshal(raw, &g) == nil {
			out = append(out, g)
		}
		return nil
	})
	return out
}

// Ruling 2026-11-22 section 4 acceptance, through the real runtime start,
// registry and job schema: a four-file model set killed mid-download and
// resumed after a restart commits once, and no listing shows a partial set
// (JOB-Y2, JOB-Y5).
func TestFourFileModelSetResumesAfterRestartAndCommitsOnce(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	files := map[string][]byte{}
	for i, name := range []string{"model-00001.safetensors", "model-00002.safetensors", "model-00003.safetensors", "config.json"} {
		files[name] = bytes.Repeat([]byte(fmt.Sprintf("shard %d of the fixture model\n", i)), 4096)
	}
	const slow = "model-00003.safetensors"
	const prefix = 32768
	var mu sync.Mutex
	requests := map[string][]string{}
	firstSent := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		body, ok := files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		first := len(requests[name]) == 0
		requests[name] = append(requests[name], r.Header.Get("Range"))
		mu.Unlock()
		w.Header().Set("ETag", `"`+name+`"`)
		if name == slow && first {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			//unchecked: the client disconnecting is what this response waits for
			_, _ = w.Write(body[:prefix])
			w.(http.Flusher).Flush()
			close(firstSent)
			<-r.Context().Done()
			return
		}
		if name == slow && r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", prefix) {
			t.Errorf("the resumed shard refetched its prefix: Range %q", r.Header.Get("Range"))
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(origin.Close)
	options, _ := isolatedRuntime(t)
	stop := startGroupRuntime(t, options)
	jobs := groupJobs(t, options.endpoint)
	ctx, cancel := context.WithTimeout(context.Background(), 4*runtimeWait)
	defer cancel()
	window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"model-00001.safetensors", "model-00002.safetensors", slow, "config.json"}
	set := api.JobSet{Group: true}
	for _, name := range names {
		set.Members = append(set.Members, downloadMember(t, window.HistoryEpoch, "model-set/"+name, origin.URL+"/"+name, files[name]))
	}
	accepted, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).SubmitSet(set)
	if err != nil || accepted.Outcome != api.AcceptanceOutcomeAccepted || accepted.Group == "" {
		t.Fatalf("submit set: %+v %v", accepted, err)
	}
	observe := func(jobs client.Binding, r api.Receipt) api.OperationSnapshot {
		t.Helper()
		v, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ObserveWork(r.Identity)
		if err != nil || v.Outcome != api.ObservationOutcomeObserved {
			t.Fatalf("observe: %+v %v", v, err)
		}
		return *v.Snapshot
	}
	// No listing shows a member complete while the set is partial.
	partialView := func(jobs client.Binding) {
		t.Helper()
		for _, r := range accepted.Receipts {
			if s := observe(jobs, r); s.State == api.WorkStateComplete {
				t.Fatalf("a member of a partial set reads complete: %+v", s)
			}
		}
		inventory, err := fixtureMachine(t, options.endpoint).ResolveJobInventory(ctx, client.Requirements{Guarantees: api.AdmissionGuarantees})
		if err != nil {
			t.Fatal(err)
		}
		page, err := inventory.WithContext(ctx).ListWork("", 64)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range page.Snapshots {
			if s.State == api.WorkStateComplete {
				t.Fatalf("the job listing shows a partial set: %+v", s)
			}
		}
		read, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ReadResult(accepted.Receipts[0].Identity, 0, 1024)
		if err != nil || read.Outcome != api.ResultOutcomeNotReady {
			t.Fatalf("a staged member's bytes are readable: %+v %v", read, err)
		}
	}
	select {
	case <-firstSent:
	case <-time.After(runtimeWait):
		t.Fatal("the slow shard never started")
	}
	deadline := time.Now().Add(runtimeWait)
	for {
		staged := 0
		for i, r := range accepted.Receipts {
			if names[i] != slow && observe(jobs, r).Waiting == "group:staged" {
				staged++
			}
		}
		if staged == 3 && observe(jobs, accepted.Receipts[2]).Progress.Done >= prefix {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("three shards never staged")
		}
		time.Sleep(100 * time.Millisecond)
	}
	partialView(jobs)
	// The kill: the runtime stops with the slow shard mid-transfer.
	stop()
	if groups := groupRecords(t, options.stateDir); len(groups) != 1 || groups[0]["State"] != "open" {
		t.Fatalf("group before restart: %v", groups)
	}
	stop = startGroupRuntime(t, options)
	jobs = groupJobs(t, options.endpoint)
	if again, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).SubmitSet(set); err != nil || again.Outcome != api.AcceptanceOutcomeAccepted || again.Receipts[2].OperationID != accepted.Receipts[2].OperationID {
		t.Fatalf("replayed set after restart: %+v %v", again, err)
	}
	deadline = time.Now().Add(2 * runtimeWait)
	for {
		complete := 0
		for _, r := range accepted.Receipts {
			if observe(jobs, r).State == api.WorkStateComplete {
				complete++
			}
		}
		if complete == len(names) {
			break
		}
		if complete != 0 {
			// A commit is one visible effect: once any member reads complete,
			// every member does.
			for _, r := range accepted.Receipts {
				if s := observe(jobs, r); s.State != api.WorkStateComplete {
					t.Fatalf("the set appeared part by part: %+v", s)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the set never committed")
		}
		time.Sleep(50 * time.Millisecond)
	}
	for i, r := range accepted.Receipts {
		var got []byte
		for offset := int64(0); ; {
			read, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ReadResult(r.Identity, offset, 65536)
			if err != nil || read.Outcome != api.ResultOutcomeData {
				t.Fatalf("read %s: %+v %v", names[i], read, err)
			}
			got = append(got, read.Chunk.Data...)
			offset += int64(len(read.Chunk.Data))
			if read.Chunk.EOF {
				break
			}
		}
		if !bytes.Equal(got, files[names[i]]) {
			t.Fatalf("%s bytes differ", names[i])
		}
	}
	committed := groupRecords(t, options.stateDir)
	if len(committed) != 1 || committed[0]["State"] != "committed" || len(committed[0]["Published"].([]any)) != len(names) {
		t.Fatalf("group after commit: %v", committed)
	}
	stop()
	// A third start finds the group committed and commits nothing again.
	startGroupRuntime(t, options)
	jobs = groupJobs(t, options.endpoint)
	time.Sleep(time.Second)
	again := groupRecords(t, options.stateDir)
	if fmt.Sprint(again) != fmt.Sprint(committed) {
		t.Fatalf("the committed group moved: %v then %v", committed, again)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, name := range names {
		want := 1
		if name == slow {
			want = 2
		}
		if len(requests[name]) != want {
			t.Fatalf("%s fetched %d times: %v", name, len(requests[name]), requests[name])
		}
	}
}

// Ruling 2026-11-22 section 4 acceptance: cancelling the parent leaves no
// running child (JOB-Y9).
func TestCancellingParentLeavesNoRunningChild(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	body := bytes.Repeat([]byte("slow fixture\n"), 8192)
	var mu sync.Mutex
	open := 0
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		open++
		mu.Unlock()
		defer func() {
			mu.Lock()
			open--
			mu.Unlock()
		}()
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		//unchecked: the client disconnecting is what this response waits for
		_, _ = w.Write(body[:1024])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(origin.Close)
	options, _ := isolatedRuntime(t)
	startGroupRuntime(t, options)
	jobs := groupJobs(t, options.endpoint)
	ctx, cancel := context.WithTimeout(context.Background(), 4*runtimeWait)
	defer cancel()
	window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	parent := downloadMember(t, window.HistoryEpoch, "parent", origin.URL+"/parent", body)
	first := downloadMember(t, window.HistoryEpoch, "child-1", origin.URL+"/child-1", body)
	second := downloadMember(t, window.HistoryEpoch, "child-2", origin.URL+"/child-2", body)
	first.Parent, second.Parent = "member:1", "member:1"
	accepted, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).SubmitSet(api.JobSet{Members: []api.SetMember{parent, first, second}})
	if err != nil || accepted.Outcome != api.AcceptanceOutcomeAccepted {
		t.Fatalf("submit set: %+v %v", accepted, err)
	}
	deadline := time.Now().Add(runtimeWait)
	for {
		mu.Lock()
		n := open
		mu.Unlock()
		if n == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 3 transfers started", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
	tree, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).Tree(accepted.Receipts[0].Identity)
	if err != nil || tree.Outcome != api.ObservationOutcomeObserved || len(tree.Nodes) != 3 || tree.Progress.Total <= 0 {
		t.Fatalf("tree: %+v %v", tree, err)
	}
	page, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).Children(accepted.Receipts[0].Identity, "")
	if err != nil || len(page.Snapshots) != 2 {
		t.Fatalf("children: %+v %v", page, err)
	}
	if c, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).CancelWork(accepted.Receipts[0].Identity); err != nil || c.Outcome != api.CancellationOutcomeRequested {
		t.Fatalf("cancel parent: %+v %v", c, err)
	}
	deadline = time.Now().Add(runtimeWait)
	for {
		ended := 0
		for _, r := range accepted.Receipts {
			v, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ObserveWork(r.Identity)
			if err == nil && v.Snapshot != nil && v.Snapshot.State == api.WorkStateCancelled {
				ended++
			}
		}
		mu.Lock()
		n := open
		mu.Unlock()
		if ended == 3 && n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after cancelling the parent %d of 3 ended and %d transfers stayed open", ended, n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
