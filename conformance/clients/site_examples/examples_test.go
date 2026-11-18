package examples_test

// The examples runner (run.py) builds each example that carries
// <!-- run: NAME --> and names it in the plan file OA_EXAMPLE_PLAN. This test
// serves a runtime with the tiered log store, runs every program with
// OA_EXAMPLE_ENDPOINT naming that runtime's resolver and OA_EXAMPLE_SERVER
// naming this test's program, and checks the scenario in the runtime's own
// records.
//
//   - logging: the program ends with status 0, and its record "worker started"
//     with component=indexer is in the store's memory ring when it has ended.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

type program struct {
	Argv     []string          `json:"argv"`
	Scenario string            `json:"scenario"`
	Env      map[string]string `json:"env"`
}

func TestExamplesRunAgainstAnIsolatedRuntime(t *testing.T) {
	path := os.Getenv("OA_EXAMPLE_PLAN")
	if path == "" {
		t.Skip("run.py names the programs in OA_EXAMPLE_PLAN")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var programs map[string]program
	if err := json.Unmarshal(b, &programs); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	maxUse := int64(64 << 20)
	sink, err := logstore.OpenTieredFileSink(filepath.Join(root, "logging", "records.jsonl"),
		logstore.ResolvedLogsRetention{MaxUse: &maxUse}, logstore.TierPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	options := host.Options{Endpoint: listen.Endpoint("se-r-" + id), LogEndpoint: listen.Endpoint("se-l-" + id),
		ConfigEndpoint: listen.Endpoint("se-c-" + id), Sink: sink}
	h, err := host.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	defer func() {
		cancel()
		h.Close()
		<-done
	}()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// find reads the whole ring once for a record of image that matches. The
	// program has ended, so a record it delivered is there.
	find := func(image string, match func(logstore.MemoryRecord) bool) bool {
		for after := uint64(0); ; {
			page := sink.ReadMemory(logstore.MemoryQuery{After: after, Limit: 256, Select: func(e logstore.Emitter) bool {
				return identity.SameSubjectProgram(e.Program, image)
			}})
			for _, r := range page.Records {
				if match(r) {
					return true
				}
			}
			if len(page.Records) == 0 || page.Next == after {
				return false
			}
			after = page.Next
		}
	}
	for label, p := range programs {
		t.Run(label, func(t *testing.T) {
			c := exec.CommandContext(ctx, p.Argv[0], p.Argv[1:]...)
			c.Env = append(os.Environ(), "OA_EXAMPLE_ENDPOINT="+options.Endpoint, "OA_EXAMPLE_SERVER="+self)
			for k, v := range p.Env {
				c.Env = append(c.Env, k+"="+v)
			}
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("the example ended with %v\n%s", err, out)
			}
			// The image the runtime proves is the interpreter for Python and
			// JavaScript and the program itself otherwise.
			image := p.Argv[0]
			if resolved, err := exec.LookPath(image); err == nil {
				image = resolved
			}
			switch p.Scenario {
			case "logging":
				if !find(image, func(r logstore.MemoryRecord) bool {
					return r.Record.Msg == "worker started" && r.Record.Attrs["component"] == "indexer"
				}) {
					t.Fatalf("the record \"worker started\" with component=indexer is not in the runtime's log\n%s", out)
				}
			default:
				t.Fatalf("no check for scenario %q", p.Scenario)
			}
		})
	}
}
