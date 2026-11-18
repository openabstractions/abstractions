package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// A download the runtime runs holds the machine awake through the runtime's
// own resource service: while bytes arrive, the job's owner holds an awake
// lease there, and the lease ends with the job.
func TestDownloadRunnerHoldsAwakeThroughLease(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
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
	case <-wakeLeaseWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitWakeRuntimeStopped(t, done); err != nil {
			t.Error(err)
		}
	})

	self := testProgram(t)
	// The runtime runs in this process, so the job's owner is the runtime's
	// image, and an installation rule for that image admits only the serving
	// runtime (servingStanding). The person's own rule admits the owner.
	if out, err := runRights(t, "grant", "--program", self, "--action", resourceservice.ActionHold, "--resource", resourceservice.ResourceAwake,
		"--why", "the person keeps downloads awake", "--endpoint", options.endpoint, "--timeout", "30s"); err != nil {
		t.Fatalf("rights grant: %v\n%s", err, out)
	}

	body := bytes.Repeat([]byte("awake "), 64<<10)
	sum := sha256.Sum256(body)
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body[:1024])
		w.(http.Flusher).Flush()
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		w.Write(body[1024:])
	}))
	t.Cleanup(server.Close)
	released := false
	release := func() {
		if !released {
			released = true
			close(gate)
		}
	}
	t.Cleanup(release)

	endpoint, err := resourceTableEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	table := resclient.NewTableClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)})
	awake := func() int {
		reply, err := table.Holders(resourceservice.ResourceAwake, false)
		if err != nil || reply.Outcome != resclient.ResourceCallOutcomeOk {
			t.Fatal(reply.Outcome, err)
		}
		n := 0
		for _, h := range reply.State.Holders {
			if h.Lease != "" {
				n++
			}
		}
		return n
	}
	if n := awake(); n != 0 {
		t.Fatalf("%d awake leases before any download", n)
	}

	sink := t.TempDir()
	args := []string{server.URL + "/awake.bin", "--endpoint", options.endpoint, "--out", sink,
		"--sha256", hex.EncodeToString(sum[:]), "--no-wait", "--json"}
	submitted := runJSON(t, "download", func(out, diag io.Writer) error { return downloadCommand(withRuntimeProgram(t, args), out, diag) })
	operation := submitted.Receipt.OperationID
	if operation == "" {
		t.Fatalf("no receipt: %+v", submitted)
	}

	deadline := wakeLeaseWait(t)
	poll := time.NewTicker(20 * time.Millisecond)
	defer poll.Stop()
	for awake() != 1 {
		select {
		case <-deadline:
			t.Fatal("the running download took no awake lease in the runtime's resource service")
		case <-poll.C:
		}
	}
	release()
	for {
		shown := runJSON(t, "jobs show", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"show", operation, "--endpoint", options.endpoint, "--json"}), out, diag)
		})
		if shown.Snapshot != nil && shown.Snapshot.State == "complete" {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("the download did not complete: %+v", shown.Snapshot)
		case <-poll.C:
		}
	}
	for awake() != 0 {
		select {
		case <-deadline:
			t.Fatal("the awake lease outlived the download")
		case <-poll.C:
		}
	}
}

// A download the person started on the command line holds the machine awake
// through the installation's rule alone: the serving runner holds the lease
// for the job in the command line's name until the download ends.
func TestCommandLineDownloadHoldsAwakeUntilItEnds(t *testing.T) {
	for _, end := range []string{"complete", "cancelled", "failed"} {
		t.Run(end, func(t *testing.T) { commandLineDownloadHoldsAwakeUntil(t, end) })
	}
}

// commandLineDownloadHoldsAwakeUntil submits a command-line download, sees
// its awake lease while bytes move, ends the download as end says and sees
// the lease gone.
func commandLineDownloadHoldsAwakeUntil(t *testing.T, end string) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options := startAwakeRuntime(t)

	body := bytes.Repeat([]byte("awake "), 64<<10)
	sum := sha256.Sum256(body)
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.Write(body[:1024])
		w.(http.Flusher).Flush()
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		w.Write(body[1024:])
	}))
	t.Cleanup(server.Close)
	released := false
	release := func() {
		if !released {
			released = true
			close(gate)
		}
	}
	t.Cleanup(release)

	endpoint, err := resourceTableEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	table := resclient.NewTableClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)})
	awake := func() int {
		reply, err := table.Holders(resourceservice.ResourceAwake, false)
		if err != nil || reply.Outcome != resclient.ResourceCallOutcomeOk {
			t.Fatal(reply.Outcome, err)
		}
		n := 0
		for _, h := range reply.State.Holders {
			if h.Lease != "" {
				n++
			}
		}
		return n
	}
	if n := awake(); n != 0 {
		t.Fatalf("%d awake leases before any download", n)
	}

	sink := t.TempDir()
	digest := hex.EncodeToString(sum[:])
	if end == "failed" {
		digest = strings.Repeat("0", len(digest))
	}
	args := []string{server.URL + "/awake.bin", "--endpoint", options.endpoint, "--out", sink,
		"--sha256", digest, "--no-wait", "--json"}
	submitted := runJSON(t, "download", func(out, diag io.Writer) error { return downloadCommand(withRuntimeProgram(t, args), out, diag) })
	operation := submitted.Receipt.OperationID
	if operation == "" {
		t.Fatalf("no receipt: %+v", submitted)
	}

	deadline := wakeLeaseWait(t)
	for awake() != 1 {
		select {
		case <-deadline:
			t.Fatal("the running download took no awake lease in the runtime's resource service")
		case <-time.After(wakeLeasePollPace):
		}
	}
	if end == "cancelled" {
		runJSON(t, "jobs cancel", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"cancel", operation, "--endpoint", options.endpoint, "--json"}), out, diag)
		})
	} else {
		release()
	}
	for {
		shown := runJSON(t, "jobs show", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"show", operation, "--endpoint", options.endpoint, "--json"}), out, diag)
		})
		if shown.Snapshot != nil && shown.Snapshot.State == end {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("the download did not end %s: %+v", end, shown.Snapshot)
		case <-time.After(wakeLeasePollPace):
		}
	}
	for awake() != 0 {
		select {
		case <-deadline:
			t.Fatal("the awake lease outlived the download")
		case <-time.After(wakeLeasePollPace):
		}
	}
}

// startAwakeRuntime starts an isolated runtime through the production start
// and stops it when the test ends.
func startAwakeRuntime(t *testing.T) runtimeFlags {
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
	case <-wakeLeaseWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitWakeRuntimeStopped(t, done); err != nil {
			t.Error(err)
		}
	})
	return options
}

// wakeLog is a log destination the test reads while the runtime writes.
type wakeLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *wakeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *wakeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A download whose owner may not keep the device awake still runs, and the
// refusal writes one log line naming the job, the app and the reason.
func TestRefusedWakeLeaseLogsOnce(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options := startAwakeRuntime(t)
	self := testProgram(t)
	if out, err := runRights(t, "grant", "--deny", "--program", self, "--action", resourceservice.ActionHold, "--resource", resourceservice.ResourceAwake,
		"--why", "the person lets the device sleep", "--endpoint", options.endpoint, "--timeout", "30s"); err != nil {
		t.Fatalf("rights deny: %v\n%s", err, out)
	}
	logged := &wakeLog{}
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })

	body := bytes.Repeat([]byte("asleep "), 1<<10)
	sum := sha256.Sum256(body)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	t.Cleanup(server.Close)
	args := []string{server.URL + "/asleep.bin", "--endpoint", options.endpoint, "--out", t.TempDir(),
		"--sha256", hex.EncodeToString(sum[:]), "--no-wait", "--json"}
	submitted := runJSON(t, "download", func(out, diag io.Writer) error { return downloadCommand(withRuntimeProgram(t, args), out, diag) })
	operation := submitted.Receipt.OperationID
	if operation == "" {
		t.Fatalf("no receipt: %+v", submitted)
	}
	deadline := wakeLeaseWait(t)
	for {
		shown := runJSON(t, "jobs show", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"show", operation, "--endpoint", options.endpoint, "--json"}), out, diag)
		})
		if shown.Snapshot != nil && shown.Snapshot.State == "complete" {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("the download did not complete: %+v", shown.Snapshot)
		case <-time.After(wakeLeasePollPace):
		}
	}
	var lines []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, "keep-awake refused") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("%d refusal lines, want one:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, want := range []string{"job=" + operation, "app=", "reason="} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the refusal line lacks %q: %s", want, lines[0])
		}
	}
}

// wakeLeasePollPace paces the reads of states that report no event; the
// test's deadline bounds the wait.
const wakeLeasePollPace = 20 * time.Millisecond

// wakeLeaseWaitBound bounds each wait of these tests on its own, so one
// failing wait ends within it and leaves the rest of the run its time.
const wakeLeaseWaitBound = 30 * time.Second

// wakeLeaseWait fires at wakeLeaseWaitBound from now or at the test's
// deadline, whichever comes first.
func wakeLeaseWait(t *testing.T) <-chan time.Time {
	t.Helper()
	return time.After(min(wakeLeaseWaitBound, time.Until(testWaitDeadline(t))))
}

// awaitWakeRuntimeStopped waits for the cancelled runtime within one wait
// bound of its own.
func awaitWakeRuntimeStopped(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(wakeLeaseWaitBound):
		t.Errorf("runtime did not return within %s of its cancellation", wakeLeaseWaitBound)
		return nil
	}
}
