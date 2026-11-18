package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	facadewire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	logging "github.com/openabstractions/abstraction-logging/go"
	wire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// The Panel logs the way any app adopts OA logging: one handler from
// logging.NewDefaultHandler, installed as slog's default. Every kind of start
// calls startPanelLogging once. The handler queues records in its bounded
// queue while the runtime does not answer, delivers them once it binds and
// writes one record that counts what it dropped. The standard library's log
// package writes through the same default at INFO.

// panelResolver resolves through the Panel's current Machine at each call,
// so a runtime named by -runtime-endpoint after the route starts is used.
type panelResolver struct{}

func (panelResolver) ResolveService(ctx context.Context, contract string, need resolution.Requirements) (resolution.Binding, error) {
	return panelMachine().ResolveService(ctx, contract, need)
}

var (
	panelRouteMu sync.Mutex
	panelRoute   *panelLogging
)

// sharedPanelHandler is the started route's handler, or nil before a start.
func sharedPanelHandler() *logging.Handler {
	panelRouteMu.Lock()
	defer panelRouteMu.Unlock()
	if panelRoute == nil {
		return nil
	}
	return panelRoute.handler
}

// panelFatal records err as an ERROR, delivers the queued records and ends
// the process with exit code 1.
func panelFatal(err any) {
	panelRouteMu.Lock()
	route := panelRoute
	panelRouteMu.Unlock()
	if route == nil {
		//unchecked: before the route starts, standard error is the only place
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	slog.Error(fmt.Sprint(err), "component", "start")
	route.close(logging.DefaultCloseTimeout)
	os.Exit(1)
}

// panelLogging is one started route. Stop must be deferred directly in the
// function that started it.
type panelLogging struct {
	handler  *logging.Handler
	previous *slog.Logger
}

// startPanelLogging installs the Panel's route with start as the component
// of records that name none: window, presenter, background, connection or
// menu. Standard error receives a copy only when it is a terminal.
func startPanelLogging(start string) *panelLogging {
	h := logging.NewDefaultHandler(&logging.Options{Program: panelProgram, Machine: panelResolver{}})
	var terminal io.Writer
	if stderrIsTerminal() {
		terminal = os.Stderr
	}
	route := &panelLogging{handler: h, previous: slog.Default()}
	panelRouteMu.Lock()
	panelRoute = route
	panelRouteMu.Unlock()
	slog.SetDefault(slog.New(newPanelRecordHandler(h, start, terminal)))
	return route
}

// Stop delivers what is queued. A panic of the starting goroutine is
// delivered with its records, reported through abstraction.logging/crash@1
// and raised again.
func (l *panelLogging) Stop() {
	if p := recover(); p != nil {
		stack := debug.Stack()
		slog.Error("the Panel stopped on a panic", "component", "crash", "cause", fmt.Sprint(p))
		l.close(time.Duration(wire.CrashFlushTimeoutMs) * time.Millisecond)
		reportPanelPanic(p, stack)
		panic(p)
	}
	l.close(logging.DefaultCloseTimeout)
}

// close delivers the queued records within budget and puts the earlier
// logger back.
func (l *panelLogging) close(budget time.Duration) {
	panelRouteMu.Lock()
	if panelRoute == l {
		panelRoute = nil
	}
	panelRouteMu.Unlock()
	slog.SetDefault(l.previous)
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	if _, err := l.handler.Close(ctx); err != nil {
		//unchecked: standard error is the last place left to say the records were lost
		fmt.Fprintf(os.Stderr, "abstraction.logging: %v\n", err)
	}
}

func reportPanelPanic(p any, stack []byte) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(wire.CrashReportTimeoutMs)*time.Millisecond)
	defer cancel()
	binding, err := panelResolver{}.ResolveService(ctx, "abstraction.logging/crash@1", resolution.Requirements{Scope: facadewire.ScopeLocal})
	if err == nil {
		err = wire.NewCrashReporterClient(binding.Transport().WithContext(ctx)).ReportPanic(panelProgram, p, stack)
	}
	if err != nil {
		//unchecked: standard error is the last place left to say the crash was not reported
		fmt.Fprintf(os.Stderr, "abstraction.logging: crash not reported: %v\n", err)
	}
}

// panelStartKind names the component of a Panel start's own records.
func panelStartKind(background, menu bool) string {
	switch {
	case background:
		return "background"
	case menu && runtime.GOOS == "darwin":
		return "menu"
	}
	return "window"
}

func stderrIsTerminal() bool {
	info, err := os.Stderr.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// panelRecordHandler gives each record a component, keeps the account's home
// folder out of messages and attributes, and copies records to a terminal.
type panelRecordHandler struct {
	next     slog.Handler
	terminal slog.Handler
	start    string
	home     []string
	attrs    []slog.Attr
}

func newPanelRecordHandler(next slog.Handler, start string, terminal io.Writer) *panelRecordHandler {
	h := &panelRecordHandler{next: next, start: start}
	if terminal != nil {
		h.terminal = slog.NewTextHandler(terminal, nil)
	}
	if home, err := layout.ProcessHome(); err == nil && len(home) > 3 {
		h.home = []string{home, strings.ReplaceAll(home, `\`, "/")}
	}
	return h
}

func (h *panelRecordHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level) || (h.terminal != nil && h.terminal.Enabled(ctx, level))
}

// scrub replaces the account's home folder with "~".
func (h *panelRecordHandler) scrub(s string) string {
	for _, home := range h.home {
		if strings.Contains(s, home) {
			s = strings.ReplaceAll(s, home, "~")
		}
	}
	return s
}

func (h *panelRecordHandler) scrubAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, h.scrub(v.String()))
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return slog.String(a.Key, h.scrub(err.Error()))
		}
		return slog.String(a.Key, h.scrub(v.String()))
	case slog.KindGroup:
		group := v.Group()
		out := make([]any, len(group))
		for i, g := range group {
			out[i] = h.scrubAttr(g)
		}
		return slog.Group(a.Key, out...)
	}
	return slog.Attr{Key: a.Key, Value: v}
}

func (h *panelRecordHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, h.scrub(r.Message), r.PC)
	component := false
	for _, a := range h.attrs {
		component = component || a.Key == "component"
	}
	r.Attrs(func(a slog.Attr) bool {
		component = component || a.Key == "component"
		out.AddAttrs(h.scrubAttr(a))
		return true
	})
	if !component {
		out.AddAttrs(slog.String("component", h.start))
	}
	if h.terminal != nil && h.terminal.Enabled(ctx, r.Level) {
		//unchecked: the terminal copy is for a person watching; the service copy follows
		_ = h.terminal.Handle(ctx, out.Clone())
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, out)
}

func (h *panelRecordHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	scrubbed := make([]slog.Attr, len(as))
	for i, a := range as {
		scrubbed[i] = h.scrubAttr(a)
	}
	c.attrs = append(append([]slog.Attr{}, h.attrs...), scrubbed...)
	c.next = h.next.WithAttrs(scrubbed)
	if h.terminal != nil {
		c.terminal = h.terminal.WithAttrs(scrubbed)
	}
	return &c
}

func (h *panelRecordHandler) WithGroup(name string) slog.Handler {
	c := *h
	c.next = h.next.WithGroup(name)
	if h.terminal != nil {
		c.terminal = h.terminal.WithGroup(name)
	}
	return &c
}
