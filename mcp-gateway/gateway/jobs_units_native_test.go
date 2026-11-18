package gateway

import (
	"context"
	"encoding/json"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/oatest"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	jobwire "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// An agent reads units of work through oa_api_read, decided for its own
// program by abstraction.job/inventory.read (ruling 2026-11-23 section 2,
// abstraction-job JOB-Y10).
func TestAPIReadReachesAccountUnitsUnderInventoryRead(t *testing.T) {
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
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), []string{facaderuntime.JobInventoryAction})
	if err != nil {
		t.Fatal(err)
	}
	decide := facaderuntime.JobPolicyFromRights(policy, facaderuntime.JobRightsActions)
	cfg := oatest.NewConfig("account-units")
	cfg.JobRoot = filepath.Join(t.TempDir(), "jobs")
	cfg.Allowed = []string{exe}
	cfg.JobMethodPolicy = func(ctx context.Context, peer *identity.Peer, service, method string) error {
		if service != facade.JobOperatorContract {
			// Submitting this fixture's own work is outside the test.
			return nil
		}
		return decide(ctx, peer, service, method)
	}
	server := oatest.Start(t, cfg)
	defer server.Stop(t)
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
	accepted, err := jobs.WithContext(ctx).Submit(jobwire.Submission{Identity: jobwire.RequestIdentity{Key: "units-read", HistoryEpoch: window.HistoryEpoch}, Kind: "inference", Spec: []byte(`{}`), RequiredGuarantees: []string{}, Label: "one job"})
	if err != nil || accepted.Receipt == nil {
		t.Fatal(accepted, err)
	}
	backend, err := NewOA(machine, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, session := connected(t, backend, "units-reader", "2026-07-28")
	read := func(method string, arguments map[string]any) (*mcp.CallToolResult, string) {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: ToolAPIRead, Arguments: map[string]any{"contract": facade.JobOperatorContract, "method": method, "arguments": arguments}})
		if err != nil {
			t.Fatal(err)
		}
		return result, result.Content[0].(*mcp.TextContent).Text
	}
	// value is the generated result inside the tool's {"value": ...} envelope.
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
	list := map[string]any{"cursor": "", "limit": 8}
	unit := map[string]any{"operation_id": accepted.Receipt.OperationID}
	for method, arguments := range map[string]map[string]any{"ListAccountUnits": list, "ReadAccountUnit": unit} {
		if _, text := read(method, arguments); !strings.Contains(text, `"forbidden"`) || strings.Contains(text, accepted.Receipt.OperationID) {
			t.Fatalf("%s without the rule: %s", method, text)
		}
	}
	subject := rightswire.Subject{Account: current.Uid, Program: identity.CanonicalProgramPath(exe)}
	if err := policy.Set(subject, facaderuntime.JobInventoryAction, facaderuntime.JobResource, true); err != nil {
		t.Fatal(err)
	}
	result, text := read("ListAccountUnits", list)
	var page jobwire.WorkUnitPage
	if result.IsError || jobwire.FromJSON(value(text), &page) != nil || page.Outcome != jobwire.InventoryOutcomePage || len(page.Units) != 1 || page.Units[0].Head != accepted.Receipt.OperationID || page.Units[0].Label != "one job" {
		t.Fatalf("ListAccountUnits under the rule: %s", text)
	}
	result, text = read("ReadAccountUnit", unit)
	var tree jobwire.WorkTree
	if result.IsError || jobwire.FromJSON(value(text), &tree) != nil || tree.Outcome != jobwire.ObservationOutcomeObserved || len(tree.Nodes) != 1 {
		t.Fatalf("ReadAccountUnit under the rule: %s", text)
	}
	if err := policy.Revoke(subject, facaderuntime.JobInventoryAction, facaderuntime.JobResource); err != nil {
		t.Fatal(err)
	}
	if _, text := read("ListAccountUnits", list); !strings.Contains(text, `"forbidden"`) {
		t.Fatalf("ListAccountUnits after the rule was removed: %s", text)
	}
}
