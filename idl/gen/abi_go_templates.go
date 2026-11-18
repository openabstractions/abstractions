package main

// The Go App Model binding's template text (abi_go.go). Tokens: {{records}}
// is the generated appmodel records package, {{module}} the facade module,
// {{version}} the block's version and {{Enum.member}} each enum constant.

const goAbiWindowsTemplate = `//go:build windows && amd64

package appmodelhost

import (
	"errors"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

// abiLibrary is one loaded App Model library and its resolved functions.
type abiLibrary struct {
	dll   windows.Handle
	procs [len(abiProcs)]uintptr
}

func nativePlatformError() error { return nil }

// loadAbiLibrary loads an absolute application-local library from its own
// folder and System32 only, and refuses one that answers another ABI version.
func loadAbiLibrary(path string) (l *abiLibrary, err error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("AppModel library must be absolute")
	}
	dll, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return nil, err
	}
	l = &abiLibrary{dll: dll}
	defer func() {
		if err != nil {
			l.free() //unchecked: the load already failed; that error is the one returned
		}
	}()
	for i, name := range abiProcs {
		address, e := windows.GetProcAddress(dll, abiPrefix+name)
		if e != nil {
			return nil, e
		}
		l.procs[i] = address
	}
	if l.fnAbiVersion() != abiVersion {
		return nil, errors.New("AppModel ABI{{version}} required")
	}
	return l, nil
}

// call passes words as the x64 calling convention takes them. Every pointer
// word is pinned by the typed wrapper for the call's duration.
func (l *abiLibrary) call(proc int, words ...uintptr) uintptr {
	r, _, _ := syscall.SyscallN(l.procs[proc], words...)
	return r
}

func (l *abiLibrary) free() error {
	if l.dll == 0 {
		return nil
	}
	err := windows.FreeLibrary(l.dll)
	l.dll = 0
	return err
}

// readyWaiter waits on the core's ABI{{version}} wait handle, a manual-reset event the
// core owns, and on a stop event of its own.
type readyWaiter struct{ ready, stop windows.Handle }

func newReadyWaiter(ready uint64) (*readyWaiter, error) {
	stop, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	return &readyWaiter{ready: windows.Handle(ready), stop: stop}, nil
}

// wait blocks until the core has work (true) or halt was called (false).
func (w *readyWaiter) wait() (bool, error) {
	event, err := windows.WaitForMultipleObjects([]windows.Handle{w.ready, w.stop}, false, windows.INFINITE)
	if err != nil {
		return false, err
	}
	return event == windows.WAIT_OBJECT_0, nil
}

func (w *readyWaiter) halt() error { return windows.SetEvent(w.stop) }

func (w *readyWaiter) close() error { return windows.CloseHandle(w.stop) }
`

const goAbiOtherTemplate = `//go:build !(windows && amd64)

package appmodelhost

import "errors"

// abiLibrary has no implementation on this platform.
type abiLibrary struct{}

func nativePlatformError() error {
	return errors.New("AppModel owned host requires Windows amd64")
}

func loadAbiLibrary(string) (*abiLibrary, error) { return nil, nativePlatformError() }

func (*abiLibrary) call(int, ...uintptr) uintptr { panic(nativePlatformError()) }

func (*abiLibrary) free() error { return nil }

type readyWaiter struct{}

func newReadyWaiter(uint64) (*readyWaiter, error) { return nil, nativePlatformError() }

func (*readyWaiter) wait() (bool, error) { return false, nativePlatformError() }

func (*readyWaiter) halt() error { return nil }

func (*readyWaiter) close() error { return nil }
`

const goAbiHostTemplate = `// Package appmodelhost is the Go binding of the application-local App Model
// core (abstraction-facade CONTRACT.md "Application model"). It is generated
// from the abi block of appmodel.thrift: Open loads the ABI{{version}} library and
// creates one core, Registry declares kinds, commands and contexts, and Serve
// carries the core's MCP session over caller-owned stdio. The native core owns
// MCP parsing, tools, revisions, refusal and lifecycle. The binding grants no
// OA authority and performs no registration. It runs on Windows amd64.
package appmodelhost

import (
	"context"
	"errors"
	"io"
	"sync"
)

// FrameLimit is the existing application gateway's maximum stdio frame size.
const FrameLimit = 1 << 20

// ServeEmpty takes ownership of both streams until EOF, cancellation or failure.
// Library is an absolute application-local ABI{{version}} library path. No environment,
// runtime, registration or authority is consulted. The core declares nothing.
func ServeEmpty(ctx context.Context, library, instance, name, version string, input io.ReadCloser, output io.WriteCloser) error {
	if input == nil || output == nil {
		return errors.New("owned host requires both streams")
	}
	var once sync.Once
	closeIO := func() { once.Do(func() { input.Close(); output.Close() }) }
	defer closeIO()
	registry, err := Open(library, instance, nil, nil)
	if err != nil {
		return err
	}
	return registry.Serve(ctx, name, version, input, output)
}
`

const goAbiRegistryTemplate = `package appmodelhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"{{records}}"
)

// Registry is one application-local core: the kinds, commands and contexts
// the application declares, and the callbacks that answer for them.
type Registry struct {
	lib   *abiLibrary
	model uintptr
	// gate serializes native calls; no callback runs while it is held.
	gate     sync.Mutex
	tables   sync.Mutex
	commands map[uint64]registeredCommand
	contexts map[uint64]*Context
	token    uint64
	wake     chan struct{}
	work     sync.WaitGroup
	served   bool
}

type registeredCommand struct {
	name string
	run  func(*Call) (json.RawMessage, error)
}

// Context is one context the application offers, read through its callback.
// A Context given to a command handler commits as that call's step.
type Context struct {
	registry *Registry
	id       uint64
	call     uint64
	read     func() ([]appmodel.Entity, []appmodel.Collection)
}

// Call is one call of a declared command.
type Call struct {
	Context    *Context
	Command    string
	Invocation appmodel.Invocation
	// ByPerson is true when the gateway marked this call as the person's,
	// made through OA's Panel; only an instance whose description lists the
	// extension by_person receives the mark (FAC-M9, FAC-M14).
	ByPerson bool
}

type refusal struct{ outcome, reason, detail string }

func (r *refusal) Error() string { return r.outcome + ": " + r.reason }

// Refuse is a command handler's answer that refuses the call with one of
// FAC-M11's refusal outcomes and a reason.
func Refuse(outcome, reason string) error { return &refusal{outcome: outcome, reason: reason} }

// RefuseCause refuses the call with the application's own cause: reason is
// app:<word> and detail one sentence of the application's fixed wording
// (FAC-M11).
func RefuseCause(outcome, reason, detail string) error {
	return &refusal{outcome: outcome, reason: reason, detail: detail}
}

// Open loads an absolute application-local ABI{{version}} library and creates one core
// for instance. Nil bounds take the library's defaults. No environment,
// runtime, registration or authority is consulted.
func Open(library, instance string, extensions []string, bounds *appmodel.ContextBounds) (*Registry, error) {
	lib, err := loadAbiLibrary(library)
	if err != nil {
		return nil, err
	}
	r := &Registry{lib: lib, commands: map[uint64]registeredCommand{}, contexts: map[uint64]*Context{}, wake: make(chan struct{}, 1)}
	if bounds == nil {
		raw, err := r.output(func(b *abiBuffer) abiStatus { return lib.fnDefaultBounds(b) })
		if err != nil {
			lib.free() //unchecked: Open already failed; that error is the one returned
			return nil, err
		}
		bounds = &appmodel.ContextBounds{}
		if err := appmodel.FromJSON(raw, bounds); err != nil {
			lib.free() //unchecked: Open already failed; that error is the one returned
			return nil, err
		}
	}
	encodedBounds, err := appmodel.ToJSON(*bounds)
	if err != nil {
		lib.free() //unchecked: Open already failed; that error is the one returned
		return nil, err
	}
	if extensions == nil {
		extensions = []string{}
	}
	encodedExtensions, err := json.Marshal(extensions)
	if err != nil {
		lib.free() //unchecked: Open already failed; that error is the one returned
		return nil, err
	}
	var detail abiError
	if err := refused(lib.fnCreate([]byte(instance), encodedBounds, encodedExtensions, &r.model, &detail), &detail, instance); err != nil {
		lib.free() //unchecked: Open already failed; that error is the one returned
		return nil, err
	}
	return r, nil
}

func refused(status abiStatus, detail *abiError, name string) error {
	switch status {
	case {{Status.ok}}:
		return nil
	case {{Status.invalid}}:
		return fmt.Errorf("%s:%s", abiWord(detail), name)
	}
	return fmt.Errorf("native AppModel status %d", status)
}

// native runs one native call under the gate.
func (r *Registry) native(call func() abiStatus) abiStatus {
	r.gate.Lock()
	defer r.gate.Unlock()
	return call()
}

// output fills a caller-owned buffer, growing it once to the size the library
// reports. Empty answers nil.
func (r *Registry) output(call func(*abiBuffer) abiStatus) ([]byte, error) {
	raw := make([]byte, 4096)
	for attempts := 0; attempts < 2; attempts++ {
		b := abiBuffer{data: abiBytesOf(raw).data, capacity: uintptr(len(raw))}
		status := call(&b)
		switch status {
		case {{Status.empty}}:
			return nil, nil
		case {{Status.buffer}}:
			if b.size == 0 || b.size > FrameLimit {
				return nil, errors.New("native AppModel output exceeds limit")
			}
			raw = make([]byte, b.size)
			continue
		case {{Status.ok}}:
			if b.size > uintptr(len(raw)) {
				return nil, errors.New("native AppModel buffer length")
			}
			return append([]byte{}, raw[:b.size]...), nil
		}
		return nil, fmt.Errorf("native AppModel status %d", status)
	}
	return nil, errors.New("native AppModel unstable output size")
}

// Kind declares one entity kind (FAC-M4).
func (r *Registry) Kind(kind appmodel.Kind) error {
	raw, err := appmodel.ToJSON(kind)
	if err != nil {
		return err
	}
	var detail abiError
	return refused(r.native(func() abiStatus { return r.lib.fnKind(r.model, raw, &detail) }), &detail, kind.Name)
}

// Command declares one command and the handler that answers its calls
// (FAC-M9, FAC-M10). In mode apply the handler returns the effects, a JSON
// object; in mode propose it returns the summary, a JSON string. An error
// from Refuse refuses the call; any other error faults it.
func (r *Registry) Command(spec appmodel.CommandSpec, handle func(*Call) (json.RawMessage, error)) error {
	if handle == nil {
		return errors.New("AppModel command requires a handler")
	}
	var detail abiError
	if err := refused(r.native(func() abiStatus {
		return r.lib.fnDeclarationPrefix(r.model, []byte(spec.Name), []byte(spec.Class.String()), &detail)
	}), &detail, spec.Name); err != nil {
		return err
	}
	raw, err := appmodel.ToJSON(spec)
	if err != nil {
		return err
	}
	r.tables.Lock()
	r.token++
	token := r.token
	r.commands[token] = registeredCommand{spec.Name, handle}
	r.tables.Unlock()
	if err := refused(r.native(func() abiStatus { return r.lib.fnCommand(r.model, raw, token, &detail) }), &detail, spec.Name); err != nil {
		r.tables.Lock()
		delete(r.commands, token)
		r.tables.Unlock()
		return err
	}
	return nil
}

// Context opens one context whose state read returns (FAC-M2, FAC-M5).
func (r *Registry) Context(name, title string, read func() ([]appmodel.Entity, []appmodel.Collection)) (*Context, error) {
	if read == nil {
		return nil, errors.New("AppModel context requires a read callback")
	}
	c := &Context{registry: r, read: read}
	projection, err := c.projection()
	if err != nil {
		return nil, err
	}
	var detail abiError
	status := r.native(func() abiStatus {
		return r.lib.fnContextOpen(r.model, []byte(name), []byte(title), projection, &c.id, &detail)
	})
	if err := refused(status, &detail, name); err != nil {
		return nil, err
	}
	r.tables.Lock()
	r.contexts[c.id] = c
	r.tables.Unlock()
	r.nudge()
	return c, nil
}

// projection encodes the context's current state as the core's two arrays.
func (c *Context) projection() (abiProjection, error) {
	entities, collections := c.read()
	var arrays [2][]byte
	for i, encode := range []func() ([][]byte, error){
		func() ([][]byte, error) {
			var rows [][]byte
			for _, e := range entities {
				raw, err := appmodel.ToJSON(e)
				if err != nil {
					return nil, err
				}
				rows = append(rows, raw)
			}
			return rows, nil
		},
		func() ([][]byte, error) {
			var rows [][]byte
			for _, e := range collections {
				raw, err := appmodel.ToJSON(e)
				if err != nil {
					return nil, err
				}
				rows = append(rows, raw)
			}
			return rows, nil
		},
	} {
		rows, err := encode()
		if err != nil {
			return abiProjection{}, err
		}
		array := []byte{'['}
		for j, row := range rows {
			if j > 0 {
				array = append(array, ',')
			}
			array = append(array, row...)
		}
		arrays[i] = append(array, ']')
	}
	return abiProjection{entities: abiBytesOf(arrays[0]), collections: abiBytesOf(arrays[1])}, nil
}

// Commit records the context's current state as one step and returns its
// JSON Patch, or nil when nothing changed. Inside a handler it is the call's
// step; otherwise it is the person's (FAC-M6).
func (c *Context) Commit() (json.RawMessage, error) {
	r := c.registry
	projection, err := c.projection()
	if err != nil {
		return nil, err
	}
	var detail abiError
	raw, err := r.output(func(b *abiBuffer) abiStatus {
		return r.native(func() abiStatus { return r.lib.fnCommitPatch(r.model, c.id, c.call, projection, b, &detail) })
	})
	if err != nil {
		return nil, err
	}
	r.nudge()
	if len(raw) == 0 {
		return nil, nil
	}
	return raw, nil
}

// Replace replaces the context's state with a new epoch (FAC-M2).
func (c *Context) Replace() error {
	r := c.registry
	projection, err := c.projection()
	if err != nil {
		return err
	}
	var detail abiError
	status := r.native(func() abiStatus { return r.lib.fnReplace(r.model, c.id, projection, &detail) })
	r.nudge()
	return refused(status, &detail, "replace")
}

// Close withdraws the context. Calls already issued keep their own lifetime.
func (c *Context) Close() error {
	r := c.registry
	var detail abiError
	status := r.native(func() abiStatus { return r.lib.fnContextClose(r.model, c.id, &detail) })
	r.nudge()
	return refused(status, &detail, "close")
}

// CloseCause withdraws the context with the application's cause: calls
// naming it read unavailable with reason (app:<word>) and detail (FAC-M11).
func (c *Context) CloseCause(reason, cause string) error {
	raw, err := appmodel.ToJSON(&appmodel.ApplicationCause{Reason: reason, Detail: cause})
	if err != nil {
		return err
	}
	r := c.registry
	var detail abiError
	status := r.native(func() abiStatus { return r.lib.fnContextCloseCause(r.model, c.id, raw, &detail) })
	r.nudge()
	return refused(status, &detail, "close")
}

// nudge asks a running Serve to pump the core's events.
func (r *Registry) nudge() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Serve carries the core's MCP session over caller-owned stdio until EOF,
// cancellation or failure, answering command and read callbacks. It takes
// ownership of the registry and of both streams, and releases the core and
// the library when it returns.
func (r *Registry) Serve(ctx context.Context, name, version string, input io.ReadCloser, output io.WriteCloser) (err error) {
	if input == nil || output == nil {
		return errors.New("owned host requires both streams")
	}
	var once sync.Once
	//unchecked: closing ends the caller-owned streams; Serve reports its own outcome
	closeIO := func() { once.Do(func() { input.Close(); output.Close() }) }
	if r.served {
		closeIO()
		return errors.New("AppModel registry already served")
	}
	r.served = true
	// The core signals its wait handle while next has work, including an
	// app_changes wait whose deadline passed (ABI{{version}}).
	var ready uint64
	if status := r.native(func() abiStatus { return r.lib.fnWaitHandle(r.model, &ready) }); status != {{Status.ok}} {
		closeIO()
		return errors.Join(fmt.Errorf("native AppModel status %d", status), r.release())
	}
	waiter, err := newReadyWaiter(ready)
	if err != nil {
		closeIO()
		return errors.Join(err, r.release())
	}
	var session uintptr
	if status := r.native(func() abiStatus { return r.lib.fnSessionCreate(r.model, []byte(name), []byte(version), &session) }); status != {{Status.ok}} {
		closeIO()
		return errors.Join(fmt.Errorf("native AppModel status %d", status), waiter.close(), r.release())
	}
	frames := make(chan []byte)
	scanned := make(chan error, 1)
	done := make(chan struct{})
	read := make(chan struct{})
	go func() {
		defer close(read)
		scanner := bufio.NewScanner(input)
		scanner.Buffer(make([]byte, 4096), FrameLimit+1)
		for scanner.Scan() {
			frame := append([]byte{}, scanner.Bytes()...)
			select {
			case frames <- frame:
			case <-done:
				return
			}
		}
		scanned <- scanner.Err()
	}()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			closeIO()
		case <-done:
		}
	}()
	failures := make(chan error, 1)
	// The ready goroutine hands one signal at a time to the loop and waits for
	// the loop's pump before it waits again: the handle stays set until next
	// is drained.
	readied, pumped, waited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(waited)
		for {
			work, err := waiter.wait()
			if err != nil {
				select {
				case failures <- err:
				default:
				}
				return
			}
			if !work {
				return
			}
			select {
			case readied <- struct{}{}:
			case <-done:
				return
			}
			select {
			case <-pumped:
			case <-done:
				return
			}
		}
	}()
	defer func() {
		// Stop the watchers and the reader, then retire the session after the
		// admitted callbacks finish, and release the core.
		close(done)
		err = errors.Join(err, waiter.halt())
		<-waited
		err = errors.Join(err, waiter.close())
		<-stopped
		closeIO()
		<-read
		r.work.Wait()
		err = errors.Join(err, r.status(r.native(func() abiStatus { return r.lib.fnSessionRetire(session) })))
		err = errors.Join(err, r.status(r.native(func() abiStatus { return r.lib.fnSessionDestroy(session) })))
		err = errors.Join(err, r.release())
	}()
	readyPump := func() error {
		if err := r.pump(session, output, failures); err != nil {
			return err
		}
		pumped <- struct{}{}
		return nil
	}
	var ticket uint64
	for {
		select {
		case frame := <-frames:
			if err := ctx.Err(); err != nil {
				return err
			}
			if len(frame) > FrameLimit {
				return errors.New("owned host frame exceeds limit")
			}
			ticket++
			var responding int32
			if err := r.status(r.native(func() abiStatus { return r.lib.fnSessionReceive(session, ticket, frame, &responding) })); err != nil {
				return err
			}
		case <-r.wake:
		case <-readied:
			if err := readyPump(); err != nil {
				return err
			}
			continue
		case err := <-failures:
			return err
		case err := <-scanned:
			if e := ctx.Err(); e != nil {
				return e
			}
			if err != nil {
				return err
			}
			for {
				// EOF: answer the calls already admitted, then retire.
				if err := r.pump(session, output, failures); err != nil {
					return err
				}
				idle := make(chan struct{})
				go func() { r.work.Wait(); close(idle) }()
				select {
				case <-idle:
					return r.pump(session, output, failures)
				case <-r.wake:
				case <-readied:
					if err := readyPump(); err != nil {
						return err
					}
				case err := <-failures:
					return err
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := r.pump(session, output, failures); err != nil {
			return err
		}
	}
}

func (r *Registry) status(status abiStatus) error {
	if status != {{Status.ok}} {
		return fmt.Errorf("native AppModel status %d", status)
	}
	return nil
}

// pump takes every queued core event, hands callbacks to their handlers and
// writes the session's frames.
func (r *Registry) pump(session uintptr, output io.Writer, failures chan<- error) error {
	for count := 0; ; count++ {
		if count == 4096 {
			return errors.New("native AppModel event bound exceeded")
		}
		var event abiEvent
		var detail abiError
		body, err := r.output(func(b *abiBuffer) abiStatus {
			return r.native(func() abiStatus { return r.lib.fnNext(r.model, &event, b, &detail) })
		})
		if err != nil {
			return err
		}
		if body == nil {
			break
		}
		var consumed int32
		var host uint64
		if err := r.status(r.native(func() abiStatus { return r.lib.fnSessionAccept(session, &event, body, &consumed, &host) })); err != nil {
			return err
		}
		if consumed != 0 {
			continue
		}
		switch event.kind {
		case {{EventKind.command}}, {{EventKind.read}}, {{EventKind.reveal}}, {{EventKind.undo}}, {{EventKind.activate}}:
			r.work.Add(1)
			go func() {
				defer r.work.Done()
				if err := r.answer(event, body); err != nil {
					select {
					case failures <- err:
					default:
					}
				}
				r.nudge()
			}()
		case {{EventKind.context_retired}}:
			r.tables.Lock()
			delete(r.contexts, event.context)
			r.tables.Unlock()
			var detail abiError
			r.native(func() abiStatus { return r.lib.fnContextRelease(r.model, event.context, &detail) })
		case {{EventKind.reply}}, {{EventKind.fault}}:
			return fmt.Errorf("unowned AppModel event %d", event.kind)
		}
	}
	for count := 0; count < 4096; count++ {
		var ticket uint64
		frame, err := r.output(func(b *abiBuffer) abiStatus {
			return r.native(func() abiStatus { return r.lib.fnSessionNext(session, &ticket, b) })
		})
		if err != nil {
			return err
		}
		if frame == nil && ticket == 0 {
			return nil
		}
		if len(frame) == 0 {
			continue
		}
		if len(frame) > FrameLimit {
			return errors.New("owned host output exceeds limit")
		}
		wire := append(frame, '\n')
		written, err := output.Write(wire)
		if err == nil && written != len(wire) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return fmt.Errorf("owned host output: %w", err)
		}
	}
	return errors.New("native AppModel frame bound exceeded")
}

// answer runs one callback outside every native call and completes it.
func (r *Registry) answer(event abiEvent, body []byte) (err error) {
	r.tables.Lock()
	c := r.contexts[event.context]
	command, known := r.commands[event.callback]
	r.tables.Unlock()
	fault := func() error {
		var detail abiError
		return r.status(r.native(func() abiStatus { return r.lib.fnCallbackFault(r.model, event.call, &detail) }))
	}
	if c == nil {
		return fault()
	}
	var completion abiCompletion
	span := abiBytesOf
	switch event.kind {
	case {{EventKind.read}}:
		projection, err := c.projection()
		if err != nil {
			return fault()
		}
		var detail abiError
		status := r.native(func() abiStatus { return r.lib.fnCompleteRead(r.model, event.call, projection, &detail) })
			return r.status(status)
	case {{EventKind.reveal}}:
		completion.effects = span([]byte("{}"))
	case {{EventKind.command}}:
		var invocation appmodel.Invocation
		if !known || appmodel.FromJSON(body, &invocation) != nil {
			return fault()
		}
		var byPerson int32
		var detail abiError
		if r.status(r.native(func() abiStatus { return r.lib.fnCallByPerson(r.model, event.call, &byPerson, &detail) })) != nil {
			return fault()
		}
		call := &Call{Context: &Context{registry: r, id: c.id, call: event.call, read: c.read}, Command: command.name, Invocation: invocation, ByPerson: byPerson == 1}
		result, failed := run(command.run, call)
		var refusal *refusal
		switch {
		case errors.As(failed, &refusal):
			completion.outcome, completion.reason = span([]byte(refusal.outcome)), span([]byte(refusal.reason))
			completion.detail = span([]byte(refusal.detail))
		case failed != nil:
			return fault()
		case invocation.Mode == appmodel.InvokeModePropose:
			var summary string
			if len(result) > 0 && json.Unmarshal(result, &summary) != nil {
				return fault()
			}
			completion.summary = span([]byte(summary))
		case len(result) == 0 || string(result) == "null":
			completion.effects = span([]byte("{}"))
		default:
			completion.effects = span(result)
		}
	default:
		// Undo and activation are absent from the Go binding.
		return fault()
	}
	projection, err := c.projection()
	if err != nil {
		return fault()
	}
	completion.projection = projection
	var detail abiError
	status := r.native(func() abiStatus { return r.lib.fnComplete(r.model, event.call, &completion, &detail) })
	return r.status(status)
}

// run calls a handler and turns a panic into a fault.
func run(handle func(*Call) (json.RawMessage, error), call *Call) (result json.RawMessage, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("AppModel handler panicked: %v", recovered)
		}
	}()
	return handle(call)
}

// release closes and destroys the core and frees the library. A core that
// refuses destruction keeps the library loaded: its threads still run there.
func (r *Registry) release() error {
	var err error
	if r.model != 0 {
		var detail abiError
		err = errors.Join(err, r.status(r.native(func() abiStatus { return r.lib.fnClose(r.model, &detail) })))
		destroyed := r.status(r.native(func() abiStatus { return r.lib.fnDestroy(r.model) }))
		if destroyed != nil {
			return errors.Join(err, destroyed)
		}
		r.model = 0
	}
	return errors.Join(err, r.lib.free())
}
`

const goAbiPresenceTemplate = `package appmodelhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	facade "{{module}}"
	wire "{{module}}/abstraction/facade"
	applications "{{module}}/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
)

// ServeOwned announces through the caller-selected native applications@3 owner,
// uses its service-issued instance, holds its presence, and withdraws on shutdown.
// declare, when not nil, declares the core's kinds, commands and contexts
// before it serves. It performs no registration. A missing, forbidden or
// uncertain announcement refuses startup; it never fabricates an instance or
// retries a lost initial reply.
func ServeOwned(ctx context.Context, machine *facade.Machine, library, application, version string, declare func(*Registry) error, input io.ReadCloser, output io.WriteCloser) error {
	if input == nil || output == nil {
		return errors.New("owned host requires both streams")
	}
	defer input.Close()
	defer output.Close()
	if err := nativePlatformError(); err != nil {
		return err
	}
	if !filepath.IsAbs(library) {
		return errors.New("AppModel library must be absolute")
	}
	if info, err := os.Stat(library); err != nil {
		return err
	} else if !info.Mode().IsRegular() {
		return errors.New("AppModel library must be an ordinary file")
	}
	if machine == nil {
		return errors.New("owned host requires a selected native runtime")
	}
	resolve := func(ctx context.Context) (presenceCalls, error) {
		return resolvePresence(ctx, machine)
	}
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	calls, err := resolve(startup)
	cancel()
	if err != nil {
		return err
	}
	return servePresence(ctx, calls, resolve, library, application, version, declare, input, output)
}

func resolvePresence(ctx context.Context, machine *facade.Machine) (presenceCalls, error) {
	binding, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return presenceCalls{}, err
	}
	return presenceCalls{
		announce: func(ctx context.Context, key string, p wire.ApplicationPresence) (wire.ApplicationChange, error) {
			return applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Announce(key, p)
		},
		hold: func(ctx context.Context, presence wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
			return facade.HoldPresence(ctx, binding, presence)
		},
		withdraw: func(ctx context.Context, app, instance string) error {
			v, e := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Withdraw(app, instance)
			if e != nil {
				return e
			}
			if v.Outcome != wire.ApplicationOutcomeApplied && v.Outcome != wire.ApplicationOutcomeStale {
				return fmt.Errorf("native withdrawal: %s", v.Reason)
			}
			return nil
		},
	}, nil
}

type presenceCalls struct {
	announce func(context.Context, string, wire.ApplicationPresence) (wire.ApplicationChange, error)
	hold     func(context.Context, wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error)
	withdraw func(context.Context, string, string) error
}

func servePresence(ctx context.Context, calls presenceCalls, resolve func(context.Context) (presenceCalls, error), library, application, version string, declare func(*Registry) error, input io.ReadCloser, output io.WriteCloser) (err error) {
	announcementContext := func(owner context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(owner, 5*time.Second)
	}
	initial, cancel := announcementContext(ctx)
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		cancel()
		return err
	}
	presence := wire.ApplicationPresence{Application: application, LeaseMs: 30000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{}}
	lastApplied := time.Now()
	change, err := calls.announce(initial, key, presence)
	cancel()
	if err != nil {
		return err
	}
	if change.Outcome != wire.ApplicationOutcomeApplied || change.Instance == "" {
		return fmt.Errorf("native announcement: %s %s", change.Outcome, change.Reason)
	}
	presence.Instance = change.Instance
	defer func() {
		withdraw, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err = errors.Join(err, calls.withdraw(withdraw, application, change.Instance))
	}()
	registry, err := Open(library, change.Instance, nil, nil)
	if err != nil {
		return err
	}
	if declare != nil {
		if err := declare(registry); err != nil {
			return errors.Join(err, registry.release())
		}
	}
	life, retire := context.WithCancel(ctx)
	defer retire()
	var group sync.WaitGroup
	group.Add(1)
	go func() {
		defer group.Done()
		for calls.hold != nil && life.Err() == nil {
			renewed, result, err := calls.hold(life, presence)
			if life.Err() != nil {
				return
			}
			if !renewed.IsZero() {
				lastApplied = renewed
			}
			var service *applications.ServiceError
			older := errors.As(err, &service) && service.Code == applications.ServiceErrorCodeUnknownMethod
			atLimit := err == nil && result.Outcome == wire.ApplicationOutcomeUnavailable && result.Reason == "hold_limit" && result.Instance == ""
			if older || atLimit {
				break
			}
			stale := err == nil && result.Outcome == wire.ApplicationOutcomeStale && result.Instance == ""
			if resolve == nil || (!stale && !presenceHoldClosed(err)) {
				retire()
				return
			}
			// The Core already owns this instance. Resolve and announce with
			// the ordinary unary budget, then open Hold on its original life.
			readmit, cancel := announcementContext(life)
			fresh, err := resolve(readmit)
			submitted := time.Now()
			current := err == nil && readmit.Err() == nil && fresh.hold != nil && renewPresence(readmit, fresh, application, presence.Instance) == nil
			cancel()
			if !current {
				retire()
				return
			}
			calls = fresh
			lastApplied = submitted
		}
		const cadence = 10 * time.Second
		timer := time.NewTimer(max(0, time.Until(lastApplied.Add(cadence))))
		defer timer.Stop()
		for {
			select {
			case <-life.Done():
				return
			case <-timer.C:
				renewal, cancel := announcementContext(life)
				submitted := time.Now()
				e := renewPresence(renewal, calls, application, change.Instance)
				cancel()
				if e != nil {
					retire()
					return
				}
				timer.Reset(max(0, time.Until(submitted.Add(cadence))))
			}
		}
	}()
	err = registry.Serve(life, application, version, input, output)
	retire()
	group.Wait()
	return err
}

// Only a disconnect can retry a Hold transport failure. A joined proof,
// protocol or deadline failure remains terminal even if Close also failed.
func presenceHoldClosed(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		for _, cause := range causes {
			if !presenceHoldClosed(cause) {
				return false
			}
		}
		return len(causes) != 0
	}
	if cause := errors.Unwrap(err); cause != nil {
		return presenceHoldClosed(cause)
	}
	return errors.Is(err, io.EOF) || listen.CallerClosed(err)
}

func renewPresence(ctx context.Context, calls presenceCalls, application, instance string) error {
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		return err
	}
	current, err := calls.announce(ctx, key, wire.ApplicationPresence{Application: application, Instance: instance, LeaseMs: 30000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{}})
	if err != nil {
		return err
	}
	if current.Outcome != wire.ApplicationOutcomeApplied || current.Instance != instance {
		return errors.New("native lease no longer current")
	}
	return nil
}
`
