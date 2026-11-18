package releasearchiveproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-download/go/archive"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	identity "github.com/openabstractions/abstraction-identity"
	job "github.com/openabstractions/abstraction-job/go"
	"github.com/openabstractions/abstraction-storage/go/digest"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/serve/internal/downloadspace"
)

const (
	releaseAcquireEnv = "OA_RELEASE_ARCHIVE_ACQUIRE"
	qwenRegistry      = "https://registry.ollama.ai/v2/library/qwen2.5"
	dockerManifest    = "application/vnd.docker.distribution.manifest.v2+json"
)

var errAcquireArchive = errors.New("the private acquisition could not prove the configured archive member")

func TestAcquirePinnedModelSetRelease(t *testing.T) {
	optIn := os.Getenv(releaseAcquireEnv)
	if optIn == "" {
		t.Skip("requires explicit admission for the exact Qwen archive acquisition")
	}
	if optIn != qwenProof || os.Getenv("OA_RELEASE_ARCHIVE_PROOF") != "" || os.Getenv("OA_RELEASE_ARCHIVE_MANIFEST_BYTES") != "" {
		t.Fatal("run acquisition separately from the later archive-only proof")
	}
	ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
	defer cancel()
	current := func() (string, error) { return effectiveAccountArchive(proofAccount) }
	folder, err := current()
	if err != nil {
		t.Fatal(errAccountArchive)
	}
	acquire := newModelAcquirer(t, ctx, folder, current, qwenRegistry, false)
	result, err := acquire.model(ctx, qwenManifest, download.Artifact{Digest: qwenWeights, Size: qwenWeightBytes})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("complete model acquisition verified: manifest=%s manifest_bytes=%d expected_members=%d restored_members=%d distinct_digests=%d fetched_members=%d bytes=%d archive_setting=download.archive_folder",
		qwenManifest, result.manifestBytes, result.members, result.members, result.distinct, result.fetched, result.total)
}

type modelAcquirer struct {
	store                   *job.FileStore
	folder, queue, registry string
	current                 func() (string, error)
	changes                 <-chan struct{}
	loopback                bool
	space                   downloadspace.Policy
}

func newModelAcquirer(t *testing.T, ctx context.Context, folder string, current func() (string, error), registry string, loopback bool) modelAcquirer {
	t.Helper()
	store := newArchiveProofStore(t, ctx, folder)
	state, err := archive.StateFor(filepath.Dir(store.Root()))
	if err != nil {
		t.Fatal("could not identify the private acquisition state")
	}
	queue := filepath.Join(state, "downloads", "archive-out")
	if err := os.MkdirAll(queue, 0o700); err != nil || watch.DirsDeclared() != watch.Native {
		t.Fatal("private acquisition requires native local queue observation")
	}
	if err := identity.LocalPath(queue); err != nil {
		t.Fatal("private acquisition queue must be on a local volume")
	}
	changes, stop, _, err := watch.Dirs([]string{queue}, nil)
	if err != nil {
		t.Fatal("could not arm private model queue observation")
	}
	t.Cleanup(stop)
	archive.UseFolderSetting(func() (string, bool) {
		selected, err := current()
		if err != nil || selected != folder {
			return "", false
		}
		return folder, true
	})
	t.Cleanup(func() { archive.UseFolderSetting(nil) })
	t.Cleanup(archive.BindModelWrites())
	return modelAcquirer{store: store, folder: folder, queue: queue, registry: registry, current: current, changes: changes, loopback: loopback}
}

type acquiredModel struct {
	manifestBytes, total       int64
	members, distinct, fetched int
}

func (a modelAcquirer) model(ctx context.Context, manifestDigest string, weights download.Artifact) (acquiredModel, error) {
	var result acquiredModel
	var roster []archiveMember
	root, err := a.archiveRoot(ctx)
	if err != nil {
		return result, errAcquireArchive
	}
	manifest := archiveMember{role: "manifest", file: download.Artifact{Digest: manifestDigest}}
	inspect := func(path string) error {
		raw, err := cas.ReadLimitContext(ctx, path, manifestLimit)
		if err != nil {
			return errRoster
		}
		manifest.file.Size = int64(len(raw))
		roster, result.total, err = manifestRoster(raw, manifest, weights)
		return err
	}
	fetched, err := a.member(ctx, root, manifest, manifestDigest, inspect)
	if err != nil {
		return result, fmt.Errorf("manifest acquisition: %w", err)
	}
	if len(roster) == 0 {
		return result, errRoster
	}
	result.manifestBytes = manifest.file.Size
	seen := map[string]bool{manifestDigest: true}
	if fetched {
		result.fetched++
	}
	for position, member := range roster[1:] {
		fetched, err := a.member(ctx, root, member, manifestDigest, nil)
		if err != nil {
			return result, fmt.Errorf("member %d of %d: %w", position+2, len(roster), err)
		}
		seen[member.file.Digest] = true
		if fetched {
			result.fetched++
		}
	}
	if err := a.checkRoot(ctx, root); err != nil {
		return result, errAcquireArchive
	}
	result.members, result.distinct = len(roster), len(seen)
	return result, nil
}

func (a modelAcquirer) member(ctx context.Context, root os.FileInfo, member archiveMember, manifestDigest string, inspect func(string) error) (bool, error) {
	entry, err := a.archiveMember(ctx, root, member)
	if err != nil {
		return false, errAcquireArchive
	}
	if entry != nil {
		member.file.Size = entry.Size()
		return false, a.restore(ctx, root, member, manifestDigest, inspect)
	}
	if member.file.Size > 0 {
		// A known-sized miss still takes the existing no-source terminal path.
		// A wholly absent manifest has no size to admit until Download proves
		// the bytes against its separately pinned whole digest.
		selected, ok := (archive.Service{}).SelectRestore(ctx, member.file.Digest, member.file.Size)
		if ok {
			// A stale/noncanonical selection is not evidence that the
			// expected public archive member can be reopened by name.
			return false, errAcquireArchive
		}
		if err := restoreProofMember(ctx, a.store, member, manifestDigest, selected, nil); !errors.Is(err, download.ErrArchiveRestoreUnavailable) {
			return false, errAcquireArchive
		}
	}
	if entry, err := a.archiveMember(ctx, root, member); err != nil || entry != nil {
		return false, errAcquireArchive
	}
	measured, collect, err := a.origin(ctx, member)
	if err != nil {
		return false, err
	}
	member.file.Size = measured
	if err := a.waitOwnedWrite(ctx, member.file.Digest); err != nil {
		return false, errAcquireArchive
	}
	if err := a.restore(ctx, root, member, manifestDigest, inspect); err != nil {
		return false, err
	}
	if err := collect(); err != nil {
		return false, err
	}
	return true, nil
}

func (a modelAcquirer) restore(ctx context.Context, root os.FileInfo, member archiveMember, manifestDigest string, inspect func(string) error) error {
	before, err := a.archiveMember(ctx, root, member)
	if err != nil || before == nil || before.Size() != member.file.Size {
		return errAcquireArchive
	}
	selected, ok := (archive.Service{}).SelectRestore(ctx, member.file.Digest, member.file.Size)
	if !ok {
		return errAcquireArchive
	}
	if err := restoreProofMember(ctx, a.store, member, manifestDigest, selected, inspect); err != nil {
		if errors.Is(err, errRoster) {
			return errRoster
		}
		return errAcquireArchive
	}
	// RestoreSource's payload proof does not cover the provenance sidecar.
	// Recheck open provenance in the same canonical entry and bracket that
	// recheck with the exact native selection that delivered the bytes.
	selection, ok := (archive.Service{}).SelectRestore(ctx, member.file.Digest, member.file.Size)
	if !ok || selection.Proof() != selected.Proof() {
		return errAcquireArchive
	}
	after, err := a.archiveMember(ctx, root, member)
	if err != nil || !sameArchiveMember(before, after) {
		return errAcquireArchive
	}
	selection, ok = (archive.Service{}).SelectRestore(ctx, member.file.Digest, member.file.Size)
	if !ok || selection.Proof() != selected.Proof() {
		return errAcquireArchive
	}
	return nil
}

// ArchiveOnly deliberately reports failure without distinguishing a missing
// entry from inaccessible, malformed or changed evidence. Only a separate
// ordinary-name observation in the held, approved archive admits the origin.
func (a modelAcquirer) archiveMember(ctx context.Context, expected os.FileInfo, member archiveMember) (os.FileInfo, error) {
	return awaitArchiveObservation(ctx, func() (os.FileInfo, error) {
		return a.readArchiveMember(ctx, expected, member)
	})
}

func (a modelAcquirer) readArchiveMember(ctx context.Context, expected os.FileInfo, member archiveMember) (os.FileInfo, error) {
	if !digest.Valid(member.file.Digest) {
		return nil, errRoster
	}
	sha := strings.TrimPrefix(member.file.Digest, "sha256:")
	var canonical os.FileInfo
	err := a.withArchiveRoot(ctx, expected, func(root *os.Root, _ os.FileInfo) error {
		info, err := root.Lstat("sha256")
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || !info.IsDir() {
			return errAcquireArchive
		}
		folder, err := root.OpenRoot("sha256")
		if err != nil {
			return errAcquireArchive
		}
		defer folder.Close()
		held, err := folder.Stat(".")
		if err != nil || !os.SameFile(info, held) {
			return errAcquireArchive
		}
		entry, err := folder.Lstat(sha)
		if errors.Is(err, os.ErrNotExist) {
			if _, err := folder.Lstat(sha + ".source"); !errors.Is(err, os.ErrNotExist) {
				return errAcquireArchive
			}
		} else if err != nil || !entry.Mode().IsRegular() || entry.Size() <= 0 ||
			member.file.Size > 0 && entry.Size() != member.file.Size ||
			member.role == "manifest" && entry.Size() > manifestLimit {
			return errAcquireArchive
		} else {
			if err := checkOpenArchiveProof(folder, sha); err != nil {
				return err
			}
			after, err := folder.Lstat(sha)
			if err != nil || !sameArchiveMember(entry, after) {
				return errAcquireArchive
			}
			canonical = entry
		}
		after, err := root.Lstat("sha256")
		if err != nil || !os.SameFile(info, after) {
			return errAcquireArchive
		}
		return nil
	})
	return canonical, err
}

func sameArchiveMember(a, b os.FileInfo) bool {
	return a != nil && b != nil && b.Mode().IsRegular() && os.SameFile(a, b) &&
		a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// Public registry downloads have no locator or credential bounds. An
// existing sidecar must independently say open before this harness adopts
// the bytes. ArchiveOnly verifies the content of that selected occurrence.
func checkOpenArchiveProof(folder *os.Root, sha string) error {
	const openSidecarLimit = 4096
	name := sha + ".source"
	before, err := folder.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !before.Mode().IsRegular() {
		return errAcquireArchive
	}
	file, err := folder.Open(name)
	if err != nil {
		return errAcquireArchive
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, before) {
		return errAcquireArchive
	}
	raw, err := io.ReadAll(io.LimitReader(file, openSidecarLimit+1))
	if err != nil || len(raw) > openSidecarLimit {
		return errAcquireArchive
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil || compact.String() != `{"bounds":[]}` {
		return errAcquireArchive
	}
	after, err := folder.Lstat(name)
	if err != nil || !os.SameFile(after, before) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return errAcquireArchive
	}
	return nil
}

func (a modelAcquirer) archiveRoot(ctx context.Context) (os.FileInfo, error) {
	return awaitArchiveObservation(ctx, func() (os.FileInfo, error) {
		var pinned os.FileInfo
		err := a.withArchiveRoot(ctx, nil, func(_ *os.Root, info os.FileInfo) error {
			pinned = info
			return nil
		})
		return pinned, err
	})
}

func (a modelAcquirer) checkRoot(ctx context.Context, expected os.FileInfo) error {
	_, err := awaitArchiveObservation(ctx, func() (struct{}, error) {
		return struct{}{}, a.withArchiveRoot(ctx, expected, func(*os.Root, os.FileInfo) error { return nil })
	})
	return err
}

// A stalled filesystem observation owns its handles until the syscall
// returns. The test stops at its caller deadline and never starts another
// observation or origin job after that refusal.
func awaitArchiveObservation[T any](ctx context.Context, observe func() (T, error)) (T, error) {
	type outcome struct {
		value T
		err   error
	}
	result := make(chan outcome, 1)
	go func() {
		value, err := observe()
		result <- outcome{value, err}
	}()
	select {
	case observed := <-result:
		return observed.value, observed.err
	case <-ctx.Done():
		var zero T
		return zero, errAcquireArchive
	}
}

func (a modelAcquirer) withArchiveRoot(ctx context.Context, expected os.FileInfo, inspect func(*os.Root, os.FileInfo) error) error {
	if ctx.Err() != nil {
		return errAcquireArchive
	}
	if current, err := a.current(); err != nil || current != a.folder {
		return errAcquireArchive
	}
	root, err := os.OpenRoot(a.folder)
	if err != nil {
		return errAcquireArchive
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() || expected != nil && !os.SameFile(expected, info) {
		return errAcquireArchive
	}
	if err := inspect(root, info); err != nil {
		return err
	}
	named, err := os.Stat(a.folder)
	if err != nil || !os.SameFile(info, named) || ctx.Err() != nil {
		return errAcquireArchive
	}
	if current, err := a.current(); err != nil || current != a.folder {
		return errAcquireArchive
	}
	return nil
}

// Select the production durable writer without a second, less restrictive
// archive read in the origin run. All archive reads use the private restore.
type archiveOriginWrite struct{ download.ModelKeepArchive }

func (archiveOriginWrite) Fill(context.Context, string, int64, string, func(int64, int64)) (int64, bool) {
	return 0, false
}

func (archiveOriginWrite) Keep(string, string, string) {}

func (a modelAcquirer) origin(ctx context.Context, member archiveMember) (int64, func() error, error) {
	if ctx.Err() != nil {
		return 0, nil, errors.New("acquisition expired before the registry job")
	}
	if !a.loopback {
		size := member.file.Size
		if size == 0 {
			size = manifestLimit
		}
		if err := archive.CheckWriteSpace(a.folder, size); err != nil {
			return 0, nil, errors.New("the configured archive cannot reserve space for this model member")
		}
	}
	source := request.Source{Scheme: "https", Locator: a.registry + "/blobs/" + member.file.Digest}
	if member.role == "manifest" {
		source.Locator = a.registry + "/manifests/0.5b"
	}
	if a.loopback {
		source.Scheme = "http"
	}
	id := job.NewID()
	raw := request.Encode(&request.Request{
		Artifact: request.Artifact{Digest: member.file.Digest, Size: member.file.Size},
		Sources:  []request.Source{source},
	})
	prepared, err := (downloadserve.HTTPExecution{}).Prepare(id, download.Kind, raw)
	if err != nil {
		return 0, nil, errors.New("the private origin job could not prepare managed download work")
	}
	work := job.Record{ID: id, Kind: download.Kind, Spec: prepared}
	work.Progress.Total = member.file.Size
	spec, err := download.SpecOf(&work)
	if err != nil {
		return 0, nil, errors.New("the managed origin work could not be read")
	}
	operation, err := a.store.Submit(work)
	if err != nil || operation != id {
		return 0, nil, errors.New("the private origin job was refused")
	}
	runner := download.NewRunner(a.store, "release-model-acquisition")
	runner.Archive = archiveOriginWrite{archive.Service{}}
	runner.CheckWriteSpace = a.space.Check
	runner.Egress = &download.Egress{Loopback: a.loopback}
	client := &http.Client{CheckRedirect: approvedBlobRedirect(member)}
	httpFetcher := acquisitionRegistryHTTP{download.HTTP{Client: client}}
	if member.role == "manifest" {
		runner.Fetchers = download.NewFetchers(manifestFetcher{httpFetcher})
		runner.Connections = 1
	} else {
		runner.Fetchers = download.NewFetchers(httpFetcher)
	}
	runner.ClassifyModelMember = func(_ context.Context, operation string, artifact download.Artifact) (download.ModelArchiveMember, error) {
		if operation != id || artifact.Digest != member.file.Digest || artifact.Size <= 0 ||
			member.file.Size > 0 && artifact.Size != member.file.Size ||
			member.role == "manifest" && artifact.Size > manifestLimit {
			return download.ModelArchiveUnconfirmed, errRoster
		}
		return download.ModelArchivePinned, nil
	}
	runner.Proven = func(delivered download.ProvenDelivery) {
		if delivered.Operation == id && delivered.ModelMember == download.ModelArchivePinned {
			archive.ResumeWrites()
		}
	}
	if err := runner.Run(ctx, id); err != nil {
		return 0, nil, errors.New("the exact registry artifact was not verified and staged")
	}
	record, err := a.store.Load(id)
	if err != nil || record.State != job.StateTransferred || record.Progress.Done <= 0 ||
		record.Progress.Total != record.Progress.Done {
		return 0, nil, errors.New("the private origin job did not transfer an exact delivery")
	}
	measured := record.Progress.Done
	// The caller retains the verified local result until the archive-only
	// readback has independently verified the same member.
	collect := func() error {
		root, err := os.OpenRoot(a.store.Root())
		if err != nil {
			return errors.New("could not reopen the private origin store")
		}
		defer root.Close()
		result, err := root.Lstat(spec.Sink.Final)
		if err != nil || !result.Mode().IsRegular() || result.Size() != measured {
			return errors.New("the private origin result changed before collection")
		}
		if err := runner.TakeDelivery(id); err != nil {
			return errors.New("could not settle the private origin delivery")
		}
		completed, err := a.store.Load(id)
		if err != nil || completed.State != job.StateComplete ||
			completed.Progress.Total != measured || completed.Progress.Done != measured {
			return errors.New("the private origin delivery did not settle")
		}
		if err := root.Remove(spec.Sink.Final); err != nil {
			return errors.New("could not collect the private origin result")
		}
		return nil
	}
	return measured, collect, nil
}

// The manifest's exact length is absent from the job specification. Cap
// the normal HTTP fetcher's output without converting the maximum to a size
// claim. The production runner still hashes every accepted byte.
type manifestFetcher struct{ download.Fetcher }

func (f manifestFetcher) Fetch(ctx context.Context, req download.Request) (download.Result, error) {
	if req.From != 0 || req.To != 0 {
		return download.Result{}, errRoster
	}
	req.Headers = map[string]string{"Accept": dockerManifest}
	req.Out = &manifestWriter{out: req.Out, left: manifestLimit}
	return f.Fetcher.Fetch(ctx, req)
}

type manifestWriter struct {
	out  io.Writer
	left int
}

func (w *manifestWriter) Write(data []byte) (int, error) {
	if len(data) > w.left {
		return 0, errRoster
	}
	n, err := w.out.Write(data)
	w.left -= n
	return n, err
}

func (a modelAcquirer) waitOwnedWrite(ctx context.Context, identity string) error {
	prefix := strings.TrimPrefix(identity, "sha256:") + "."
	for ctx.Err() == nil {
		entries, err := os.ReadDir(a.queue)
		if err != nil {
			return errAcquireArchive
		}
		pending := false
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, prefix) && (strings.HasSuffix(name, ".chosen") || strings.HasSuffix(name, ".chosen-data")) {
				pending = true
				break
			}
		}
		if !pending {
			// A vanished journal could be an opt-out. It is only a wake
			// condition; the caller must independently restore the bytes.
			return nil
		}
		select {
		case <-ctx.Done():
			return errAcquireArchive
		case _, ok := <-a.changes:
			if !ok {
				return errAcquireArchive
			}
		}
	}
	return errAcquireArchive
}

func TestArchiveAcquisitionRequiresCompleteVerifiedSet(t *testing.T) {
	weights := []byte("disposable model weights")
	config := []byte("disposable model config")
	template := []byte("disposable model template")
	descriptor := func(mediaType string, bytes []byte) manifestDescriptor {
		hash := sha256.Sum256(bytes)
		return manifestDescriptor{mediaType, digest.Hex(hash[:]), int64(len(bytes))}
	}
	cfg := descriptor("application/vnd.docker.container.image.v1+json", config)
	model := descriptor(ollamaLayer+"model", weights)
	metadata := descriptor(ollamaLayer+"template", template)
	encode := func(layers []manifestDescriptor) []byte {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"schemaVersion": 2, "mediaType": dockerManifest, "config": cfg, "layers": layers})
		if err != nil {
			t.Fatal("could not encode fixture manifest")
		}
		return raw
	}
	complete := encode([]manifestDescriptor{model, metadata})
	sealed := sha256.Sum256(complete)
	manifestDigest := digest.Hex(sealed[:])
	partial := encode([]manifestDescriptor{model})
	known := download.Artifact{Digest: model.Digest, Size: model.Size}
	for _, mode := range []struct {
		name     string
		present  bool
		finish   bool
		requests int64
	}{
		{name: "corrupt archive refuses origin", present: true},
		{name: "partial origin manifest refuses layers", requests: 1},
		{name: "acquire then restore every member", finish: true, requests: 4},
	} {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
			defer cancel()
			folder := t.TempDir()
			if mode.finish {
				largest := int64(max(len(complete), len(config), len(weights), len(template)))
				if err := archive.CheckWriteSpace(folder, largest); err != nil {
					t.Skip("the production NAS space check refused the disposable archive")
				}
			}
			bucket := filepath.Join(folder, "sha256")
			if err := os.Mkdir(bucket, 0o700); err != nil {
				t.Fatal("could not create fixture archive")
			}
			entry := filepath.Join(bucket, strings.TrimPrefix(manifestDigest, "sha256:"))
			if mode.present {
				if err := os.WriteFile(entry, partial, 0o600); err != nil {
					t.Fatal("could not seed invalid archived manifest")
				}
			}
			order := []string{"/manifests/0.5b", "/blobs/" + cfg.Digest, "/blobs/" + model.Digest, "/blobs/" + metadata.Digest}
			bodies := [][]byte{complete, config, weights, template}
			if !mode.finish {
				bodies[0] = partial
			}
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pos := requests.Add(1) - 1
				if pos >= mode.requests || r.URL.Path != order[pos] {
					t.Error("origin fetched an undisclosed or out-of-order member")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Write(bodies[pos])
			}))
			defer server.Close()
			acquire := newModelAcquirer(t, ctx, folder, func() (string, error) { return folder, nil }, server.URL, true)
			receipt, err := acquire.model(ctx, manifestDigest, known)
			if mode.finish {
				if err != nil || receipt.members != 4 || receipt.fetched != 4 || receipt.distinct != 4 ||
					receipt.manifestBytes != int64(len(complete)) {
					t.Fatalf("the complete fixture did not verify: %+v, %v", receipt, err)
				}
				if now, err := os.ReadDir(filepath.Join(acquire.store.Root(), "results")); err != nil || len(now) != 0 {
					t.Fatal("the verified archive readback did not release each origin result")
				}
				cold := newModelAcquirer(t, ctx, folder, func() (string, error) { return folder, nil }, server.URL, true)
				if receipt, err := cold.model(ctx, manifestDigest, known); err != nil ||
					receipt.members != 4 || receipt.fetched != 0 {
					t.Fatalf("fresh acquisition could not restore the complete archived fixture: %+v, %v", receipt, err)
				}
			} else if err == nil {
				t.Fatal("a partial manifest passed the whole digest")
			}
			if got := requests.Load(); got != mode.requests {
				t.Fatalf("origin request count = %d, want %d", got, mode.requests)
			}
			if !mode.present && !mode.finish {
				if files, err := os.ReadDir(bucket); err != nil || len(files) != 0 {
					t.Fatal("unverified response became an archived member")
				}
			}
		})
	}
}

func TestArchiveAcquisitionRechecksArchiveAuthority(t *testing.T) {
	const protected = `{"bounds":[{"kind":"credential","host":"https://registry.example","credential":"fixture"}]}`
	body := []byte("a verified synthetic public artifact")
	hash := sha256.Sum256(body)
	identity := digest.Hex(hash[:])
	member := archiveMember{role: "weights", file: download.Artifact{Digest: identity, Size: int64(len(body))}}
	for _, mode := range []struct {
		name        string
		before      string
		after       string
		replaceRoot bool
	}{
		{name: "protected at selection", before: protected},
		{name: "malformed at selection", before: `{"bounds":`},
		{name: "sidecar appears during proof", after: protected},
		{name: "archive root replaced during proof", replaceRoot: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
			defer cancel()
			area := t.TempDir()
			folder := filepath.Join(area, "archive")
			entry := filepath.Join(folder, "sha256", strings.TrimPrefix(identity, "sha256:"))
			seed := func() error {
				if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
					return err
				}
				return os.WriteFile(entry, body, 0o600)
			}
			if err := seed(); err != nil {
				t.Fatal(err)
			}
			if mode.before != "" {
				if err := os.WriteFile(entry+".source", []byte(mode.before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.Write(body)
			}))
			defer server.Close()
			acquire := newModelAcquirer(t, ctx, folder, func() (string, error) { return folder, nil }, server.URL, true)
			root, err := acquire.archiveRoot(ctx)
			if err != nil {
				t.Fatal("could not select the synthetic archive")
			}
			inspected := false
			inspect := func(string) error {
				inspected = true
				if mode.replaceRoot {
					if err := os.Rename(folder, filepath.Join(area, "moved")); err != nil {
						t.Fatalf("could not replace the synthetic archive root: %v", err)
					}
					if err := seed(); err != nil {
						t.Fatal(err)
					}
				}
				if mode.after != "" {
					if err := os.WriteFile(entry+".source", []byte(mode.after), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			}
			if fetched, err := acquire.member(ctx, root, member, identity, inspect); fetched || !errors.Is(err, errAcquireArchive) {
				t.Fatalf("uncertain archive authority returned fetched=%t, err=%v", fetched, err)
			}
			if inspected != (mode.before == "") || requests.Load() != 0 {
				t.Fatalf("authority refusal inspected=%t and made %d origin requests", inspected, requests.Load())
			}
		})
	}
}

func TestArchiveAcquisitionOriginEnforcesLocalFloor(t *testing.T) {
	body := []byte("a synthetic registry response")
	hash := sha256.Sum256(body)
	identity := digest.Hex(hash[:])
	for _, mode := range []struct {
		name         string
		member       archiveMember
		wantRequests int64
	}{
		{
			name:   "known size refuses before the origin request",
			member: archiveMember{role: "weights", file: download.Artifact{Digest: identity, Size: int64(len(body))}},
		},
		{
			name:         "unknown size refuses before the first write",
			member:       archiveMember{role: "manifest", file: download.Artifact{Digest: identity}},
			wantRequests: 1,
		},
	} {
		t.Run(mode.name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
			defer cancel()
			store := newArchiveProofStore(t, ctx, t.TempDir())
			var requests, checks atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/manifests/0.5b" || r.Header.Get("Accept") != dockerManifest {
					t.Error("the manifest fetch did not preserve its pinned media type and route")
				}
				w.(http.Flusher).Flush()
				w.Write(body)
			}))
			defer server.Close()
			space := downloadspace.Policy{Read: func(folder string) (uint64, uint64, error) {
				checks.Add(1)
				if folder != filepath.Join(store.Root(), "work") || requests.Load() != mode.wantRequests {
					t.Error("the local reserve ran outside the managed work directory or at the wrong phase")
				}
				// This volume has exactly the capped floor left. No
				// positive write passes the actual DL-R45 policy.
				return 1 << 30, 1000 << 30, nil
			}}
			acquire := modelAcquirer{store: store, registry: server.URL, loopback: true, space: space}
			if _, collect, err := acquire.origin(ctx, mode.member); err == nil || collect != nil {
				t.Fatal("the floor refusal exposed an origin delivery")
			}
			records, err := store.List()
			if err != nil || len(records) != 1 || records[0].State != job.StateFailed {
				t.Fatal("the managed job did not retain the terminal local space refusal")
			}
			record := records[0]
			spec, err := download.SpecOf(record)
			if err != nil || spec.Artifact != mode.member.file ||
				spec.Sink.Partial != "work/"+record.ID || spec.Sink.Final != "results/"+record.ID {
				t.Fatal("managed preparation changed the artifact or reserved sink pair")
			}
			failure := download.LastFailure(record)
			if !download.Permanent(failure) || !strings.Contains(failure.Error(), download.ErrDiskFloor.Error()) {
				t.Fatalf("the managed failure was not the actual local floor: %v", failure)
			}
			if checks.Load() == 0 || requests.Load() != mode.wantRequests || record.Progress.Done != 0 {
				t.Fatalf("floor refusal checks=%d requests=%d proven=%d", checks.Load(), requests.Load(), record.Progress.Done)
			}
			result := filepath.Join(store.Root(), filepath.FromSlash(spec.Sink.Final))
			if _, err := os.Lstat(result); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("a floor refusal produced a final artifact")
			}
		})
	}
}
