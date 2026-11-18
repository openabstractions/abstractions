package plug

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/oatest/agent"
)

// Main checks your two documents, the application manifest and the Panel
// manifest (JSON, as oatest/agent.CheckDocuments accepts them), registers
// the plug with OpenAbstractions on its first start, calls Run, and returns
// the process exit code. It knows three command lines besides an empty one:
// InstanceArgument from OpenAbstractions, ConnectionRemoveArgument from the
// integration's uninstaller, and "--state-dir <folder>" from the entry
// OpenAbstractions saves in an agent's settings, and the setup command
// lines of an earlier Panel (former_setup.go). Any other command line
// prints one line and returns 2.
func Main(host Host, application, panel []byte) int {
	// Every command line runs under the checked Panel manifest's
	// declaration: RunCommand and DeclaredProgram read it. Documents that do
	// not check declare nothing, and RunCommand then starts nothing.
	docs, docsErr := agent.CheckDocuments(application, panel)
	checked := docsErr == nil && docs.Panel != nil
	if checked {
		declareAgent(docs.Panel.AgentHost)
		if s, ok := parseFormerSetup(docs.Panel.Name, os.Args[1:]); ok {
			return formerSetupMain(host, s)
		}
	}
	if !knownArguments(os.Args[1:]) {
		fmt.Fprintf(os.Stderr, "%s does not know the command %q. It is started by an agent app or by OpenAbstractions.\n", filepath.Base(os.Args[0]), os.Args[1])
		return 2
	}
	if len(os.Args) == 2 && os.Args[1] == ConnectionRemoveArgument {
		if !checked {
			fmt.Fprintf(os.Stderr, "agent plug: its documents do not pass the agent contract, so the removal finds no program and the app's settings may still start this helper: %v\n", docsErr)
			return 1
		}
		return removeConnection(host)
	}
	if len(os.Args) == 2 && os.Args[1] == boxChatArgument {
		boxed, ok := boxChatOf(host)
		if host == nil || !ok {
			fmt.Fprintln(os.Stderr, "agent plug: a box chat start needs its chat and its key")
			return 2
		}
		host = boxed
	}
	return main(host, application, panel)
}

// removeConnection takes the helper's entry out of the app's settings and
// returns the exit code: 0 when it is out, 1 with one line otherwise.
func removeConnection(host Host) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if host == nil {
		fmt.Fprintln(os.Stderr, "agent plug: no app to take the connection out of")
		return 1
	}
	if err := host.RemoveConnection(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "agent plug: the app's settings still start this helper: %v\n", err)
		return 1
	}
	return 0
}

// knownArguments reports a command line Main serves.
func knownArguments(args []string) bool {
	switch len(args) {
	case 0:
		return true
	case 1:
		return args[0] == InstanceArgument || args[0] == ConnectionRemoveArgument || args[0] == boxChatArgument
	case 2:
		return args[0] == "--state-dir" && filepath.IsAbs(args[1])
	}
	return false
}

// main is the plug process's entry: it makes the process's one root
// context, ended by an interrupt.
func main(host Host, application, panel []byte) int {
	docs, err := agent.CheckDocuments(application, panel)
	if err != nil || docs.Panel == nil {
		fmt.Fprintln(os.Stderr, "agent plug: its documents do not pass the agent contract:", err)
		return 2
	}
	if docs.Application != nil {
		agentconn.SetApplicationTitle(docs.Application.Title)
		agentconn.SetHandoverReadiness(time.Duration(docs.Application.Host.ReadinessDeadlineMs) * time.Millisecond)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if host != nil {
		// Registration is display and listing data. It runs beside serving,
		// so the MCP connection answers at once while the runtime starts or
		// restarts. A plug that cannot register still serves, and the line
		// says why.
		registering, endRegistering := context.WithCancel(ctx)
		defer endRegistering()
		// The registration is recorded before serving starts, so an agent
		// presence the runtime refuses while it runs waits for its outcome.
		registered := agentconn.OwnRegistrationPending()
		slog.InfoContext(ctx, "agent plug started; registering with OpenAbstractions", "pid", os.Getpid())
		go func() {
			err := registerPlug(registering)
			registered(err == nil)
			if err != nil && registering.Err() == nil {
				slog.WarnContext(registering, "agent plug registration", "error", err.Error())
			}
		}()
	}
	if err := Run(ctx, host, *docs.Panel); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "agent plug pid=%d: %v\n", os.Getpid(), err)
		return 1
	}
	return 0
}

// registerPlug is the registration main runs; tests replace it.
var registerPlug = register

// register asks OpenAbstractions to register this program. The runtime reads
// the two documents from the verified program file. A program already
// registered answers conflict, which leaves its record as it is.
func register(ctx context.Context) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "agent plug registration waits for the OpenAbstractions runtime")
	binding, err := plugruntime.Machine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "agent plug registration reached the runtime")
	return registerWith(ctx, applications.NewApplicationsClient(binding.Transport().WithContext(ctx)), program)
}

// namePending is the runtime's refusal while the person has not yet answered
// the question for the app's new name. The runtime holds the request and
// applies it after the person's Allow.
const namePending = "name_pending"

// registrar is the part of applications@3 registration uses.
type registrar interface {
	Register(applications.RegisterRequest) (applications.Change, error)
	ObserveOwn(cursor string, waitMs int64) (applications.OwnRegistrationPage, error)
	ObserveOwnWithPrevious(previous applications.OwnRegistrationPage) (applications.OwnRegistrationPage, error)
}

// registerWith registers program through c. It reads its own registration
// page before each Register, so an answer that lands between the Register
// and the wait moves that page's cursor and the wait returns at once. While
// its name waits for the person, it parks ObserveOwn on that page. The
// runtime wakes it when the person answers: after Allow the held request is
// registered, and after a Deny or an expiry the cursor moves. On each wake
// the plug registers once more; a refusal other than name_pending ends the
// wait with one line.
func registerWith(ctx context.Context, c registrar, program string) error {
	waited := false
	for {
		page, err := c.ObserveOwn("", 0)
		if err != nil {
			return err
		}
		change, err := c.Register(applications.RegisterRequest{Program: program})
		if err != nil {
			return err
		}
		switch {
		case change.Outcome == applications.OutcomeApplied || change.Outcome == applications.OutcomeConflict:
			if waited {
				slog.InfoContext(ctx, "agent plug registered after the person's answer", "outcome", change.Outcome.String())
			} else {
				slog.InfoContext(ctx, "agent plug registered", "outcome", change.Outcome.String())
			}
			return nil
		case change.Reason != namePending:
			slog.InfoContext(ctx, "agent plug registration ends", "outcome", change.Outcome.String(), "reason", change.Reason)
			return errors.New(change.Outcome.String() + ": " + change.Reason)
		}
		slog.InfoContext(ctx, "agent plug registration waits for the person's answer to the app's name")
		waited = true
		if err := awaitOwnChange(ctx, c, page); err != nil {
			return err
		}
	}
}

// awaitOwnChange parks until the program's own registration moves from
// page, read before the Register. A parked wait has no end of its own; the
// session or ctx ends it.
func awaitOwnChange(ctx context.Context, c registrar, page applications.OwnRegistrationPage) error {
	for ctx.Err() == nil {
		if page.Outcome != applications.OutcomePage {
			return errors.New("observe own registration: " + page.Outcome.String() + ": " + page.Reason)
		}
		next, err := c.ObserveOwnWithPrevious(page)
		if err != nil {
			return err
		}
		if next.Outcome == applications.OutcomeStale || next.Cursor != page.Cursor {
			return nil
		}
		page = next
	}
	return ctx.Err()
}
