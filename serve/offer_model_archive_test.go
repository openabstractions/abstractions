package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	job "github.com/openabstractions/abstraction-job/go"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

type archiveWriterWitness struct {
	archive.Service
	ordinary chan<- string
	chosen   chan<- string
}

func (w archiveWriterWitness) KeepBounded(operation, path, digest string, bounds []download.Bound) {
	w.ordinary <- digest
	w.Service.KeepBounded(operation, path, digest, bounds)
}

func (w archiveWriterWitness) StageModelKeep(ctx context.Context, operation, source, digest string, size int64, bounds []download.Bound, automatic bool,
	clone func(source, destination string) error, reserve func(folder string, size int64) error, progress func(int64)) error {
	if err := w.Service.StageModelKeep(ctx, operation, source, digest, size, bounds, automatic, clone, reserve, progress); err != nil {
		return err
	}
	w.chosen <- digest
	return nil
}

func TestConfirmedModelMembersWriteBackAndColdRestore(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	folder := t.TempDir()
	archive.UseState(filepath.Join(t.TempDir(), "setup"))
	t.Cleanup(func() { archive.UseState("") })
	// A test-sized volume: the outcome must not depend on the host's free space.
	t.Cleanup(archive.UseVolumeSpace(func(string) (int64, int64, error) { return 1 << 30, 2 << 30, nil }))
	if err := archive.SetFolder(ctx, folder); err != nil {
		t.Fatal(err)
	}

	// Start the manifest with a trusted digest and unknown length.
	bodies := map[string][]byte{
		"/manifest": []byte("pinned manifest fixture"),
		"/member":   bytes.Repeat([]byte{0x41}, 1<<20),
		"/ordinary": bytes.Repeat([]byte{0x42}, 1<<20),
	}
	var originCalls atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		http.ServeContent(w, r, r.URL.Path, time.Unix(1, 0), bytes.NewReader(bodies[r.URL.Path]))
	}))
	defer origin.Close()

	models := make(map[string]download.Artifact, len(bodies))
	for name, body := range bodies {
		models[name] = download.Artifact{Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(body)), Size: int64(len(body))}
	}
	keeps := &chosenOfferKeeps{
		pins: map[string]bool{models["/manifest"].Digest: true, models["/member"].Digest: true},
		logf: t.Logf,
	}
	delivered := make(chan string, len(bodies))
	ordinaryWrites, chosenWrites := make(chan string, len(bodies)), make(chan string, len(bodies))
	provider, err := acceptanceprovider.OpenWithExecutor(t.TempDir(), "owner", downloadserve.HTTPExecution{
		Archive:             archiveWriterWitness{ordinary: ordinaryWrites, chosen: chosenWrites},
		ClassifyModelMember: keeps.modelMember,
		CheckWriteSpace:     func(string, int64) error { return nil },
		Proven: func(d download.ProvenDelivery) {
			keeps.proven(d)
			delivered <- d.Digest
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	caller := provider.Bind("fixture")
	window, err := caller.GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	for name, artifact := range models {
		size := artifact.Size
		if name == "/manifest" {
			size = 0
		}
		spec := request.Encode(&request.Request{
			Artifact: request.Artifact{Digest: artifact.Digest, Size: size},
			Sources:  []request.Source{{Scheme: "http", Locator: origin.URL + name}},
		})
		identity := api.RequestIdentity{Key: strings.TrimPrefix(name, "/"), HistoryEpoch: window.HistoryEpoch}
		accepted, err := caller.Submit(api.Submission{Identity: identity, Kind: download.Kind, Spec: spec})
		if err != nil || accepted.Outcome != api.AcceptanceOutcomeAccepted {
			t.Fatalf("submit %s: %+v %v", name, accepted, err)
		}
	}

	stopped := make(chan error, 1)
	go func() { stopped <- provider.Execute(ctx) }()
	providerRunning := true
	defer func() {
		cancel()
		if providerRunning {
			<-stopped
		}
	}()
	proven := make(map[string]bool, len(models))
	for range models {
		select {
		case sum := <-delivered:
			proven[sum] = true
		case <-ctx.Done():
			t.Fatal("verified downloads did not arrive")
		}
	}
	for _, artifact := range models {
		if !proven[artifact.Digest] {
			t.Fatalf("missing proof for %s", artifact.Digest)
		}
	}

	if len(ordinaryWrites) != 1 || <-ordinaryWrites != models["/ordinary"].Digest {
		t.Fatal("the ordinary archive writer did not see exactly the unrelated download")
	}
	confirmed := []string{"/manifest", "/member"}
	if len(chosenWrites) != len(confirmed) {
		t.Fatal("the chosen archive writer did not see exactly the confirmed members")
	}
	chosenDigests := make(map[string]bool, len(confirmed))
	for range confirmed {
		chosenDigests[<-chosenWrites] = true
	}
	for _, name := range confirmed {
		if !chosenDigests[models[name].Digest] {
			t.Fatalf("the chosen archive writer did not see %s", name)
		}
		sha := strings.TrimPrefix(models[name].Digest, "sha256:")
		entry := filepath.Join(folder, "sha256", sha)
		eventually(t, runtimeWait, "confirmed model archive write-back", func() bool {
			info, err := os.Lstat(entry)
			return err == nil && info.Mode().IsRegular() && info.Size() == models[name].Size
		})
		data, err := os.ReadFile(entry)
		if err != nil || !bytes.Equal(data, bodies[name]) {
			t.Fatalf("archive readback for %s differs: %v", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(folder, "sha256", strings.TrimPrefix(models["/ordinary"].Digest, "sha256:"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary small download entered the archive: %v", err)
	}

	cancel()
	err = <-stopped
	providerRunning = false
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("first runtime did not shut down: %v", err)
	}

	coldCtx := t.Context()
	beforeCold := originCalls.Load()
	archive.UseState(filepath.Join(t.TempDir(), "setup"))
	if err := archive.SetFolder(coldCtx, folder); err != nil {
		t.Fatal(err)
	}
	cold, err := job.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	restore := func(artifact download.Artifact) (string, error) {
		t.Helper()
		id, err := download.SubmitArchiveRestore(cold, job.NewID(), artifact, nil)
		if err != nil {
			t.Fatal(err)
		}
		return download.RunArchiveRestore(coldCtx, cold, id, archive.Service{}, nil)
	}
	for _, name := range confirmed {
		path, err := restore(models[name])
		if err != nil {
			t.Fatalf("cold restore %s: %v", name, err)
		}
		data, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(data, bodies[name]) {
			t.Fatalf("cold restore %s differs: %v", name, err)
		}
	}
	sha := strings.TrimPrefix(models["/member"].Digest, "sha256:")
	if err := os.Remove(filepath.Join(folder, "sha256", sha)); err != nil {
		t.Fatal(err)
	}
	if _, err := restore(models["/member"]); !errors.Is(err, download.ErrArchiveRestoreUnavailable) {
		t.Fatalf("missing member returned %v", err)
	}
	if originCalls.Load() != beforeCold {
		t.Fatal("archive-only restore opened the original source")
	}
}
