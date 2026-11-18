package main

import (
	"bufio"
	"context"
	"fmt"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	config "github.com/openabstractions/abstraction-config/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
)

// An isolated runtime reads no machine-wide configuration. %ProgramData% points
// at a sentinel directory holding a machine file. A machine read checks that
// file's owner first and, finding this unprivileged account, prints "ignoring
// <path>" to stderr; a privileged account would merge its value instead. The
// runtime runs as a child process, so its stderr is its own: neither the path
// nor the value may appear.
func TestIsolatedRuntimeReadsNoMachineConfiguration(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	const marker = "SENTINEL-MACHINE-store-should-never-be-read"
	sentinel := t.TempDir()
	machine := filepath.Join(sentinel, config.Name, "config.json")
	if err := os.MkdirAll(filepath.Dir(machine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(machine, []byte(`{"store":"`+marker+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	profile := t.TempDir()
	state := filepath.Join(t.TempDir(), "private")
	if err := layout.Ensure(state, state); err != nil {
		t.Fatal(err)
	}
	for dir, file := range map[string][2]string{
		"credentials": {credentialsBackendFile, "file-0600\n"},
		"inference":   {inferenceHostsFile, `{"local": []}`},
	} {
		writeStateFile(t, filepath.Join(state, dir, file[0]), file[1])
	}
	name := fmt.Sprintf("machine-%d", os.Getpid())
	args := []string{"--isolated", name, "--state-dir", state, "--without-jobs", "--endpoint", fullEndpoint(t, name+"-runtime"), "--log-endpoint", fullEndpoint(t, name+"-logging"), "--config-endpoint", fullEndpoint(t, name+"-config"), "--model-endpoint", fullEndpoint(t, name+"-model")}
	options, err := parseFixtureRuntime(args)
	if err != nil {
		t.Fatal(err)
	}
	_, _, namespace, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeStoreItems(t, namespace) })

	child := exec.Command(os.Args[0], "-test.run=^TestSupervisedProcessHelper$")
	child.Env = append(helperEnv("fixture-runtime", append([]string{"--supervised"}, args...)),
		"ProgramData="+sentinel, "APPDATA="+profile, "LOCALAPPDATA="+profile)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	child.Stderr = &stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make(chan bool, 1)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if lines.Text() == "READY 1" {
				ready <- true
			}
		}
		io.Copy(io.Discard, stdout)
		close(ready)
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		stdin.Close()
		done := make(chan error, 1)
		go func() { done <- child.Wait() }()
		select {
		case <-done:
		case <-time.After(runtimeWait):
			child.Process.Kill()
			<-done
			t.Error("isolated runtime did not stop on stdin EOF")
		}
	}
	defer stop()
	select {
	case ok := <-ready:
		if !ok {
			stop()
			t.Fatalf("isolated runtime exited before READY:\n%s", stderr.String())
		}
	case <-testWait(t):
		t.Fatalf("isolated runtime not ready by the test's deadline:\n%s", stderr.String())
	}
	endpoint := options.configEndpoint
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snapshot, err := configwire.NewConfigReaderClient(listen.FrameClient{Endpoint: endpoint}).WithContext(ctx).Read(configwire.RunOverrides{})
	if err != nil {
		t.Fatalf("isolated config read: %v\n%s", err, stderr.String())
	}
	stop()
	if snapshot.Store == marker || snapshot.Origins.Store.Rung == config.Machine {
		t.Fatalf("the isolated runtime answered with the machine rung: %+v", snapshot)
	}
	if strings.Contains(strings.ToLower(stderr.String()), strings.ToLower(sentinel)) {
		t.Fatalf("the isolated runtime read the sentinel machine directory:\n%s", stderr.String())
	}
}
