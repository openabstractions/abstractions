package releasearchiveproof

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	download "github.com/openabstractions/abstraction-download/go"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/placetest"
	"github.com/openabstractions/abstraction-storage/go/digest"
)

const ollamaFixtureParentEnv = "OA_RELEASE_ARCHIVE_OLLAMA_STAGE_PARENT"
const ollamaFixtureSource = "ollama-source"

var errOllamaFixtureStage = errors.New("could not prepare the isolated Ollama source fixture")

// The coordinator supplies a fresh local parent. Hold it without following
// aliases and verify physical separation from the configured local archive.
func openOllamaFixtureStage(ctx context.Context, archiveFolder, parent string) (*os.Root, error) {
	if !filepath.IsAbs(archiveFolder) || !filepath.IsAbs(parent) {
		return nil, errOllamaFixtureStage
	}
	if rel, err := filepath.Rel(archiveFolder, parent); err == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errOllamaFixtureStage
	}
	options := fileid.Options{Links: fileid.RefuseLinks}
	held, err := fileid.Open(ctx, fileid.Self, parent, options)
	if err != nil {
		return nil, errOllamaFixtureStage
	}
	defer held.Close()
	expected, err := held.File().Stat()
	if err != nil || !expected.IsDir() {
		return nil, errOllamaFixtureStage
	}

	// Effective B3 Config has already normalized the explicit Windows UNC
	// form. A canonical share gets no second archive probe for staging.
	// Every other folder must resolve to a held local directory.
	var live fileid.Handle
	if runtime.GOOS != "windows" || !strings.HasPrefix(filepath.VolumeName(archiveFolder), "\\\\") {
		live, err = fileid.Open(ctx, fileid.Self, archiveFolder, fileid.Options{Links: fileid.FollowLocalLinks})
		if err != nil {
			return nil, errOllamaFixtureStage
		}
		defer live.Close()
		if !live.FileID().IsDir() || !separateOllamaFixtureFolders(held, live) {
			return nil, errOllamaFixtureStage
		}
	}

	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, errOllamaFixtureStage
	}
	defer root.Close()
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		return nil, errOllamaFixtureStage
	}
	if err := root.Mkdir(ollamaFixtureSource, 0700); err != nil {
		return nil, errOllamaFixtureStage
	}
	return bindOllamaFixtureChild(root, held, live)
}

func separateOllamaFixtureFolders(a, b fileid.Handle) bool {
	relation, err := a.Relate(b)
	if err != nil || relation.Kind != fileid.RelationOutside {
		return false
	}
	relation, err = b.Relate(a)
	return err == nil && relation.Kind == fileid.RelationOutside
}

func bindOllamaFixtureChild(root *os.Root, parent, archive fileid.Handle) (*os.Root, error) {
	options := fileid.Options{Links: fileid.RefuseLinks}
	child, err := parent.Beneath(ollamaFixtureSource, options)
	if err != nil {
		return nil, errOllamaFixtureStage
	}
	defer child.Close()
	relation, err := child.Relate(parent)
	if err != nil || relation.Kind != fileid.RelationInside || relation.Rel != ollamaFixtureSource ||
		archive.File() != nil && !separateOllamaFixtureFolders(child, archive) {
		return nil, errOllamaFixtureStage
	}
	expected, err := child.File().Stat()
	if err != nil || !expected.IsDir() {
		return nil, errOllamaFixtureStage
	}
	stage, err := root.OpenRoot(ollamaFixtureSource)
	if err != nil {
		return nil, errOllamaFixtureStage
	}
	actual, err := stage.Stat(".")
	if err != nil || !os.SameFile(expected, actual) {
		stage.Close()
		return nil, errOllamaFixtureStage
	}
	named, err := parent.Beneath(ollamaFixtureSource, options)
	if err != nil {
		stage.Close()
		return nil, errOllamaFixtureStage
	}
	defer named.Close()
	if !named.FileID().Equal(child.FileID()) {
		stage.Close()
		return nil, errOllamaFixtureStage
	}
	return stage, nil
}

func ollamaFixtureName(member archiveMember) string {
	if member.role == "manifest" {
		return filepath.FromSlash("manifests/registry.ollama.ai/library/qwen2.5/0.5b")
	}
	return filepath.Join("blobs", "sha256-"+strings.TrimPrefix(member.file.Digest, "sha256:"))
}

func stageOllamaFixtureMember(ctx context.Context, stage *os.Root, source string, member archiveMember) error {
	before, err := os.Lstat(source)
	if err != nil || !before.Mode().IsRegular() {
		return errOllamaFixtureStage
	}
	in, err := os.Open(source)
	if err != nil {
		return errOllamaFixtureStage
	}
	defer in.Close()
	if actual, err := in.Stat(); err != nil || !os.SameFile(before, actual) || actual.Size() != member.file.Size {
		return errOllamaFixtureStage
	}
	return writeOllamaFixtureMember(ctx, stage, in, member)
}

func writeOllamaFixtureMember(ctx context.Context, stage *os.Root, source io.Reader, member archiveMember) error {
	if ctx.Err() != nil || !digest.Valid(member.file.Digest) || member.file.Size <= 0 {
		return errOllamaFixtureStage
	}
	name := ollamaFixtureName(member)
	if err := stage.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return errOllamaFixtureStage
	}
	out, err := stage.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errOllamaFixtureStage
	}
	verified := false
	defer func() {
		if !verified {
			out.Close()
			stage.Remove(name)
		}
	}()
	hash := sha256.New()
	written, err := io.CopyN(io.MultiWriter(out, hash), source, member.file.Size)
	if err != nil || written != member.file.Size || digest.Hex(hash.Sum(nil)) != member.file.Digest {
		return errOllamaFixtureStage
	}
	var next [1]byte
	if n, err := io.ReadFull(source, next[:]); n != 0 || !errors.Is(err, io.EOF) {
		return errOllamaFixtureStage
	}
	if ctx.Err() != nil || out.Sync() != nil || out.Close() != nil {
		return errOllamaFixtureStage
	}
	verified = true
	return nil
}

func TestOllamaFixtureStageUsesExactNames(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage, err := openOllamaFixtureStage(t.Context(), archive, parent)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	body := []byte("sanitized staging fixture")
	hash := sha256.Sum256(body)
	member := archiveMember{role: "weights", file: download.Artifact{Digest: digest.Hex(hash[:]), Size: int64(len(body))}}
	if err := writeOllamaFixtureMember(t.Context(), stage, bytes.NewReader(body), member); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("blobs", "sha256-"+strings.TrimPrefix(member.file.Digest, "sha256:"))
	if info, err := stage.Lstat(path); err != nil || !info.Mode().IsRegular() || info.Size() != member.file.Size {
		t.Fatal("the verified member did not use its Ollama blob name")
	}
	member.role = "manifest"
	if err := writeOllamaFixtureMember(t.Context(), stage, bytes.NewReader(bytes.Repeat([]byte{0}, len(body))), member); err == nil {
		t.Fatal("wrong manifest bytes reached staging")
	}
	path = filepath.FromSlash("manifests/registry.ollama.ai/library/qwen2.5/0.5b")
	if _, err := stage.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the failed manifest is visible")
	}
	if err := writeOllamaFixtureMember(t.Context(), stage, bytes.NewReader(body), member); err != nil {
		t.Fatal(err)
	}
	if err := writeOllamaFixtureMember(t.Context(), stage, bytes.NewReader(body), member); err == nil {
		t.Fatal("a second manifest replaced the completed fixture")
	}
}

func TestOllamaFixtureStageRefusesArchiveAliases(t *testing.T) {
	area, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(area, "archive")
	nested := filepath.Join(archive, "candidate")
	parent := filepath.Join(area, "parent")
	for _, path := range []string{nested, parent} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(t *testing.T, name, target string) {
		t.Helper()
		var err error
		if runtime.GOOS == "windows" {
			err = placetest.Junction(name, target)
		} else {
			err = os.Symlink(target, name)
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(name) })
	}
	t.Run("staging-parent-alias", func(t *testing.T) {
		alias := filepath.Join(area, "parent-alias")
		link(t, alias, nested)
		stage, err := openOllamaFixtureStage(t.Context(), archive, alias)
		if stage != nil {
			stage.Close()
		}
		if !errors.Is(err, errOllamaFixtureStage) {
			t.Fatal("a staging alias into the archive was admitted")
		}
	})
	t.Run("configured-archive-alias", func(t *testing.T) {
		alias := filepath.Join(area, "archive-alias")
		link(t, alias, archive)
		stage, err := openOllamaFixtureStage(t.Context(), alias, nested)
		if stage != nil {
			stage.Close()
		}
		if !errors.Is(err, errOllamaFixtureStage) {
			t.Fatal("a physical descendant of the configured archive was admitted")
		}
	})
	t.Run("substituted-child", func(t *testing.T) {
		held, err := fileid.Open(t.Context(), fileid.Self, parent, fileid.Options{Links: fileid.RefuseLinks})
		if err != nil {
			t.Fatal(err)
		}
		defer held.Close()
		root, err := os.OpenRoot(parent)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		link(t, filepath.Join(parent, ollamaFixtureSource), nested)
		stage, err := bindOllamaFixtureChild(root, held, fileid.Handle{})
		if stage != nil {
			stage.Close()
		}
		if !errors.Is(err, errOllamaFixtureStage) {
			t.Fatal("a substituted fixture child was opened")
		}
	})
	entries, err := os.ReadDir(nested)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the disposable archive descendant was changed: %v, %v", entries, err)
	}
}
