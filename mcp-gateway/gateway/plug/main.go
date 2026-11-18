package plug

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"
	"log/slog"
	"os"
	"os/signal"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/oatest/agent"
)

// Main checks your two documents, the application manifest and the Panel
// manifest (JSON, as oatest/agent.CheckDocuments accepts them), registers
// the plug with OpenAbstractions on its first start, calls Run, and returns
// the process exit code.
func Main(host Host, application, panel []byte) int {
	return main(host, application, panel)
}

// main is the plug process's entry: it makes the process's one root
// context, ended by an interrupt.
func main(host Host, application, panel []byte) int {
	docs, err := agent.CheckDocuments(application, panel)
	if err != nil || docs.Panel == nil {
		fmt.Fprintln(os.Stderr, "agent plug: its documents do not pass the agent contract:", err)
		return 2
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
		go func() {
			if err := registerPlug(registering); err != nil && registering.Err() == nil {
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
	binding, err := plugruntime.Machine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return err
	}
	change, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Register(applications.RegisterRequest{Program: program})
	if err != nil {
		return err
	}
	if change.Outcome != applications.OutcomeApplied && change.Outcome != applications.OutcomeConflict {
		return errors.New(change.Outcome.String() + ": " + change.Reason)
	}
	return nil
}
