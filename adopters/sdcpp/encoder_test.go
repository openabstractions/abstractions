package sdcpp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// fakeServer builds testdata/fakesdcli as the sd-cli beside a stand-in
// sd-server and returns that sd-server's path.
func fakeServer(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("the conversion runs supervised on Windows")
	}
	dir := t.TempDir()
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-o", filepath.Join(dir, sdCLIName()), "./testdata/fakesdcli").CombinedOutput(); err != nil {
		t.Fatalf("build fakesdcli: %v\n%s", err, out)
	}
	return filepath.Join(dir, "sd-server.exe")
}

func pinOf(name string, data []byte) reviewed.VideoModelFile {
	sum := sha256.Sum256(data)
	return reviewed.VideoModelFile{Name: name, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

// The provider converts the downloaded encoder once with its own sd-cli,
// in its own state folder; a second start reads the copy, a copy already
// placed is taken over where it lies, and no file is removed.
func TestEncoderCopyIsMadeOnceAndTakenOver(t *testing.T) {
	server := fakeServer(t)
	data := []byte("bf16 encoder weights")
	models := t.TempDir()
	source := filepath.Join(models, "encoder-bf16.safetensors")
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	c := encoderCopy{from: pinOf("encoder-bf16.safetensors", data), to: pinOf("encoder-Q8_0.gguf", bytes.ToUpper(data)), convert: sdCLIConvert(server)}
	state := t.TempDir()
	got, err := c.ensure(t.Context(), state, filepath.Join(models, c.to.Name), source)
	if err != nil || got != filepath.Join(encoderFolder(state), c.to.Name) {
		t.Fatalf("first start: %q %v", got, err)
	}
	ran := filepath.Join(encoderFolder(state), "args.txt")
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("sd-cli did not convert: %v", err)
	}
	if err := os.Rename(ran, ran+".first"); err != nil {
		t.Fatal(err)
	}
	if again, err := c.ensure(t.Context(), state, "", source); err != nil || again != got {
		t.Fatalf("second start: %q %v", again, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the second start converted again")
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("the downloaded file is gone: %v", err)
	}

	placed := filepath.Join(models, c.to.Name)
	if err := os.WriteFile(placed, bytes.ToUpper(data), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := t.TempDir()
	if took, err := c.ensure(t.Context(), fresh, placed, ""); err != nil || took != placed {
		t.Fatalf("takeover: %q %v", took, err)
	}
	if _, err := os.Stat(filepath.Join(encoderFolder(fresh), "args.txt")); err == nil {
		t.Fatal("a placed copy was converted again")
	}
	if _, err := c.ensure(t.Context(), t.TempDir(), "", ""); err == nil {
		t.Fatal("a copy with no downloaded file was reported ready")
	}
}

// A stopped conversion's partial file goes at once; at a later start the
// provider removes its own old partial file and old work folders, and only
// those: a finished copy, a fresh work folder, other names and what a link
// points at stay.
func TestEncoderLeftoversAreRemovedAndNothingElse(t *testing.T) {
	data := []byte("bf16 encoder weights")
	models := t.TempDir()
	source := filepath.Join(models, "encoder-bf16.safetensors")
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	folder := encoderFolder(state)
	stopped := encoderCopy{from: pinOf("encoder-bf16.safetensors", data), to: pinOf("encoder-Q8_0.gguf", bytes.ToUpper(data)),
		convert: func(_ context.Context, _, output, _ string) error {
			if err := os.WriteFile(output, []byte("half"), 0o600); err != nil {
				return err
			}
			return errors.New("stopped")
		}}
	if _, err := stopped.ensure(t.Context(), state, filepath.Join(models, stopped.to.Name), source); err == nil {
		t.Fatal("a stopped conversion was reported ready")
	}
	partial := filepath.Join(folder, stopped.to.Name+".partial")
	if _, err := os.Lstat(partial); err == nil {
		t.Fatal("the stopped conversion's partial file stays")
	}

	old := time.Now().Add(-2 * staleLeftover)
	write := func(path string, aged bool) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if aged {
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	age := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	write(partial, true)
	write(filepath.Join(models, ".oa-convert-123", "encoder-bf16.safetensors"), false)
	age(filepath.Join(models, ".oa-convert-123"))
	write(filepath.Join(folder, ".oa-convert-77", "x.partial"), false)
	age(filepath.Join(folder, ".oa-convert-77"))
	gone := []string{partial, filepath.Join(models, ".oa-convert-123"), filepath.Join(folder, ".oa-convert-77")}

	finished := filepath.Join(folder, "other-Q8_0.gguf")
	write(finished, true)
	write(filepath.Join(models, "encoder-Q8_0.gguf.partial"), true)
	write(filepath.Join(models, ".oa-convert-12x"), true)
	write(filepath.Join(models, ".oa-convert-"), true)
	write(filepath.Join(models, ".oa-convert-999", "f"), false)
	write(filepath.Join(models, "sub", ".oa-convert-5", "f"), false)
	age(filepath.Join(models, "sub", ".oa-convert-5"))
	stay := []string{source, finished, filepath.Join(models, "encoder-Q8_0.gguf.partial"), filepath.Join(models, ".oa-convert-12x"),
		filepath.Join(models, ".oa-convert-"), filepath.Join(models, ".oa-convert-999", "f"), filepath.Join(models, "sub", ".oa-convert-5", "f")}

	target := filepath.Join(t.TempDir(), "kept")
	write(filepath.Join(target, "model.gguf"), false)
	work := filepath.Join(models, ".oa-convert-456")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(work, "link")); err != nil {
		t.Logf("no link made (%v); the link case is not run", err)
	}
	age(work)
	gone = append(gone, work)
	stay = append(stay, filepath.Join(target, "model.gguf"))

	c := encoderCopy{from: stopped.from, to: stopped.to, convert: func(_ context.Context, _, output, _ string) error {
		return os.WriteFile(output, bytes.ToUpper(data), 0o600)
	}}
	got, err := c.ensure(t.Context(), state, filepath.Join(models, c.to.Name), source)
	if err != nil || got != filepath.Join(folder, c.to.Name) {
		t.Fatalf("start: %q %v", got, err)
	}
	for _, path := range gone {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("the leftover %s stays", path)
		}
	}
	for _, path := range append(stay, got) {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
}
