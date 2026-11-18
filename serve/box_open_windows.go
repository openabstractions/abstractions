//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"time"

	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
)

// boxLaunch is one start of an app in its box: the app's kept declaration
// names the box and its program, the launcher's guest data names the app's
// own settings, and the runtime fills in its own values.
type boxLaunch struct {
	app, title, workspace, program  string
	args, readExecute               []string
	state, endpoint, runtimeProgram string
	newWindow                       bool
	// relaunch is this command's arguments, for --new-window.
	relaunch []string
	// guest writes the app's own files into the box's home and returns the
	// box's environment over base.
	guest func(ctx context.Context, base []string, values boxValues) ([]string, error)
	// protected names more paths no grant of the box may reach.
	protected []string
	// launchFiles are files the launch read, and seeds files it copies into
	// the box's home: the box may have written neither (step 10b S2).
	launchFiles, seeds []string
	// prepare runs once before the box opens, under the launch's proof, with
	// the runtime state the box is judged in.
	prepare func(state string)
	// attach, when set, serves beside the box from before its program
	// starts until it ends; started receives the program's process.
	attach func(ctx context.Context, opened boxOpened) (started func(*supervision.Process), closeAttached func() error, err error)
}

// boxOpened is an open box, for an attached server.
type boxOpened struct {
	session   *box.Session
	values    boxValues
	selection bootstrap.Selection
	// authority holds the paths no folder of the box may overlap beside its
	// protected paths: the installation and the folders it runs from.
	authority []string
	program   string
}

// boxLaunchNonce is one launch's random identity.
func boxLaunchNonce() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

// boxRuntime is the selected runtime the box reaches: the installed one, or
// the explicit same-account runtime the launch named.
func boxRuntime(ctx context.Context, endpoint, runtimeProgram string, self identity.User) (bootstrap.Selection, error) {
	if endpoint == "" {
		return bootstrap.SelectInstalled(ctx)
	}
	program := identity.CanonicalProgramPath(runtimeProgram)
	if !filepath.IsAbs(program) || identity.LocalPath(program) != nil {
		return bootstrap.Selection{}, errors.New("box open: absolute local runtime program required")
	}
	if err := programfiles.CheckPlainPath(program); err != nil {
		return bootstrap.Selection{}, err
	}
	return bootstrap.Selection{Endpoint: endpoint, EndpointFromEnvironment: true,
		Server: listen.ServerExpectation{Principal: self, Program: program}}, nil
}

// startBoxLaunch opens the app's box for the workspace, starts its kept
// program there and waits for it to end.
func startBoxLaunch(l boxLaunch, output, diagnostics io.Writer) (result error) {
	ownerProgram, err := os.Executable()
	if err != nil {
		return err
	}
	ownerProgram = identity.CanonicalProgramPath(ownerProgram)
	if l.newWindow {
		return launchThroughShellVisible(ownerProgram, filepath.Dir(ownerProgram), l.relaunch...)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	workspace := identity.CanonicalProgramPath(filepath.Clean(l.workspace))
	state := l.state
	if state == "" {
		// The installed runtime's state, as the OS records the account's
		// folders: the box root and the box state are judged there
		// (BOX-ENV-FOLDER-LOOKUPS).
		root, err := boxRoot("")
		if err != nil {
			return err
		}
		state = filepath.Dir(root)
	}
	choice, err := appBoxSelection(ctx, state, l.app)
	if err != nil {
		var undecodable *appBoxUndecodable
		if !errors.As(err, &undecodable) {
			return unreadableBoxSettings(ctx, appBoxPath(state))
		}
		complain("box open: the box state:", err)
	}
	if choice.source == applications.BoxSourcePerson && !choice.boxed {
		if l.title == "" {
			l.title = l.app
		}
		if l.program == "" {
			return fmt.Errorf("%s runs outside its box as you chose; name its program with --program", l.title)
		}
		return startAppUnboxed(ctx, state, l.app, l.title, choice, l.program, l.args, workspace, diagnostics)
	}
	self, err := identity.Self()
	if err != nil {
		return err
	}
	releaseSettings, err := selectedStateGuard(ctx, l.state)
	if err != nil {
		return err
	}
	defer releaseSettings()
	core, coreProof, err := holdKeptBox(ctx, state, l.app, l.program)
	if errors.Is(err, errNoBoxProgram) {
		complain("box open: no_box_program")
		return err
	} else if err != nil {
		return errKeptBoxImage
	}
	defer core.Close()
	if l.title == "" {
		l.title = coreProof.title()
	}
	program := core.program
	installRoot := filepath.Dir(program)
	// The declaration names the program on a signed runtime, so the launch
	// holds it whoever chose the box; a box the person chose gets no widening.
	declaration, err := coreProof.holdBoxDeclaration(ctx, core)
	if err != nil {
		complain("box open: the kept box declaration is unavailable", err)
		return err
	}
	defer declaration.close()
	if choice.source == applications.BoxSourcePerson {
		declaration.widenings = nil
	}
	selection, err := boxRuntime(ctx, l.endpoint, l.runtimeProgram, self)
	if err != nil {
		return err
	}
	launch, err := boxLaunchNonce()
	if err != nil {
		return err
	}
	root, err := boxRoot(l.state)
	if err != nil {
		return err
	}
	// A box cannot change its own next launch (step 10b ruling S2).
	for _, file := range l.launchFiles {
		if err := box.CheckLaunchFile(root, declaration.app, workspace, file, false); err != nil {
			return fmt.Errorf("box open: the guest data: %w", err)
		}
	}
	for _, file := range l.seeds {
		if err := box.CheckLaunchFile(root, declaration.app, workspace, file, true); err != nil {
			return fmt.Errorf("box open: a seed: %w", err)
		}
	}
	// The workspace is the person's yes (sandboxing ruling O3); it may not
	// hold the installation the box runs or a folder it runs from.
	authority := []string{installRoot}
	// A folder the app runs from outside its program's folder, such as an
	// application's own package cache, is read there, with write-attributes
	// when the app's box declaration widens it (Bun 1.3.14 opens every module
	// it imports with FILE_WRITE_ATTRIBUTES).
	var readExecute, attributes []string
	for _, dir := range l.readExecute {
		dir = identity.CanonicalProgramPath(filepath.Clean(dir))
		authority = append(authority, dir)
		if inside, err := identity.Within(dir, installRoot); err != nil {
			return err
		} else if inside {
			continue
		}
		if slices.ContainsFunc(declaration.widenings, func(w box.Widening) bool { return w.Kind == box.WriteAttributes }) {
			attributes = append(attributes, dir)
		} else {
			readExecute = append(readExecute, dir)
		}
	}
	if err := rejectBoxAuthorityOverlap(l.title, workspace, authority); err != nil {
		return err
	}
	protected := append(append(boxProtected(root), l.protected...), selection.Server.Program, ownerProgram)
	boxOptions := box.Options{Root: root, App: declaration.app, Workspace: workspace, Program: program,
		Keep: coreProof.record, Revision: coreProof.revision, ReadExecute: readExecute, ReadExecuteAttributes: attributes, Widenings: declaration.widenings,
		Protected: protected, Diagnostics: diagnostics}
	var session *box.Session
	err = coreProof.withCurrent(ctx, state, core, program, &declaration, &choice, func() error {
		if l.prepare != nil {
			l.prepare(state)
		}
		opened, err := box.Open(boxOptions)
		session = opened
		return err
	})
	if errors.Is(err, box.ErrWorkspace) {
		return fmt.Errorf("start %s in a project folder: %w", l.title, err)
	} else if err != nil {
		return err
	}
	b := session.Box()
	closed := false
	defer func() {
		if !closed {
			_, closeErr := session.Close()
			result = errors.Join(result, closeErr)
		}
	}()
	if _, err := fmt.Fprintf(diagnostics, "Starting the official program %s in its box for %s (%s).\n", program, b.Workspace, b.Subject); err != nil {
		return err
	}
	values := boxValues{Home: session.Home(), Subject: b.Subject, Launch: launch, Launcher: ownerProgram, Account: self.SID,
		RuntimeEndpoint: selection.Endpoint, RuntimeProgram: selection.Server.Program, RuntimeAccount: selection.Server.Principal.SID}
	guest := l.guest
	if guest == nil {
		guest = boxGuest{}.apply
	}
	env, err := guest(ctx, os.Environ(), values)
	if err != nil {
		return err
	}
	started := func(*supervision.Process) {}
	if l.attach != nil {
		var closeAttached func() error
		started, closeAttached, err = l.attach(ctx, boxOpened{session: session, values: values, selection: selection, authority: authority, program: program})
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, closeAttached()) }()
	}
	// The runtime admits the box's container to OA's services once the box's
	// folder exists; the app starts once it has (KIT-B7).
	if _, err := box.WaitForAdmission(root, session.SID(), 5*time.Second); errors.Is(err, box.ErrTooManyBoxes) {
		//unchecked: advice only; the box runs either way
		fmt.Fprintf(diagnostics, "%s cannot reach OA's services because too many boxes exist. Remove boxes you no longer use.\n", l.title)
	} else if err != nil {
		//unchecked: advice only; the box runs either way
		fmt.Fprintf(diagnostics, "OA's services may not answer %s yet: %v\n", l.title, err)
	}
	var process *supervision.Process
	err = coreProof.withCurrent(ctx, state, core, program, &declaration, &choice, func() error {
		begun, err := session.Start(ctx, core.program, l.args, env, "", os.Stdin, os.Stdout, os.Stderr, true)
		process = begun
		return err
	})
	if err != nil {
		return err
	}
	//unchecked: the box has started; the proof it rested on is released
	_ = declaration.close()
	started(process)
	code, waitErr := process.Wait()
	if exit, known := process.Exit(); waitErr != nil || !known || exit.Unknown != "" {
		// Processes of the box may still run: its grants stay until its next
		// start restores them (KIT-B5).
		closed = true
		session.ReleaseConsole()
		return errors.Join(fmt.Errorf("%s: the box's processes did not all end; its next start restores its folders", l.title), waitErr)
	}
	closed = true
	removal, closeErr := session.Close()
	if closeErr != nil {
		return closeErr
	}
	if removal != nil {
		for _, changed := range removal.Changed {
			//unchecked: advice only; the restoration itself succeeded
			fmt.Fprintf(diagnostics, "The access list of %s was changed by someone else while %s ran; it keeps that change.\n", changed, l.title)
		}
	}
	if _, err := fmt.Fprintf(output, "%s ended; the access lists of its folders are restored.\n", l.title); err != nil {
		return err
	}
	if code != 0 {
		return &exitError{code: code, err: fmt.Errorf("%s exited with %d", filepath.Base(program), code)}
	}
	return nil
}

// startAppUnboxed runs the app's program as the person in the workspace,
// for an app the person runs outside its box (owner decision 2026-11-23).
func startAppUnboxed(ctx context.Context, state, app, title string, choice appBoxChoice, program string, args []string, workspace string, diagnostics io.Writer) error {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = workspace, os.Stdin, os.Stdout, os.Stderr
	err := withCurrentBoxChoice(ctx, state, app, choice, func() error {
		if _, err := fmt.Fprintf(diagnostics, "%s runs as you in %s, with no box.\n", title, workspace); err != nil {
			return err
		}
		return cmd.Start()
	})
	if err != nil {
		return err
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &exitError{code: exit.ExitCode(), err: fmt.Errorf("%s exited with %d", filepath.Base(program), exit.ExitCode())}
	}
	return err
}
