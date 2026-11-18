package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

const usage = "Usage: logging-quickstart [--runtime-program PATH] [RUNTIME_ENDPOINT]\n       logging-quickstart --program"

func main() {
	if ownedHost() {
		return
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run writes one event through the development runtime the facade selects
// [FAC-B5] and reads it back. It returns the exit status: 0 when the event
// was read back, 2 for a usage error and 1 for any other failure.
func run(args []string, stdout, stderr io.Writer) int {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.Abs(exe)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if len(args) == 1 && args[0] == "--program" {
		// The path the runtime observes, 8.3 short names expanded, so a rights
		// rule written from this output names the same program.
		fmt.Fprintln(stdout, identity.CanonicalProgramPath(exe))
		return 0
	}
	flags := flag.NewFlagSet("logging-quickstart", flag.ContinueOnError)
	flags.SetOutput(stderr)
	runtimeProgram := flags.String("runtime-program", "", "verify the selected runtime as this account's named executable")
	flags.Usage = func() { fmt.Fprintln(stderr, usage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 1 {
		flags.Usage()
		return 2
	}
	endpoint, _ := bootstrap.DevelopmentEndpoint(flags.Arg(0))
	if endpoint == "" {
		fmt.Fprintln(stderr, bootstrap.ErrNoDevelopmentRuntime)
		flags.Usage()
		return 2
	}
	machine := client.NewUnverified(endpoint)
	if *runtimeProgram != "" {
		selected, err := bootstrap.SelectDevelopment(endpoint, *runtimeProgram)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		machine = client.NewVerified(selected.Endpoint, selected.Server)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := writeAndReadBack(ctx, machine, stdout); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

// writeAndReadBack writes one event with a unique event_id and pages the
// retained history until that event appears or ctx ends.
func writeAndReadBack(ctx context.Context, machine *facade.Machine, stdout io.Writer) error {
	need := facade.Requirements{Scope: facade.ScopeLocal}
	sink, err := machine.ResolveLoggingSink(ctx, need)
	if err != nil {
		return err
	}
	eventID := fmt.Sprintf("quickstart-%d-%d", time.Now().UTC().UnixNano(), os.Getpid())
	message := "worker started"
	if err := sink.WithContext(ctx).Write(logwire.Record{Schema: 1, Time: logwire.FormatTimestamp(time.Now()), Msg: message,
		Attrs:    map[string]string{"component": "quickstart", "event_id": eventID},
		Identity: []logwire.Attestation{{By: "self", UID: -1, GID: -1, PID: -1}},
	}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote: %s (%s)\n", message, eventID)

	// The runtime holds the application's records of every level in memory,
	// and the application reads its own there with no grant (LOG-P11).
	if served, err := readBackFromMemory(ctx, machine, eventID, stdout); served {
		return err
	}
	// A runtime without the memory read is read from retained history.
	history, err := machine.ResolveLoggingReader(ctx, need)
	if err != nil {
		return err
	}
	cursor := ""
	for {
		page, err := history.WithContext(ctx).Read(cursor, 256, 65536)
		if err != nil {
			return err
		}
		if page.Outcome != logwire.PageOutcomePage {
			return fmt.Errorf("history returned %s", page.Outcome)
		}
		for _, record := range page.Records {
			if record.Attrs["event_id"] == eventID {
				fmt.Fprintf(stdout, "read back: %s (component=%s)\n", record.Msg, record.Attrs["component"])
				return nil
			}
		}
		cursor = page.Next
		if !page.AtEnd {
			continue
		}
		select {
		case <-ctx.Done():
			return errors.New("record was not retained before the deadline")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// readBackFromMemory pages the program's own memory ring until the event
// appears or ctx ends, waiting at the ring's end. served is false when the
// runtime offers no memory read.
func readBackFromMemory(ctx context.Context, machine *facade.Machine, eventID string, stdout io.Writer) (served bool, err error) {
	reader, err := machine.ResolveLoggingReaderV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return false, nil
	}
	program, err := os.Executable()
	if err != nil {
		return false, nil
	}
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(program)}
	cursor := ""
	for {
		wait := int64(30000)
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(max(time.Until(deadline)-200*time.Millisecond, 0).Milliseconds(), 30000)
		}
		page, err := reader.WithContext(ctx).ReadMemory(target, cursor, 256, 65536, false, wait)
		if err != nil {
			var service *logwire.ServiceError
			if errors.As(err, &service) && service.Code == logwire.ServiceErrorCodeUnknownMethod && cursor == "" {
				return false, nil
			}
			return true, err
		}
		if page.Outcome == logwire.HistoryPageOutcomeUnsupported && cursor == "" {
			return false, nil
		}
		if page.Outcome != logwire.HistoryPageOutcomePage {
			return true, fmt.Errorf("memory read returned %s", page.Outcome)
		}
		for _, record := range page.Records {
			if record.Attrs["event_id"] == eventID {
				fmt.Fprintf(stdout, "read back: %s (component=%s)\n", record.Msg, record.Attrs["component"])
				return true, nil
			}
		}
		cursor = page.Next
		if page.AtEnd && wait == 0 || ctx.Err() != nil {
			return true, errors.New("record was not held before the deadline")
		}
	}
}
