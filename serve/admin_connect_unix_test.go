//go:build linux || darwin

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"golang.org/x/sys/unix"
)

func TestAdminConnectNeedsAnAdministratorFolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the folder must be root's: run as root")
	}
	folder, err := os.MkdirTemp("/var/lib", "oa-admin-connect-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	program, err := filepath.EvalSymlinks("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(folder, "check.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(entry, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"format":1,"program":"` + program + `"}`)
	prior := adminConnectFolder
	adminConnectFolder = func() string { return folder }
	t.Cleanup(func() { adminConnectFolder = prior })
	ctx := t.Context()
	d := &applicationDirectory{dir: t.TempDir()}
	found := func() bool { _, ok := d.adminConnectFor(ctx, program); return ok }

	if !found() {
		t.Fatal("an entry in a root-only folder naming a root-only program connects nothing")
	}
	if _, ok := d.adminConnectFor(ctx, "/home/someone/true"); ok {
		t.Fatal("the entry connected another program")
	}
	if err := os.Chmod(folder, 0o777); err != nil {
		t.Fatal(err)
	}
	if found() {
		t.Fatal("a folder every account can write connected its entry")
	}
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(entry, 0o666); err != nil {
		t.Fatal(err)
	}
	if found() {
		t.Fatal("an entry every account can write connected its program")
	}
	if err := os.Chmod(entry, 0o644); err != nil {
		t.Fatal(err)
	}
	marked := withAdminConnectPath(ctx, nil)
	if !d.adminConnectAnswer(marked, program) {
		t.Fatal("the entry did not answer the name question")
	}
	if d.adminConnectAnswer(marked, program) {
		t.Fatal("the entry answered the name question a second time, past the person's Remove")
	}
	// The person's removal sticks for an entry whose program no longer
	// stands, and an unreadable record keeps every entry unused.
	gone := filepath.Join(folder, "gone.json")
	if err := os.WriteFile(gone, []byte(`{"format":1,"program":"/home/nobody/app"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := d.declineAdminConnect(context.WithoutCancel(ctx), "/home/nobody/app"); err != nil {
		t.Fatal(err)
	}
	goneEntry, err := readAdminConnectEntry(gone, folder, trustedpath.MachineOwners(), false)
	if err != nil {
		t.Fatal(err)
	}
	if declined, err := d.adminConnectRecorded(ctx, adminConnectDeclinedFile, goneEntry.Digest); err != nil || !declined {
		t.Fatalf("the removal of an app whose program fails the check was not recorded: %v %v", declined, err)
	}
	declined := filepath.Join(d.dir, adminConnectDeclinedFile)
	saved, err := os.ReadFile(declined)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(declined, []byte("not a list"), 0o600); err != nil {
		t.Fatal(err)
	}
	if found() {
		t.Fatal("an unreadable removal record let an entry connect")
	}
	if err := os.WriteFile(declined, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	// A removal whose record cannot be written fails, so the removal waits.
	broken := &applicationDirectory{dir: entry}
	if err := broken.declineAdminConnect(context.WithoutCancel(ctx), program); err == nil {
		t.Fatal("a removal whose record could not be written went ahead")
	}
	// A pipe in the folder is skipped without blocking the read.
	if err := unix.Mkfifo(filepath.Join(folder, "pipe.json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !found() {
		t.Fatal("a pipe in the folder stopped the entries from being read")
	}
	if err := d.declineAdminConnect(context.WithoutCancel(ctx), program); err != nil {
		t.Fatal(err)
	}
	if found() {
		t.Fatal("the entry of a removed app connected it again")
	}
	write(`{"format":1,"program":"` + program + `" }`)
	if !found() {
		t.Fatal("a changed entry stayed unused after a removal")
	}
}
