//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	config "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstraction-download/go/archive"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"golang.org/x/sys/windows"
)

// J-NAS (owner, R30, 2026-11-11): a model served from the download
// archive took 33 s where copying the same file took 5 s.
//
// The journey names a fake archive folder as the download archive on the
// Panel's Settings row, the setting Setup keeps in the runtime's state. A
// download through OA (openabstractions download with its SHA-256) from a
// pinned public source is written back into the archive's sha256 folder. A fresh
// runtime requests the same SHA-256 and exact source, and serves it from the
// archive: the fresh runtime measures the archive as its only source, and
// the command takes at most twice a plain copy of the file.
func init() { registerTimed(46, "J-NAS", nasBudget, runNAS) }

// Use the measured SmolLM2 size and a revision-pinned public file. This
// exercises production egress and keeps the model well above the write-back floor.
const (
	nasFileBytes = 144_811_072
	nasFileName  = "SmolLM2-135M-Instruct-Q8_0.gguf"
	nasFileSHA   = "c4a3dd037301b6ecea31d6da37f5cd793ead920dd5ddfe6d589294628d6ce66a"
	nasSource    = "https://huggingface.co/unsloth/SmolLM2-135M-Instruct-GGUF/resolve/9e6855bc4be717fca1ef21360a1db4b29d5c559a/"
)

// Budget two runtime job results, two command outputs, the
// archive entry and the timed plain copy. Outputs can be hard links, but
// count them as full copies for filesystems that require copy-out. Allow
// additional space for the isolated state, logs and allocation overhead.
const nasFixtureWriteBytes = 6*nasFileBytes + (16 << 20)

var nasCheckWriteSpace = archive.CheckWriteSpace

func nasPreflight(work, archiveParent string) error {
	if archiveParent == "" {
		if err := nasCheckWriteSpace(work, nasFixtureWriteBytes); err != nil {
			return fmt.Errorf("J-NAS requires %d fixture bytes above the archive reserve on the work volume: %w", nasFixtureWriteBytes, err)
		}
		return nil
	}
	if !filepath.IsAbs(archiveParent) {
		return fmt.Errorf("J-NAS archive parent must be an absolute path")
	}
	info, err := os.Lstat(archiveParent)
	if err != nil {
		return fmt.Errorf("J-NAS archive parent: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("J-NAS archive parent must be an ordinary directory")
	}
	if err := nasCheckWriteSpace(archiveParent, nasFileBytes+(16<<20)); err != nil {
		return fmt.Errorf("J-NAS requires room for one archive copy on the selected volume: %w", err)
	}
	path, err := windows.UTF16PtrFromString(work)
	if err != nil {
		return err
	}
	var free uint64
	if err := windows.GetDiskFreeSpaceEx(path, &free, nil, nil); err != nil {
		return fmt.Errorf("J-NAS work volume free space: %w", err)
	}
	if free < nasFixtureWriteBytes-nasFileBytes {
		return fmt.Errorf("J-NAS requires %d free bytes on its work volume", nasFixtureWriteBytes-nasFileBytes)
	}
	return nil
}

// nasCommandFloor is the least the archive-served command is allowed: the
// command's own start, the job's admission and the archive's probe, which a
// plain copy of a file on a fast local disk does not pay. The command takes
// 2.2 s on an idle PC and 3.5 s on one that runs other builds; the fault it
// guards against cost 19-30 s, which stays far above the floor.
const nasCommandFloor = 10 * time.Second

func nasBudget(*options) time.Duration { return 4 * time.Minute }

func runNAS(ctx context.Context, e *env, o *options, r *result) {
	work := filepath.Join(e.work, "nas")
	archiveFolder := filepath.Join(work, "archive")
	if err := os.MkdirAll(work, 0o700); err != nil {
		r.check("work folder", false, "%v", err)
		return
	}
	var err error
	if o.nasArchiveParent == "" {
		err = os.Mkdir(archiveFolder, 0o700)
	} else {
		archiveFolder, err = os.MkdirTemp(o.nasArchiveParent, "oa-journey-nas-")
		if err == nil {
			// Clean this attempt's own leaf after stopping the archive writer.
			e.nasArchiveCleanup = archiveFolder
		}
	}
	if err != nil {
		r.check("archive folder", false, "%v", err)
		return
	}
	var settings map[string]any
	_, err = e.panel(ctx, "POST", "/settings/archive", map[string]any{"folder": archiveFolder}, &settings)
	if !r.check("the Settings row names the archive folder", err == nil && fmt.Sprint(settings["folder"]) == archiveFolder, "%v %v", settings, err) {
		return
	}
	setting := filepath.Join(e.state, "setup", "download-archive.json")
	_, err = os.Stat(setting)
	r.check("the setting is in the runtime's state", err == nil, "%s: %v", setting, err)
	// The folder is the config@2 setting download.archive_folder, read
	// through the runtime's config service (architect ruling 2026-11-23, B3).
	// The Panel answers with the generated config ReadResult.
	var raw json.RawMessage
	var typed config.ReadResult
	_, err = e.panel(ctx, "GET", "/settings/typed?action=read", nil, &raw)
	if err == nil {
		err = config.FromJSON(raw, &typed)
	}
	held := false
	for _, entry := range typed.Entries {
		held = held || entry.Key == "download.archive_folder" && entry.Value != nil && entry.Value.Text == archiveFolder
	}
	r.check("the archive folder is the download.archive_folder setting", err == nil && held, "%+v %v", typed.Entries, err)

	download := func(runtime *env, name string) (time.Duration, string, error) {
		out := filepath.Join(work, name)
		_ = os.MkdirAll(out, 0o700)
		at := time.Now()
		text, err := runtime.cli(ctx, "download", nasSource+nasFileName, "--sha256", nasFileSHA, "--size", strconv.Itoa(nasFileBytes), "--out", out,
			"--key", "j-nas-"+name+"-"+newID()[:8], "--timeout", "3m", "--quiet")
		took := time.Since(at)
		if err == nil {
			if got, herr := hashFile(filepath.Join(out, nasFileName)); herr != nil || got != nasFileSHA {
				err = fmt.Errorf("result %s: %v sha256 %s", filepath.Join(out, nasFileName), herr, got)
			}
		}
		return took, strings.TrimSpace(text), err
	}

	// The runtime owns the transfer and the archive's write-back; the
	// command copies the result out. Before the R31 fix one copy-out call of
	// a file this size outlasted the command's 30 s call budget.
	took, text, err := download(e, "first")
	if !r.check("the first download's command completes with the file", err == nil, "%.1fs: %v %s", took.Seconds(), err, clip(text, 300)) {
		return
	}
	entry := filepath.Join(archiveFolder, "sha256", nasFileSHA)
	kept := false
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline) && ctx.Err() == nil; time.Sleep(500 * time.Millisecond) {
		if info, err := os.Stat(entry); err == nil && info.Size() == nasFileBytes {
			kept = true
			break
		}
	}
	r.check("the first download is copied into the archive's sha256 folder", kept, "%s", entry)
	if !kept {
		return
	}
	if digest, err := hashFile(entry); !r.check("the archive file has the pinned digest", err == nil && digest == nasFileSHA, "%s: %v", digest, err) {
		return
	}
	plain, err := plainCopy(entry, filepath.Join(work, "plain-copy.bin"))
	if !r.check("a plain copy of the archive file", err == nil, "%v", err) {
		return
	}
	// Give the new runtime the fixture's saved archive setting before startup.
	// It has no job cache and never starts with an empty archive setting.
	// Keep the exact source so it meets the archive's locator provenance.
	readerWork := filepath.Join(work, "archive-reader")
	readerState := filepath.Join(readerWork, "state")
	if err := os.MkdirAll(readerState, 0o700); !r.check("fresh runtime evidence folder", err == nil, "%v", err) {
		return
	}
	if err := privatedir.Tighten(readerState); !r.check("fresh runtime state is private", err == nil, "%v", err) {
		return
	}
	readerConfig := filepath.Join(readerState, "config")
	if err := os.Mkdir(readerConfig, 0o700); !r.check("fresh runtime configuration folder", err == nil, "%v", err) {
		return
	}
	err = copyFile(filepath.Join(e.state, "config", "config.json"), filepath.Join(readerConfig, "config.json"))
	if !r.check("only the fixture's saved settings carry forward", err == nil, "%v", err) {
		return
	}
	reader, err := startEnv(ctx, o.bin, o.runtimeTools, readerWork, "", e.logf, nil)
	if !r.check("the second download uses fresh runtime state", err == nil, "%v", err) {
		return
	}
	defer reader.close()
	reader.startAnswerer(o.answerDelay)
	settings = nil
	_, err = reader.panel(ctx, "GET", "/settings/archive", nil, &settings)
	if !r.check("the fresh runtime uses the same archive", err == nil && fmt.Sprint(settings["folder"]) == archiveFolder, "%v %v", settings, err) {
		return
	}
	took, text, err = download(reader, "second")
	sources, sourceErr := os.ReadFile(filepath.Join(reader.state, "download-sources.json"))
	r.check("the fresh runtime measured only the archive source", sourceErr == nil && onlyArchiveSource(sources), "%v: %s", sourceErr, clip(string(sources), 600))
	r.check("the second download's command completes with the file", err == nil, "%.1fs: %v %s", took.Seconds(), err, clip(text, 300))
	bound := max(2*plain, nasCommandFloor)
	r.check("the archive-served download takes at most twice a plain copy", err == nil && took <= bound,
		"%.2fs; plain copy %.2fs; bound %.2fs (twice the copy, at least %s)", took.Seconds(), plain.Seconds(), bound.Seconds(), nasCommandFloor)
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, 1<<20)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// plainCopy copies from to to with its SHA-256 computed on the way, as the
// archive's fill does, and returns the time it took.
func plainCopy(from, to string) (time.Duration, error) {
	at := time.Now()
	in, err := os.Open(from)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return 0, err
	}
	h := sha256.New()
	_, err = io.CopyBuffer(io.MultiWriter(out, h), in, make([]byte, 1<<20))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	took := time.Since(at)
	_ = os.Remove(to)
	return took, err
}

func onlyArchiveSource(raw []byte) bool {
	var measured struct {
		Version int
		Sources []struct {
			Source   string
			Rate     float64
			Failures int
		}
	}
	return json.Unmarshal(raw, &measured) == nil && measured.Version == 1 && len(measured.Sources) == 1 &&
		measured.Sources[0].Source == "archive" && measured.Sources[0].Rate > 0 && measured.Sources[0].Failures == 0
}
