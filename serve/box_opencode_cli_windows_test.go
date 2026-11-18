//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// checkOpenCodeBoxProgramPin holds OpenCode's declared box program the way a
// box launch does, under a fixture local data folder. An unsigned file and a
// tampered copy of the signed CLI at the declared path are refused, and so
// is another publisher's intact signed program. The pinned signed CLI,
// named by OA_OPENCODE_CLI, is held with its publisher.
func checkOpenCodeBoxProgramPin(t *testing.T, box *registrationwire.BoxDeclaration) {
	t.Helper()
	if box == nil || box.Host == nil || box.Host.Program != "OpenAbstractions/integrations/opencode/cli/opencode.exe" ||
		box.Host.Signer != "authenticode-dn-sha256:3274e033ec485fa437c2dd32dece1ff2e0239de186821285781ddc0f748ba7c8" {
		t.Fatalf("the kept box declares the program %+v", box)
	}
	place := func(data []byte, link string) string {
		local := t.TempDir()
		target := filepath.Join(local, filepath.FromSlash(box.Host.Program))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		var err error
		if link != "" {
			err = os.Link(link, target)
		} else {
			err = os.WriteFile(target, data, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		return local
	}
	if held, _, err := holdDeclaredBoxHostUnder(t.Context(), box.Host, place([]byte("MZ unsigned"), "")); err == nil || held != nil {
		t.Fatal("an unsigned file at the declared path was held as the box program")
	}
	other, _, _ := signedRuntimeImageFixture(t)
	if held, _, err := holdDeclaredBoxHostUnder(t.Context(), box.Host, place(nil, other)); err == nil || held != nil {
		t.Fatal("another publisher's intact signed program at the declared path was held as the box program")
	}
	cli := os.Getenv("OA_OPENCODE_CLI")
	if cli == "" {
		cli = other
		t.Log("OA_OPENCODE_CLI is unset; the tampered case uses another publisher's signed image")
	}
	data, err := os.ReadFile(cli)
	if err != nil {
		t.Fatal(err)
	}
	tampered := append([]byte(nil), data...)
	tampered[len(tampered)/2] ^= 0xff
	if held, _, err := holdDeclaredBoxHostUnder(t.Context(), box.Host, place(tampered, "")); err == nil || held != nil {
		t.Fatal("a tampered CLI at the declared path was held as the box program")
	}
	if os.Getenv("OA_OPENCODE_CLI") == "" {
		return
	}
	held, source, err := holdDeclaredBoxHostUnder(t.Context(), box.Host, place(nil, cli))
	if err != nil {
		t.Fatalf("the pinned signed CLI was refused: %v", err)
	}
	defer held.Close()
	if !source.signed() {
		t.Fatalf("the held CLI source %+v", source)
	}
}
