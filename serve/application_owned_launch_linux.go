//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

// ownedApplicationLaunchContext admits a binding of the runtime's own account
// and its one Linux place, the account's user manager.
func ownedApplicationLaunchContext(b ownedApplicationBinding) error {
	u, err := identity.Self()
	if err != nil {
		return err
	}
	account, err := u.Account()
	if err != nil {
		return err
	}
	if b.account != account || b.desktop != linuxAccountSession {
		return errors.New("application host: binding of another account or place")
	}
	return nil
}

// connectionBindingSupported is the kernel check that an accepted connection
// binds to its process; tests replace it.
var connectionBindingSupported = identity.ConnectionBindingSupported

// startOwnedApplication starts the held image through its descriptor under
// supervision: a process group of its own whose keeper ends it when the
// runtime ends. The started program is bound through its pidfd, and every
// later check requires it to run the held file.
func startOwnedApplication(ctx context.Context, image oasetup.OwnedApplicationImage, binding ownedApplicationBinding, args []string, authority func(context.Context, ownedApplicationBinding) error) (_ *ownedApplicationSession, err error) {
	pid := 0
	defer func() {
		if err != nil {
			logOwnedRefusal(binding.application, image.Program, pid, err)
		}
	}()
	transferred := false
	defer func() {
		if !transferred && image.Close != nil {
			_ = image.Close()
		}
	}()
	if authority == nil || image.File == nil {
		return nil, errors.New("application host: missing native image authority")
	}
	// A helper whose announcement this kernel cannot bind never starts.
	if err := connectionBindingSupported(); err != nil {
		return nil, err
	}
	if err := image.Admit(ctx); err != nil {
		return nil, err
	}
	if err := ownedApplicationLaunchContext(binding); err != nil {
		return nil, err
	}
	if err := authority(ctx, binding); err != nil {
		return nil, err
	}
	var childIn, in *os.File
	childIn, in, err = os.Pipe()
	if err != nil {
		return nil, err
	}
	out, childOut, err := os.Pipe()
	if err != nil {
		_ = childIn.Close()
		_ = in.Close()
		return nil, err
	}
	cleanup := func() { _ = in.Close(); _ = out.Close() }
	if err = image.Admit(ctx); err == nil {
		err = authority(ctx, binding)
	}
	if err == nil {
		err = ctx.Err()
	}
	var proc *supervision.Process
	if err == nil {
		proc, err = supervision.Start(ctx, supervision.Options{
			Executable: image.Program,
			Image:      image.File,
			Args:       args,
			Env:        image.Env,
			Dir:        filepath.Dir(image.Program),
			Stdin:      childIn,
			Stdout:     childOut,
		})
	}
	_ = childIn.Close()
	_ = childOut.Close()
	if err != nil {
		cleanup()
		return nil, err
	}
	pid = proc.PID()
	tree := &supervisedTree{proc: proc, done: make(chan struct{})}
	launch := newOwnedLaunch(tree)
	go func() {
		//unchecked: the session reads the end from the closed pipe
		_, _ = proc.Wait()
		close(tree.done)
	}()
	pin, err := proc.BindStarted()
	p := &ownedApplicationProcess{pin: pin, image: image, binding: binding}
	if err == nil {
		err = p.bindStarted(ctx)
	}
	var s *ownedApplicationSession
	if err == nil {
		s, err = newUnixOwnedApplicationSession(p.binding, in, out, p.guard(authority), p.authenticate, p.close)
	}
	if err != nil {
		cleanup()
		_ = proc.Stop()
		if pin != nil {
			_ = p.close()
		}
		go func() { <-tree.done; launch.drop() }()
		return nil, errors.Join(errOwnedApplicationUncertain, err)
	}
	s.launch = launch
	go func() {
		<-tree.done
		_ = s.processExited()
		launch.drop()
	}()
	transferred = true
	return s, nil
}

// runsImage requires the pinned process to be alive and to run the held
// file.
func (p *ownedApplicationProcess) runsImage() error {
	err := p.pin.RunsFile(p.image.File)
	if err != nil {
		logOwnedRefusal(p.binding.application, p.image.Program, p.binding.pid, err)
		return loggedOwnedRefusal{err}
	}
	return nil
}

// loggedOwnedRefusal is a refusal whose log line is written.
type loggedOwnedRefusal struct{ error }

func (e loggedOwnedRefusal) Unwrap() error { return e.error }

// logOwnedRefusal writes one line for a refused start or check: the app,
// the program, the pid when there is one, the failed check and its cause.
func logOwnedRefusal(application, program string, pid int, err error) {
	if errors.As(err, new(loggedOwnedRefusal)) {
		return
	}
	runtimeDiagnostic(logstore.LevelWarn, fmt.Sprintf("application host: refused %s helper %s pid %d: %s: %v",
		application, program, pid, ownedRefusalCheck(err), err))
}

// ownedRefusalCheck names the check an error comes from.
func ownedRefusalCheck(err error) string {
	var image *oasetup.ErrOwnedImage
	switch {
	case errors.As(err, &image):
		return image.Check
	case errors.Is(err, identity.ErrPeerGone):
		return "process ended"
	case errors.Is(err, identity.ErrNoBinding):
		return "no pidfd"
	case errors.Is(err, identity.ErrNotProven) && strings.Contains(err.Error(), "runs uid"), errors.Is(err, identity.ErrNotProven) && strings.Contains(err.Error(), "capabilities"):
		return "credentials differ"
	case errors.Is(err, identity.ErrNotProven), errors.Is(err, identity.ErrPeerMoved):
		return "process runs another file"
	case strings.Contains(err.Error(), "held file metadata changed"), strings.Contains(err.Error(), "file hold closed"):
		return "held file changed"
	}
	return "start"
}

// matchRequest adds nothing on Linux: authenticate compares the request's
// kernel-bound process with the pin, whose process is unreaped and alive, so
// its number names no other process.
func (p *ownedApplicationProcess) matchRequest(ownedApplicationRequestMatcher) error { return nil }

// supervisedTree is an owned launch's tree on Linux: the supervised
// program's process group. Wait ends the members left once the program
// exits, and the keeper ends the group when the runtime ends.
type supervisedTree struct {
	proc *supervision.Process
	done chan struct{}
}

func (t *supervisedTree) WaitTree(ctx context.Context) error {
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *supervisedTree) Stop() error { return t.proc.Stop() }

func (t *supervisedTree) Release() {}
