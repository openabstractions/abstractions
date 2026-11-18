//go:build !windows

package main

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
)

// supervisedChild is a provider started under supervision with its whole
// process identity: on darwin its pidversion names the instance and
// StartTime is descriptive.
type supervisedChild struct {
	tree     *supervision.Process
	instance identity.Process
}

func (p *supervisedChild) PID() int             { return p.tree.PID() }
func (p *supervisedChild) StartTime() time.Time { return p.tree.StartTime() }
func (p *supervisedChild) Stop() error          { return p.tree.Stop() }
func (p *supervisedChild) Wait() (int, error)   { return p.tree.Wait() }

// Process is the child's process instance as identity read it at start.
func (p *supervisedChild) Process() identity.Process { return p.instance }

func providerChildIdentity(providerChild) *providerChildServer { return nil }

// startProviderChild starts program with env as its whole environment,
// stdout and stderr as its standard output and error, the crash files and
// the runtime leaf, as a supervised process group whose keeper ends it when
// this process ends; a nil file leaves that stream unconnected,
// and a nil leaf hands none.
func startProviderChild(program string, args, env []string, stdout, stderr *os.File, crash *crashLaunch, leaf *providerLeaf) (providerChild, error) {
	env = slices.Concat(env, leaf.pass(crash))
	started, err := supervision.Start(context.Background(), supervision.Options{
		Executable: program, Args: args, Env: env,
		ForceTimeout: providerForceTimeout, Stdout: stdout, Stderr: stderr, Inherit: crash.inherit(),
	})
	if err != nil {
		return nil, err
	}
	child := &supervisedChild{tree: started, instance: identity.Process{PID: started.PID(), StartTime: started.StartTime()}}
	// Wait has not run: the id still names this child.
	if found, err := os.FindProcess(started.PID()); err == nil {
		if instance, err := identity.ProcessInstance(found); err == nil && instance.StartTime.Equal(started.StartTime()) {
			child.instance = instance
		}
	}
	return child, nil
}
