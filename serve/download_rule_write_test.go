package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// A download the person started on the command line goes on through a rule
// written for another program: every committed rights change decides the
// running job and its awake hold again, and neither ends. The job completes,
// and the awake lease is held after both rule writes have committed.
func TestCommandLineDownloadSurvivesAnUnrelatedRuleWrite(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options := startAwakeRuntime(t)

	body := bytes.Repeat([]byte("going on "), 64<<10)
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

	args := []string{server.URL + "/going-on.bin", "--endpoint", options.endpoint, "--out", t.TempDir(),
		"--sha256", hex.EncodeToString(sum[:]), "--no-wait", "--json"}
	submitted := runJSON(t, "download", func(out, diag io.Writer) error { return downloadCommand(withRuntimeProgram(t, args), out, diag) })
	operation := submitted.Receipt.OperationID
	if operation == "" {
		t.Fatalf("no receipt: %+v", submitted)
	}
	deadline := wakeLeaseWait(t)
	for awake() != 1 {
		select {
		case <-deadline:
			t.Fatal("the running download took no awake lease")
		case <-time.After(wakeLeasePollPace):
		}
	}

	// Two rules for a program that is not part of this download. The second
	// write commits after the first one's recheck was requested.
	other := os.Args[0] + ".other.exe"
	for _, why := range []string{"an unrelated rule", "another unrelated rule"} {
		if out, err := runRights(t, "grant", "--program", other, "--action", resourceservice.ActionHold, "--resource", resourceservice.ResourceAwake,
			"--why", why, "--endpoint", options.endpoint, "--timeout", "30s"); err != nil {
			t.Fatalf("rights grant: %v\n%s", err, out)
		}
	}
	show := func() string {
		shown := runJSON(t, "jobs show", func(out, diag io.Writer) error {
			return jobsCommand(withRuntimeProgram(t, []string{"show", operation, "--endpoint", options.endpoint, "--json"}), out, diag)
		})
		if shown.Snapshot == nil {
			return ""
		}
		return shown.Snapshot.State
	}
	if state := show(); state != "running" {
		t.Fatalf("the download reads %q after an unrelated rule write", state)
	}
	for awake() != 1 {
		select {
		case <-deadline:
			t.Fatal("an unrelated rule write ended the download's awake lease")
		case <-time.After(wakeLeasePollPace):
		}
	}

	release()
	for state := show(); state != "complete"; state = show() {
		if state == "failed" || state == "cancelled" {
			t.Fatalf("the download ended %s after an unrelated rule write", state)
		}
		select {
		case <-deadline:
			t.Fatalf("the download did not complete: %s", state)
		case <-time.After(wakeLeasePollPace):
		}
	}
}
