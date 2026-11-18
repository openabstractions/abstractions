//go:build !windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/openabstractions/abstraction-storage/go/layout"
)

// startRuntimeProcess starts bin with its address space bounded to memory
// bytes; stop ends it by its PID.
func startRuntimeProcess(ctx context.Context, bin string, args, env []string, out *os.File, memory uint64) (func(), error) {
	cmd := exec.Command("/bin/sh", append([]string{"-c", fmt.Sprintf(`ulimit -v %d && exec "$0" "$@"`, memory>>10), bin}, args...)...)
	cmd.Stdout, cmd.Stderr, cmd.Env = out, out, env
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }, nil
}

// pairedEndpoint is the endpoint a runtime binary derives for service: the
// formula of bootstrap.Endpoint, which refuses inside a test binary.
func pairedEndpoint(service string) (string, error) {
	dir, err := layout.RuntimeEndpointRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, service+".sock"), nil
}
