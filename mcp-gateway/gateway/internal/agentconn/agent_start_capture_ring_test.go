package agentconn

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// The agent-exit read-back runs against the runtime's composition: the tiered
// store at its WARN default with a batch interval longer than the test, the
// shipped rights catalogue with no rule for this program, and the facade
// client. The INFO exit record never reaches the disk; the read-back confirms
// it from the program's own memory ring within one batch interval (1 s).
func TestAgentStartReadBackConfirmsFromTheRingWithinOneBatch(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("current Program proof limitation")
	}
	root := t.TempDir()
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(root, "rights.json"), []string{host.LogHistoryAction}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := logstore.OpenTieredFileSink(filepath.Join(root, "logging", "records.jsonl"), logstore.ResolvedLogsRetention{}, logstore.TierPolicy{
		BatchInterval: time.Hour, Report: func(err error) { t.Errorf("store: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	options := host.Options{Endpoint: listen.Endpoint("gr-r-" + id), LogEndpoint: listen.Endpoint("gr-l-" + id), ConfigEndpoint: listen.Endpoint("gr-c-" + id), Sink: sink,
		LogHistoryPolicy: host.HistoryPolicyFromRights(policy), LogApplicationHistoryPolicy: host.ApplicationHistoryPolicyFromRights(policy)}
	h, err := host.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("runtime did not stop")
		}
	}()
	previous := receiverStartMachine
	receiverStartMachine = func() *client.Machine { return client.New(options.Endpoint) }
	defer func() { receiverStartMachine = previous }()

	for i := 0; i < 3; i++ {
		started := time.Now()
		capture, err := submitAgentStartMetadata(ctx, agentStartExitMetadata{Schema: "test", Provenance: "test", VendorStatus: "success", DurationMS: int64(i)})
		if err != nil || capture != "retained" {
			t.Fatalf("submission %d: %q %v", i, capture, err)
		}
		if took := time.Since(started); took > time.Second {
			t.Fatalf("submission %d confirmed after %v, longer than one batch interval", i, took)
		}
	}
	var memoryOnly int64
	for _, app := range sink.TierStats().Applications {
		memoryOnly += app.MemoryOnly
	}
	if memoryOnly != 3 {
		t.Fatalf("the INFO exit records were not held in memory only: %+v", sink.TierStats())
	}
}
