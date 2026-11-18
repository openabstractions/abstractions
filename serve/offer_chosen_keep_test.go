package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/acceptanceprovider"
)

func TestChosenOfferClassifiesMatchingDelivery(t *testing.T) {
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("model")))
	spec := request.Encode(&request.Request{
		Artifact: request.Artifact{Digest: digest, Size: 5},
		Sources:  []request.Source{{Scheme: "https", Locator: "https://models.example/chosen.gguf"}},
	})
	const chosen = "accepted-op"
	keeps := &chosenOfferKeeps{
		accepted: func(_ context.Context, operation string) ([]byte, bool, error) {
			return spec, operation == chosen, nil
		},
		logf: t.Logf,
	}
	other := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("other")))
	for _, c := range []struct {
		operation string
		artifact  download.Artifact
		expected  download.ModelArchiveMember
	}{
		{"different-op", download.Artifact{Digest: digest, Size: 5}, download.ModelArchiveUnconfirmed},
		{chosen, download.Artifact{Digest: digest, Size: 6}, download.ModelArchiveUnconfirmed},
		{chosen, download.Artifact{Digest: other, Size: 5}, download.ModelArchiveUnconfirmed},
		{chosen, download.Artifact{Digest: digest, Size: 5}, download.ModelArchiveAcceptedOffer},
	} {
		if got, err := keeps.modelMember(t.Context(), c.operation, c.artifact); err != nil || got != c.expected {
			t.Fatalf("classification %s, %+v: %v, %v, want %v", c.operation, c.artifact, got, err, c.expected)
		}
	}
	keeps.pins = map[string]bool{digest: true}
	artifact := download.Artifact{Digest: digest, Size: 5}
	pinned, pinErr := keeps.modelMember(t.Context(), "different-op", artifact)
	accepted, acceptErr := keeps.modelMember(t.Context(), chosen, artifact)
	if pinErr != nil || acceptErr != nil || pinned != download.ModelArchivePinned || accepted != download.ModelArchiveAcceptedOffer {
		t.Fatal("compiled pin obscured accepted offer authority")
	}
}

// Ruling AL's addendum: a file of the person's offer row passes Download's
// verified staging, then KeepChosen copies it to the download archive with
// the runner's provenance. The chosen file is below the ordinary 50 MB keep
// minimum. A file nobody chose stays out of the archive.
func TestOfferDownloadKeepsOnlyTheChosenFileInTheArchive(t *testing.T) {
	// Every wait follows the caller's deadline, less a margin to report it.
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	archive.UseState(filepath.Join(t.TempDir(), "state"))
	t.Cleanup(func() { archive.UseState("") })
	// A test-sized volume: the outcome must not depend on the host's free space.
	t.Cleanup(archive.UseVolumeSpace(func(string) (int64, int64, error) { return 1 << 30, 2 << 30, nil }))
	folder := filepath.Join(t.TempDir(), "nas", "archive")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := archive.SetFolder(ctx, folder); err != nil {
		t.Fatal(err)
	}
	if err := archive.SetKeep(ctx, false); err != nil {
		t.Fatal(err)
	}
	chosen := bytes.Repeat([]byte("chosen model "), 80<<10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, r.URL.Path, time.Unix(1, 0), bytes.NewReader(chosen))
	}))
	defer server.Close()

	keeps := &chosenOfferKeeps{logf: t.Logf}
	deliveries := make(chan download.ProvenDelivery, 2)
	p, err := acceptanceprovider.OpenWithExecutor(t.TempDir(), "owner", downloadserve.HTTPExecution{
		Archive:             archive.Service{},
		ClassifyModelMember: keeps.modelMember,
		CheckWriteSpace:     func(string, int64) error { return nil },
		Proven: func(d download.ProvenDelivery) {
			keeps.proven(d)
			deliveries <- d
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	chosenDigest := fmt.Sprintf("sha256:%x", sha256.Sum256(chosen))
	window, err := p.Bind("alice").GetHistoryWindow()
	if err != nil {
		t.Fatal(err)
	}
	submit := func(caller, key, path string) (string, []byte) {
		id := api.RequestIdentity{Key: key, HistoryEpoch: window.HistoryEpoch}
		spec := request.Encode(&request.Request{
			Artifact: request.Artifact{Digest: chosenDigest, Size: int64(len(chosen))},
			Sources:  []request.Source{{Scheme: "http", Locator: server.URL + path}},
		})
		v, err := p.Bind(caller).Submit(api.Submission{Identity: id, Kind: "download", Spec: spec})
		if err != nil || v.Outcome != api.AcceptanceOutcomeAccepted || v.Receipt == nil {
			t.Fatalf("submit %s: %+v %v", key, v, err)
		}
		return v.Receipt.OperationID, spec
	}
	otherOp, _ := submit("other-program", "other", "/other.gguf")
	chosenOp, accepted := submit("panel", "chosen", "/chosen.gguf")
	keeps.accepted = func(_ context.Context, operation string) ([]byte, bool, error) {
		if operation == chosenOp {
			return accepted, true, nil
		}
		return nil, false, nil
	}
	executed := make(chan error, 1)
	go func() { executed <- p.Execute(ctx) }()
	defer func() { cancel(); <-executed }()

	chosenSHA := chosenDigest[len("sha256:"):]
	delivered := map[string]download.ModelArchiveMember{}
	for len(delivered) < 2 {
		select {
		case d := <-deliveries:
			delivered[d.Operation] = d.ModelMember
		case <-ctx.Done():
			t.Fatal("the two downloads did not reach the proof callback")
		}
	}
	if len(delivered) != 2 || delivered[chosenOp] != download.ModelArchiveAcceptedOffer {
		t.Fatalf("unexpected operation proofs: %v", delivered)
	}
	if role, exists := delivered[otherOp]; !exists || role != download.ModelArchiveUnconfirmed {
		t.Fatalf("ordinary operation gained offer authority: %v", delivered)
	}
	entry := filepath.Join(folder, "sha256", chosenSHA)
	eventually(t, time.Until(testWaitDeadline(t)), "explicit offer archive entry", func() bool {
		info, err := os.Lstat(entry)
		return err == nil && info.Mode().IsRegular() && info.Size() == int64(len(chosen))
	})
	if kept, err := os.ReadFile(entry); err != nil || !bytes.Equal(kept, chosen) {
		t.Fatalf("the archive entry: %v", err)
	}

}
