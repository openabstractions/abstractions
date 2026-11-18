package main

import (
	"context"
	"os"

	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// startRuntimeProcess starts bin hidden in its own job, each process of which
// may commit at most memory bytes; stop ends that job.
func startRuntimeProcess(ctx context.Context, bin string, args, env []string, out *os.File, memory uint64) (func(), error) {
	p, err := supervision.Start(ctx, supervision.Options{Executable: bin, Args: args, Env: env, Stdout: out, Stderr: out, ForceTimeout: 5e9, ProcessMemoryLimit: memory})
	if err != nil {
		return nil, err
	}
	return func() { _ = p.Stop(); _, _ = p.Wait() }, nil
}

// pairedEndpoint is the endpoint a runtime binary derives for service, the
// current user's: the formula of bootstrap.Endpoint, which refuses inside a
// test binary.
func pairedEndpoint(service string) (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return listen.Endpoint("user-" + user.User.Sid.String() + "-" + service), nil
}
