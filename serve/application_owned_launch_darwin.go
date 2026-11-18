//go:build darwin && cgo

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
)

func ownedApplicationLaunchContext(b ownedApplicationBinding) error {
	u, err := identity.Self()
	if err != nil {
		return err
	}
	account, err := u.Account()
	if err != nil {
		return err
	}
	if u.AuditSessionID == 0 || b.account != account || b.desktop != "darwin:"+strconv.FormatUint(uint64(u.AuditSessionID), 10) {
		return errors.New("application host: unknown or different runtime audit session")
	}
	return nil
}

// A normal direct child may execute before capture. Protected OA dispatch is
// admitted only after its retained occurrence and sealed main image match.
func startOwnedApplication(ctx context.Context, image oasetup.OwnedApplicationImage, binding ownedApplicationBinding, args []string, authority func(context.Context, ownedApplicationBinding) error) (*ownedApplicationSession, error) {
	transferred := false
	defer func() {
		if !transferred && image.Close != nil {
			_ = image.Close()
		}
	}()
	if authority == nil || image.Sealed == nil && image.File == nil {
		return nil, errors.New("application host: missing native image authority")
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
	cmd := exec.Command(image.Program, args...)
	cmd.Dir = filepath.Dir(image.Program)
	cmd.Env = image.Env
	// The null device is a file: Wait copies nothing and returns on the
	// launcher's exit, even while a process it started holds the device.
	cmd.Stderr = nil
	// The launch leads a process group of its own, which holds every
	// process it starts (launchTree).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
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
	if err != nil {
		cleanup()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cleanup()
		return nil, err
	}
	exited := make(chan struct{})
	launch := newOwnedLaunch(&processGroup{id: cmd.Process.Pid, exited: exited})
	waited := func() {
		_ = cmd.Wait()
		close(exited)
	}
	// No Wait or Release may race capture of this caller-owned child.
	pin, err := identity.BindStartedProcess(cmd.Process)
	p := &ownedApplicationProcess{pin: pin, image: image, binding: binding}
	if err == nil {
		err = p.bindStarted(ctx)
	}
	if err != nil {
		cleanup()
		_ = p.close()
		go func() { waited(); launch.drop() }()
		return nil, errors.Join(errOwnedApplicationUncertain, err)
	}
	s, err := newUnixOwnedApplicationSession(p.binding, in, out, p.guard(authority), p.authenticate, p.close)
	if err != nil {
		cleanup()
		_ = p.close()
		go func() { waited(); launch.drop() }()
		return nil, errors.Join(errOwnedApplicationUncertain, err)
	}
	s.launch = launch
	go func() {
		waited()
		if cmd.ProcessState != nil {
			_ = s.processExited()
		} else {
			_ = s.Close()
		}
		launch.drop()
	}()
	transferred = true
	return s, nil
}

// runsImage requires the pinned occurrence to run the image's trusted
// sealed code, or the code of the held signed file.
func (p *ownedApplicationProcess) runsImage() error {
	if p.image.Sealed == nil {
		return p.pin.RunsFile(p.image.File)
	}
	code, proof, err := p.image.Sealed.MatchStartedProcess(p.pin)
	if err != nil {
		return err
	}
	if !code.Trusted || proof != identity.ProofBound {
		return identity.ErrNotProven
	}
	return nil
}

// matchRequest requires the request's native sender to be the pinned
// occurrence running the image's trusted sealed code. A held-file image adds
// nothing: authenticate compares the request's kernel-bound process with the
// pin, whose occurrence runsImage proves alive and running the held code.
func (p *ownedApplicationProcess) matchRequest(match ownedApplicationRequestMatcher) error {
	if p.image.Sealed == nil {
		return nil
	}
	code, proof, err := match(p.pin, p.image.Sealed)
	if err != nil {
		return err
	}
	if !code.Trusted || proof != identity.ProofBound {
		return identity.ErrNotProven
	}
	return nil
}
