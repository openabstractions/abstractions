package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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

// A download that 0.9.0's Setup saved and submitted is picked up after the
// update. 0.9.0 wrote the work entry, in its own JSON form, before it sent
// the job; the runtime then restarts as an update restarts it. Today's Setup
// reads the entry, reconciles the job without sending a second one, follows
// it to complete and copies its bytes.
func TestAJobSavedBy090IsPickedUpAfterTheUpdate(t *testing.T) {
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	body := []byte("a download 0.9.0 saved before the update")
	var fetches atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead {
			fetches.Add(1)
			_, _ = w.Write(body)
		}
	}))
	defer server.Close()
	const mirrorHost = "192.168.56.10"
	port := server.Listener.Addr().(*net.TCPAddr).Port
	previousClient := http.DefaultClient
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != net.JoinHostPort(mirrorHost, strconv.Itoa(port)) {
			return nil, errors.New("fixture refuses every non-owned HTTP origin")
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	http.DefaultClient = &http.Client{Transport: transport}
	defer func() { http.DefaultClient = previousClient; transport.CloseIdleConnections() }()
	catalog, pin, mirror := desktopQualificationFixture(t, body)
	mirror.MirrorURL = "http://" + net.JoinHostPort(mirrorHost, strconv.Itoa(port)) + "/native-qualification/" + strings.Repeat("a", 32) + "/" + strings.Repeat("b", 64)
	if err := download.DefaultLocalHosts().Add(mirrorHost, "0.9.0 pickup fixture mirror"); err != nil {
		t.Fatal(err)
	}
	canonical, err := url.Parse(pin.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := download.DefaultRefusals().Refuse(canonical.Hostname(), "0.9.0 pickup fixture stays offline"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = download.DefaultLocalHosts().Remove(mirrorHost)
		_ = download.DefaultRefusals().Allow(canonical.Hostname())
	})
	root := t.TempDir()
	var endpointNumber atomic.Uint64
	endpoint := func(name string) string {
		return listen.Endpoint(fmt.Sprintf("oa-090-%d-%d-%s", os.Getpid(), endpointNumber.Add(1), name))
	}
	// The logical owner has the form 0.9.0's runtime gave its job history.
	options := host.Options{Endpoint: endpoint("resolver"), LogEndpoint: endpoint("log"), ConfigEndpoint: endpoint("config"), JobEndpoint: endpoint("job"),
		JobRoot: filepath.Join(root, "jobs"), JobOwner: "openabstractions.job/1792751411854-9b632b849b17315dedb5", JobExecutor: downloadserve.HTTPExecution{}, Sink: qualificationSink{}}
	onFixtureNamespace(t, &options)
	ctx, cancel := context.WithTimeout(context.Background(), testWait(t))
	defer cancel()
	serve := func() func() {
		h, err := host.Listen(options)
		if err != nil {
			t.Fatal(err)
		}
		serving, stopServing := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- h.Serve(serving) }()
		return func() {
			stopServing()
			_ = h.Close()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	machine := client.NewVerified(options.Endpoint, listen.ServerExpectation{Principal: self, Program: identity.CanonicalProgramPath(program)})
	// The transfer stays valid for as long as the test runs, within the
	// longest lifetime a transfer may have.
	transferUntil, _ := ctx.Deadline()
	if longest := time.Now().Add(qualificationLifetime); transferUntil.After(longest) {
		transferUntil = longest
	}
	transfer, err := qualificationTransfer(machine, catalog, []QualificationMirror{mirror}, transferUntil)
	if err != nil {
		t.Fatal(err)
	}

	stop := serve()
	reserved, err := transfer.Reserve(ctx, pin, "download-saved-by-0.9.0")
	if err != nil {
		t.Fatal(err)
	}
	// The work entry as 0.9.0's journal held it: client.JobsBinding's fields.
	binding090 := func(b JobBinding) map[string]any {
		return map[string]any{"provider": b.Provider, "contract": b.Contract, "endpoint": b.Endpoint, "logical_owner": b.LogicalOwner,
			"required_guarantees": b.RequiredGuarantees, "result_retention_ms": b.ResultRetentionMs}
	}
	saved, err := json.Marshal(map[string]any{"revision": 1, "phase": "requested", "work": map[string]any{
		"key": reserved.Key, "history_epoch": reserved.HistoryEpoch, "attempt": 0,
		"binding": binding090(reserved.Binding), "operations_binding": binding090(reserved.OperationsBinding)}})
	if err != nil {
		t.Fatal(err)
	}
	// 0.9.0 sent the job over the acceptance binding it had resolved.
	submission, err := transfer.submission(pin, reserved)
	if err != nil {
		t.Fatal(err)
	}
	acceptance, err := machine.ResolveService(ctx, client.JobAcceptanceContract, client.Requirements{Guarantees: api.AdmissionGuarantees})
	if err != nil {
		t.Fatal(err)
	}
	accepted, err := api.NewRecoverableAcceptanceClient(acceptance.Transport()).WithContext(ctx).Submit(submission)
	if err != nil || accepted.Outcome != api.AcceptanceOutcomeAccepted || accepted.Receipt == nil {
		t.Fatalf("0.9.0's submission: %+v %v", accepted, err)
	}
	stop()

	// The update: the runtime starts again over the same job history.
	defer serve()()
	var effect Effect
	if err := json.Unmarshal(saved, &effect); err != nil || effect.Work == nil {
		t.Fatalf("0.9.0's work entry does not read: %v", err)
	}
	work := *effect.Work
	if work.Binding.LogicalOwner != options.JobOwner || work.OperationsBinding.Contract != client.JobOperationsContract {
		t.Fatalf("0.9.0's binding read as %+v and %+v", work.Binding, work.OperationsBinding)
	}
	if err := transfer.Submit(ctx, pin, work); err != nil {
		t.Fatal(err)
	}
	after := ""
	for {
		observed, next, err := transfer.Follow(ctx, work, after, 1000)
		if err != nil {
			t.Fatal(err)
		}
		if observed.Operation != "" && observed.Operation != accepted.Receipt.OperationID {
			t.Fatalf("followed operation %s, 0.9.0 accepted %s", observed.Operation, accepted.Receipt.OperationID)
		}
		if observed.State == "complete" {
			break
		}
		if observed.State == "failed" || observed.State == "cancelled" {
			t.Fatalf("the saved job ended %+v", observed)
		}
		after = next
	}
	var got bytes.Buffer
	if _, err := transfer.Copy(ctx, work, &got); err != nil || !bytes.Equal(got.Bytes(), body) {
		t.Fatalf("the saved job's result: %q %v", got.Bytes(), err)
	}
	inventory, err := machine.ResolveJobInventory(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := inventory.WithContext(ctx).ListWork("", 16)
	if err != nil || len(page.Snapshots) != 1 || page.Snapshots[0].Receipt.OperationID != accepted.Receipt.OperationID {
		t.Fatalf("the job history holds a second job: %+v %v", page, err)
	}
}
