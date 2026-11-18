//go:build windows || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	router "github.com/openabstractions/abstraction-router/go"
)

// The provider leaf fixture runs this test binary as a provider (serve) or
// as a process that dials a leaf it was not handed (dial).
const (
	leafFixtureMode    = "OA_TEST_PROVIDER_LEAF_MODE"
	leafFixtureRuntime = "OA_TEST_PROVIDER_LEAF_RUNTIME"
	leafFixtureSocket  = "OA_TEST_PROVIDER_LEAF_SOCKET"
	// leafNoRuntimeLeaf is the provider fixture's exit when it was handed
	// no runtime leaf and so serves no designated runtime channel.
	leafNoRuntimeLeaf = 3
	// leafRefused is the dial fixture's exit when the leaf answered nothing.
	leafRefused = 4
	// leafHeld is the spawn and hold fixtures' exit when a handed handle
	// stays inheritable or a provider's child holds the leaf.
	leafHeld = 5
	// leafFixtureHandle names the leaf's handle to the hold fixture.
	leafFixtureHandle = "OA_TEST_PROVIDER_LEAF_HANDLE"
)

func init() {
	switch os.Getenv(leafFixtureMode) {
	case "serve":
		os.Exit(leafProviderMain(os.Getenv(leafFixtureRuntime)))
	case "dial":
		os.Exit(leafDialMain(os.Getenv(leafFixtureSocket)))
	case "spawn":
		os.Exit(leafSpawnMain())
	case "hold":
		os.Exit(leafHoldMain(os.Getenv(leafFixtureHandle)))
	}
}

// leafSpawnMain is a provider that never adopts its leaf. It requires the
// handed leaf and launcher handles to be non-inheritable, then starts a
// child of its own (hold) and exits with that child's code.
func leafSpawnMain() int {
	digits, ok := strings.CutPrefix(os.Getenv(identity.RuntimeLeafVariable), identity.EndpointPrefix)
	leaf, err := strconv.ParseUint(digits, 10, 64)
	if !ok || err != nil {
		fmt.Fprintln(os.Stderr, "the provider was handed no runtime leaf")
		return 1
	}
	handles := []uintptr{uintptr(leaf)}
	if digits, ok := strings.CutPrefix(os.Getenv(identity.LauncherVariable), identity.LauncherPrefix); ok {
		launcher, err := strconv.ParseUint(digits, 10, 64)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		handles = append(handles, uintptr(launcher))
	}
	for _, h := range handles {
		inheritable, err := handleInheritable(h)
		if err != nil {
			fmt.Fprintf(os.Stderr, "handle %d: %v\n", h, err)
			return 1
		}
		if inheritable {
			fmt.Fprintf(os.Stderr, "handle %d is inheritable\n", h)
			return leafHeld
		}
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cmd := exec.Command(self, "-test.run=^$")
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(name, identity.RuntimeLeafVariable) && !strings.EqualFold(name, identity.LauncherVariable) && !strings.EqualFold(name, leafFixtureMode) {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, leafFixtureMode+"=hold", leafFixtureHandle+"="+strconv.FormatUint(leaf, 10))
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// leafHoldMain exits leafHeld when handle, the provider's leaf, is an
// AF_UNIX listener in this process.
func leafHoldMain(handle string) int {
	n, err := strconv.ParseUint(handle, 10, 64)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	// The file is left open: when n names no inherited leaf it may name
	// one of this process's own descriptors.
	l, err := net.FileListener(os.NewFile(uintptr(n), "leaf"))
	if err != nil {
		return 0
	}
	if _, ok := l.(*net.UnixListener); ok {
		fmt.Fprintf(os.Stderr, "the provider's child holds the leaf at %d (%s)\n", n, l.Addr())
		return leafHeld
	}
	return 0
}

// leafProviderMain is a designated inference leaf, as modelhostd serves one.
func leafProviderMain(runtimeProgram string) int {
	provider, err := inference.New(inference.Config{Router: router.New(),
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "applied"
		}})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer provider.Close()
	host, err := inferenceservice.ListenDesignatedLeaf(provider, inference.ExecutionLocal, runtimeProgram)
	if errors.Is(err, identity.ErrNoRuntimeLeaf) {
		return leafNoRuntimeLeaf
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	host.OnError = func(err error) { fmt.Fprintln(os.Stderr, err) }
	if err := host.Serve(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// leafDialMain calls Describe on the leaf at socket. It exits 0 when the
// provider answered and leafRefused when it closed the connection unanswered.
func leafDialMain(socket string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := listen.FrameClient{Endpoint: socket, Server: fixtureServer(socket), MaxFrame: 1 << 20,
		Dialer: func(ctx context.Context, path string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}
	if _, err := wire.NewEndpointClient(client.WithContext(ctx)).Describe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if ctx.Err() != nil {
			return 1
		}
		return leafRefused
	}
	return 0
}

func leafTestProgram(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return identity.CanonicalProgramPath(filepath.Clean(self))
}

// startLeafProvider starts this test binary as a provider through the
// runtime's own provider start, with leaf (nil hands none).
func startLeafProvider(t *testing.T, program, mode string, leaf *providerLeaf) providerChild {
	t.Helper()
	env := append(os.Environ(), leafFixtureMode+"="+mode, leafFixtureRuntime+"="+program)
	child, err := startProviderChild(program, []string{"-test.run=^$"}, env, nil, os.Stderr, &crashLaunch{}, leaf)
	var job identity.TreeContains
	if err == nil {
		job = leafJob(child)
	}
	if handErr := leaf.started(job); handErr != nil {
		t.Error(handErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	return child
}

// dialLeafAs runs program as a process that dials socket and calls Describe.
func dialLeafAs(t *testing.T, program, socket string) (int, string) {
	t.Helper()
	cmd := exec.Command(program, "-test.run=^$")
	cmd.Env = append(os.Environ(), leafFixtureMode+"=dial", leafFixtureSocket+"="+socket)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stderr.String()
}

// TestProviderLeafAdmitsOnlyItsRuntime starts a designated inference leaf
// through the runtime's provider start with a runtime leaf (architect ruling
// 2026-11-28, engines off TCP, point H). The runtime's probe finds it on the
// leaf, and every call to the provider's declared endpoint then reaches it
// there. A second process of the runtime's image and a stranger program dial
// the same leaf and are refused unanswered.
func TestProviderLeafAdmitsOnlyItsRuntime(t *testing.T) {
	program := leafTestProgram(t)
	leaf, err := newProviderLeaf()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := leaf.close(); err != nil {
			t.Error(err)
		}
	})
	child := startLeafProvider(t, program, "serve", leaf)
	t.Cleanup(func() {
		//unchecked: the fixture provider ends with the test
		child.Stop()
		//unchecked: as above
		child.Wait()
	})

	// The declared endpoint is never served: the provider serves on its
	// leaf alone, and the race finds it there.
	endpoint := listen.Endpoint(fmt.Sprintf("oa-leaf-declared-%d-%d", os.Getpid(), endpointSeq.Add(1)))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	named := listen.FrameClient{Endpoint: endpoint, MaxFrame: 8 << 20,
		Server: &listen.ServerExpectation{Principal: principal, Program: program}}
	race := &leafRace{ctx: ctx, leaf: leaf, endpoint: endpoint, program: program, named: named, budget: time.Minute}
	if _, err := wire.NewEndpointClient(race).Describe(); err != nil {
		t.Fatalf("the runtime's Describe on the leaf: %v", err)
	}
	if leaf.where() != leafOnLeaf {
		t.Fatalf("the probe decided %d, want the leaf", leaf.where())
	}
	if !listen.Routed(endpoint) {
		t.Fatal("the declared endpoint is not routed to the leaf")
	}
	if _, err := wire.NewEndpointClient(named.WithContext(ctx)).Describe(); err != nil {
		t.Fatalf("a runtime call to the declared endpoint: %v", err)
	}

	if code, out := dialLeafAs(t, program, leaf.dir.Socket); code != leafRefused {
		t.Fatalf("a second process of the runtime's image exited %d, want %d (refused): %s", code, leafRefused, out)
	}
	stranger := filepath.Join(t.TempDir(), "stranger.exe")
	copyLeafProgram(t, program, stranger)
	if code, out := dialLeafAs(t, stranger, leaf.dir.Socket); code != leafRefused {
		t.Fatalf("a stranger exited %d, want %d (refused): %s", code, leafRefused, out)
	}
	// The provider still serves its runtime after the refusals.
	if _, err := wire.NewEndpointClient(named.WithContext(ctx)).Describe(); err != nil {
		t.Fatalf("the runtime after the refusals: %v", err)
	}
}

// TestProviderWithoutAnInheritedLeafServesNoRuntimeChannel starts the same
// designated leaf through the runtime's provider start without a runtime
// leaf, as a person or an older runtime would: it serves no designated
// runtime channel and exits.
func TestProviderWithoutAnInheritedLeafServesNoRuntimeChannel(t *testing.T) {
	program := leafTestProgram(t)
	child := startLeafProvider(t, program, "serve", nil)
	code, err := child.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if code != leafNoRuntimeLeaf {
		t.Fatalf("the provider without a leaf exited %d, want %d (no designated runtime channel)", code, leafNoRuntimeLeaf)
	}
}


// TestAProvidersChildHoldsNoRuntimeLeaf starts a provider through the
// runtime's provider start with a runtime leaf it never adopts (identity
// ID-T10). The handed leaf, and the launcher handle on Windows, are
// non-inheritable from the provider's start, and a child the provider
// starts holds no leaf.
func TestAProvidersChildHoldsNoRuntimeLeaf(t *testing.T) {
	program := leafTestProgram(t)
	leaf, err := newProviderLeaf()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := leaf.close(); err != nil {
			t.Error(err)
		}
	})
	child := startLeafProvider(t, program, "spawn", leaf)
	code, err := child.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("the provider exited %d, want 0 (%d: a handle stays inheritable or its child holds the leaf)", code, leafHeld)
	}
}

func copyLeafProgram(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}
