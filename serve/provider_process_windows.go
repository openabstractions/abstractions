package main

import (
	"context"
	"os"
	"slices"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
)

// startProviderChild starts program with env as its whole environment,
// stdout and stderr as its standard output and error, the crash handles and
// the runtime leaf, in the runtime's kill-on-close job, which forbids
// breakaway; a nil file leaves that stream unconnected, and a nil leaf
// hands none.
func startProviderChild(program string, args, env []string, stdout, stderr *os.File, crash *crashLaunch, leaf *providerLeaf) (providerChild, error) {
	return supervision.Start(context.Background(), supervision.Options{
		Executable: program, Args: args, Env: slices.Concat(env, leaf.environment()), ForceTimeout: providerForceTimeout, Stdout: stdout, Stderr: stderr,
		Inherit: slices.Concat(crash.inherit(), leaf.inherit()),
	})
}

func providerChildIdentity(child providerChild) *providerChildServer {
	owned, ok := child.(*supervision.Process)
	if !ok || owned == nil || owned.PID() <= 0 || owned.StartTime().IsZero() {
		return nil
	}
	return &providerChildServer{
		process: identity.Process{PID: owned.PID(), StartTime: owned.StartTime()},
		alive:   owned.Alive,
	}
}
