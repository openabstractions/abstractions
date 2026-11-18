//go:build linux

package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
)

const userUnitEndpointEnv = "OA_TEST_USER_UNIT_ENDPOINT"

// TestLinuxUserUnitRuntimeAdmitsLoginCaller runs the runtime's session
// decision inside a transient systemd user unit, as the installed runtime
// runs, and calls it from this test's own login. The unit has no audit
// session; the caller may have one. The decision is the account's place.
func TestLinuxUserUnitRuntimeAdmitsLoginCaller(t *testing.T) {
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("not run: systemd-run is not installed")
	}
	if err := exec.CommandContext(t.Context(), "systemctl", "--user", "show-environment").Run(); err != nil {
		t.Skipf("not run: this login has no systemd user manager: %v", err)
	}
	endpoint := shortMediationEndpoint(t)
	skipWithoutProgramProof(t, endpoint)
	// The test binary reads its fixtures relative to the package folder.
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	unit := exec.CommandContext(ctx, "systemd-run", "--user", "--pipe", "--wait", "--quiet", "--collect",
		"--working-directory="+dir, "--setenv="+userUnitEndpointEnv+"="+endpoint,
		os.Args[0], "-test.run", "^TestLinuxUserUnitRuntimeHelper$", "-test.v")
	unit.Stderr = os.Stderr
	out, err := unit.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := unit.Start(); err != nil {
		t.Fatal(err)
	}
	defer unit.Wait()
	lines := bufio.NewScanner(out)
	read := func(prefix string) string {
		for lines.Scan() {
			if rest, ok := strings.CutPrefix(lines.Text(), prefix); ok {
				return rest
			}
		}
		t.Fatalf("the user unit printed no %q line: %v", prefix, lines.Err())
		return ""
	}
	t.Logf("unit audit session: %s", read("unit-session "))
	if own, err := os.ReadFile("/proc/self/sessionid"); err == nil {
		t.Logf("caller audit session: %s", own)
	}
	conn, err := listen.Dial(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := listen.WriteFrameTo(conn, []byte("{}"), ownedApplicationFrameLimit); err != nil {
		t.Fatal(err)
	}
	if fact, want := read("fact "), fmt.Sprintf("%s %d", linuxAccountSession, sessionSame); fact != want {
		t.Fatalf("the user unit runtime decided %q for a caller of its own account, want %q", fact, want)
	}
}

// TestLinuxUserUnitRuntimeHelper is the runtime side of
// TestLinuxUserUnitRuntimeAdmitsLoginCaller, inside the user unit.
func TestLinuxUserUnitRuntimeHelper(t *testing.T) {
	endpoint := os.Getenv(userUnitEndpointEnv)
	if endpoint == "" {
		t.Skip("runs only inside the user unit")
	}
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	session, err := os.ReadFile("/proc/self/sessionid")
	if err != nil {
		session = []byte("unreadable")
	}
	fmt.Printf("unit-session %s\n", session)
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	call, err := listen.ReceiveFramed(t.Context(), conn, listen.Program, ownedApplicationFrameLimit)
	if err != nil {
		t.Fatal(err)
	}
	defer call.Close()
	peer, err := call.Peer()
	if err != nil {
		t.Fatal(err)
	}
	place, state := applicationSessionFact(peer)
	fmt.Printf("fact %s %d\n", place, state)
}
