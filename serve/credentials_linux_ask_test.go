package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
)

type scriptedTerminal struct {
	io.Reader
	asked strings.Builder
}

func (t *scriptedTerminal) Write(p []byte) (int, error) { return t.asked.Write(p) }
func (t *scriptedTerminal) Close() error                { return nil }

// On Linux, a key write the runtime refuses with no_secure_store, because the
// runtime has no session bus, and with no store choice asks
// in the command's own terminal. A yes records the file store as
// "credentials backend file" does and the write is made again; a no records
// nothing. A recorded choice asks nothing, and without a terminal the refusal
// names the command.
func TestTheCommandLineAsksBeforeTheFileStore(t *testing.T) {
	savedGOOS, savedTerminal := credentialsBackendGOOS, openOwnTerminal
	t.Cleanup(func() {
		credentialsBackendGOOS, openOwnTerminal = savedGOOS, savedTerminal
	})
	credentialsBackendGOOS = "linux"
	marker := func(state string) string { return credentials.LinuxStoreMarker(filepath.Join(state, "credentials")) }

	declined := privateTestState(t)
	openOwnTerminal = func() (io.ReadWriteCloser, error) { return &scriptedTerminal{Reader: strings.NewReader("n\n")}, nil }
	if chosen, _ := chooseLinuxFileStore(io.Discard, io.Discard, "no_secure_store", "", declined); chosen {
		t.Fatal("a no chose the file store")
	}
	if _, err := os.Lstat(marker(declined)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a no recorded a choice", err)
	}

	state := privateTestState(t)
	terminal := &scriptedTerminal{Reader: strings.NewReader("y\n")}
	openOwnTerminal = func() (io.ReadWriteCloser, error) { return terminal, nil }
	if chosen, _ := chooseLinuxFileStore(io.Discard, io.Discard, "no_secure_store", "", state); !chosen {
		t.Fatal("a yes did not choose the file store")
	}
	if !strings.Contains(terminal.asked.String(), credentials.LinuxFileStoreQuestion) {
		t.Fatalf("asked %q", terminal.asked.String())
	}
	if data, err := os.ReadFile(marker(state)); err != nil || string(data) != credentials.StoreFile+"\n" {
		t.Fatalf("marker %q, %v", data, err)
	}
	openOwnTerminal = func() (io.ReadWriteCloser, error) { t.Fatal("a recorded choice asked again"); return nil, nil }
	if chosen, _ := chooseLinuxFileStore(io.Discard, io.Discard, "no_secure_store", "", state); chosen {
		t.Fatal("a recorded choice was asked again")
	}

	silent := privateTestState(t)
	openOwnTerminal = func() (io.ReadWriteCloser, error) { return nil, errors.New("no terminal") }
	if chosen, reason := chooseLinuxFileStore(io.Discard, io.Discard, "no_secure_store", "", silent); chosen || reason != linuxFileStoreCommand {
		t.Fatal(chosen, reason)
	}
}

// A runtime that has a session bus answers unavailable while its Secret
// Service restarts or is locked, whatever the command's own environment
// holds: the command asks nothing and its refusal says to try again.
func TestTheCommandLineAsksOnlyWhenTheRuntimeHasNoBus(t *testing.T) {
	savedGOOS, savedTerminal := credentialsBackendGOOS, openOwnTerminal
	t.Cleanup(func() { credentialsBackendGOOS, openOwnTerminal = savedGOOS, savedTerminal })
	credentialsBackendGOOS = "linux"
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	openOwnTerminal = func() (io.ReadWriteCloser, error) { t.Fatal("the command asked"); return nil, nil }
	state := privateTestState(t)
	chosen, reason := chooseLinuxFileStore(io.Discard, io.Discard, "unavailable", "", state)
	if chosen || reason != storeRetryReason {
		t.Fatal(chosen, reason)
	}
	if _, err := os.Lstat(credentials.LinuxStoreMarker(filepath.Join(state, "credentials"))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a choice was recorded", err)
	}
}
