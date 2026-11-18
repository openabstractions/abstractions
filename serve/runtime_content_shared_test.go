package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storageclient "github.com/openabstractions/abstraction-storage/go/client"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// TestRuntimeContentTwoAppsShareOneStoredFile stores one file through the
// runtime's storage writer as one app, stores it again, and reads it as a
// second app with its own read permission. The runtime keeps one copy, and
// a third app without permission reads nothing.
func TestRuntimeContentTwoAppsShareOneStoredFile(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	state := t.TempDir()
	rights := testRights(t, state)
	runtimeOptions, _ := isolatedRuntime(t)
	content, err := composeContent(runtimeOptions, state, rights)
	if err != nil {
		t.Fatal(err)
	}
	var options host.Options
	content.configure(&options)
	for _, action := range []string{contentReadAction, contentWriteAction} {
		if err := rights.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	writerApp := inference.Subject{Account: rights.owner, Program: rights.operators[0]}
	readerApp := inference.Subject{Account: rights.owner, Program: filepath.Join(filepath.Dir(rights.operators[0]), "Picture Editor.exe")}
	strangerApp := inference.Subject{Account: rights.owner, Program: filepath.Join(filepath.Dir(rights.operators[0]), "Stranger.exe")}
	body := bytes.Repeat([]byte("one shared picture "), 4096)
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	for _, action := range []string{contentReadAction, contentWriteAction} {
		if err := rights.policy.Set(rwire.Subject{Account: writerApp.Account, Program: writerApp.Program}, action, digest, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := rights.policy.Set(rwire.Subject{Account: readerApp.Account, Program: readerApp.Program}, contentReadAction, digest, true); err != nil {
		t.Fatal(err)
	}
	server, err := storageservice.Listen(content.endpoint, options.Storage, options.StoragePolicy)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableWriter(options.StorageWritePolicy, options.StorageWriteLimit, casapi.FileStore{}, options.StorageWriteRecordPath); err != nil {
		server.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	defer server.Close()
	go func() { _ = server.Serve(ctx) }()

	writer := storageclient.NewWriter(content.endpoint)
	for range 2 {
		request, err := storageclient.NewRequestID()
		if err != nil {
			t.Fatal(err)
		}
		if stored, err := writer.Write(ctx, request, digest, bytes.NewReader(body), int64(len(body))); err != nil || stored.Digest != digest {
			t.Fatalf("IPC write: %+v %v", stored, err)
		}
	}
	for _, app := range []inference.Subject{writerApp, readerApp} {
		got, outcome := content.read(ctx, app, digest, int64(len(body)))
		if outcome != inference.ContentResolved || !bytes.Equal(got, body) {
			t.Fatalf("%s read outcome=%v, %d bytes", filepath.Base(app.Program), outcome, len(got))
		}
	}
	if got, outcome := content.read(ctx, strangerApp, digest, int64(len(body))); outcome == inference.ContentResolved || len(got) != 0 {
		t.Fatalf("an app without permission read the file: outcome=%v", outcome)
	}
	copies := 0
	if err := filepath.WalkDir(state, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if info, err := d.Info(); err == nil && info.Size() == int64(len(body)) {
			copies++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if copies != 1 {
		t.Fatalf("the runtime keeps %d copies of the shared file", copies)
	}
}
