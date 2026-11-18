package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// ipv6SquatterScript listens on [::1] at a port whose 127.0.0.1 is free,
// prints its pid and port, accepts and holds connections, and closes
// everything when its stdin closes.
const ipv6SquatterScript = `import os, socket, sys, threading
for _ in range(16):
    s = socket.socket(socket.AF_INET6)
    s.bind(("::1", 0))
    port = s.getsockname()[1]
    probe = socket.socket(socket.AF_INET)
    try:
        probe.bind(("127.0.0.1", port))
    except OSError:
        s.close()
        continue
    finally:
        probe.close()
    break
s.listen(8)
print(os.getpid(), port, flush=True)
held = []
def serve():
    while True:
        try:
            held.append(s.accept()[0])
        except OSError:
            return
threading.Thread(target=serve, daemon=True).start()
sys.stdin.read()
`

// ipv6Squatter starts another program of this user that listens on [::1]
// at a port whose 127.0.0.1 is free, as a real server does, until stop. It
// returns its pid, its program and its port, and skips on a machine
// without IPv6 loopback or Python.
func ipv6Squatter(t *testing.T) (stop func(), pid int, program string, port int) {
	t.Helper()
	if l, err := net.Listen("tcp6", "[::1]:0"); err != nil {
		t.Skipf("IPv6 loopback is unavailable on this machine: %v", err)
	} else {
		l.Close()
	}
	exe, prefix, program := scriptPython(t)
	child := exec.Command(exe, append(prefix, "-c", ipv6SquatterScript)...)
	child.Stderr = os.Stderr
	in, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			in.Close()
			done := make(chan struct{})
			go func() { child.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				child.Process.Kill()
				<-done
			}
		})
	}
	t.Cleanup(stop)
	if _, err := fmt.Fscan(bufio.NewReader(out), &pid, &port); err != nil {
		t.Fatalf("the squatter announced nothing: %v", err)
	}
	return stop, pid, program, port
}

// listening6 reports whether something accepts TCP connections at [::1]:port.
func listening6(port int) bool {
	c, err := net.DialTimeout("tcp6", "[::1]:"+strconv.Itoa(port), 2*time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Ruling 2026-11-24 item 43 on the composed runtime: another program of
// this user that listens on [::1] at the window's port first keeps the gateway window
// and the standard-port window closed, GatewayState.why and OllamaState.why
// name the address and that program, and port_free counts [::1]. Once the
// program lets the port go, each window holds the port on 127.0.0.1 and
// [::1].
func TestAnIPv6LoopbackListenerKeepsTheWindowsClosedAndIsNamed(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("this platform cannot bind a loopback peer")
	}
	gatewaySquatter, gatewayPID, program, gatewayPort := ipv6Squatter(t)
	ollamaSquatter, ollamaPID, _, ollamaPort := ipv6Squatter(t)
	gatewayAt := "127.0.0.1:" + strconv.Itoa(gatewayPort)
	saved := standardPortAddress
	standardPortAddress = "127.0.0.1:" + strconv.Itoa(ollamaPort)
	t.Cleanup(func() { standardPortAddress = saved })
	// The reason names the squatter, never the runtime's own process.
	names := func(why string, port, pid int) bool {
		if !strings.HasPrefix(why, "listen:") || !strings.Contains(why, "[::1]:"+strconv.Itoa(port)+" is held by ") ||
			strings.Contains(why, "(pid "+strconv.Itoa(os.Getpid())+")") {
			return false
		}
		return runtime.GOOS != "windows" && runtime.GOOS != "linux" ||
			strings.Contains(strings.ToLower(why), strings.ToLower(program)) && strings.Contains(why, "(pid "+strconv.Itoa(pid)+")")
	}

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	operator, err := fixtureMachine(t, options.endpoint).ResolveInferenceOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}

	gateway, err := operator.WithContext(ctx).Gateway()
	if err != nil || gateway.Outcome != iwire.ListOutcomePage {
		t.Fatalf("Gateway: %+v %v", gateway, err)
	}
	change, err := operator.WithContext(ctx).SetGateway(gateway.Revision, true, gatewayAt)
	if err != nil || change.Outcome != iwire.EditOutcomeUnavailable || !names(change.Reason, gatewayPort, gatewayPID) {
		t.Fatalf("SetGateway with [::1]:%d held: %+v %v", gatewayPort, change, err)
	}
	t.Logf("SetGateway: %s", change.Reason)
	if gateway, err = operator.WithContext(ctx).Gateway(); err != nil || gateway.Listening || !names(gateway.Why, gatewayPort, gatewayPID) {
		t.Fatalf("Gateway with [::1]:%d held: %+v %v", gatewayPort, gateway, err)
	}
	if listening(gatewayAt) {
		t.Fatalf("the closed window kept %s", gatewayAt)
	}

	ollama, err := operator.WithContext(ctx).Ollama()
	if err != nil || ollama.Outcome != iwire.ListOutcomePage || ollama.PortFree {
		t.Fatalf("Ollama with [::1]:%d held reads the port free: %+v %v", ollamaPort, ollama, err)
	}
	set, err := operator.WithContext(ctx).SetOllama(ollama.Revision, true, nil)
	if err != nil || set.Outcome != iwire.EditOutcomeUnavailable || !names(set.Reason, ollamaPort, ollamaPID) {
		t.Fatalf("SetOllama with [::1]:%d held: %+v %v", ollamaPort, set, err)
	}
	if ollama, err = operator.WithContext(ctx).Ollama(); err != nil || ollama.Listening || !names(ollama.Why, ollamaPort, ollamaPID) {
		t.Fatalf("Ollama with [::1]:%d held: %+v %v", ollamaPort, ollama, err)
	}

	// The program lets the ports go; each window then holds both addresses.
	gatewaySquatter()
	ollamaSquatter()
	if ollama, err = operator.WithContext(ctx).Ollama(); err != nil || !ollama.PortFree {
		t.Fatalf("Ollama once [::1]:%d is free: %+v %v", ollamaPort, ollama, err)
	}
	if change, err = operator.WithContext(ctx).SetGateway(gateway.Revision, true, gatewayAt); err != nil || change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("SetGateway once [::1]:%d is free: %+v %v", gatewayPort, change, err)
	}
	if set, err = operator.WithContext(ctx).SetOllama(ollama.Revision, true, nil); err != nil || set.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("SetOllama once [::1]:%d is free: %+v %v", ollamaPort, set, err)
	}
	for _, port := range []int{gatewayPort, ollamaPort} {
		if !listening("127.0.0.1:"+strconv.Itoa(port)) || !listening6(port) {
			t.Fatalf("the window on port %d does not hold both loopback addresses", port)
		}
	}
	if gateway, err = operator.WithContext(ctx).Gateway(); err != nil || !gateway.Listening || gateway.Why != "" || gateway.ListeningAddress != gatewayAt {
		t.Fatalf("Gateway once open: %+v %v", gateway, err)
	}
	if ollama, err = operator.WithContext(ctx).Ollama(); err != nil || !ollama.Listening || ollama.Why != "" {
		t.Fatalf("Ollama once open: %+v %v", ollama, err)
	}
}
