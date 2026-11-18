package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	operators "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/oatest"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An agent reads the person's downloads through oa_api_read, decided for its
// own program by abstraction.download/operator.read on
// abstraction.download/operator@1, from a runtime whose job executor is the
// download execution (ruling 2026-11-23 downloads page, Rights; DL-O1).
func TestAPIReadReachesListDownloadsUnderOperatorRead(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("native Program proof unavailable")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	expected := listen.ServerExpectation{Program: exe, Principal: identity.User{Kind: "windows", SID: current.Uid}}
	if runtime.GOOS != "windows" {
		expected.Principal = identity.User{Kind: "posix", UID: os.Geteuid(), GID: -1}
	}
	// The download's origin listens on loopback, which the download service
	// refuses outside tests (download DL-G4).
	defer downloadserve.AllowLoopbackForTesting()()
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{facaderuntime.DownloadOperatorReadAction, facaderuntime.JobInventoryAction})
	if err != nil {
		t.Fatal(err)
	}
	decide := facaderuntime.JobPolicyFromRights(policy, facaderuntime.JobRightsActions)
	cfg := oatest.NewConfig("downloads")
	options := facaderuntime.Options{
		Endpoint: cfg.RuntimeEndpoint, LogEndpoint: cfg.LogEndpoint, ConfigEndpoint: cfg.ConfigEndpoint,
		ConfigWithoutMachine: true, Sink: completionSink{},
		JobRoot: filepath.Join(t.TempDir(), "jobs"), JobOwner: "mcp-downloads-owner", JobEndpoint: cfg.JobEndpoint,
		JobExecutor: downloadserve.HTTPExecution{},
		JobMethodPolicy: func(ctx context.Context, peer *identity.Peer, service, method string) error {
			if service != facade.DownloadOperatorContract {
				// Submitting this test's own download is outside the test.
				return nil
			}
			return decide(ctx, peer, service, method)
		},
	}
	h, err := facaderuntime.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stopServe := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(serveCtx) }()
	defer func() {
		stopServe()
		_ = h.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("runtime did not drain")
		}
	}()
	// A download held at its origin stays live for the whole test.
	release := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer origin.Close()
	defer close(release)

	machine := facade.NewVerified(cfg.RuntimeEndpoint, expected)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	jobs, err := machine.ResolveJobAcceptance(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	window, err := jobs.WithContext(ctx).GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	spec := request.Encode(&request.Request{Artifact: request.Artifact{Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("held"))), Size: 4},
		Sources: []request.Source{{Scheme: "http", Locator: origin.URL + "/weights/held-model.bin"}}})
	accepted, err := jobs.WithContext(ctx).Submit(jobwire.Submission{Identity: jobwire.RequestIdentity{Key: "held", HistoryEpoch: window.HistoryEpoch}, Kind: "download", Spec: spec, Label: "Held model"})
	if err != nil || accepted.Receipt == nil {
		t.Fatal(accepted, err)
	}
	backend, err := NewOA(machine, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, session := connected(t, backend, "downloads-reader", "2026-07-28")
	list := func() (*mcp.CallToolResult, string) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolAPIRead, Arguments: map[string]any{"contract": facade.DownloadOperatorContract, "method": "ListDownloads", "arguments": map[string]any{"cursor": "", "limit": 8}}})
		if err != nil {
			t.Fatal(err)
		}
		return result, result.Content[0].(*mcp.TextContent).Text
	}
	value := func(text string) []byte {
		t.Helper()
		var envelope struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal([]byte(text), &envelope); err != nil {
			t.Fatal(err, text)
		}
		return envelope.Value
	}
	if _, text := list(); !strings.Contains(text, `"forbidden"`) || strings.Contains(text, accepted.Receipt.OperationID) {
		t.Fatalf("ListDownloads without the rule: %s", text)
	}
	subject := rightswire.Subject{Account: current.Uid, Program: identity.CanonicalProgramPath(exe)}
	// The job inventory's rule reads no download row.
	if err := policy.Set(subject, facaderuntime.JobInventoryAction, facaderuntime.JobResource, true); err != nil {
		t.Fatal(err)
	}
	if _, text := list(); !strings.Contains(text, `"forbidden"`) || strings.Contains(text, accepted.Receipt.OperationID) {
		t.Fatalf("ListDownloads under inventory.read alone: %s", text)
	}
	if err := policy.Set(subject, facaderuntime.DownloadOperatorReadAction, facaderuntime.DownloadOperatorResource, true); err != nil {
		t.Fatal(err)
	}
	result, text := list()
	var page operators.DownloadPage
	if result.IsError || operators.FromJSON(value(text), &page) != nil || page.Outcome != jobwire.InventoryOutcomePage || len(page.Rows) != 1 ||
		page.Rows[0].Head != accepted.Receipt.OperationID || page.Rows[0].Label != "Held model" || page.Rows[0].ApplicationTitle == "" {
		t.Fatalf("ListDownloads under the rule: %s", text)
	}
	for _, secret := range []string{origin.URL, strings.TrimPrefix(origin.URL, "http://"), "/weights/"} {
		if strings.Contains(text, secret) {
			t.Fatalf("the agent's row carries %q: %s", secret, text)
		}
	}
	if err := policy.Revoke(subject, facaderuntime.DownloadOperatorReadAction, facaderuntime.DownloadOperatorResource); err != nil {
		t.Fatal(err)
	}
	if _, text := list(); !strings.Contains(text, `"forbidden"`) {
		t.Fatalf("ListDownloads after the rule was removed: %s", text)
	}
}
