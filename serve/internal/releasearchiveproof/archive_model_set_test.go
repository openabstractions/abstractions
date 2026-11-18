package releasearchiveproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	download "github.com/openabstractions/abstraction-download/go"
	"github.com/openabstractions/abstraction-download/go/archive"
	downloadrec "github.com/openabstractions/abstraction-download/go/rec"
	job "github.com/openabstractions/abstraction-job/go"
	"github.com/openabstractions/abstraction-storage/go/digest"
	"github.com/openabstractions/abstractions/serve/internal/knownfolders"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

const (
	manifestLimit = 64 << 10
	qwenProof     = "qwen2.5:0.5b"
	// The independently reviewed registry manifest and weights in the
	// NAS-ALL release plan. Roster rows are read from the exact manifest.
	qwenManifest    = "sha256:a8b0c51577010a279d933d14c2a8ab4b268079d44c5c8830c0a93900f1827c67"
	qwenWeights     = "sha256:c5396e06af294bd101b30dce59131a76d2b773e76950acc870eda801d3ab0515"
	qwenWeightBytes = 397807936
	ollamaLayer     = "application/vnd.ollama.image."
)

var (
	errRoster         = errors.New("invalid or unadmitted archive proof manifest")
	errAccountArchive = errors.New("the effective account download.archive_folder is unavailable")
	layerName         = regexp.MustCompile("^[a-z][a-z0-9._-]{0,63}$")
)

type archiveMember struct {
	role string
	file download.Artifact
}

type accountLayout struct {
	user, machine, legacy string
}

var proofAccount accountLayout

func TestMain(m *testing.M) {
	// Archive I/O diagnostics may contain the archive folder. The release
	// receipt below is the only archive evidence this process prints.
	log.SetOutput(io.Discard)
	if (os.Getenv("OA_RELEASE_ARCHIVE_PROOF") == qwenProof || os.Getenv(releaseAcquireEnv) == qwenProof) && os.Getenv("OA_TEST_PERSON") == "" {
		// Capture canonical path names before moving tests to their stand-in
		// user. Only the exact opted-in test may read their contents.
		legacy, err := archive.StateFor("")
		if err == nil {
			proofAccount = accountLayout{config.UserPath(), config.MachinePath(), legacy}
		}
	}
	os.Exit(personfolders.Main(knownfolders.Pinned(m)))
}

func TestArchiveOnlyModelSetRelease(t *testing.T) {
	proof, size := os.Getenv("OA_RELEASE_ARCHIVE_PROOF"), os.Getenv("OA_RELEASE_ARCHIVE_MANIFEST_BYTES")
	if proof == "" && size == "" {
		t.Skip("requires the coordinator-approved exact Qwen proof and measured manifest size")
	}
	length, err := strconv.ParseInt(size, 10, 64)
	if proof != qwenProof || err != nil || length <= 0 || length > manifestLimit || strconv.FormatInt(length, 10) != size {
		t.Fatal(errRoster)
	}
	ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
	defer cancel()
	folder, err := effectiveAccountArchive(proofAccount)
	if err != nil {
		t.Fatal(err)
	}
	var stage *os.Root
	if parent := os.Getenv(ollamaFixtureParentEnv); parent != "" {
		stage, err = openOllamaFixtureStage(ctx, folder, parent)
		if err != nil {
			t.Fatal(err)
		}
		defer stage.Close()
	}
	store := newArchiveProofStore(t, ctx, folder)
	manifest := archiveMember{role: "manifest", file: download.Artifact{Digest: qwenManifest, Size: length}}
	anchor, _ := (archive.Service{}).SelectRestore(ctx, manifest.file.Digest, manifest.file.Size)

	var members []archiveMember
	var total int64
	var manifestBytes []byte
	weights := download.Artifact{Digest: qwenWeights, Size: qwenWeightBytes}
	checkManifest := func(path string) error {
		raw, err := cas.ReadLimitContext(ctx, path, manifestLimit)
		if err != nil {
			return errRoster
		}
		members, total, err = manifestRoster(raw, manifest, weights)
		if err == nil && stage != nil {
			manifestBytes = raw
		}
		return err
	}
	if err := restoreProofMember(ctx, store, manifest, qwenManifest, anchor, checkManifest); err != nil {
		if errors.Is(err, download.ErrArchiveRestoreUnavailable) {
			t.Fatalf("manifest: %s", download.ErrArchiveRestoreUnavailable)
		}
		t.Fatal("verified manifest restore or authoritative roster readback failed")
	}
	anchorMatches := func() bool {
		selected, ok := (archive.Service{}).SelectRestore(ctx, manifest.file.Digest, manifest.file.Size)
		return ok && selected.Proof() == anchor.Proof()
	}
	digests := map[string]bool{manifest.file.Digest: true}
	restored := 1
	for i, member := range members[1:] {
		if !anchorMatches() {
			t.Fatal("the archive manifest or its directory occurrence changed")
		}
		// A zero RestoreSource on a miss still exercises the ArchiveOnly
		// runner's terminal unavailable path with no other source.
		selected, _ := (archive.Service{}).SelectRestore(ctx, member.file.Digest, member.file.Size)
		var stageMember func(string) error
		if stage != nil && !digests[member.file.Digest] {
			stageMember = func(path string) error {
				return stageOllamaFixtureMember(ctx, stage, path, member)
			}
		}
		if err := restoreProofMember(ctx, store, member, qwenManifest, selected, stageMember); err != nil {
			if errors.Is(err, download.ErrArchiveRestoreUnavailable) {
				t.Fatalf("member %d of %d: %s", i+2, len(members), download.ErrArchiveRestoreUnavailable)
			}
			t.Fatalf("member %d of %d: archive restore or independent readback failed", i+2, len(members))
		}
		digests[member.file.Digest] = true
		restored++
	}
	if !anchorMatches() {
		t.Fatal("the archive manifest or its directory occurrence changed")
	}
	if after, err := effectiveAccountArchive(proofAccount); err != nil || after != folder {
		t.Fatal("the effective account archive setting changed during the proof")
	}
	if stage != nil {
		if err := writeOllamaFixtureMember(ctx, stage, bytes.NewReader(manifestBytes), manifest); err != nil {
			t.Fatal(err)
		}
		t.Logf("isolated Ollama source prepared: name=%s members=%d distinct_digests=%d bytes=%d",
			ollamaFixtureSource, restored, len(digests), total)
	}
	t.Logf("archive-only model set verified: manifest=%s manifest_bytes=%d expected_members=%d restored_members=%d distinct_digests=%d bytes=%d archive_setting=download.archive_folder",
		qwenManifest, manifest.file.Size, len(members), restored, len(digests), total)
}

// Ask Config's trusted machine/user selection for the one effective key. Only
// a missing setting can take the same legacy folder startup would migrate;
// an explicit empty or inadmissible entry cannot revive the legacy value.
func effectiveAccountArchive(layout accountLayout) (string, error) {
	if layout.user == "" || layout.machine == "" || layout.legacy == "" {
		return "", errAccountArchive
	}
	sources := config.TypedSources{
		UserStore: casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes},
		UserPath:  layout.user, MachinePath: layout.machine,
	}
	key := downloadrec.ArchiveFolderSetting
	entries, err := sources.ReadKeys(map[string]bool{key: true})
	if err != nil || len(entries) != 1 || entries[0].Key != key {
		return "", errAccountArchive
	}
	entry := entries[0]
	var folder string
	switch {
	case entry.Value != nil && entry.Value.Kind == configwire.ValueKindText && entry.Origin.State != "ignored":
		folder = entry.Value.Text
	case entry.Value == nil && entry.Origin.State == "default":
		// Read the legacy setting directly. A concurrent acquisition writer
		// owns its private state, and the migration writes stay with Serve.
		raw, err := cas.ReadLimit(filepath.Join(layout.legacy, "download-archive.json"), 4096)
		var legacy struct {
			Folder string `json:"folder"`
		}
		if err != nil || json.Unmarshal(raw, &legacy) != nil {
			return "", errAccountArchive
		}
		folder = legacy.Folder
	default:
		return "", errAccountArchive
	}
	canonical, err := archive.CheckFolder(folder)
	if err != nil {
		return "", errAccountArchive
	}
	return canonical, nil
}

func testDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("archive proof needs a caller test deadline")
	}
	return deadline
}

type manifestDescriptor struct {
	MediaType string `json:"mediaType"`
	Digest    string `json:"digest"`
	Size      int64  `json:"size"`
}

// This reads the existing Ollama manifest, preserving its declared layer
// order. Manifest lists and omitted, zero or contradictory sizes refuse.
func manifestRoster(raw []byte, manifest archiveMember, knownWeights download.Artifact) ([]archiveMember, int64, error) {
	seal := sha256.Sum256(raw)
	if len(raw) == 0 || len(raw) > manifestLimit || int64(len(raw)) != manifest.file.Size || digest.Hex(seal[:]) != manifest.file.Digest {
		return nil, 0, errRoster
	}
	var doc struct {
		Version   int                  `json:"schemaVersion"`
		Config    manifestDescriptor   `json:"config"`
		Layers    []manifestDescriptor `json:"layers"`
		Manifests json.RawMessage      `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Version != 2 || len(doc.Manifests) != 0 || len(doc.Layers) == 0 {
		return nil, 0, errRoster
	}
	members := []archiveMember{manifest}
	total := manifest.file.Size
	sizes := map[string]int64{manifest.file.Digest: manifest.file.Size}
	add := func(role string, descriptor manifestDescriptor) bool {
		old := sizes[descriptor.Digest]
		if !digest.Valid(descriptor.Digest) || descriptor.Size <= 0 ||
			(old != 0 && descriptor.Size != old) || total > math.MaxInt64-descriptor.Size {
			return false
		}
		sizes[descriptor.Digest] = descriptor.Size
		total += descriptor.Size
		members = append(members, archiveMember{role: role, file: download.Artifact{Digest: descriptor.Digest, Size: descriptor.Size}})
		return true
	}
	if !add("config", doc.Config) {
		return nil, 0, errRoster
	}
	weights := 0
	for _, layer := range doc.Layers {
		role, ok := strings.CutPrefix(layer.MediaType, ollamaLayer)
		if !ok || !layerName.MatchString(role) {
			return nil, 0, errRoster
		}
		if role == "model" {
			if layer.Digest != knownWeights.Digest || layer.Size != knownWeights.Size {
				return nil, 0, errRoster
			}
			weights++
			role = "weights"
		}
		if !add(role, layer) {
			return nil, 0, errRoster
		}
	}
	if weights != 1 {
		return nil, 0, errRoster
	}
	return members, total, nil
}

func newArchiveProofStore(t *testing.T, ctx context.Context, folder string) *job.FileStore {
	t.Helper()
	private := t.TempDir()
	blocked := filepath.Join(private, "no-runtime")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal("could not isolate the private wake endpoint")
	}
	// The standard runner tries a best-effort native wake lease. This path
	// cannot reach the installed runtime or a listener in the fresh area.
	t.Setenv("ABSTRACTION_RESOURCE_ENDPOINT", filepath.Join(blocked, "unbound"))
	state, err := archive.StateFor(private)
	if err != nil {
		t.Fatal("could not set the fresh runtime state")
	}
	archive.UseState(state)
	t.Cleanup(func() { archive.UseState("") })
	// A test-sized volume: the outcome must not depend on the host's free space.
	t.Cleanup(archive.UseVolumeSpace(func(string) (int64, int64, error) { return 1 << 30, 2 << 30, nil }))
	archiveFolder, err := archive.CheckFolder(folder)
	if err != nil {
		t.Fatal("the explicit archive path was refused")
	}
	if err := archive.SetFolder(ctx, archiveFolder); err != nil || archive.Folder() != archiveFolder {
		t.Fatal("could not admit the explicit archive in the private runtime state")
	}
	store, err := job.NewFileStore(filepath.Join(private, "downloads"))
	if err != nil {
		t.Fatal("could not open the fresh local job store")
	}
	return store
}

func restoreProofMember(ctx context.Context, store *job.FileStore, member archiveMember, manifestDigest string,
	selected archive.RestoreSource, inspect func(string) error) error {
	file := member.file
	admission := json.RawMessage(strconv.Quote(manifestDigest + "#" + member.role))
	id, err := download.SubmitArchiveRestore(store, job.NewID(), file, admission)
	if err != nil {
		return err
	}
	rec, err := store.Load(id)
	if err != nil {
		return err
	}
	spec, err := download.SpecOf(rec)
	if err != nil || !spec.ArchiveOnly || spec.Artifact != file || len(spec.Sources) != 0 ||
		spec.Request != "" || spec.Constraints != nil || !bytes.Equal(spec.ArchiveAdmission, admission) || spec.Validate() == nil {
		return errors.New("invalid private archive job")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := download.RunArchiveRestore(ctx, store, id, selected, nil)
	if err != nil {
		return err
	}
	if path != filepath.Join(store.Root(), "results", id) {
		return errors.New("archive delivery left its private sink")
	}
	held, err := os.Lstat(path)
	if err != nil || !held.Mode().IsRegular() || held.Size() != file.Size {
		return errors.New("archive delivery is not the expected regular file")
	}
	size, observed, err := digest.File(ctx, path, nil)
	after, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !os.SameFile(held, after) ||
		after.Size() != held.Size() || !after.ModTime().Equal(held.ModTime()) ||
		size != file.Size || observed != file.Digest {
		return errors.New("archive delivery bytes differ from the admitted member")
	}
	if inspect != nil {
		if err := inspect(path); err != nil {
			return err
		}
	}
	if err := download.NewRunner(store, "release-archive-proof").TakeDelivery(id); err != nil {
		return err
	}
	rec, err = store.Load(id)
	if err != nil || rec.State != job.StateComplete || rec.Progress.Done != file.Size || rec.Progress.Total != file.Size {
		return errors.New("archive delivery did not settle")
	}
	return download.CleanArchiveRestore(store, rec)
}

func TestArchiveOnlyMissingMemberDisposable(t *testing.T) {
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, "sha256"), 0o700); err != nil {
		t.Fatal("could not create disposable archive")
	}
	ctx, cancel := context.WithDeadline(t.Context(), testDeadline(t))
	defer cancel()
	store := newArchiveProofStore(t, ctx, folder)
	body := []byte("disposable missing archive member")
	sum := sha256.Sum256(body)
	file := download.Artifact{Digest: digest.Hex(sum[:]), Size: int64(len(body))}
	selected, ok := (archive.Service{}).SelectRestore(ctx, file.Digest, file.Size)
	if ok {
		t.Fatal("the missing fixture is present in its disposable archive")
	}
	member := archiveMember{role: "missing", file: file}
	if err := restoreProofMember(ctx, store, member, file.Digest, selected, nil); !errors.Is(err, download.ErrArchiveRestoreUnavailable) {
		t.Fatal("a missing archive member did not end without a source")
	}
	entries, err := store.List()
	if err != nil || len(entries) != 1 || entries[0].State != job.StateFailed {
		t.Fatal("missing archive member left a nonterminal private job")
	}
	if _, err := os.Lstat(filepath.Join(store.Root(), "results", entries[0].ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing archive member left a delivery")
	}
}

func TestArchiveOnlyRosterSeal(t *testing.T) {
	weightsHash := sha256.Sum256([]byte("disposable weights"))
	configHash := sha256.Sum256([]byte("disposable config"))
	metadataHash := sha256.Sum256([]byte("shared metadata"))
	weights := download.Artifact{Digest: digest.Hex(weightsHash[:]), Size: 18}
	model := manifestDescriptor{ollamaLayer + "model", weights.Digest, weights.Size}
	cfg := manifestDescriptor{"application/vnd.docker.container.image.v1+json", digest.Hex(configHash[:]), 17}
	template := manifestDescriptor{ollamaLayer + "template", digest.Hex(metadataHash[:]), 15}
	license := manifestDescriptor{ollamaLayer + "license", template.Digest, template.Size}
	encode := func(config manifestDescriptor, layers ...manifestDescriptor) ([]byte, archiveMember) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"schemaVersion": 2, "mediaType": "application/vnd.docker.distribution.manifest.v2+json",
			"config": config, "layers": layers,
		})
		if err != nil {
			t.Fatal("could not encode fixture")
		}
		seal := sha256.Sum256(raw)
		return raw, archiveMember{role: "manifest", file: download.Artifact{Digest: digest.Hex(seal[:]), Size: int64(len(raw))}}
	}
	raw, pinned := encode(cfg, model, template, license)
	members, total, err := manifestRoster(raw, pinned, weights)
	if err != nil || len(members) != 5 || total != int64(len(raw))+65 {
		t.Fatal("the complete pinned roster was refused")
	}
	for i, role := range []string{"manifest", "config", "weights", "template", "license"} {
		if members[i].role != role {
			t.Fatal("manifest order or role was dropped")
		}
	}
	partial, _ := encode(cfg, model, template)
	if _, _, err := manifestRoster(partial, pinned, weights); !errors.Is(err, errRoster) {
		t.Fatal("a partial manifest passed the independently fixed pin")
	}
	for _, rows := range [][]manifestDescriptor{
		{model, {ollamaLayer + "license", license.Digest, 0}},
		{{ollamaLayer + "model", weights.Digest, weights.Size + 1}, license},
		{{ollamaLayer + "model", template.Digest, weights.Size}, license},
		{model, template, {ollamaLayer + "license", template.Digest, template.Size + 1}},
		{license, template},
	} {
		raw, seal := encode(cfg, rows...)
		if _, _, err := manifestRoster(raw, seal, weights); !errors.Is(err, errRoster) {
			t.Fatal("an invalid descriptor or weights override was admitted")
		}
	}
}

func TestEffectiveArchiveProofSetting(t *testing.T) {
	root := t.TempDir()
	layout := accountLayout{filepath.Join(root, "typed.json"), filepath.Join(root, "absent-machine.json"),
		filepath.Join(root, "legacy")}
	if err := os.Mkdir(layout.legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, key string, value any) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{key: value})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	legacy, typed := filepath.Join(root, "previous-folder"), filepath.Join(root, "current-folder")
	write(filepath.Join(layout.legacy, "download-archive.json"), "folder", legacy)
	if got, err := effectiveAccountArchive(layout); err != nil || got != legacy {
		t.Fatal("missing Config entry did not find the read-only migration")
	}
	write(layout.user, downloadrec.ArchiveFolderSetting, typed)
	if got, err := effectiveAccountArchive(layout); err != nil || got != typed {
		t.Fatal("legacy location displaced the authoritative typed entry")
	}
	for _, value := range []any{"", true} {
		write(layout.user, downloadrec.ArchiveFolderSetting, value)
		if _, err := effectiveAccountArchive(layout); !errors.Is(err, errAccountArchive) {
			t.Fatal("an empty or invalid typed entry revived the legacy location")
		}
	}
}
