package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	"golang.org/x/sys/windows"
)

type ownedApplicationProcess struct {
	mu      sync.Mutex
	handle  windows.Handle
	image   oasetup.OwnedApplicationImage
	binding ownedApplicationBinding
	closed  bool
	// running is set once the program has started from the held file. A
	// check after that takes the strict hold for its own moment only.
	running bool
}

// TOKEN_INFORMATION_CLASS, winnt.h; x/sys does not currently name this value.
const ownedApplicationTokenIsAppContainer = 29

// The launch starts through supervision in a job of its own (StartRetained):
// it breaks away from the runtime's job when that job allows it, so it
// outlives a runtime restart, and otherwise nests under the runtime's job.
// The job holds no kill-on-close and lets no member leave, so every process
// the launch starts stays in it. The session keeps the job (ownedLaunch),
// through which a woken turn's revoke waits for the launch and stops it, and
// the application's hold keeps it across a host update.
func startOwnedApplication(ctx context.Context, image oasetup.OwnedApplicationImage, binding ownedApplicationBinding, args []string, authority func(context.Context, ownedApplicationBinding) error) (*ownedApplicationSession, error) {
	transferred := false
	defer func() {
		if !transferred && image.Close != nil {
			_ = image.Close()
		}
	}()
	if authority == nil {
		return nil, errors.New("application host: no authority recheck")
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
	// The child's ends of its standard pipes; the runtime keeps in and out.
	childIn, in, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	out, childOut, err := os.Pipe()
	if err != nil {
		childIn.Close()
		in.Close()
		return nil, err
	}
	cleanup := func() { in.Close(); out.Close() }
	// Recheck the live held image immediately before the one launch attempt.
	err = image.Admit(ctx)
	if err == nil {
		err = authority(ctx, binding)
	}
	if err == nil {
		err = ctx.Err()
	}
	var process *supervision.RetainedProcess
	if err == nil {
		process, err = supervision.StartRetained(ctx, supervision.Options{Executable: image.Program, Args: args, Dir: filepath.Dir(image.Program),
			Env: image.Env, Stdin: childIn, Stdout: childOut})
	}
	childIn.Close()
	childOut.Close()
	if err != nil {
		cleanup()
		return nil, err
	}
	launch := newOwnedLaunch(process)
	pin := &ownedApplicationProcess{image: image, binding: binding}
	// The process is opened by its id and proven the one started by its
	// creation time, so a reused id is refused.
	pin.handle, err = windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(process.PID()))
	if err == nil {
		var created, exited, kernel, user windows.Filetime
		err = windows.GetProcessTimes(pin.handle, &created, &exited, &kernel, &user)
		if err == nil && !time.Unix(0, created.Nanoseconds()).Equal(process.Started()) {
			err = errors.New("application host: the started process ended and its id was reused")
		}
		if err == nil {
			pin.binding.pid = process.PID()
			pin.binding.started = process.Started()
			err = pin.check(ctx, pin.binding)
		}
	}
	if err != nil {
		cleanup()
		pin.close()
		go func() { _, _ = process.Wait(); launch.drop() }()
		return nil, errors.Join(errOwnedApplicationUncertain, err)
	}
	// The process runs the held file: the hold now lets an update move the
	// file aside.
	pin.mu.Lock()
	pin.running = true
	if image.Started != nil {
		image.Started()
	}
	pin.mu.Unlock()
	guard := func(ctx context.Context, b ownedApplicationBinding) error {
		if err := pin.check(ctx, b); err != nil {
			return err
		}
		return authority(ctx, b)
	}
	session, err := newOwnedApplicationSession(pin.binding, in, out, guard, pin.close)
	if err != nil {
		cleanup()
		pin.close()
		go func() { _, _ = process.Wait(); launch.drop() }()
		return nil, errors.Join(errOwnedApplicationUncertain, err)
	}
	session.launch = launch
	go func() {
		if _, err := process.Wait(); err == nil {
			_ = session.processExited()
		} else {
			_ = session.Close()
		}
		// The launch owner's hold ends with the launcher; a woken turn that
		// still settles keeps its own.
		launch.drop()
	}()
	transferred = true
	return session, nil
}

func ownedApplicationLaunchContext(binding ownedApplicationBinding) error {
	if err := oasetup.StartGuard(); err != nil {
		return err
	}
	view, err := bootstrap.CurrentProfileView()
	if err != nil {
		return err
	}
	if view.Virtualized {
		return errOwnedApplicationVirtualized
	}
	if err := oasetup.ShellIsThisAccount(&oasetup.ShellFrame{}); err != nil {
		return err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		return err
	}
	if session == 0 || binding.desktop != "windows:"+strconv.FormatUint(uint64(session), 10) {
		return errors.New("application host: wrong desktop session")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if binding.account != user.User.Sid.String() {
		return errors.New("application host: wrong runtime account")
	}
	return ownedApplicationToken(windows.GetCurrentProcessToken(), binding)
}

func ownedApplicationToken(token windows.Token, b ownedApplicationBinding) error {
	if err := ownedApplicationTokenFlags(token, windows.GetTokenInformation); err != nil {
		return err
	}
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	if user.User.Sid.String() != b.account {
		return errors.New("application host: child account moved")
	}
	var session, size uint32
	if err := windows.GetTokenInformation(token, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), 4, &size); err != nil {
		return err
	}
	if size != 4 || session == 0 || b.desktop != "windows:"+strconv.FormatUint(uint64(session), 10) {
		return errors.New("application host: child session moved")
	}
	return nil
}

func ownedApplicationTokenFlags(token windows.Token, inspect func(windows.Token, uint32, *byte, uint32, *uint32) error) error {
	if err := oasetup.RequireUnelevatedShell(token, inspect); err != nil {
		return err
	}
	var tokenType, size uint32
	if err := inspect(token, windows.TokenType, (*byte)(unsafe.Pointer(&tokenType)), 4, &size); err != nil {
		return err
	}
	if size != 4 || tokenType != 1 {
		return errors.New("application host: token is not primary")
	}
	for _, class := range []uint32{windows.TokenVirtualizationEnabled, ownedApplicationTokenIsAppContainer} {
		var value, size uint32
		if err := inspect(token, class, (*byte)(unsafe.Pointer(&value)), 4, &size); err != nil {
			return err
		}
		if size != 4 || value != 0 {
			return errors.New("application host: unsafe token placement")
		}
	}
	return nil
}

func (p *ownedApplicationProcess) check(ctx context.Context, b ownedApplicationBinding) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.handle == 0 || !sameOwnedApplicationProcessBinding(b, p.binding) {
		return errors.New("application host: retired or changed process binding")
	}
	// admit takes the strict hold to check the path. A running program's
	// hold goes back to letting its update move the file aside on every way
	// out of this check.
	if p.running && p.image.Started != nil {
		defer p.image.Started()
	}
	if err := p.image.Admit(ctx); err != nil {
		return err
	}
	state, err := windows.WaitForSingleObject(p.handle, 0)
	if err != nil {
		return err
	}
	if state != uint32(windows.WAIT_TIMEOUT) {
		return errors.New("application host: child ended")
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(p.handle, &created, &exited, &kernel, &user); err != nil {
		return err
	}
	if !time.Unix(0, created.Nanoseconds()).Equal(b.started) {
		return errors.New("application host: child creation time moved")
	}
	var token windows.Token
	if err := windows.OpenProcessToken(p.handle, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	if err := ownedApplicationToken(token, b); err != nil {
		return err
	}
	buffer := make([]uint16, 32768)
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(p.handle, 0, &buffer[0], &size); err != nil {
		return err
	}
	if !oasetup.SamePrograms(windows.UTF16ToString(buffer[:size]), p.image.Program) {
		return fmt.Errorf("application host: child image differs from held image")
	}
	return ctx.Err()
}

func (p *ownedApplicationProcess) close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	var err error
	if p.handle != 0 {
		err = windows.CloseHandle(p.handle)
		p.handle = 0
	}
	return errors.Join(err, p.image.Close())
}
