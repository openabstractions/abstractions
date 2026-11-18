package adoption_test

// The logging adoption fixture (designs/0.9.0/logging.md L2 and L5, logging
// CONTRACT.md LOG-S17 and LOG-S18). run.py builds each language's program and
// names it in the plan file OA_ADOPT_PLAN; this test serves a runtime with the
// tiered store, runs every program against its resolver endpoint and reads
// the store's memory rings, which is what the Panel's log view reads.
//
//   - write: the program's first record is in the ring within 1 s of the time
//     it carries.
//   - crash: the program ends with a failure, and its crash record is in the
//     ring at ERROR+4 with the forced value and a stack naming force_crash.

import (
	"context"
	"encoding/json"
	"fmt"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	client "github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

type program struct {
	Argv []string          `json:"argv"`
	Env  map[string]string `json:"env"`
	// Stack is false where the language build reports no stack (a C++17
	// standard library without std::stacktrace).
	Stack bool `json:"stack"`
}

func plan(t *testing.T) map[string]program {
	t.Helper()
	path := os.Getenv("OA_ADOPT_PLAN")
	if path == "" {
		t.Skip("run.py names the programs in OA_ADOPT_PLAN")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]program
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAdoptedProgramsWriteAndReportCrashes(t *testing.T) {
	programs := plan(t)
	if programs == nil {
		programs = map[string]program{}
	}
	root := t.TempDir()
	path := filepath.Join(root, "logging", "records.jsonl")
	maxUse := int64(64 << 20)
	var storeErrs sync.Map
	sink, err := logstore.OpenTieredFileSink(path, logstore.ResolvedLogsRetention{MaxUse: &maxUse}, logstore.TierPolicy{
		Report: func(err error) { storeErrs.Store(err.Error(), true) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	options := host.Options{Endpoint: listen.Endpoint("la-r-" + id), LogEndpoint: listen.Endpoint("la-l-" + id), ConfigEndpoint: listen.Endpoint("la-c-" + id), Sink: sink}
	h, err := host.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runtime did not stop")
		}
	}()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// find polls the rings until a record of image matches, at most 10 s.
	find := func(image string, match func(logstore.MemoryRecord) bool) (logstore.MemoryRecord, time.Time, bool) {
		var after uint64
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
			page := sink.ReadMemory(logstore.MemoryQuery{After: after, Limit: 256, Select: func(e logstore.Emitter) bool {
				return identity.SameSubjectProgram(e.Program, image)
			}})
			seen := time.Now()
			for _, r := range page.Records {
				if match(r) {
					return r, seen, true
				}
			}
			after = page.Next
			time.Sleep(5 * time.Millisecond)
		}
		return logstore.MemoryRecord{}, time.Time{}, false
	}
	for lang, p := range programs {
		t.Run(lang, func(t *testing.T) {
			run := func(mode string) (string, error) {
				c := exec.CommandContext(ctx, p.Argv[0], append(append([]string(nil), p.Argv[1:]...), mode, options.Endpoint)...)
				c.Env = os.Environ()
				for k, v := range p.Env {
					c.Env = append(c.Env, k+"="+v)
				}
				c.Env = append(c.Env, "OA_ADOPT_SERVER="+self)
				out, err := c.CombinedOutput()
				return string(out), err
			}
			// The image the runtime proves is the interpreter for Python and
			// JavaScript and the program itself otherwise.
			image := p.Argv[0]
			if resolved, err := exec.LookPath(image); err == nil {
				image = resolved
			}
			want := "first record from " + lang
			out, err := run("write")
			if err != nil {
				t.Fatalf("write: %v\n%s", err, out)
			}
			r, seen, ok := find(image, func(r logstore.MemoryRecord) bool { return r.Record.Msg == want })
			if !ok {
				t.Fatalf("%q is not in the ring\n%s", want, out)
			}
			// Each program passes language=<lang> through its bridge; Python's
			// as extra= (ruling 2026-11-23 logging adoption 6, LOG-R5).
			if got := r.Record.Attrs["language"]; got != lang {
				t.Errorf("first record's language attribute %q, want %q", got, lang)
			}
			// JavaScript's bridge attaches to the console (ruling 3).
			if lang == "javascript" {
				if _, _, ok := find(image, func(r logstore.MemoryRecord) bool { return r.Record.Msg == "console record from javascript" }); !ok {
					t.Errorf("the console.info record is not in the ring\n%s", out)
				}
			}
			at, err := time.Parse(time.RFC3339Nano, r.Record.Time)
			if err != nil {
				t.Fatalf("record time %q: %v", r.Record.Time, err)
			}
			if lag := seen.Sub(at); lag > time.Second {
				t.Errorf("first record took %s to reach the ring", lag)
			} else {
				t.Logf("first record in the ring %s after its time", lag.Round(time.Millisecond))
			}
			out, err = run("crash")
			if err == nil {
				t.Fatalf("crash: the program ended without a failure\n%s", out)
			}
			crash, _, ok := find(image, func(r logstore.MemoryRecord) bool {
				return r.Record.Level == logwire.CrashLevel && strings.Contains(r.Record.Attrs["crash.value"], "forced crash from "+lang)
			})
			if !ok {
				t.Fatalf("no crash record\n%s", out)
			}
			a := crash.Record.Attrs
			if crash.Record.Msg != "crash" || a["crash.source"] != "hook" || a["crash.kind"] == "" {
				t.Errorf("crash record %q %v", crash.Record.Msg, a)
			}
			stack := strings.ToLower(strings.ReplaceAll(a["crash.stack"], "_", ""))
			if p.Stack && !strings.Contains(stack, "forcecrash") {
				t.Errorf("the stack does not name force_crash:\n%s", a["crash.stack"])
			}
			t.Logf("crash record: kind %s, value %q, %d stack bytes", a["crash.kind"], a["crash.value"], len(a["crash.stack"]))
		})
	}
	// An oversized stack, as large as the Crash record admits, keeps its head
	// in the service's record and is marked truncated (LOG-S18).
	t.Run("oversized", func(t *testing.T) {
		binding, err := client.New(options.Endpoint).ResolveService(ctx, "abstraction.logging/crash@1", client.Requirements{})
		if err != nil {
			t.Fatal(err)
		}
		stack := "goroutine 1 [running]:\nmain.force_crash()\n" + strings.Repeat("\tframe +0x1d\n", 262144/13)
		outcome, err := logwire.NewCrashReporterClient(binding.Transport()).Report(logwire.Crash{Kind: logwire.CrashKindPanic, Stack: stack[:262144], Value: "forced oversized crash"})
		if err != nil || outcome != logwire.CrashOutcomeRecorded {
			t.Fatalf("report: %v %v", outcome, err)
		}
		crash, _, ok := find(self, func(r logstore.MemoryRecord) bool { return r.Record.Attrs["crash.value"] == "forced oversized crash" })
		if !ok {
			t.Fatal("no oversized crash record")
		}
		if a := crash.Record.Attrs; a["crash.stack.truncated"] != "true" || !strings.HasPrefix(a["crash.stack"], "goroutine 1 [running]:") || len(a["crash.stack"]) >= 262144 {
			t.Fatalf("oversized record: truncated %q, %d stack bytes", a["crash.stack.truncated"], len(a["crash.stack"]))
		}
	})
	storeErrs.Range(func(k, _ any) bool { t.Errorf("store: %v", k); return true })
}
