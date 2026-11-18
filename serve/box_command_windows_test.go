//go:build windows

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// TestRunBoxesAndKeepsGrants runs the real command path: 'run' starts a
// program in its box, which changes its workspace; 'box grant' gives the
// box a folder while it is not running; the next 'run' reads it, and every
// access list is as it was after each run (KIT-B1, KIT-B3, KIT-B4).
func TestRunBoxesAndKeepsGrants(t *testing.T) {
	base := t.TempDir()
	state, workspace, other := filepath.Join(base, "state"), filepath.Join(base, "ws"), filepath.Join(base, "other")
	for _, dir := range []string{state, workspace, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(other, "note.txt"), []byte("given"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	b, err := box.Locate(filepath.Join(state, "boxes"), "box-test", workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(b.Profile); err != nil {
			t.Error(err)
		}
	})
	run := func(script string) string {
		t.Helper()
		var out, diag bytes.Buffer
		err := runCommand([]string{"box-test", workspace, "--program", cmd, "--state-dir", state, "--", "/c", script}, &out, &diag)
		if err != nil {
			t.Fatalf("run %q: %v\n%s", script, err, diag.String())
		}
		return diag.String()
	}
	// Each script keeps cmd's own errors in a file of the workspace. Some
	// Windows versions refuse a boxed program the NUL device, and a script
	// that redirects there then never runs its read.
	diag := run(`echo boxed> made.txt & type ..\other\note.txt > copy.txt 2> refused.txt & exit /b 0`)
	if !strings.Contains(diag, b.Subject) {
		t.Fatalf("run did not name the box subject %s: %s", b.Subject, diag)
	}
	if data, err := os.ReadFile(filepath.Join(workspace, "made.txt")); err != nil || !strings.HasPrefix(string(data), "boxed") {
		t.Fatalf("the boxed program did not change its workspace: %q %v", data, err)
	}
	if data, _ := os.ReadFile(filepath.Join(workspace, "copy.txt")); len(bytes.TrimSpace(data)) != 0 {
		t.Fatalf("the box read a folder nobody gave it: %q", data)
	}
	if refused, err := os.ReadFile(filepath.Join(workspace, "refused.txt")); err != nil || len(bytes.TrimSpace(refused)) == 0 {
		t.Fatalf("the read of a folder nobody gave was not refused, or never ran: %q %v", refused, err)
	}
	run(`(echo nul opens) > nul && echo open> nul-device.txt & exit /b 0`)
	_, noNul := os.Stat(filepath.Join(workspace, "nul-device.txt"))
	t.Logf("a boxed program can open the NUL device: %v", noNul == nil)
	var out, errs bytes.Buffer
	if err := boxCommand([]string{"grant", "box-test", other, "--workspace", workspace, "--read", "--state-dir", state}, &out, &errs); err != nil {
		t.Fatalf("box grant: %v %s", err, errs.String())
	}
	second := run(`type ..\other\note.txt > copy.txt 2> why.txt & exit /b 0`)
	if data, err := os.ReadFile(filepath.Join(workspace, "copy.txt")); err != nil || strings.TrimSpace(string(data)) != "given" {
		why, _ := os.ReadFile(filepath.Join(workspace, "why.txt"))
		t.Fatalf("the kept grant did not reach the next run: %q %v; the program said %q\n%s", data, err, why, second)
	}
	sid, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{workspace, other} {
		if holders, err := sandbox.Holders(folder, sid); err != nil || len(holders) != 0 {
			t.Fatalf("%s still names the box after the run: %v %v", folder, holders, err)
		}
	}
	// cmd.exe reads its /c script unquoted: the script names the sibling
	// folder relatively, with no space in it.
	// A folder holding the runtime's state is never given.
	if err := boxCommand([]string{"grant", "box-test", base, "--workspace", workspace, "--state-dir", state}, &out, &errs); err == nil {
		t.Fatal("a folder holding the runtime state was given to a box")
	}
	if !identity.ValidBoxSubject(b.Subject) {
		t.Fatalf("subject %s", b.Subject)
	}
}

// TestBoxedPeerIsNeverThePanel: a real process inside a box that connects to
// an OA pipe is a boxed peer, which the Panel and presenter checks refuse; a
// process outside every box is not (identity ID-O1, KIT-B1).
func TestBoxedPeerIsNeverThePanel(t *testing.T) {
	base := t.TempDir()
	state, workspace := filepath.Join(base, "state"), filepath.Join(base, "ws")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	b, err := box.Locate(filepath.Join(state, "boxes"), "box-test", workspace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sandbox.DeleteProfile(b.Profile); err != nil {
			t.Error(err)
		}
	})
	sid, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		t.Fatal(err)
	}
	pipe := fmt.Sprintf(`\\.\pipe\oa-boxed-peer-%d`, os.Getpid())
	ln, err := listen.ListenAdmitting(pipe, sid)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	peers := make(chan *identity.Peer, 2)
	go func() {
		for i := 0; i < 2; i++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if _, err := bufio.NewReader(c).ReadString('\n'); err == nil {
				if bound, err := c.Bind(); err == nil {
					if p, err := bound.Peer(); err == nil {
						peers <- p
					}
					bound.Close()
				}
			}
			c.Close()
		}
	}()
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	var out, diag bytes.Buffer
	if err := runCommand([]string{"box-test", workspace, "--program", cmd, "--state-dir", state, "--", "/c", "echo boxed> " + pipe}, &out, &diag); err != nil {
		t.Fatalf("run: %v\n%s", err, diag.String())
	}
	select {
	case p := <-peers:
		if !boxedPeer(p) {
			t.Fatalf("a process in a box is not a boxed peer: %s", p.User.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the boxed process never connected")
	}
	c, err := listen.Dial(pipe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("outside\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-peers:
		if boxedPeer(p) {
			t.Fatalf("a process outside every box is a boxed peer: %s", p.User.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the unboxed connection was not bound")
	}
	c.Close()
	if boxedPeer(nil) != true {
		t.Fatal("no peer is not refused")
	}
}
