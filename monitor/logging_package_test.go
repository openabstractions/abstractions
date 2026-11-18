package main

import (
	"archive/zip"
	"bytes"
	"context"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
)

// The Panel's Save hands the person a debug package of the window shown as a
// download (LOG-K5). As the person's own log viewer it receives private
// values only when it asks for them.
func TestPanelSavesADebugPackage(t *testing.T) {
	own(t)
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
		BatchInterval: 20 * time.Millisecond, Report: func(err error) { t.Errorf("store: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.Sink = sink
		o.LogApplicationHistoryPolicy = host.ApplicationHistoryPolicyFromRights(policy)
		// This test program is the Panel, the person's log viewer.
		o.LogApplicationHistoryPolicy.Person = func(context.Context, *identity.Peer) error { return nil }
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	writer, err := panelMachine().ResolveLoggingSink(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.WithContext(ctx).Write(logRecord(int64(logwire.LevelWarn), "saved warning", nil)); err != nil {
		t.Fatal(err)
	}
	// An engine's private value: the Panel is not its emitter.
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := principal.Account()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := logstore.PrepareApplicationResource(filepath.Join(root, "engine.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.AdmitAttributed(logstore.Record{Schema: 1, Time: logstore.At(time.Now()), Level: logstore.LevelWarn, Msg: "engine exit",
		Attrs: map[string]string{"crash.output.private": "a cat"}}, logstore.Emitter{Version: 1, Account: account, Program: engine.Program, Key: engine.CapturedFileKey}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); len(sink.ReadMemory(logstore.MemoryQuery{Limit: 16}).Records) < 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the record never reached the ring")
		}
	}
	sink.Flush()
	h := newTestPanel(t).handler("test-key")
	save := func(private bool) string {
		t.Helper()
		query := url.Values{"since": {time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)}, "until": {time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano)}}
		if private {
			query.Set("private", "1")
		}
		r := panelRequest(t, h, "/logging/package?"+query.Encode(), nil)
		if r.Code != 200 || !strings.HasPrefix(r.Header().Get("Content-Disposition"), "attachment; filename=\"oa-debug-package-") {
			t.Fatalf("/logging/package: %d %v %s", r.Code, r.Header(), r.Body.String())
		}
		z, err := zip.NewReader(bytes.NewReader(r.Body.Bytes()), int64(r.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range z.File {
			if f.Name == "records.ndjson" {
				rc, _ := f.Open()
				b, _ := io.ReadAll(rc)
				rc.Close()
				return string(b)
			}
		}
		t.Fatal("no records.ndjson")
		return ""
	}
	if records := save(false); !strings.Contains(records, "saved warning") || !strings.Contains(records, "engine exit") || strings.Contains(records, "a cat") {
		t.Fatalf("without private values:\n%s", records)
	}
	if records := save(true); !strings.Contains(records, "a cat") {
		t.Fatalf("with private values:\n%s", records)
	}
}

// A refused Save answers with one plain sentence the Logs page shows in its
// status line (packageSaveScript), never an error page: a window longer than
// 7 days is refused by the logging service.
func TestPanelDebugPackageRefusalIsOneSentence(t *testing.T) {
	own(t)
	root := t.TempDir()
	sink, err := logstore.OpenTieredFileSink(filepath.Join(root, "logging", "records.jsonl"), logstore.ResolvedLogsRetention{}, logstore.TierPolicy{BatchInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{ApplicationLogs: true})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(root, "rights.json"), []string{host.LogHistoryAction}, catalog)
	if err != nil {
		t.Fatal(err)
	}
	panelConfigRuntimeWith(t, func(o *host.Options) {
		o.Sink = sink
		o.LogApplicationHistoryPolicy = host.ApplicationHistoryPolicyFromRights(policy)
	})
	h := newTestPanel(t).handler("test-key")
	refusals := map[string]bool{}
	for _, query := range []url.Values{
		{"since": {time.Now().Add(-9 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)}, "until": {time.Now().UTC().Format(time.RFC3339Nano)}},
		{"since": {"yesterday"}},
	} {
		r := panelRequest(t, h, "/logging/package?"+query.Encode(), nil)
		body := r.Body.String()
		if r.Code < 400 || !strings.HasPrefix(r.Header().Get("Content-Type"), "text/plain") || r.Header().Get("Content-Disposition") != "" {
			t.Fatalf("%v: %d %v %q", query, r.Code, r.Header(), body)
		}
		sentence := strings.TrimSuffix(body, "\n")
		if strings.Count(sentence, ". ") != 0 || !strings.HasSuffix(sentence, ".") || strings.ContainsAny(sentence, "<>()\n") || strings.Contains(sentence, "invalid") {
			t.Fatalf("%v: refusal %q is not one plain sentence", query, body)
		}
		refusals[sentence] = true
	}
	for _, want := range []string{"OpenAbstractions logging refused this window: a package covers at most 7 days.", "The start of the window is not a valid time."} {
		if !refusals[want] {
			t.Errorf("no refusal reads %q: %v", want, refusals)
		}
	}
}
