package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	config "github.com/openabstractions/abstraction-config/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

const runUsage = `Usage: openabstractions run <app> [folder] [--program EXE] [--read-execute DIR]... [--env NAME]... [-- ARGS...]

Run an application inside its box: a Windows AppContainer for this app and
this folder. The app may change files in the folder (the current folder when
none is given) and reads nothing else of yours until you give it more with
'openabstractions box grant'. Every OA service sees a process in the box,
an interpreter included, as the box: box:<app>/<workspace>. The box has no
network. A file in the folder that has a second name elsewhere (a hard
link, as package caches make) is read-only in the box. When the app ends,
every folder's access list is restored; folders you gave the box stay given
for its next run.

  <app>                 the application's name: lower-case letters, digits
                        and hyphens; also the program on PATH unless --program
  [folder]              the workspace; your home folder and a drive root are
                        refused
  --program EXE         the executable to run
  --read-execute DIR    one more folder the app runs from, such as its runtime
  --env NAME            pass this environment variable into the box; the box
                        receives only the system's, the terminal's and these
  --state-dir DIR       explicit runtime state
  ARGS                  passed to the program
`

const boxUsage = `Usage: openabstractions box open <app> --workspace DIR [options] [-- ARGS...]
       openabstractions box grant <app> <folder> [--workspace DIR] [--read] [--state-dir DIR]
       openabstractions box remove <app> [folder] [--workspace DIR] [--state-dir DIR]
       openabstractions box app <app> [on|off]

The box of <app> in a workspace is the one 'openabstractions run' started
there; the workspace is the current folder when --workspace names none.

  open      start an app whose kept declaration carries a box in that box
            ('openabstractions box open --help').
  grant     give the box one more folder. A running box opens it at once,
            with no restart; the folder stays given for the box's later
            runs. --read gives read and run access instead of change access.
  remove    with a folder, the box stops getting that folder. A running box
            loses it at once, with no restart.
            With no folder, remove the box itself: its stored state, its
            home folder and its access to OA. Stop the box first.
  app       show or set whether OpenAbstractions starts the app in its box
            ('openabstractions box app --help').
`

// boxRoot is the folder of every box's state under the runtime state. With
// no state folder named it lies in the runtime state under the account's
// recorded local data folder (layout.AccountLocalAppData): the program that
// starts this command sets its environment, and a forged LOCALAPPDATA must
// not move the boxes' records, which decide admission (KIT-B7).
func boxRoot(state string) (string, error) {
	if state == "" {
		local, err := layout.AccountLocalAppData()
		if err != nil {
			return "", err
		}
		if state, err = oasetup.RuntimeStateDir("windows", func(string) string { return local }, layout.AccountHome); err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(state) {
		return "", errors.New("the state folder must be an absolute path")
	}
	return filepath.Join(state, "boxes"), nil
}

// boxAdmissionBudget bounds a box's start's wait for its admission. A
// runtime that has not admitted the box by then leaves it without OA's
// services and the program runs: the runtime's endpoints refuse the box's
// processes until the runtime admits it (KIT-B7).
var boxAdmissionBudget = 30 * time.Second

// boxRuntimeWatch is a box's start's watch of the runtime that admits boxes
// under root: one holds the instance claim of the state the root is in
// (RUN-R11). The probe tries the claim once and waits for nothing; a claim it
// cannot read counts as no runtime, and the box runs as it would with none.
// While a runtime holds the claim, a shared hold of it, bounded by ctx, tells
// when that runtime has stopped, crash included.
func boxRuntimeWatch(root string) box.RuntimeWatch {
	claim := filepath.Join(filepath.Dir(root), runtimeClaimName)
	return func(ctx context.Context) <-chan struct{} {
		held, err := cas.LockHeld(claim)
		if err != nil {
			complain("box admission: the runtime's instance claim:", err)
		}
		if !held {
			return nil
		}
		gone := make(chan struct{})
		go func() {
			release, err := cas.LockContext(ctx, claim, true)
			if err != nil {
				return
			}
			release()
			close(gone)
		}()
		return gone
	}
}

// awaitBoxAdmission waits, within boxAdmissionBudget of ctx, until the
// runtime admits the box whose container is sid (KIT-B7). Every outcome but
// the caller's own cancellation lets the program start; name names the box
// in diagnostics.
func awaitBoxAdmission(ctx context.Context, diagnostics io.Writer, root, sid, name string) error {
	admitting, cancel := context.WithTimeout(ctx, boxAdmissionBudget)
	defer cancel()
	_, err := box.WaitForAdmission(admitting, root, sid, boxRuntimeWatch(root))
	switch {
	case err == nil:
	case errors.Is(err, box.ErrTooManyBoxes):
		//unchecked: advice only; the box runs either way
		fmt.Fprintf(diagnostics, "%s cannot reach OA's services because too many boxes exist. Remove boxes you no longer use.\n", name)
	case ctx.Err() != nil:
		return err
	default:
		//unchecked: advice only; the box runs either way
		fmt.Fprintf(diagnostics, "OA's services may not answer %s yet: %v\n", name, err)
	}
	return nil
}

// boxProtected is what no box may be given beside the box root: the runtime
// state in use, every folder of OA's data folder (installer staging, engine
// caches, the host template) and this program's own folder (KIT-B2). The data
// folder is the one under the account's recorded local data folder and the
// one under the LocalAppData known folder, where a person may have moved it;
// the environment names neither.
func boxProtected(root string) []string {
	protected := []string{filepath.Dir(root)}
	for _, local := range []func() (string, error){layout.AccountLocalAppData, layout.LocalAppData} {
		dir, err := local()
		if err != nil {
			continue
		}
		if data, err := config.DataDirFor("windows", func(string) string { return dir }, layout.AccountHome); err == nil {
			protected = append(protected, data)
		}
	}
	if self, err := os.Executable(); err == nil {
		protected = append(protected, filepath.Dir(identity.CanonicalProgramPath(self)))
	}
	return protected
}

func runCommand(args []string, output, diagnostics io.Writer) error {
	var programArgs []string
	for i, a := range args {
		if a == "--" {
			args, programArgs = args[:i], args[i+1:]
			break
		}
	}
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, runUsage)
		return err
	}
	if len(args) == 0 || args[0] == "" || args[0][0] == '-' {
		return oasetup.CommandMistake(diagnostics, "run needs an application name", "openabstractions run --help")
	}
	app := args[0]
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	program := flags.String("program", "", "executable")
	state := flags.String("state-dir", "", "runtime state")
	var readExecute, envNames repeated
	flags.Var(&readExecute, "read-execute", "folder the app runs from")
	flags.Var(&envNames, "env", "variable passed into the box")
	rest := args[1:]
	workspace := ""
	if len(rest) > 0 && rest[0] != "" && rest[0][0] != '-' {
		workspace, rest = rest[0], rest[1:]
	}
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return oasetup.CommandMistake(diagnostics, "run takes one folder; pass program arguments after --", "openabstractions run --help")
	}
	if !identity.ValidBoxApp(app) {
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("%q is not an application name: lower-case letters, digits and hyphens", app), "openabstractions run --help")
	}
	if workspace == "" {
		var err error
		if workspace, err = os.Getwd(); err != nil {
			return err
		}
	}
	workspace, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	exe := *program
	if exe == "" {
		if exe, err = exec.LookPath(app); err != nil {
			return fmt.Errorf("run: %s is not on PATH; name the program with --program: %w", app, err)
		}
	}
	if exe, err = filepath.Abs(exe); err != nil {
		return err
	}
	root, err := boxRoot(*state)
	if err != nil {
		return err
	}
	session, err := box.Open(box.Options{Root: root, App: app, Workspace: workspace, Program: exe, ReadExecute: readExecute,
		Protected: boxProtected(root), Diagnostics: diagnostics})
	if err != nil {
		return err
	}
	b := session.Box()
	if _, err := fmt.Fprintf(diagnostics, "Running %s in its box for %s (%s, container %s).\n", exe, b.Workspace, b.Subject, session.SID()); err != nil {
		_, closeErr := session.Close()
		return errors.Join(err, closeErr)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	// The runtime admits the box's container to OA's services as soon as
	// the box's folder exists; the program starts once it has, or once the
	// wait's budget ends (KIT-B7). With no runtime serving the state the
	// program starts at once, and a runtime admits the box when it starts.
	if err := awaitBoxAdmission(ctx, diagnostics, root, session.SID(), "This box"); err != nil {
		_, closeErr := session.Close()
		return errors.Join(fmt.Errorf("run: %w", err), closeErr)
	}
	process, err := session.Start(ctx, exe, programArgs, box.Environment(os.Environ(), session.Home(), envNames...), "", os.Stdin, os.Stdout, os.Stderr, true)
	if err != nil {
		_, closeErr := session.Close()
		return errors.Join(err, closeErr)
	}
	// Every way out discards pending console input and restores the console modes.
	defer session.ReleaseConsole()
	code, waitErr := process.Wait()
	if exit, known := process.Exit(); waitErr != nil || !known || exit.Unknown != "" {
		// Processes of the box may still run: its grants stay until its
		// next start restores them (KIT-B5).
		return errors.Join(errors.New("run: the box's processes did not all end; its next start restores its folders"), waitErr)
	}
	removal, closeErr := session.Close()
	if closeErr == nil && removal != nil {
		for _, changed := range removal.Changed {
			//unchecked: advice only; the restoration itself succeeded
			fmt.Fprintf(diagnostics, "The access list of %s was changed by someone else while the box ran; it keeps that change.\n", changed)
		}
	}
	if closeErr != nil {
		return closeErr
	}
	if code != 0 {
		return &oasetup.ExitError{Code: code, Err: fmt.Errorf("%s exited with %d", filepath.Base(exe), code)}
	}
	return nil
}

// boxRemoveWait bounds how long box remove waits for a running box's
// sandbox lock before it stops the box (provider kit KIT-B3).
const boxRemoveWait = 10 * time.Second

func boxCommand(args []string, output, diagnostics io.Writer) error {
	if len(args) > 0 && args[0] == "app" {
		return boxAppCommand(args[1:], output, diagnostics)
	}
	if len(args) > 0 && args[0] == "open" {
		return boxOpenCommand(args[1:], output, diagnostics)
	}
	if len(args) == 0 || oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, boxUsage)
		return err
	}
	verb := args[0]
	if verb != "grant" && verb != "remove" {
		return oasetup.CommandMistake(diagnostics, fmt.Sprintf("box has no command %q", verb), "openabstractions box --help")
	}
	args = args[1:]
	if len(args) == 0 || args[0] == "" || args[0][0] == '-' {
		return oasetup.CommandMistake(diagnostics, "box "+verb+" needs an application", "openabstractions box --help")
	}
	app, folder := args[0], ""
	rest := args[1:]
	if len(rest) > 0 && rest[0] != "" && rest[0][0] != '-' {
		folder, rest = rest[0], rest[1:]
	}
	if verb == "grant" && folder == "" {
		return oasetup.CommandMistake(diagnostics, "box grant needs an application and a folder", "openabstractions box --help")
	}
	flags := flag.NewFlagSet("box "+verb, flag.ContinueOnError)
	flags.SetOutput(diagnostics)
	workspace := flags.String("workspace", "", "the box's workspace")
	read := false
	if verb == "grant" {
		flags.BoolVar(&read, "read", false, "read and run access")
	}
	state := flags.String("state-dir", "", "runtime state")
	if err := flags.Parse(rest); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return oasetup.CommandMistake(diagnostics, "box "+verb+" takes one folder", "openabstractions box --help")
	}
	if *workspace == "" {
		var err error
		if *workspace, err = os.Getwd(); err != nil {
			return err
		}
	}
	ws, err := filepath.Abs(*workspace)
	if err != nil {
		return err
	}
	if folder != "" {
		if folder, err = filepath.Abs(folder); err != nil {
			return err
		}
	}
	root, err := boxRoot(*state)
	if err != nil {
		return err
	}
	// The person reads the box as "<app> in <folder>" (ASK-B1).
	name := app + " in " + filepath.Base(ws)
	switch {
	case verb == "grant":
		access := sandbox.Modify
		if read {
			access = sandbox.ReadExecute
		}
		if err := box.GrantFolder(root, app, ws, folder, access, boxProtected(root)); err != nil {
			return err
		}
		_, err = fmt.Fprintf(output, "%s may now use %s.\n", name, folder)
		return err
	case folder != "":
		// The person's command is the caller: the removal waits for a
		// running box until they interrupt it, and at most boxRemoveWait;
		// at that deadline the box is stopped.
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		ctx, stop := context.WithTimeout(ctx, boxRemoveWait)
		defer stop()
		if err := box.RemoveFolder(ctx, root, app, ws, folder); err != nil {
			return err
		}
		_, err = fmt.Fprintf(output, "%s can no longer use %s.\n", name, folder)
		return err
	}
	if err := box.Remove(root, app, ws); errors.Is(err, box.ErrRunning) {
		return fmt.Errorf("%s is running; stop it, then remove the box", name)
	} else if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Removed the box of %s.\n", name)
	return err
}
