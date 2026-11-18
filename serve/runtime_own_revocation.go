package main

import (
	"log/slog"
	"os"
	goruntime "runtime"
	"sync"

	identity "github.com/openabstractions/abstraction-identity"
)

// ownRevocation reads this runtime image's revocation online once per
// process. The answer fills the machine's URL cache that the next
// activation reads. A revoked answer writes one error line.
var ownRevocation = ownRevocationCheck{
	image: os.Executable,
	fetch: identity.FetchHeldFileRevocation,
	errorf: func(msg string, args ...any) {
		slog.Error(msg, args...)
	},
}

type ownRevocationCheck struct {
	once   sync.Once
	image  func() (string, error)
	fetch  func(*os.File) (identity.SignerKeys, identity.RevocationState, error)
	errorf func(string, ...any)
}

// start runs the check off every caller's path, once. done closes when it
// ends.
func (c *ownRevocationCheck) start() (done <-chan struct{}) {
	finished := make(chan struct{})
	started := false
	c.once.Do(func() {
		started = true
		go func() {
			defer close(finished)
			c.run()
		}()
	})
	if !started {
		close(finished)
	}
	return finished
}

func (c *ownRevocationCheck) run() {
	program, err := c.image()
	if err != nil {
		slog.Info("runtime: own image not named; its revocation is not fetched", "err", err)
		return
	}
	f, err := identity.OpenProgramFile(program)
	if err != nil {
		slog.Info("runtime: own image not opened; its revocation is not fetched", "err", err)
		return
	}
	defer f.Close()
	_, state, err := c.fetch(f)
	if err != nil {
		slog.Info("runtime: own revocation not read", "err", err)
		return
	}
	if state == identity.RevocationRevoked {
		c.errorf("runtime: this runtime's signing certificate is revoked; the next start refuses it", "program", program)
	}
}

// startOwnRevocationCheck starts the check on Windows, where activation
// reads revocation from the machine's cache.
func startOwnRevocationCheck() <-chan struct{} {
	if goruntime.GOOS != "windows" {
		done := make(chan struct{})
		close(done)
		return done
	}
	return ownRevocation.start()
}
