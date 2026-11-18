package main

import (
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
)

// packageReadWait is how long one package@1 Read waits for a preparation,
// and packageUnavailableTries how many retryable reads in a row are tried.
const (
	packageReadWait         = 25 * time.Second
	packageUnavailableTries = 10
)

// placeNew puts the finished part file at out, which must not exist: a hard
// link where the volume has them, else a copy into a file created
// exclusively, so an existing file is never replaced.
func placeNew(part, out string) error {
	err := os.Link(part, out)
	if err == nil || errors.Is(err, fs.ErrExist) {
		return err
	}
	src, err := os.Open(part)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(out)
		return err
	}
	if err := dst.Close(); err != nil {
		os.Remove(out)
		return err
	}
	return nil
}

const logsPackageUsage = `Usage: openabstractions logs package [--app NAME] [options]

Save a debug package: the logging service collects the records of one
registered application, or of every application you may read, with crash
records, the context kept around errors and this machine's system log, for
one window. Secrets are redacted and private values left out.

  --app NAME        one registered application (default: every one)
  --since TIME      start of the window, RFC 3339 (default: one hour ago)
  --until TIME      end of the window, RFC 3339 (default: now)
  --source ID       a native source id; repeat for more (default: this
                    platform's application and system logs)
  --private         ask for values marked private; only the person's own
                    log viewer and the application itself receive them
  --out FILE        where to save the zip (default: oa-debug-package-<time>.zip
                    in the current folder); an existing file is never replaced

A window is at most 7 days. --timeout bounds the whole command.
--endpoint and --runtime-program use the common native runtime connection.
`

// sourceList is a repeatable --source.
type sourceList []string

func (s *sourceList) String() string     { return strings.Join(*s, ",") }
func (s *sourceList) Set(v string) error { *s = append(*s, v); return nil }

// platformLogSources are the native sources a package holds by default
// (architect ruling C3 of 2026-11-23).
func platformLogSources() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{"windows/application", "windows/system"}
	case "linux":
		return []string{"linux/system-journal", "linux/user-journal"}
	case "darwin":
		return []string{"macos/oslog"}
	}
	return []string{}
}

// logsPackageCommand prepares a debug package through
// abstraction.logging/package@1 and saves it (LOG-K5).
func logsPackageCommand(args []string, output, diagnostics io.Writer) error {
	if oasetup.ContainsHelp(args) {
		_, err := io.WriteString(output, logsPackageUsage)
		return err
	}
	flags := flag.NewFlagSet("logs package", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var options serviceOptions
	options.bind(flags)
	var app, since, until, out string
	var private bool
	var sources sourceList
	flags.StringVar(&app, "app", "", "registered application name")
	flags.StringVar(&since, "since", "", "RFC 3339 start of the window")
	flags.StringVar(&until, "until", "", "RFC 3339 end of the window")
	flags.Var(&sources, "source", "native source id")
	flags.BoolVar(&private, "private", false, "ask for private values")
	flags.StringVar(&out, "out", "", "file to save the package to")
	positional, err := parsePositional(flags, args)
	if err != nil {
		return badFlag(flags, diagnostics, "logs package", logsPackageUsage, args, err)
	}
	if len(positional) > 0 || options.budget < 0 {
		return flagMistake(diagnostics, "logs package", logsPackageUsage, "name the application with --app; timeout must not be negative")
	}
	now := time.Now()
	from, to := now.Add(-time.Hour), now
	if since != "" {
		if from, err = time.Parse(time.RFC3339Nano, since); err != nil {
			return flagMistake(diagnostics, "logs package", logsPackageUsage, "--since takes an RFC 3339 time")
		}
	}
	if until != "" {
		if to, err = time.Parse(time.RFC3339Nano, until); err != nil {
			return flagMistake(diagnostics, "logs package", logsPackageUsage, "--until takes an RFC 3339 time")
		}
	}
	if !from.Before(to) || to.Sub(from) > time.Duration(wire.PackageWindowMs)*time.Millisecond {
		return flagMistake(diagnostics, "logs package", logsPackageUsage, "the window must start before it ends and cover at most 7 days")
	}
	if len(sources) == 0 {
		sources = platformLogSources()
	}
	if out == "" {
		out = "oa-debug-package-" + now.Format("20060102-150405") + ".zip"
	}
	if _, err := os.Lstat(out); err == nil {
		return fmt.Errorf("logs package: %s already exists; name another file with --out", out)
	}
	request := wire.PackageRequest{AllPrograms: app == "", Programs: []string{}, Since: from.UTC().Format(time.RFC3339Nano), Until: to.UTC().Format(time.RFC3339Nano),
		Sources: []string(sources), PrivateValues: private}
	w := newWaiting(options.budget)
	defer w.stop()
	machine, source, err := options.machine(diagnostics, "logs package", logsPackageUsage)
	if err != nil {
		return err
	}
	if app != "" {
		ctx, cancel := w.call()
		directory, err := machine.ResolveApplicationsV2(ctx, client.Requirements{Scope: client.ScopeLocal})
		cancel()
		if err != nil {
			return notResolved("logs package", source, err)
		}
		ctx, cancel = w.call()
		program, err := appservice.RegisteredApplicationProgram(ctx, applicationsObserver{directory}, app)
		cancel()
		if err != nil {
			return err
		}
		request.Programs = []string{program}
	}
	ctx, cancel := w.call()
	binding, err := machine.ResolveService(ctx, "abstraction.logging/package@1", client.Requirements{Scope: client.ScopeLocal})
	cancel()
	if err != nil {
		return notResolved("logs package", source, err)
	}
	// Read waits up to packageReadWait for the preparation; the transport
	// outlives that wait.
	transport := binding.Transport()
	transport.Timeout = packageReadWait + 5*time.Second
	packages := wire.NewPackagerClient(transport)
	prepared, err := packages.Prepare(request)
	if err != nil {
		return fmt.Errorf("logs package: %w", err)
	}
	if prepared.Outcome != wire.PackageOutcomeAccepted {
		return fmt.Errorf("logs package: the logging service answered %s", prepared.Outcome)
	}
	fmt.Fprintln(diagnostics, "Preparing the debug package.")
	return savePackage(w, packages, prepared.ID, out, output)
}

// savePackage reads the package in chunks into a part file beside out and
// renames it to out once whole.
func savePackage(w *waiting, packages *wire.PackagerClient, id, out string, output io.Writer) error {
	part, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".*.part")
	if err != nil {
		return fmt.Errorf("logs package: %w", err)
	}
	kept := false
	defer func() {
		if !kept {
			part.Close()
			os.Remove(part.Name())
		}
	}()
	var offset int64
	unavailable := 0
	for {
		if err := w.ctx.Err(); err != nil {
			return fmt.Errorf("logs package: %w", err)
		}
		chunk, err := packages.Read(id, offset, packageReadWait.Milliseconds())
		if err != nil {
			return fmt.Errorf("logs package: %w", err)
		}
		switch chunk.Outcome {
		case wire.PackageReadOutcomePreparing:
			continue
		case wire.PackageReadOutcomeUnavailable:
			// A retryable read: a pause, and at most ten in a row.
			if unavailable++; unavailable == packageUnavailableTries {
				return errors.New("logs package: the logging service could not read the package")
			}
			select {
			case <-w.ctx.Done():
			case <-time.After(time.Second):
			}
			continue
		case wire.PackageReadOutcomeData:
			unavailable = 0
		default:
			return fmt.Errorf("logs package: the logging service answered %s", chunk.Outcome)
		}
		if _, err := part.Write(chunk.Data); err != nil {
			return fmt.Errorf("logs package: %w", err)
		}
		offset += int64(len(chunk.Data))
		if chunk.EOF {
			break
		}
		if len(chunk.Data) == 0 {
			return errors.New("logs package: the logging service sent an empty chunk")
		}
	}
	if err := part.Close(); err != nil {
		return fmt.Errorf("logs package: %w", err)
	}
	if err := placeNew(part.Name(), out); err != nil {
		return fmt.Errorf("logs package: %w", err)
	}
	_, err = fmt.Fprintf(output, "Saved %s (%d bytes).\n", out, offset)
	return err
}
