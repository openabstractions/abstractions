package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestUpgradeProgramImageHoldsItsExactBytes(t *testing.T) {
	tools := t.TempDir()
	const name = "openabstractions.exe"
	path := filepath.Join(tools, name)
	body := []byte("old program fixture")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	folder, release, err := oasetup.HoldUpgradeDirectory(tools)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	held, first, err := oasetup.OpenUpgradeProgramImage(folder, name, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if first.Digest != fmt.Sprintf("sha256:%x", sha256.Sum256(body)) || first.Key == "" {
		t.Fatalf("read the wrong program occurrence: %+v", first)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatalf("proof obstructed ordinary read: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(path, os.O_WRONLY, 0)
	if writer != nil {
		_ = writer.Close()
	}
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("held program admitted write access: %v", err)
	}
	repeated, err := oasetup.ReadUpgradeProgramImage(held, "user")
	if err != nil || repeated != first {
		t.Fatalf("re-read exact held program: %+v, %v", repeated, err)
	}
}

func TestUpgradeProgramImageRefusesHardLinks(t *testing.T) {
	tools := t.TempDir()
	const name = "openabstractions.exe"
	path := filepath.Join(tools, name)
	if err := os.WriteFile(path, []byte("old program fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path, filepath.Join(tools, "second-name.exe")); err != nil {
		t.Fatal(err)
	}
	folder, release, err := oasetup.HoldUpgradeDirectory(tools)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if held, _, err := oasetup.OpenUpgradeProgramImage(folder, name, "user", true); err == nil {
		_ = held.Close()
		t.Fatal("accepted a program with two names")
	}
}
