package main

import (
	"context"
	"reflect"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	api "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageclient "github.com/openabstractions/abstraction-storage/go/client"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// STO-R14 through the runtime's content endpoint and rights: a mixed list
// reports the absent digest and the digest the caller may not read, and a
// caller with no read right to any asked digest is refused.
func TestRuntimeContentMissingAnswersUnderReadRights(t *testing.T) {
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
	if err := rights.policy.RegisterAction(contentReadAction); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: rights.owner, Program: rights.operators[0]}
	present, absent, unreadable := []byte("present bytes"), []byte("absent bytes"), []byte("unreadable bytes")
	for _, body := range [][]byte{present, unreadable} {
		if outcome := content.commitBytes(digestOf(body), body); outcome != inference.ContentResolved {
			t.Fatalf("commit=%v", outcome)
		}
	}
	for _, body := range [][]byte{present, absent} {
		if err := rights.policy.Set(subject, contentReadAction, digestOf(body), true); err != nil {
			t.Fatal(err)
		}
	}
	server, err := storageservice.Listen(content.endpoint, options.Storage, options.StoragePolicy)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer server.Close()
	go func() { _ = server.Serve(ctx) }()
	reader := storageclient.NewWithTransport(listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)})

	asked := []string{digestOf(present), digestOf(absent), digestOf(unreadable), digestOf(present)}
	got, err := api.NewContentReaderClient(reader.Transport().WithContext(ctx)).Missing(asked)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{digestOf(absent), digestOf(unreadable)}
	if got.Outcome != api.MissingOutcomeAnswered || !reflect.DeepEqual(got.Missing, want) {
		t.Fatalf("Missing = %+v, want answered %v", got, want)
	}
	// The presence query marks nothing as being read.
	if content.reading(digestOf(present)) {
		t.Fatal("Missing marked the digest as being read")
	}
	if got, err := api.NewContentReaderClient(reader.Transport().WithContext(ctx)).Missing([]string{digestOf(unreadable)}); err != nil || got.Outcome != api.MissingOutcomeForbidden || len(got.Missing) != 0 {
		t.Fatalf("Missing without a read right = %+v %v", got, err)
	}
	if err := rights.policy.Set(subject, contentReadAction, digestOf(present), false); err != nil {
		t.Fatal(err)
	}
	if got, err := api.NewContentReaderClient(reader.Transport().WithContext(ctx)).Missing([]string{digestOf(present)}); err != nil || got.Outcome != api.MissingOutcomeForbidden {
		t.Fatalf("Missing after revocation = %+v %v", got, err)
	}
	if got, err := api.NewContentReaderClient(listen.FrameClient{Endpoint: content.endpoint, Server: fixtureServer(content.endpoint)}.WithDefaults(5*time.Second, 1<<20).WithContext(ctx)).Missing([]string{"sha256:ABC"}); err != nil || got.Outcome != api.MissingOutcomeInvalid {
		t.Fatalf("Missing of a non-canonical digest = %+v %v", got, err)
	}
}
