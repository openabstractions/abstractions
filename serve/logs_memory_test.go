package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-logging/go/logview"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// lockedBuffer collects follow output written while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// The runtime's store keeps WARN by default (design §3.2), and `logs` still
// shows an application's INFO records: a listing prints the retained history
// and then the records held in memory only, and following reads the memory
// ring. The runtime's own sink constructor and rights gating run here with
// the shipped catalogue; the application is this test program reading its own.
// memoryRuntime serves the runtime's own log sink at its default kept level
// with logging gated by the shipped rights catalogue, as runRuntime composes
// them. configure adjusts the options before the runtime listens.
func memoryRuntime(t *testing.T, ctx context.Context, configure func(*host.Options)) (host.Options, *logstore.FileSink, *rights.DecisionPolicy) {
	t.Helper()
	if runtime.GOOS == "darwin" && !overXPC() {
		t.Skip("Program proof on macOS needs XPC (ruling 11)")
	}
	root := t.TempDir()
	sink, closeSink, err := runtimeLogSink(filepath.Join(root, "logging", "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeSink.Close() })
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(root, "rights.json"), []string{host.LogHistoryAction}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano()%100000)
	options := host.Options{Endpoint: fixtureEndpoint("runtime-v1", "lw-r-"+id), LogEndpoint: fixtureEndpoint("logging-v1", "lw-l-"+id), ConfigEndpoint: fixtureEndpoint("config-v1", "lw-c-"+id), Sink: sink}
	gateByRights(&options, policy)
	if configure != nil {
		configure(&options)
	}
	h, err := host.Listen(options)
	if err != nil {
		t.Fatal(err)
	}
	serve, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- h.Serve(serve) }()
	t.Cleanup(func() {
		stop()
		//unchecked: the host's own Serve error is not what this cleanup checks
		awaitStopped(t, done, "runtime")
	})
	return options, sink.(*logstore.FileSink), policy
}

func TestLogsShowInfoRecordsAtTheWarnDefault(t *testing.T) {
	if keep, err := runtimeLogKeep(""); err != nil || *keep != logstore.LevelWarn {
		t.Fatalf("default kept level %v %v", keep, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	options, raw, _ := memoryRuntime(t, ctx, nil)
	id := fmt.Sprintf("%d", time.Now().UnixNano())
	machine := fixtureMachine(t, options.Endpoint)
	log, err := machine.ResolveLoggingSink(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := machine.ResolveLoggingReaderV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(image)}
	if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelInfo), "listed info "+id, nil)); err != nil {
		t.Fatal(err)
	}
	// The listing reads this program's retained history, which holds no INFO
	// record, then its records held in memory only.
	var listing bytes.Buffer
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(listing.String(), "listed info "+id); {
		if time.Now().After(deadline) {
			t.Fatalf("listing never showed the INFO record:\n%s", listing.String())
		}
		listing.Reset()
		served, err := readMemoryLogs(ctx, reader.WithContext(ctx), reader.WithContext(ctx), target, logview.RecordFilter{}, false, &listing, false)
		if !served || err != nil {
			t.Fatalf("listing: served %v %v\n%s", served, err, listing.String())
		}
	}

	// Following prints an INFO record written after it began.
	follow, stop := context.WithCancel(ctx)
	defer stop()
	var out lockedBuffer
	followed := make(chan error, 1)
	go func() {
		_, err := readMemoryLogs(follow, nil, reader.WithContext(follow), target, logview.RecordFilter{}, true, &out, false)
		followed <- err
	}()
	// Write until the follow shows the record. It shows only records written
	// after it began, and a loaded machine begins it late.
	for deadline := testWaitDeadline(t); !strings.Contains(out.String(), "followed info "+id); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("follow never showed the INFO record:\n%s", out.String())
		}
		if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelInfo), "followed info "+id, nil)); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	if err := <-followed; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "listed info") {
		t.Fatalf("follow began before its end:\n%s", out.String())
	}
	raw.Flush()
	scan, err := raw.ScanApplicationHistory("")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range scan.Rows {
		if strings.HasSuffix(row.Record.Msg, id) {
			t.Fatalf("an INFO record reached the disk: %+v", row.Record)
		}
	}
}
