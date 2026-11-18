//go:build !windows

package main

import (
	"errors"
	"net"
	"os"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
)

// leafHandoff is the leaf's listener and the descriptor the provider
// inherits. The socket file stays when the listener closes: the provider
// keeps listening on it.
type leafHandoff struct {
	listener *net.UnixListener
	file     *os.File
}

func newLeafHandoff(dir *enginelaunch.SocketDir) (*leafHandoff, error) {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: dir.Socket, Net: "unix"})
	if err != nil {
		return nil, err
	}
	listener.SetUnlinkOnClose(false)
	file, err := listener.File()
	if err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	return &leafHandoff{listener: listener, file: file}, nil
}

// pass hands the leaf to the provider's start as one of crash's files and
// answers the environment that names it.
func (l *providerLeaf) pass(crash *crashLaunch) []string {
	if l == nil {
		return nil
	}
	fd, err := crash.pass(l.handoff.file, false)
	if err != nil {
		return nil
	}
	return []string{identity.RuntimeLeafVariable + "=" + identity.EndpointPrefix + fd}
}

func (h *leafHandoff) handed() error {
	var err error
	if h.file != nil {
		err = h.file.Close()
		h.file = nil
	}
	if h.listener != nil {
		err = errors.Join(err, h.listener.Close())
		h.listener = nil
	}
	return err
}

func (h *leafHandoff) close() error { return h.handed() }

// leafJob is the provider itself, by process id and creation time: the
// provider alone holds the leaf, and it exits with this runtime
// (PR_SET_PDEATHSIG; kqueue NOTE_EXIT).
func leafJob(child providerChild) identity.TreeContains {
	owned, ok := child.(*commandChild)
	if !ok || owned == nil || owned.StartTime().IsZero() {
		return nil
	}
	pid, created := owned.PID(), owned.StartTime()
	return func(p int, started time.Time) (bool, error) { return p == pid && started.Equal(created), nil }
}
