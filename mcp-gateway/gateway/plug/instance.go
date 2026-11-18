package plug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/runtimefollow"
	"github.com/openabstractions/abstraction-identity/listen"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// The names the agent contract fixes for an integration's instance.
const (
	wakeVerb            = "wake"
	wakeEndVerb         = "wake_end"
	chatsTool           = "chats"
	connectionContext   = "connection"
	hostEntity          = "host"
	connectionKind      = "connection"
	hostVersionProperty = "host_version"
	connectionUpdate    = "connection.update"
	connectionRemove    = "connection.remove"
	instanceEpoch       = "e1"
	instanceFrameLimit  = 1 << 20
)

// instanceMode reports whether OpenAbstractions started this process with
// InstanceArgument.
func instanceMode() bool { return slices.Contains(os.Args[1:], InstanceArgument) }

// serveInstance announces the plug's instance to OpenAbstractions, keeps
// the announcement current, and answers the runtime's calls on standard
// input and output until ctx ends or the runtime closes standard input.
func serveInstance(ctx context.Context, host Host, application string, policy wakePolicy, state string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	machine := plugruntime.Machine()
	// The instance renews like every agent connection's presence.
	lease, renewal := agentconn.PresenceCadence()
	announce := func(ctx context.Context, instance string) (string, error) {
		binding, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", err
		}
		key, err := applications.NewIdempotencyKey()
		if err != nil {
			return "", err
		}
		presence := fwire.ApplicationPresence{Application: application, Instance: instance, LeaseMs: lease.Milliseconds(), Interfaces: []fwire.ApplicationInterface{}, Contexts: []fwire.ApplicationContext{}}
		change, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Announce(key, presence)
		if err != nil {
			return "", err
		}
		if change.Outcome != fwire.ApplicationOutcomeApplied || change.Instance == "" {
			return "", fmt.Errorf("announce: %s %s", change.Outcome, change.Reason)
		}
		return change.Instance, nil
	}
	instance, err := announce(ctx, "")
	if err != nil {
		return err
	}
	var hold func(context.Context) (fwire.ApplicationChange, error)
	if binding, err := machine.ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal}); err == nil {
		presence := fwire.ApplicationPresence{Application: application, Instance: instance, LeaseMs: lease.Milliseconds(), Interfaces: []fwire.ApplicationInterface{}, Contexts: []fwire.ApplicationContext{}}
		hold = func(ctx context.Context) (fwire.ApplicationChange, error) {
			_, change, err := facade.HoldPresence(ctx, binding, presence)
			return change, err
		}
	}
	runtime := runtimefollow.Follow(ctx)
	go keepInstance(ctx, instanceKeeper{
		hold: hold,
		announce: func(ctx context.Context) error {
			_, err := announce(ctx, instance)
			return err
		},
		generation: runtime.Generation,
		next:       runtime.Next,
		renewal:    renewal,
	})
	i := &plugInstance{host: host, instance: instance, policy: policy, application: application, state: state}
	return i.serve(ctx, os.Stdin, os.Stdout)
}

// plugInstance answers the runtime's calls to one plug instance.
type plugInstance struct {
	host     Host
	instance string
	policy   wakePolicy
	// start runs a turn's command; tests replace it.
	start func(context.Context, Command) error
	// application and state name the woken chats' wake tickets: the plug's
	// application and the state folder its chats' connections share.
	application, state string
	// turnMu orders wakes from deciding to starting their turn, and turns
	// counts the turns this instance started that still run.
	turnMu sync.Mutex
	turns  int
	// wokenTurns holds, per woken chat, the turn this instance's wake
	// started last, for wake_end. Guarded by turnMu.
	wokenTurns map[wokenChat]*wokenTurn
	// readMu guards read, the connection read in progress that every
	// app_read arriving meanwhile shares.
	readMu sync.Mutex
	read   *hostRead
	// commandMu orders the connection commands.
	commandMu sync.Mutex
	// chatsNoticed is set while a chats list_changed notice waits for the
	// runtime's next chats call; the plug sends at most one meanwhile.
	chatsNoticed atomic.Bool
	// watching is set once the Host's chat watch runs for this instance.
	watching atomic.Bool
}

// serve reads OA length frames of JSON-RPC requests from in and writes the
// answers to out. The runtime's calls last while it keeps in open: when in
// ends, a Host method still running is abandoned and serve returns.
func (i *plugInstance) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var writeMu sync.Mutex
	write := func(v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		return listen.WriteFrameTo(out, raw, instanceFrameLimit)
	}
	// A wake_end call waits for its turn's end beside the other calls; a
	// notifications/cancelled naming it ends only that wait.
	var waitsMu sync.Mutex
	waits := map[string]context.CancelFunc{}
	var waiting sync.WaitGroup
	defer waiting.Wait()
	type read struct {
		frame []byte
		err   error
	}
	frames := make(chan read)
	go func() {
		for {
			frame, err := listen.ReadFrameFrom(in, instanceFrameLimit)
			if err != nil {
				cancel()
			}
			select {
			case frames <- read{frame, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		var frame []byte
		var err error
		select {
		case r := <-frames:
			frame, err = r.frame, r.err
		case <-ctx.Done():
			return nil
		}
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed) {
				return nil
			}
			return err
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"params"`
		}
		if err := json.Unmarshal(frame, &request); err != nil {
			return err
		}
		if len(request.ID) == 0 {
			if request.Method == "notifications/cancelled" {
				var cancelled struct {
					Params struct {
						RequestID json.RawMessage `json:"requestId"`
					} `json:"params"`
				}
				if json.Unmarshal(frame, &cancelled) == nil {
					waitsMu.Lock()
					if stop := waits[string(cancelled.Params.RequestID)]; stop != nil {
						stop()
					}
					waitsMu.Unlock()
				}
			}
			continue
		}
		if request.Method == "tools/call" && request.Params.Name == wakeEndVerb {
			id := request.ID
			waitCtx, stop := context.WithCancel(ctx)
			waitsMu.Lock()
			if previous := waits[string(id)]; previous != nil {
				previous()
			}
			waits[string(id)] = stop
			waitsMu.Unlock()
			waiting.Add(1)
			go func(arguments json.RawMessage) {
				defer waiting.Done()
				result, ok := i.wakeEnd(waitCtx, arguments)
				waitsMu.Lock()
				if waits[string(id)] != nil {
					delete(waits, string(id))
				}
				waitsMu.Unlock()
				stop()
				if !ok {
					// A cancelled wait gets no answer.
					return
				}
				text := applications.EncodeHostActivationResult(&result)
				_ = write(map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"resultType": "complete", "structuredContent": json.RawMessage(text),
					"content": []map[string]string{{"type": "text", "text": string(text)}}}})
			}(request.Params.Arguments)
			continue
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": request.ID}
		switch request.Method {
		case "server/discover":
			reply["result"] = map[string]any{"resultType": "complete", "supportedVersions": []string{"2026-07-28"},
				"serverInfo": map[string]string{"name": "openabstractions-agent-plug", "version": "1"}, "capabilities": map[string]any{"tools": map[string]any{}}}
		case "subscriptions/listen":
			var id string
			_ = json.Unmarshal(request.ID, &id)
			if err := write(map[string]any{"jsonrpc": "2.0", "method": "notifications/subscriptions/acknowledged", "params": map[string]any{
				"notifications": map[string]bool{"toolsListChanged": true, "resourcesListChanged": true},
				"_meta":         map[string]string{"io.modelcontextprotocol/subscriptionId": id}}}); err != nil {
				return err
			}
			i.watchChats(ctx, write)
			continue
		case "tools/call":
			// Each call runs on its own context beside the others: a slow
			// host read holds no other call, and a notifications/cancelled
			// naming it ends its host work so it answers at once.
			id := request.ID
			callCtx, stop := context.WithCancel(ctx)
			waitsMu.Lock()
			if previous := waits[string(id)]; previous != nil {
				previous()
			}
			waits[string(id)] = stop
			waitsMu.Unlock()
			waiting.Add(1)
			go func(name string, arguments json.RawMessage) {
				defer waiting.Done()
				// A command runs to its end whoever stops waiting: its
				// effect may already be made. A read ends with its cancel
				// and then answers nothing.
				command := name == connectionUpdate || name == connectionRemove || name == wakeVerb
				runCtx := callCtx
				if command {
					runCtx = ctx
				}
				reply := i.toolReply(runCtx, id, name, arguments)
				waitsMu.Lock()
				delete(waits, string(id))
				waitsMu.Unlock()
				cancelled := callCtx.Err() != nil
				stop()
				if cancelled && !command {
					return
				}
				_ = write(reply)
			}(request.Params.Name, request.Params.Arguments)
			continue
		default:
			reply["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		if err := write(reply); err != nil {
			return err
		}
	}
}

// toolReply is the JSON-RPC answer to one tools/call.
func (i *plugInstance) toolReply(ctx context.Context, id json.RawMessage, name string, arguments json.RawMessage) map[string]any {
	reply := map[string]any{"jsonrpc": "2.0", "id": id}
	if name == chatsTool {
		if text, err := i.chats(ctx, arguments); err != nil {
			reply["error"] = map[string]any{"code": -32603, "message": "chats: " + err.Error()}
		} else {
			reply["result"] = map[string]any{"resultType": "complete", "structuredContent": json.RawMessage(text),
				"content": []map[string]string{{"type": "text", "text": string(text)}}}
		}
		return reply
	}
	text, ok := i.call(ctx, name, arguments)
	if !ok {
		reply["error"] = map[string]any{"code": -32602, "message": "unknown tool " + name}
		return reply
	}
	reply["result"] = map[string]any{"resultType": "complete", "structuredContent": json.RawMessage(text),
		"content": []map[string]string{{"type": "text", "text": string(text)}}}
	return reply
}

// call answers one tool of the instance as canonical JSON, or false for a
// tool the instance does not serve.
func (i *plugInstance) call(ctx context.Context, tool string, arguments json.RawMessage) ([]byte, bool) {
	connection := appmodel.ContextRef{Instance: i.instance, Context: connectionContext, Epoch: instanceEpoch}
	encode := func(v any) ([]byte, bool) {
		raw, err := appmodel.ToJSON(v)
		if err != nil {
			return nil, false
		}
		return raw, true
	}
	switch tool {
	case "app_describe":
		// A command's name begins with the kind it belongs to: the
		// connection commands belong to the connection kind and act on the
		// host entity.
		host := appmodel.Kind{Name: hostEntity, Title: "Agent program", Schema: `{"type":"object"}`, Fields: []appmodel.KindField{}}
		link := appmodel.Kind{Name: connectionKind, Title: "Connection", Schema: `{"type":"object"}`, Fields: []appmodel.KindField{}}
		return encode(&appmodel.DescriptionResult{Outcome: appmodel.ReadingOutcomePage, Description: &appmodel.Description{Version: "appmodel@1", Kinds: []appmodel.Kind{host, link},
			Commands: []appmodel.CommandSpec{
				{Name: connectionUpdate, Title: "Connect", Class: appmodel.CommandClassEdit, InputSchema: `{"type":"object","additionalProperties":false}`, OutputSchema: `{"type":"object"}`, Targets: []string{hostEntity}},
				{Name: connectionRemove, Title: "Disconnect", Class: appmodel.CommandClassDestroy, InputSchema: `{"type":"object","additionalProperties":false}`, OutputSchema: `{"type":"object"}`, Targets: []string{hostEntity}},
			},
			Extensions: []string{},
			Bounds:     appmodel.ContextBounds{SnapshotBytes: 65536, ChangeBytes: 16384, RetainedRevisions: 16, PendingProposals: 1, CallsInFlight: 4}}})
	case "app_contexts":
		return encode(&appmodel.ContextPage{Outcome: appmodel.ReadingOutcomePage, Contexts: []appmodel.ContextEntry{{Context: connection, Title: "Connection", Revision: "r1"}}})
	case "app_read":
		request, err := appmodel.DecodeReadRequest(arguments)
		if err != nil || request.Context != connection {
			return encode(&appmodel.ContextSnapshot{Outcome: appmodel.ReadingOutcomeStale})
		}
		return encode(&appmodel.ContextSnapshot{Outcome: appmodel.ReadingOutcomePage, Context: connection, Revision: "r1",
			Entities: []appmodel.Entity{{ID: hostEntity, Kind: hostEntity, Label: "Agent program", Properties: string(i.hostProperties(ctx))}}})
	case wakeVerb:
		result := i.wake(ctx, arguments)
		return applications.EncodeHostActivationResult(&result), true
	case connectionUpdate, connectionRemove:
		// One connection command at a time; a read shared before it ends
		// is never handed to a reader that comes after it.
		i.commandMu.Lock()
		defer i.commandMu.Unlock()
		i.forgetSharedRead()
		defer i.forgetSharedRead()
		method, change := "UpdateConnection", i.host.UpdateConnection
		if tool == connectionRemove {
			method, change = "RemoveConnection", i.host.RemoveConnection
		}
		_, err := hostCall(ctx, method, func(ctx context.Context) (struct{}, error) { return struct{}{}, change(ctx) })
		if err != nil {
			return encode(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeFailed, Reason: errorWord(ctx, method, err)})
		}
		return encode(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1"})
	}
	return nil, false
}

// hostProperties is the host entity: the program's version, whether it runs
// and whether the plug's pieces in it are in place. A fact the Host cannot
// read is left at its default.
func (i *plugInstance) hostProperties(ctx context.Context) []byte {
	i.readMu.Lock()
	r := i.read
	if r == nil {
		readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		r = &hostRead{done: make(chan struct{}), cancel: cancel}
		i.read = r
		go func() {
			r.raw = i.readHostProperties(readCtx)
			i.readMu.Lock()
			if i.read == r {
				i.read = nil
			}
			i.readMu.Unlock()
			cancel()
			close(r.done)
		}()
	}
	r.waiters++
	i.readMu.Unlock()
	select {
	case <-r.done:
		return r.raw
	case <-ctx.Done():
		// The last waiter that leaves ends the read and the programs it
		// started; a later app_read starts a new one.
		i.readMu.Lock()
		r.waiters--
		if r.waiters == 0 {
			if i.read == r {
				i.read = nil
			}
			r.cancel()
		}
		i.readMu.Unlock()
		// The caller left: its call answers nothing.
		return nil
	}
}

// forgetSharedRead leaves the read in progress to the callers waiting for
// it; a later app_read starts its own.
func (i *plugInstance) forgetSharedRead() {
	i.readMu.Lock()
	i.read = nil
	i.readMu.Unlock()
}

// hostRead is one connection read shared by the app_read calls waiting for
// it.
type hostRead struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	raw     []byte
}

// readHostProperties reads the host entity's facts once.
func (i *plugInstance) readHostProperties(ctx context.Context) []byte {
	ctx = withDeclaredRead(ctx)
	properties := map[string]any{hostVersionProperty: "", "installed": false, "running": true, "connected": false, "detail": ""}
	if program, err := hostCall(ctx, "Program", i.host.Program); err == nil {
		properties[hostVersionProperty], properties["installed"] = program.Version, true
	}
	if running, err := hostCall(ctx, "Running", i.host.Running); err == nil {
		properties["running"] = running
	}
	if c, err := hostCall(ctx, "Connection", i.host.Connection); err == nil {
		properties["connected"], properties["detail"] = c.Connected, c.Detail
	} else if properties["installed"] == true {
		// An installed program whose settings did not read is unchecked,
		// with its cause in the log.
		slog.WarnContext(ctx, "agent plug could not check the program's settings", "error", err.Error())
		properties["checked"] = false
	}
	raw, _ := json.Marshal(properties)
	return raw
}

// startTurn starts command as the person signed in to this computer and
// logs how it ended. A command that hands over is waited for; any other turn
// outlives the call that started it. The program starts only from a held
// file; with signer set, that file's publisher must be signer.
func startTurn(ctx context.Context, command Command, succeeded func(context.Context, io.Reader) error, signer string) error {
	return startTurnThen(ctx, command, succeeded, signer, nil)
}

// startTurnThen is startTurn that calls ended once a started turn that
// runs on its own has ended. succeeded, when set, reads the output of a turn
// the program runs itself, as HostTurnResult.TurnSucceeded does.
func startTurnThen(ctx context.Context, command Command, succeeded func(context.Context, io.Reader) error, signer string, ended func(TurnEnd)) error {
	var output *turnOutput
	var stdout io.Writer
	if succeeded != nil && !command.HandsOver {
		o, err := newTurnOutput()
		if err != nil {
			slog.WarnContext(ctx, "agent plug turn did not start: its output pipe could not be made", "program", command.Program, "error", err.Error())
			return err
		}
		output, stdout = o, o.w
	}
	cmd, err := startHeld(ctx, command, signer, false, nil, stdout, nil)
	if err != nil {
		if output != nil {
			output.abandon()
		}
		slog.WarnContext(ctx, "agent plug turn refused: the program failed its hold or publisher check", "program", command.Program, "error", err.Error())
		return err
	}
	if command.HandsOver {
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err != nil {
				slog.InfoContext(ctx, "agent plug turn was not queued", "program", command.Program, "pid", cmd.Process.Pid, "ended", err.Error())
				return fmt.Errorf("the program did not queue the turn: %w", err)
			}
			slog.InfoContext(ctx, "agent plug turn queued", "program", command.Program, "pid", cmd.Process.Pid)
			return nil
		case <-ctx.Done():
			_ = cmd.Process.Kill()
			<-done
			return ctx.Err()
		}
	}
	slog.InfoContext(ctx, "agent plug turn started", "program", command.Program, "pid", cmd.Process.Pid)
	if output != nil {
		go output.read(context.WithoutCancel(ctx), succeeded)
	}
	go func() {
		err := cmd.Wait()
		var succeeded error
		if output != nil {
			succeeded = output.exited()
		}
		end := turnEndOf(cmd, err, succeeded)
		text := "exited"
		if err != nil {
			text = err.Error()
		}
		slog.Info("agent plug turn ended", "program", command.Program, "pid", cmd.Process.Pid, "ended", text, "end", end.String())
		if ended != nil {
			ended(end)
		}
	}()
	return nil
}

// TurnEnd is how a turn the plug started ended.
type TurnEnd int

const (
	// TurnSucceeded: exit code 0 and the program's own result reported
	// success.
	TurnSucceeded TurnEnd = iota
	// TurnEndedExit: the program exited with another code.
	TurnEndedExit
	// TurnEndedResult: exit code 0, and the program's result reported no
	// success.
	TurnEndedResult
	// TurnEndedKilled: the program was stopped by a signal before it
	// exited. The plug never stops a turn that runs on its own. On Windows a
	// process stopped from outside reports an exit with the code it was
	// given, so it reads as TurnEndedExit there, or TurnEndedResult when
	// that code is 0 and its output reported no success; every one of these
	// ends is no success.
	TurnEndedKilled
)

// String is the wake_end reason of the end; empty for success.
func (e TurnEnd) String() string {
	switch e {
	case TurnEndedExit:
		return "ended:exit"
	case TurnEndedResult:
		return "ended:result"
	case TurnEndedKilled:
		return "ended:killed"
	}
	return ""
}

func turnEndOf(cmd *exec.Cmd, waited, succeeded error) TurnEnd {
	state := cmd.ProcessState
	switch {
	case state == nil:
		return TurnEndedKilled
	case !state.Exited():
		return TurnEndedKilled
	case state.ExitCode() != 0 || waited != nil:
		return TurnEndedExit
	case succeeded != nil:
		return TurnEndedResult
	}
	return TurnSucceeded
}

// instanceKeeper is what keepInstance needs from the runtime. ticks replaces
// the renewal clock in tests.
type instanceKeeper struct {
	hold       func(context.Context) (fwire.ApplicationChange, error)
	announce   func(context.Context) error
	generation func() uint64
	next       func(context.Context, uint64) (uint64, error)
	renewal    time.Duration
	ticks      <-chan time.Time
}

// keepInstance keeps the announced instance current with one parked Hold,
// which wakes this process only when something changed:
//   - the connection ended: the runtime stopped. It waits for the next
//     runtime's ready signal, announces, and holds again;
//   - stale: it announces at once and holds again;
//   - forbidden or another refusal: it stops keeping the instance;
//   - an older runtime without Hold, or hold_limit: it renews by
//     announcement every renewal.
//
// A process that cannot follow the ready signal waits one renewal per try
// while the runtime is absent.
func keepInstance(ctx context.Context, k instanceKeeper) {
	for k.hold != nil {
		after := k.generation()
		change, err := k.hold(ctx)
		if ctx.Err() != nil {
			return
		}
		var service *applications.ServiceError
		switch {
		case errors.As(err, &service) && service.Code == applications.ServiceErrorCodeUnknownMethod,
			err == nil && change.Outcome == fwire.ApplicationOutcomeUnavailable && change.Reason == "hold_limit":
			slog.InfoContext(ctx, "agent plug instance renews by announcement", "reason", fmt.Sprint(err, change.Reason))
			renewInstance(ctx, k)
			return
		case err != nil && heldConnectionEnded(err):
			if _, err := k.next(ctx, after); err != nil {
				if ctx.Err() != nil || !waitRenewal(ctx, k) {
					return
				}
			}
		case err == nil && change.Outcome == fwire.ApplicationOutcomeStale:
		default:
			slog.WarnContext(ctx, "agent plug instance presence ended", "outcome", change.Outcome.String(), "reason", change.Reason, "error", fmt.Sprint(err))
			return
		}
		if err := k.announce(ctx); err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "agent plug instance announcement", "error", err.Error())
			}
			return
		}
	}
	renewInstance(ctx, k)
}

func heldConnectionEnded(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || listen.CallerClosed(err)
}

func waitRenewal(ctx context.Context, k instanceKeeper) bool {
	ticks := k.ticks
	if ticks == nil {
		timer := time.NewTimer(k.renewal)
		defer timer.Stop()
		ticks = timer.C
	}
	select {
	case <-ctx.Done():
		return false
	case <-ticks:
		return true
	}
}

func renewInstance(ctx context.Context, k instanceKeeper) {
	ticks := k.ticks
	if ticks == nil {
		ticker := time.NewTicker(k.renewal)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
		if err := k.announce(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "agent plug instance renewal", "error", err.Error())
		}
	}
}

// Description is the app_describe answer every agent integration's helper
// publishes, as canonical JSON.
func Description(ctx context.Context) []byte {
	raw, _ := (&plugInstance{}).call(ctx, "app_describe", nil)
	return raw
}
