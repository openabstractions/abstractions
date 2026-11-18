package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
)

// A real runtime's collection pass, run when work ends, frees a staged
// model's bytes once the person removed the model file and the result's
// retention has passed. It keeps that result while the staged name exists,
// keeps the partial of a download that is still running, and removes a
// failed download's partial and a result nothing ever linked. Each pass
// writes one log line, and no pass reports a problem.
func TestRuntimeCollectsRemovedStagedModelAndKeepsActiveWork(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	priorClock := runtimeJobTmpClock
	// Passes see the real time while the work below is set up, then a year
	// on, which is past every result retention and temporary grace. Each pass
	// reads the clock once as it starts, and passes run one after another, so
	// the start of a year-ahead pass means every earlier one has ended.
	var ahead, aheadPasses atomic.Int64
	runtimeJobTmpClock = func() time.Time {
		d := ahead.Load()
		if d != 0 {
			aheadPasses.Add(1)
		}
		return time.Now().Add(time.Duration(d))
	}
	t.Cleanup(func() {
		runtimeJobTmpClock = priorClock
	})
	// endWork starts one more download nobody fetches; its end
	// starts a pass, and the next pass's start means it has ended.
	var endWork func()
	completedPasses := func(n int64) {
		t.Helper()
		for range n + 1 {
			target := aheadPasses.Load() + 1
			endWork()
			for deadline := testWaitDeadline(t); aheadPasses.Load() < target; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("a pass did not run after work ended")
				}
			}
		}
	}

	options, _ := isolatedRuntime(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	})
	endpoint := options.endpoint
	ended := 0
	endWork = func() {
		t.Helper()
		ended++
		runJSON(t, "download ends", func(out, diag io.Writer) error {
			return downloadCommand(withRuntimeProgram(t, []string{served(t, []byte("ending work "+strconv.Itoa(ended))), "--endpoint", endpoint, "--no-wait", "--json"}), out, diag)
		})
	}
	jobs := modelplace.JobStoreIn(options.stateDir)

	// A download that is still running: its source sends part of a larger
	// file and then holds the connection until the test ends.
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(1<<20))
		if _, err := w.Write(bytes.Repeat([]byte("running "), 8192)); err != nil {
			return
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	active := runJSON(t, "download running", func(out, diag io.Writer) error {
		return downloadCommand(withRuntimeProgram(t, []string{slow.URL + "/running.bin", "--endpoint", endpoint, "--no-wait", "--json"}), out, diag)
	})
	activeID := active.Receipt.OperationID
	if activeID == "" {
		t.Fatalf("running download: %+v", active)
	}
	activePartial := filepath.Join(jobs, "work", activeID)
	deadline := testWaitDeadline(t)
	for {
		if st, err := os.Lstat(activePartial); err == nil && st.Size() > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the running download wrote no partial")
		}
		time.Sleep(50 * time.Millisecond)
	}
	stillRunning := func(when string) {
		t.Helper()
		if _, err := os.Lstat(activePartial); err != nil {
			t.Fatalf("%s: the running download's partial was removed: %v", when, err)
		}
		shown := runJSON(t, "jobs show running", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"show", activeID, "--endpoint", endpoint, "--json"}), out, diag)
		})
		if shown.Snapshot == nil || (shown.Snapshot.State != "running" && shown.Snapshot.State != "pending") {
			t.Fatalf("%s: the download is no longer running: %+v", when, shown.Snapshot)
		}
	}

	// A staged model: the download's result gets a second name in a model
	// folder (JOB-A17).
	models := filepath.Join(t.TempDir(), "OA-models", "fixture-set")
	if err := os.MkdirAll(models, 0o700); err != nil {
		t.Fatal(err)
	}
	body := bytes.Repeat([]byte("staged model bytes "), 4096)
	staged := runJSON(t, "download staged", func(out, diag io.Writer) error {
		return downloadCommand(withRuntimeProgram(t, []string{served(t, body), "--endpoint", endpoint, "--out", models, "--json", "--timeout", "90s"}), out, diag)
	})
	stagedID := staged.Receipt.OperationID
	if stagedID == "" || staged.Snapshot == nil || staged.Snapshot.State != "complete" {
		t.Fatalf("staged download: %+v", staged)
	}
	result := filepath.Join(jobs, "results", stagedID)
	if n := linkCount(t, staged.Out); n != 2 {
		t.Fatalf("the staged model file has %d names; the result was copied, not linked", n)
	}

	// A failed download: a wrong digest ends it permanently. Its allocated
	// partial name holds bytes, as an interrupted transfer leaves them.
	wanted := sha256.Sum256([]byte("other bytes"))
	var out, diagnostics bytes.Buffer
	assertExit(t, downloadCommand(withRuntimeProgram(t, []string{served(t, []byte("held bytes")), "--endpoint", endpoint, "--out", t.TempDir(), "--sha256", hex.EncodeToString(wanted[:]), "--json", "--timeout", "90s"}), &out, &diagnostics), oasetup.ExitEnded, "download with a wrong digest")
	listed := runJSON(t, "jobs list", func(out, diag io.Writer) error {
		return jobsCommand(withRuntimeProgram(t, []string{"list", "--endpoint", endpoint, "--json"}), out, diag)
	})
	failedID := ""
	for _, s := range listed.Snapshots {
		if s.State == "failed" {
			failedID = s.Receipt.OperationID
		}
	}
	if failedID == "" {
		t.Fatalf("no failed operation: %+v", listed.Snapshots)
	}
	failedPartial := filepath.Join(jobs, "work", failedID)
	if err := os.WriteFile(failedPartial, []byte("abandoned partial bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A completed download nothing linked: its result stays at any age.
	unfetched := runJSON(t, "download unfetched", func(out, diag io.Writer) error {
		return downloadCommand(withRuntimeProgram(t, []string{served(t, []byte("bytes a caller fetches later")), "--endpoint", endpoint, "--no-wait", "--json"}), out, diag)
	})
	unfetchedID := unfetched.Receipt.OperationID
	unfetchedResult := filepath.Join(jobs, "results", unfetchedID)
	for deadline := testWaitDeadline(t); ; time.Sleep(50 * time.Millisecond) {
		shown := runJSON(t, "jobs show unfetched", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"show", unfetchedID, "--endpoint", endpoint, "--json"}), out, diag)
		})
		if shown.Snapshot != nil && shown.Snapshot.State == "complete" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the unfetched download did not complete: %+v", shown.Snapshot)
		}
	}

	gone := func(path, what string) {
		t.Helper()
		deadline := testWaitDeadline(t)
		for {
			_, err := os.Lstat(path)
			if os.IsNotExist(err) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s still present: %v", what, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// The passes from now on see a year later. The first one keeps the staged
	// result and the result nothing linked, and removes the failed partial.
	ahead.Store(int64(365 * 24 * time.Hour))
	completedPasses(1)
	gone(failedPartial, "the failed download's partial")
	if _, err := os.Lstat(result); err != nil {
		t.Fatalf("the staged model's result was removed while it is staged: %v", err)
	}
	stillRunning("after the first collection")
	// The person removes the staged model. The pass after the next ended work
	// frees its bytes.
	if err := aroundScanners(t, func() error { return os.Remove(staged.Out) }); err != nil {
		t.Fatal(err)
	}
	completedPasses(1)
	gone(result, "the removed model's result")
	// Two further whole passes keep the running download's partial.
	completedPasses(2)
	stillRunning("after the result was collected")
	if _, err := os.Lstat(unfetchedResult); err != nil {
		t.Fatalf("the result nothing linked was removed: %v", err)
	}

	// The collected result reads as gone.
	if err := jobsCommand(withRuntimeProgram(t, []string{"result", stagedID, "--out", filepath.Join(t.TempDir(), "again.bin"), "--endpoint", endpoint, "--json"}), io.Discard, io.Discard); err == nil {
		t.Fatal("jobs result read a collected result")
	}

	// The pass lines name the failed partial and the freed result, with
	// their bytes; none names the running download or the unfetched result.
	var lines []string
	for deadline := testWaitDeadline(t); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		data, _ := readStoredLog(options.out)
		lines = lines[:0]
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, "abstraction.storage/retention.pass") {
				lines = append(lines, line)
			}
		}
		all := strings.Join(lines, "\n")
		if strings.Contains(all, "work/"+failedID) && strings.Contains(all, "results/"+stagedID) {
			break
		}
	}
	if all := strings.Join(lines, "\n"); !strings.Contains(all, "work/"+failedID) || !strings.Contains(all, "results/"+stagedID) || strings.Contains(all, "results/"+unfetchedID) || strings.Contains(all, activeID) {
		t.Fatalf("pass lines: %q", lines)
	}
	// A staged result, a running download and a never-linked result are the
	// ordinary state: no pass reports a problem with them. A record another
	// program holds open for a moment is retired by a later pass.
	data, _ := readStoredLog(options.out)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "job temporary collection") && !strings.Contains(line, "used by another process") {
			t.Fatalf("a pass reported a problem:\n%s", line)
		}
	}
}
