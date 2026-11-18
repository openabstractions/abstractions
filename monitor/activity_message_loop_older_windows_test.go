//go:build windows

package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// OA_TEST_LOOP_OLDER_RUNTIME supplies the exact held preview program. The
// stock older binary listens only on a new isolated endpoint and state folder.
func TestMessageLoopPanelHidesControlsWithOlderRuntime(t *testing.T) {
	program := os.Getenv("OA_TEST_LOOP_OLDER_RUNTIME")
	if program == "" {
		t.Skip("no held older runtime image supplied")
	}
	if !filepath.IsAbs(program) {
		t.Fatal("older runtime image must be absolute")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	account, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	work := t.TempDir()
	roaming, local := filepath.Join(work, "AppData", "Roaming"), filepath.Join(work, "AppData", "Local")
	for _, path := range []string{roaming, local} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(ctx, program, "serve", "runtime", "--isolated", "test-old-loop-"+mint()[:10],
		"--state-dir", filepath.Join(work, "state"), "--operator-program", self)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "HOME="+work, "USERPROFILE="+work, "APPDATA="+roaming, "LOCALAPPDATA="+local)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
	}()
	type runtimeStart struct{ endpoint, diagnostic string }
	started := make(chan runtimeStart, 1)
	go func() {
		lines := bufio.NewScanner(stderr)
		var last string
		ready := false
		for lines.Scan() {
			last = strings.TrimSpace(lines.Text())
			if endpoint, ok := strings.CutPrefix(last, "ABSTRACTION_RUNTIME_ENDPOINT="); ok && !ready {
				started <- runtimeStart{endpoint: endpoint}
				ready = true
			}
		}
		if !ready {
			started <- runtimeStart{diagnostic: last}
		}
	}()
	var start runtimeStart
	select {
	case start = <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if start.endpoint == "" {
		t.Fatalf("the stock older runtime emitted no isolated endpoint: %s", start.diagnostic)
	}
	server := listen.ServerExpectation{Principal: account, Program: identity.CanonicalProgramPath(program)}
	previous := panelMachine
	panelMachine = func() *facade.Machine { return client.NewVerified(start.endpoint, server) }
	t.Cleanup(func() { panelMachine = previous })
	panel := (&servicePanel{}).handler("test-key")
	response := panelRequest(t, panel, "/activity/messages/loops", nil)
	page := decodePanel[activityMessageLoopPage](t, response.Code, response.Body.Bytes())
	if page.Outcome != "unsupported" || page.Revision != "" || len(page.Pairs) != 0 {
		t.Fatalf("stock older runtime exposed a loop control: %+v", page)
	}
}
