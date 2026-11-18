package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	jobapi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// engineTransfer is a download service that either serves body for every
// download or answers that the release has not published it.
type engineTransfer struct {
	setup.Transfer
	body     []byte
	asked    *[]string
	refusing bool
}

func (t engineTransfer) Reserve(_ context.Context, p setup.PinnedDownload, key string) (setup.WorkIdentity, error) {
	*t.asked = append(*t.asked, p.URL)
	if t.refusing {
		return setup.WorkIdentity{}, setup.ErrNotPublished
	}
	return setup.WorkIdentity{Key: key}, nil
}

func (engineTransfer) Observe(context.Context, setup.WorkIdentity) (setup.TransferObservation, error) {
	return setup.TransferObservation{State: jobapi.WorkStateComplete.String()}, nil
}

func (engineTransfer) Copy(context.Context, setup.WorkIdentity, io.Writer) (int64, error) {
	return 0, errors.New("no copy")
}

func (t engineTransfer) Link(_ context.Context, _ setup.WorkIdentity, dest string) (jobapi.LinkOutcome, error) {
	return jobapi.LinkOutcomeLinked, os.WriteFile(dest, t.body, 0o600)
}

// The chat engine stages from the local copy of OpenAbstractions for
// llama.cpp when it matches the pin, and asks the download service for
// nothing. A tampered copy is skipped and the catalogue's address serves the
// archive. When neither has it, the step stops with the sentence that names
// the package and its size; once the package is placed, the next try uses it.
func TestEngineInstallUsesLocalCopy(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("the chat engine package is built for Windows x64")
	}
	compiled, ok := modelhost.PinnedEngine("windows", "amd64")
	if !ok {
		t.Fatal("no llama.cpp pin for windows/amd64")
	}
	body := []byte("the reduced bundle")
	sum := sha256.Sum256(body)
	pin := modelHostPin{Release: compiled.Release,
		Bundle: modelHostBundlePin{Name: compiled.Bundle.Name, Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:])}}
	pkg, ok := setup.CatalogEnginePackage(modelhost.ChatPackage, pin.Bundle.Name)
	if !ok {
		t.Fatalf("the engine catalogue lists no %s %s", modelhost.ChatPackage, pin.Bundle.Name)
	}
	base := t.TempDir()
	tools := filepath.Join(base, "tools")
	programs := modelHostPrograms{ModelHost: filepath.Join(tools, "modelhostd.exe")}
	home := setup.Home{Config: filepath.Join(base, "config"), Data: filepath.Join(base, "data")}
	local := modelHostBundledArchivePath(programs, pin)
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	var asked []string
	previous := modelHostEngineTransfer
	t.Cleanup(func() { modelHostEngineTransfer = previous })
	transfer := engineTransfer{body: body, asked: &asked}
	modelHostEngineTransfer = func() setup.Transfer { return transfer }
	p := &servicePanel{}
	ctx := t.Context()

	if err := os.WriteFile(local, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := p.modelHostEngineArchive(ctx, home, programs, pin); err != nil || got != local || len(asked) != 0 {
		t.Fatalf("local copy: %q, %v, downloads %v; want %q and no download", got, err, asked, local)
	}

	if err := os.WriteFile(local, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := p.modelHostEngineArchive(ctx, home, programs, pin)
	if err != nil || got != modelHostEngineDownloadPath(home, pin) || len(asked) != 1 || asked[0] != pkg.Download.URL {
		t.Fatalf("tampered copy: %q, %v, downloads %v; want the catalogue's %s", got, err, asked, pkg.Download.URL)
	}

	if err := os.Remove(local); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(got); err != nil {
		t.Fatal(err)
	}
	transfer.refusing = true
	modelHostEngineTransfer = func() setup.Transfer { return transfer }
	_, err = p.modelHostEngineArchive(ctx, home, programs, pin)
	var missing *setup.EngineMissing
	want := "Chat needs " + pkg.Title + " (" + appsBytes(pkg.Download.Bytes) + "), and it could not be downloaded."
	if !errors.As(err, &missing) || missing.Sentence != want {
		t.Fatalf("missing package: %v; want the sentence %q", err, want)
	}
	if pkg.Title != "OpenAbstractions for llama.cpp" || !strings.HasSuffix(want, "(75 MB), and it could not be downloaded.") {
		t.Fatalf("the sentence reads %q", want)
	}

	if err := os.WriteFile(local, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := p.modelHostEngineArchive(ctx, home, programs, pin); err != nil || got != local {
		t.Fatalf("try again with the package placed: %q, %v; want %q", got, err, local)
	}
}
