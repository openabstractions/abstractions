package plug

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"sync/atomic"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// ErrNotDeclared is a program whose publisher is not the signer the Panel
// manifest's agent_host declares. A reinstall or update by the person can
// change that, so it is an ErrUnavailable.
var ErrNotDeclared = fmt.Errorf("%w: the program's publisher is not the declared one", ErrUnavailable)

// declared is the plug's own declaration of its agent program, set when
// Run starts.
var declared atomic.Pointer[agentDeclaration]

// agentDeclaration is whether the Panel manifest has an agent_host, and
// the signer it names.
type agentDeclaration struct {
	host   bool
	signer string
	// agent is the Panel manifest's agent_host, or nil.
	agent *registration.AgentHost
}

// declareAgent records the plug's agent_host for RunCommand and
// DeclaredProgram.
func declareAgent(agent *registration.AgentHost) {
	d := &agentDeclaration{host: agent != nil, agent: agent}
	if agent != nil {
		d.signer = agent.Signer
	}
	declared.Store(d)
}

// heldProgram is a program file, held so that nobody can change, replace or
// rename it until the program has started from it.
type heldProgram struct{ file *os.File }

// Close lets the file change again.
func (h heldProgram) Close() error {
	if h.file == nil {
		return nil
	}
	return h.file.Close()
}

// holdProgram holds program and, with signer set, checks that its
// publisher is signer. A publisher that differs answers ErrNotDeclared; one
// that cannot be read now answers ErrUnavailable.
func holdProgram(ctx context.Context, program, signer string) (heldProgram, error) {
	file, err := holdProgramFile(program)
	if err != nil {
		return heldProgram{}, err
	}
	held := heldProgram{file: file}
	if signer == "" || !checksPublisher {
		return held, nil
	}
	found, err := heldPublisher(file)
	if err != nil {
		slog.WarnContext(ctx, "agent plug could not read the program's publisher", "program", program, "declared", signer, "error", err.Error())
		return heldProgram{}, errors.Join(fmt.Errorf("%w: the program's publisher cannot be read: %v", ErrUnavailable, err), held.Close())
	}
	if found != signer {
		slog.WarnContext(ctx, "agent plug refused the program: its publisher is not the declared one", "program", program, "declared", signer, "found", found)
		return heldProgram{}, errors.Join(ErrNotDeclared, held.Close())
	}
	return held, nil
}

// startHeld holds command's program, checks its publisher against signer,
// and starts it from the held file. The hold ends once the process has
// started, so the program's own update can replace the file afterwards.
// On Windows the program starts suspended and goes on only after its image
// is compared with the held file.
// bound ties the process to ctx; otherwise it outlives ctx.
func startHeld(ctx context.Context, command Command, signer string, bound bool, stdin io.Reader, stdout, stderr io.Writer) (*exec.Cmd, error) {
	if command.Program == "" {
		return nil, errors.New("the Host's command names no program")
	}
	held, err := holdProgram(ctx, command.Program, signer)
	if err != nil {
		return nil, err
	}
	path, err := heldPath(ctx, held.file)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: the held program's path: %v", ErrUnavailable, err), held.Close())
	}
	life := ctx
	if !bound {
		life = context.WithoutCancel(ctx)
	}
	cmd := childproc.Hidden(exec.CommandContext(life, path, command.Args...))
	// A program that ended on its own before the caller's end is ended, not
	// a failure to end it.
	cmd.Cancel = func() error { return endProgram(cmd.Process) }
	cmd.Env = append(os.Environ(), command.Env...)
	cmd.Dir = command.Dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	startSuspended(cmd)
	err = cmd.Start()
	if err == nil {
		mismatch := checkStartedFromHeld(ctx, cmd.Process, held.file)
		if mismatch == nil {
			mismatch = resumeStarted(cmd.Process)
		}
		if mismatch != nil {
			slog.WarnContext(ctx, "agent plug ended the started program: it does not run the held file", "program", command.Program, "error", mismatch.Error())
			//unchecked: the program is ended and waited for; the mismatch is the answer
			_ = endProgram(cmd.Process)
			//unchecked: the wait only reaps the ended program
			_ = cmd.Wait()
			err = fmt.Errorf("%w: the started program is not the held file: %v", ErrUnavailable, mismatch)
		}
	}
	if closeErr := held.Close(); err == nil && closeErr != nil {
		slog.InfoContext(ctx, "agent plug released its hold on the program late", "program", command.Program, "error", closeErr.Error())
	}
	if err != nil {
		return nil, err
	}
	return cmd, nil
}

// RunCommand runs c's program as the plug's agent program and waits for it
// to exit within ctx. The program starts only from its held file; where the
// Panel manifest's agent_host names a signer, that file's publisher must be
// the signer. A publisher that differs answers ErrNotDeclared and one that
// cannot be read now answers ErrUnavailable; nothing starts in either case.
// A nonzero exit is an *exec.ExitError. Start your agent program only
// through RunCommand.
func RunCommand(ctx context.Context, c Command, stdin io.Reader, stdout, stderr io.Writer) error {
	d := declared.Load()
	if d == nil {
		slog.WarnContext(ctx, "agent plug ran no program: its declaration is not read yet", "program", c.Program)
		return fmt.Errorf("%w: the plug's declaration is not read yet", ErrUnavailable)
	}
	out, err := newOutput(stdout)
	if err != nil {
		return err
	}
	diag, err := newOutput(stderr)
	if err != nil {
		out.abandon()
		return err
	}
	cmd, err := startHeld(ctx, c, d.signer, true, stdin, out.child(), diag.child())
	out.started()
	diag.started()
	if err != nil {
		out.abandon()
		diag.abandon()
		return err
	}
	err = cmd.Wait()
	// A program's descendant can keep the output open after the program
	// exits; the copies end with ctx.
	out.finish(ctx)
	diag.finish(ctx)
	return err
}

// output copies a program's output to a writer through a pipe the plug
// owns, so that its copy ends with the caller's context even while a
// descendant of the program still holds the pipe open.
type output struct {
	w      io.Writer
	r, wr  *os.File
	copied chan struct{}
}

// newOutput makes the pipe for w; a nil w needs none.
func newOutput(w io.Writer) (*output, error) {
	if w == nil {
		return &output{}, nil
	}
	r, wr, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("%w: the program's output: %v", ErrUnavailable, err)
	}
	o := &output{w: w, r: r, wr: wr, copied: make(chan struct{})}
	go func() {
		defer close(o.copied)
		_, _ = io.Copy(w, r)
	}()
	return o, nil
}

// child is the program's end of the pipe, or nil.
func (o *output) child() io.Writer {
	if o.wr == nil {
		return nil
	}
	return o.wr
}

// started closes the plug's copy of the program's end.
func (o *output) started() {
	if o.wr != nil {
		_ = o.wr.Close()
		o.wr = nil
	}
}

// finish waits for the copy until the pipe closes or ctx ends.
func (o *output) finish(ctx context.Context) {
	if o.r == nil {
		return
	}
	select {
	case <-o.copied:
	case <-ctx.Done():
	}
	_ = o.r.Close()
	<-o.copied
}

// abandon ends the copy at once.
func (o *output) abandon() {
	o.started()
	if o.r != nil {
		_ = o.r.Close()
		<-o.copied
	}
}
