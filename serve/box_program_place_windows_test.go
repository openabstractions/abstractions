//go:build windows

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// Turning a box on places its declared program from the declared archive
// once, records the digest, and takes no download while the record matches.
func TestBoxProgramPlacedFromDeclaredDownload(t *testing.T) {
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	w, err := z.Create("tool.exe")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("program bytes"))
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive.Bytes())
	declaration := &registrationwire.BoxDeclaration{
		Host:         &registrationwire.AgentHost{Program: "OpenAbstractions/integrations/tool/cli/tool.exe", Signer: "authenticode-dn-sha256:" + hex.EncodeToString(sum[:])},
		HostDownload: &registrationwire.ProgramDownload{URL: "https://example.com/tool.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(archive.Len()), Member: "tool.exe"},
	}
	fetches := 0
	fetch := func(_ context.Context, _ *registrationwire.ProgramDownload, dest string) error {
		fetches++
		return os.WriteFile(dest, archive.Bytes(), 0o600)
	}
	local := t.TempDir()
	for range 2 {
		if _, err := placeDeclaredBoxProgram(t.Context(), declaration, local, fetch); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(filepath.Join(local, "OpenAbstractions", "integrations", "tool", "cli", "tool.exe"))
	if err != nil || string(got) != "program bytes" || fetches != 1 {
		t.Fatalf("program %q, err %v, fetches %d", got, err, fetches)
	}
	member := sha256.Sum256([]byte("program bytes"))
	record, _ := os.ReadFile(filepath.Join(local, "OpenAbstractions", "integrations", "tool", "cli", "tool.exe.placed.json"))
	if !bytes.Contains(record, []byte(`"program_sha256":"`+hex.EncodeToString(member[:])+`"`)) {
		t.Fatalf("record %s", record)
	}
	declaration.HostDownload.Member = "other.exe"
	declaration.HostDownload.SHA256 = hex.EncodeToString(make([]byte, 32))
	if placed, err := placeDeclaredBoxProgram(t.Context(), declaration, local, fetch); err == nil || placed {
		t.Fatalf("a file of another digest was placed: %v", err)
	}
}

// A start that ends with a context error leaves the placed program and its
// record; only the signer's refusal in a live start places it again.
func TestBoxProgramStaysAfterCancelledHold(t *testing.T) {
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	w, _ := z.Create("tool.exe")
	w.Write([]byte("program bytes"))
	z.Close()
	sum := sha256.Sum256(archive.Bytes())
	declaration := &registrationwire.BoxDeclaration{
		Host:         &registrationwire.AgentHost{Program: "OpenAbstractions/integrations/tool/cli/tool.exe", Signer: "authenticode-dn-sha256:" + hex.EncodeToString(sum[:])},
		HostDownload: &registrationwire.ProgramDownload{URL: "https://example.com/tool.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(archive.Len()), Member: "tool.exe"},
	}
	fetches := 0
	fetch := func(_ context.Context, _ *registrationwire.ProgramDownload, dest string) error {
		fetches++
		return os.WriteFile(dest, archive.Bytes(), 0o600)
	}
	local := t.TempDir()
	if _, err := placeDeclaredBoxProgram(t.Context(), declaration, local, fetch); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	hold := func(ctx context.Context, _ *registrationwire.AgentHost, _ string) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
		return nil, applicationV3Source{}, errors.Join(ctx.Err(), errDeclaredHostSigner)
	}
	if _, _, err := holdPlacingUnder(ctx, declaration, local, fetch, hold); err == nil {
		t.Fatal("the cancelled hold succeeded")
	}
	program := filepath.Join(local, "OpenAbstractions", "integrations", "tool", "cli", "tool.exe")
	for _, name := range []string{program, program + ".placed.json"} {
		if _, err := os.Stat(name); err != nil {
			t.Fatalf("%s left: %v", name, err)
		}
	}
	if fetches != 1 {
		t.Fatalf("fetches %d", fetches)
	}
}
