package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// adoptDefinitionPath is the definition a run reads; the Go adoption and the
// Go queued client find the module of its Go binding from it.
var adoptDefinitionPath string

func init() {
	adoptEmitters["go"] = adoptEmitter{path: "go/adopt.go", emit: goAdopt}
}

// goModule reads the module path of the go.mod at dir.
func goModule(dir string) (string, error) {
	f, err := os.Open(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(scan.Text()), "module "); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", fmt.Errorf("%s/go.mod names no module", dir)
}

// goAdopt emits the adoption names into the Go facade package beside the
// definition (go/, package logging): Default, NewDefaultHandler, Resolve,
// Handler.Check and DefaultCloseTimeout over the facade Machine's resolution
// of the adopt service (ruling 2026-11-24 generated-only-2, 5; generated-only-3,
// 10), and Start, StartWith and Stop. Start installs the resolved slog handler
// as the default logger; Stop, deferred directly in main, recovers a panic of
// main's goroutine, reports it through the generated crash client and panics
// again with the same value, then drains the handler. Go offers no hook for a
// panic on another goroutine or a fatal runtime error; OA's own Go services
// leave those to their supervisor's crash output (LOG-S18).
func goAdopt(def *Definition) (string, error) {
	sink, crash, report, err := adoptServices(def)
	if err != nil {
		return "", err
	}
	// The timeouts come from the definition's constants (M1).
	if _, err := adoptConstants(def); err != nil {
		return "", err
	}
	module, err := goModule(filepath.Join(filepath.Dir(adoptDefinitionPath), "go"))
	if err != nil {
		return "", err
	}
	path, _ := namespacedOutput(backends[0], def.Namespaces, "")
	wire := module + "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Dir(path)), "go/")
	return fmt.Sprintf(`// Package logging adopts OA logging in a Go program. The program keeps
// log/slog; this package supplies the slog handler that sends each record to
// %[7]s, resolved through the facade:
//
//	defer logging.Start("my-app").Stop()
package logging

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"
	"time"

	facadewire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-identity/listen"
	wire %[1]q
)

// DefaultCloseTimeout bounds Handler.Close when its context has no deadline:
// the definition's %[8]s [LOG-S12].
const DefaultCloseTimeout = time.Duration(wire.%[8]s) * time.Millisecond

// Default returns a handler bound lazily to the resolved logging service.
// Handle queues each record and returns at once. An AsyncSink binds in the
// background, starts a stopped installed runtime, retries and rebinds while the
// service is absent, and reports each transition on standard error [LOG-S11,
// LOG-S12, LOG-S13]. Nothing falls back to a file or stderr. Close returns the
// resolution error when records were logged and the handler never bound, and
// Check returns it at once.
//
// Default returns the *Handler so the program can drain it before exit:
//
//	h := logging.Default("my-app")
//	defer h.Close(context.Background())
//	slog.SetDefault(slog.New(h))
func Default(program string) *Handler {
	return NewDefaultHandler(&Options{Program: program})
}

// NewDefaultHandler is Default with Options: Machine names the facade Machine
// it resolves %[7]s through, and OnFailure, OnRecovery and OnOverflow replace
// the standard-error reporter.
func NewDefaultHandler(opts *Options) *Handler {
	return newAdoptedHandler(opts)
}

// Resolve selects the installed runtime and resolves %[7]s now, returning a
// handler bound to that service. It is the eager form of the handler Default
// returns, for a program that reports at startup whether its logging was
// adopted. A selection, trust or resolution failure is returned; a
// *resolution.Error carries the resolver's typed status. Once bound,
// records are delivered as Default delivers them [LOG-S12].
func Resolve(ctx context.Context, program string) (*Handler, error) {
	handler := NewDefaultHandler(&Options{Program: program})
	if err := handler.Check(ctx); err != nil {
		return nil, err
	}
	return handler, nil
}

// Check resolves a handler whose service binding is selected lazily (Default,
// NewDefaultHandler) now, within ctx, and reports why it cannot deliver. A
// handler over any other sink has nothing to resolve and returns nil. A
// successful binding is kept for later records.
func (h *Handler) Check(ctx context.Context) error {
	if sink, ok := h.sink.(*adoptedSink); ok {
		return sink.check(ctx)
	}
	return nil
}

// Started is a program's adopted logging (LOG-S17).
type Started struct {
	handler *Handler
	machine resolution.ServiceResolver
	program string
}

// Start adopts OA logging in one statement:
//
//	defer logging.Start("my-app").Stop()
//
// It installs Default(program) as slog's default handler. Records queue at
// once and bind in the background [LOG-S11, LOG-S12]; with no runtime, the
// handler's standard-error line and Stop report the resolution error.
func Start(program string) *Started {
	return start(program, resolution.Discover())
}

// StartWith is Start at an explicit resolver endpoint, trusting it by server,
// through resolution.NewVerified: for tests and programs that name their runtime.
// It never selects or starts the installed runtime.
func StartWith(program, endpoint string, server listen.ServerExpectation) *Started {
	return start(program, resolution.NewVerified(endpoint, server))
}

func start(program string, machine resolution.ServiceResolver) *Started {
	h := NewDefaultHandler(&Options{Program: program, Machine: machine})
	slog.SetDefault(slog.New(h))
	return &Started{handler: h, machine: machine, program: program}
}

// Stop drains the handler before the program ends. Deferred directly in
// main, it also recovers a panic of main's goroutine, drains the handler
// for at most %[5]s, reports the panic through %[2]s %[3]s with its stack,
// within %[6]s, and panics again with the same value (LOG-S18).
func (s *Started) Stop() {
	if p := recover(); p != nil {
		stack := debug.Stack()
		// The records queued before the panic reach the service first, so
		// the store keeps them as the crash's context (LOG-S16).
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(wire.%[5]s)*time.Millisecond)
		s.close(ctx)
		cancel()
		s.report(p, stack)
		panic(p)
	}
	s.close(context.Background())
}

func (s *Started) report(p interface{}, stack []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(wire.%[6]s)*time.Millisecond)
	defer cancel()
	binding, err := s.machine.ResolveService(ctx, %[2]q, resolution.Requirements{Scope: facadewire.ScopeLocal})
	if err == nil {
		err = wire.New%[4]sClient(binding.Transport().WithContext(ctx)).ReportPanic(s.program, p, stack)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "abstraction.logging: crash not reported: %%v\n", err)
	}
}

func (s *Started) close(ctx context.Context) {
	if _, err := s.handler.Close(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "abstraction.logging: %%v\n", err)
	}
}
`, wire, crash.WireName, report.Name, crash.Name, goName("crash_flush_timeout_ms"), goName("crash_report_timeout_ms"), sink.WireName, goName("default_close_timeout_ms")), nil
}
