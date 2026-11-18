package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logservice "github.com/openabstractions/abstraction-logging/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// seedReadCompleteArchive creates ordinary attributed gzip history for a
// different program. The returned mutation damages the first sealed member
// after its real host has opened the store and served a healthy control.
func seedReadCompleteArchive(t *testing.T, path string) func() {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	emitterPath := filepath.Join(scratch, "other-app.exe")
	if err := os.WriteFile(emitterPath, []byte("owned emitter fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	resource, err := logstore.PrepareApplicationResource(emitterPath)
	if err != nil {
		t.Fatal(err)
	}
	emitter := logstore.Emitter{Version: 1, Account: account.Uid, Program: resource.Program, Key: resource.CapturedFileKey}
	encoder, err := logstore.OpenRetainedFileSink(filepath.Join(scratch, "encoder"), logstore.LogsRetention{MaxUse: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer encoder.Close()
	archive := path + ".history"
	if err := os.Mkdir(archive, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	base := 0
	var first []byte
	for i, message := range []string{"another application's record", "later history"} {
		record := logstore.Record{Schema: 1, Time: logstore.At(now.Add(-time.Minute)), Level: logstore.LevelWarn, Msg: message}
		row, err := encoder.EncodeAttributedExact(record, emitter, logstore.MaxHistoryScanBytes)
		if err != nil {
			t.Fatal(err)
		}
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		if _, err := writer.Write(row); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(archive, fmt.Sprintf("%020d.jsonl.gz", base)), compressed.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = bytes.Clone(compressed.Bytes())
		}
		base += len(row)
	}
	return func() {
		t.Helper()
		member := filepath.Join(archive, "00000000000000000000.jsonl.gz")
		first[len(first)-8] ^= 0x80
		if err := os.WriteFile(member, first, 0o600); err != nil {
			t.Fatal(err)
		}
		changed := now.Add(-time.Minute)
		if err := os.Chtimes(member, changed, changed); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActivityAndSetupCommandsStopAtKnownSavedLogGap(t *testing.T) {
	options, _ := isolatedRuntime(t)
	if err := listen.CanEver(options.endpoint, listen.Program); err != nil {
		t.Skipf("Program proof unavailable on this test transport: %v", err)
	}
	damage := seedReadCompleteArchive(t, options.out)
	maxUse := int64(8 << 20)
	sink, err := logstore.OpenTieredFileSink(options.out, logstore.ResolvedLogsRetention{MaxUse: &maxUse}, logstore.TierPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	server := runtimeExpectation(t)
	panel := identity.NormalizeSubjectProgram(filepath.Join(filepath.Dir(server.Program), oasetup.OaProgramFiles([]string{oasetup.OaPanelProgramStem})[0]))
	policy := logservice.ApplicationHistoryPolicy{
		Fits: func(_ *identity.Peer, q logservice.ApplicationHistoryQuery) bool {
			return q.Selection == wire.ApplicationLogSelectionOneApp && (identity.SamePathName(q.Target.Program, server.Program) || q.Target.Program == panel)
		},
		Check: func(_ context.Context, _ *identity.Peer, q logservice.ApplicationHistoryQuery) ([]bool, error) {
			return make([]bool, len(q.Emitters)), nil
		},
	}
	config, key := isolatedConfigStore(options.stateDir)
	runtime, err := host.Listen(host.Options{
		Endpoint: options.endpoint, LogEndpoint: options.logEndpoint, ConfigEndpoint: options.configEndpoint, Sink: sink,
		ConfigStore: config, ConfigUserKey: key, ConfigWithoutMachine: true, LogApplicationHistoryPolicy: policy,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runtime.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "log readback fixture"); err != nil {
			t.Error(err)
		}
	})
	const endMarker = `"kind":"end"`
	var activity, setup, diagnostics bytes.Buffer
	readActivity := func() error {
		activity.Reset()
		return activityCommand([]string{"--app", server.Program, "--endpoint", options.endpoint, "--runtime-program", server.Program, "--json", "--timeout", runtimeWait.String()}, &activity, &diagnostics)
	}
	readSetup := func() error {
		setup.Reset()
		w := newWaiting(runtimeWait)
		defer w.stop()
		// Supply this test's registered locator through the existing selection
		// seam. Resolution, native service and setup output use production code.
		machine, source, target, err := setupRuntime(w.ctx, serviceOptions{endpoint: options.endpoint, runtimeProgram: server.Program}, io.Discard,
			func(context.Context) (bootstrap.Selection, error) {
				return bootstrap.Selection{Endpoint: options.endpoint, Server: server}, nil
			})
		if err != nil {
			return err
		}
		if target != panel {
			return fmt.Errorf("fixture selected another Panel emitter: %q", target)
		}
		read, err := activityRead(w, machine, source, "setup steps", target)
		if err != nil {
			return err
		}
		return writeSetupSteps(&setup, read)
	}
	if err := readActivity(); err != nil || !strings.Contains(activity.String(), endMarker) {
		t.Fatalf("healthy activity control: %s, %v, %s", &activity, err, &diagnostics)
	}
	if err := readSetup(); err != nil || strings.TrimSpace(setup.String()) != "[]" {
		t.Fatalf("healthy setup control: %s, %v", &setup, err)
	}
	damage()
	for _, command := range []struct {
		name string
		out  *bytes.Buffer
		read func() error
	}{{"activity", &activity, readActivity}, {"setup steps", &setup, readSetup}} {
		err := command.read()
		var refusal *oasetup.ExitError
		if !errors.As(err, &refusal) || refusal.Code != oasetup.ExitNotResolved || !strings.HasSuffix(refusal.Error(), "(gap)") || command.out.Len() != 0 {
			t.Fatalf("%s crossed a known gap: output %s, error %v", command.name, command.out, err)
		}
	}
}
