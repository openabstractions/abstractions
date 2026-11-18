package main

import (
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
)

// leafHandoff is the leaf's inherited endpoint: the listener and the
// handle to this process that the provider names its parent by (ruling
// 2026-11-28, amendment "the contained engine's launcher").
type leafHandoff struct {
	endpoint *enginelaunch.InheritedEndpoint
}

func newLeafHandoff(dir *enginelaunch.SocketDir) (*leafHandoff, error) {
	endpoint, err := enginelaunch.NewInheritedEndpoint(dir)
	if err != nil {
		return nil, err
	}
	return &leafHandoff{endpoint: endpoint}, nil
}

// environment names the leaf and the launcher handle to the provider.
func (l *providerLeaf) environment() []string {
	if l == nil {
		return nil
	}
	return append([]string{identity.RuntimeLeafVariable + "=" + l.handoff.endpoint.Argument()}, l.handoff.endpoint.Environment()...)
}

// inherit is the handles the provider's start passes for the leaf.
func (l *providerLeaf) inherit() []uintptr {
	if l == nil {
		return nil
	}
	return l.handoff.endpoint.Inherit()
}

func (h *leafHandoff) handed() error { return h.endpoint.Handed() }

func (h *leafHandoff) close() error { return h.endpoint.Close() }

// leafJob is the provider's job: the runtime's kill-on-close job, which
// forbids breakaway, so the provider ends when the runtime exits.
func leafJob(child providerChild) identity.TreeContains {
	owned, ok := child.(*supervision.Process)
	if !ok || owned == nil {
		return nil
	}
	return func(pid int, started time.Time) (bool, error) { return owned.Contains(pid, started) }
}
