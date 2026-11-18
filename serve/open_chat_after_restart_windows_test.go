//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// openChatImage places a copy of the test binary at program with the example
// integration's two documents as named RCDATA resources: a runnable image
// that registers as the example integration.
func openChatImage(t *testing.T) func(string) {
	return func(program string) {
		t.Helper()
		app, panel := exampleIntegrationDocuments(t)
		writeRunnableImage(t, program, app, panel)
	}
}

// writeRunnableImage places a copy of the test binary at program with app and
// panel as its two named RCDATA resources.
func writeRunnableImage(t *testing.T, program string, app, panel []byte) {
	t.Helper()
	exe := testProgram(t)
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, data, 0o700); err != nil {
		t.Fatal(err)
	}
	path, _ := windows.UTF16PtrFromString(program)
	h, _, callErr := procBeginUpdateRes.Call(uintptr(unsafe.Pointer(path)), 0)
	if h == 0 {
		t.Fatalf("BeginUpdateResource: %v", callErr)
	}
	const rtRCData = 10
	for _, r := range []struct {
		name string
		body []byte
	}{{oasetup.ApplicationManifestResourceName, app}, {oasetup.ApplicationPanelResourceName, panel}} {
		name, _ := windows.UTF16PtrFromString(r.name)
		if ok, _, callErr := procUpdateRes.Call(h, rtRCData, uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&r.body[0])), uintptr(len(r.body))); ok == 0 {
			procEndUpdateRes.Call(h, 1)
			t.Fatalf("UpdateResource %s: %v", r.name, callErr)
		}
	}
	if ok, _, callErr := procEndUpdateRes.Call(h, 0); ok == 0 {
		t.Fatalf("EndUpdateResource: %v", callErr)
	}
	openChatUTF8Resources(t, program)
}

// openChatUTF8Resources marks every resource data entry of program as UTF-8
// text: UpdateResource records code page 1252, and the manifest reader takes
// 0 or 65001.
func openChatUTF8Resources(t *testing.T, program string) {
	t.Helper()
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	pe := int(u32(data[60:]))
	count, optSize := int(u16(data[pe+6:])), int(u16(data[pe+20:]))
	table := pe + 24 + optSize
	raw := -1
	for i := 0; i < count; i++ {
		s := data[table+i*40:]
		if string(bytes.TrimRight(s[:8], "\x00")) == ".rsrc" {
			raw = int(u32(s[20:]))
		}
	}
	if raw < 0 {
		t.Fatal("no resource section")
	}
	var walk func(off, depth int)
	walk = func(off, depth int) {
		n := int(u16(data[raw+off+12:])) + int(u16(data[raw+off+14:]))
		for i := 0; i < n; i++ {
			child := u32(data[raw+off+16+i*8+4:])
			if child&0x80000000 != 0 {
				walk(int(child&0x7fffffff), depth+1)
				continue
			}
			binary.LittleEndian.PutUint32(data[raw+int(child)+8:], 65001)
		}
	}
	walk(0, 0)
	if err := os.WriteFile(program, data, 0o700); err != nil {
		t.Fatal(err)
	}
}

// openChatHelper is the integration's chat helper: a process started from
// the integration's image whose calls reach the runtime only when the test
// sends them, so its report after a restart is held back by the test.
type openChatHelper struct {
	cmd    *exec.Cmd
	bridge *messagesNativeBridge
	apps   *wire.ApplicationsClient
	msgs   *msg.MessagesClient
	ended  atomic.Bool
}

func startOpenChatHelper(t *testing.T, program, endpoint string) *openChatHelper {
	t.Helper()
	cmd := exec.Command(program, "-test.run=^TestMessagesReceiverBridgeChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), "OA_MESSAGES1756_BRIDGE="+endpoint)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &openChatHelper{cmd: cmd, bridge: &messagesNativeBridge{input: json.NewEncoder(in), output: json.NewDecoder(out)}}
	c.apps, c.msgs = wire.NewApplicationsClient(c.bridge), msg.NewMessagesClient(c.bridge)
	t.Cleanup(func() {
		in.Close()
		c.stop(t)
	})
	return c
}

// stop ends the helper process by its PID and waits for it.
func (c *openChatHelper) stop(t *testing.T) {
	if c.ended.Swap(true) {
		return
	}
	if p, err := os.FindProcess(c.cmd.Process.Pid); err == nil {
		_ = p.Kill()
	}
	_ = c.cmd.Wait()
}

// open announces the chat, opens its inbox and returns the instance.
func (c *openChatHelper) open(t *testing.T, chat string) string {
	t.Helper()
	change, err := c.apps.Announce(wire.ApplicationPresence{Application: exampleIntegrationApp, LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: chat}}})
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the helper's announce: %+v %v", change, err)
	}
	opened, err := c.msgs.InboxOpen(change.Instance, chat, "")
	if err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatalf("the helper's inbox: %+v %v", opened, err)
	}
	return change.Instance
}

// openChatRestart is the example integration with a runnable image, served
// on a real listener, whose chat a live helper holds when the runtime
// restarts.
type openChatRestart struct {
	f      *exampleWakeFlow
	helper *openChatHelper
	// resource is the sender's start permit toward the chat.
	resource  string
	asked     atomic.Int32
	endpoint  string
	stopServe func()
	// woke receives one value per wake of the restarted runtime.
	woke chan struct{}
	// first is the key of the message the first runtime decided.
	first string
}

// openChatWakes signals each wake call of the integration's helper.
type openChatWakes struct {
	*exampleIntegrationHelper
	woke chan struct{}
}

func (w openChatWakes) wake(ctx context.Context, account, program, name string, payload []byte, authority func(context.Context) error) applicationMessageStartResult {
	result := w.exampleIntegrationHelper.wake(ctx, account, program, name, payload, authority)
	w.woke <- struct{}{}
	return result
}

// openChatServe serves d's applications at endpoint, or a fresh endpoint
// when it is empty, with store. stop ends the listener.
func openChatServe(t *testing.T, endpoint string, d *applicationDirectory, store *messageStore, policy *runtimeRights, configure ...func(*applicationsHost)) (string, func()) {
	t.Helper()
	if endpoint == "" {
		id, err := applicationToken()
		if err != nil {
			t.Fatal(err)
		}
		endpoint = mustProviderEndpoint(t, "oa-test-open-chat-"+strings.ToLower(id[:16]))
	}
	host, err := listenApplications(endpoint, d, policy.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	host.messages, host.messageRights = store, policy
	for _, c := range configure {
		c(host)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			host.Close()
			<-done
		})
	}
	t.Cleanup(stop)
	return endpoint, stop
}

// openChatAnnounces lets the integration's program announce, as the
// person's grant does on the owner's machine.
func openChatAnnounces(d *applicationDirectory) {
	original := d.decide
	d.decide = func(ctx context.Context, s rights.Subject, a, r string) (bool, error) {
		if a == ActionApplicationAnnounce {
			return true, nil
		}
		return original(ctx, s, a, r)
	}
}

// newOpenChatRestart prepares the chat with a waiting message and wake on
// for its sender. With permit, the sender's start permit is given. The
// helper holds the chat in the first runtime.
func newOpenChatRestart(t *testing.T, permit bool) *openChatRestart {
	t.Helper()
	return newOpenChatRestartHeld(t, permit, func(o *openChatRestart) {
		o.helper.open(t, o.f.chat)
		if open, err := o.f.run.d.messageContextOpen(o.f.run.ctx, exampleIntegrationApp, o.f.chat); err != nil || !open {
			t.Fatalf("the helper's chat is not open: %v", err)
		}
	})
}

// newOpenChatRestartHeld is newOpenChatRestart with hold run once the helper
// process runs in the first runtime.
func newOpenChatRestartHeld(t *testing.T, permit bool, hold func(o *openChatRestart)) *openChatRestart {
	t.Helper()
	f := newExampleWakeFlowImage(t, "", openChatImage(t))
	o := &openChatRestart{f: f}
	openChatAnnounces(f.run.d)
	if err := f.policy.policy.Set(rights.Subject{Account: f.run.d.owner, Program: identity.NormalizeSubjectProgram(f.program)}, grants.ApplicationMessageFullToolsAction, "app:"+f.actor.Application, true); err != nil {
		t.Fatal(err)
	}
	// The permit's resource is the one the closed chat's start asks for.
	key, r, _ := f.send(0)
	f.h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, _, target string) string {
		o.resource = target
		return "pending"
	}
	if err := f.h.progressMessageStartSettled(f.run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if o.resource == "" || len(f.helper.calls()) != 0 {
		t.Fatalf("the closed chat asked %q and woke %v", o.resource, f.helper.calls())
	}
	if permit {
		if err := f.policy.policy.Set(rights.Subject{Account: f.actor.Account, Program: f.actor.Program}, grants.ApplicationMessageStartAction, o.resource, true); err != nil {
			t.Fatal(err)
		}
	}
	o.endpoint, o.stopServe = openChatServe(t, "", f.run.d, f.store, f.policy)
	o.helper = startOpenChatHelper(t, f.program, o.endpoint)
	o.first = key
	hold(o)
	return o
}

// announce admits the helper for its app with no chat open, as a helper
// whose woken turn has not opened its own inbox yet.
func (c *openChatHelper) announce(t *testing.T) {
	t.Helper()
	change, err := c.apps.Announce(wire.ApplicationPresence{Application: exampleIntegrationApp, LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{}})
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the helper's announce: %+v %v", change, err)
	}
}

// restart starts the runtime again from the same state folder and message
// store; the helper's report is held back. dropHolder, when set, runs on the
// state folder before the start, as a store an older version wrote.
func (o *openChatRestart) restart(t *testing.T, dropHolder func(state string)) *applicationsHost {
	t.Helper()
	run := o.f.run
	if dropHolder != nil {
		run.cancel()
		dropHolder(run.state)
	}
	o.stopServe()
	run.restart(t)
	if err := run.d.attachApplicationV3(run.ctx, unsignedTestDecoder); err != nil {
		t.Fatal(err)
	}
	agent1478Attach(t, run)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	run.d.messageStartSession = func() (string, error) { return "windows:1", nil }
	openChatAnnounces(run.d)
	clock := run.d.now
	run.d.now = func() time.Time { return clock().Add(time.Duration(o.f.later.Load())) }
	o.woke = make(chan struct{}, 8)
	o.f.policy.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		o.asked.Add(1)
		return "pending"
	}
	// The restarted runtime is one served host at the same endpoint, as on
	// the person's machine: its own progress loop decides the waiting
	// messages, and the helper's next calls reach it when the test sends
	// them.
	var h *applicationsHost
	_, o.stopServe = openChatServe(t, o.endpoint, run.d, o.f.store, o.f.policy, func(served *applicationsHost) {
		served.integrations = openChatWakes{o.f.helper, o.woke}
		served.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
			value := defaultMessageStartSettings()
			value.PerHour = 4
			return value, nil
		}
		h = served
	})
	return h
}

// decide runs the restarted runtime's decision for a new message to the chat.
func (o *openChatRestart) decide(t *testing.T, h *applicationsHost, n int) *msg.SendRequest {
	t.Helper()
	key, r, request := o.f.send(n)
	// The host's own progress loop decides the same message; a wake it
	// already holds is that decision.
	if err := h.progressMessageStartSettled(h.ctx, key, r); err != nil && !errors.Is(err, errMessageChatHeld) {
		t.Fatal(err)
	}
	return request
}

// awaitWake waits for the restarted runtime's next wake, within the
// test's own limit.
func (o *openChatRestart) awaitWake(t *testing.T) {
	t.Helper()
	// A wake attempt the helper did not take signals too, and the start is
	// tried again: the wait ends at the first wake the helper took.
	until := testWait(t)
	for {
		select {
		case <-o.woke:
			if len(o.f.helper.calls()) > 0 {
				return
			}
		case <-until:
			t.Fatalf("no wake of the closed chat; wakes %v", o.f.helper.calls())
		}
	}
}

// The evidence sequence: the chat is open with a live helper, the runtime
// restarts and its first decision runs before the helper reports back. The
// chat is reconnecting: nobody is asked and, with the permit, nothing is
// started. The helper then re-admits and holds its chat.
func TestRestartOpenChatHelperReportsLate(t *testing.T) {
	for _, permit := range []bool{false, true} {
		name := "no_permit"
		if permit {
			name = "permit"
		}
		t.Run(name, func(t *testing.T) {
			o := newOpenChatRestart(t, permit)
			h := o.restart(t, nil)
			request := o.decide(t, h, 1)
			if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 0 {
				t.Fatalf("the restarted runtime asked %d times and woke %d times for a chat its live helper holds", n, len(calls))
			}
			if live, why := h.directory.messageReceiverLive(h.ctx, exampleIntegrationApp, o.f.chat); live || why != "receiver_lapsed" {
				t.Fatalf("the sender reads %v %q for the reconnecting chat", live, why)
			}
			instance := o.helper.open(t, o.f.chat)
			page, err := o.helper.msgs.Wait(instance, o.f.chat, msg.ViewBody, "", "", 0)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, m := range page.Messages {
				found = found || m.IdempotencyKey == request.IdempotencyKey
			}
			if !found {
				t.Fatalf("the helper's next Wait lacks the waiting message: %+v", page)
			}
			if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 0 {
				t.Fatalf("after re-admission the runtime asked %d times and woke %d times", n, len(calls))
			}
		})
	}
}

// The helper ended during the restart: the first decision finds the chat
// closed and wakes it exactly once, with no wait for any bound.
func TestRestartHelperGoneChatStartsOncePromptly(t *testing.T) {
	o := newOpenChatRestart(t, true)
	o.helper.stop(t)
	h := o.restart(t, nil)
	o.decide(t, h, 1)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 || calls[0].Context != o.f.chat {
		t.Fatalf("the closed chat's wakes after the restart: %v", calls)
	}
}

// The wake decision cannot be read at the first pass: the full-tools rules
// wait for a lost record's sweep, which fails once. Nothing else changes.
// The message is not taken as wake off: it is tried again and wakes the
// chat once.
func TestRestartUnreadWakeDecisionDecidesAgainWhenRead(t *testing.T) {
	o := newOpenChatRestart(t, true)
	o.helper.stop(t)
	rules := o.f.policy
	rules.fullTools = &fullToolsRemovals{record: &appliedEffects{path: filepath.Join(t.TempDir(), "full-tools-removals.json"), keepAll: true}}
	rules.fullTools.noteLoss()
	var failed atomic.Bool
	rules.fullToolsSweep = func(context.Context) {
		if failed.Swap(true) {
			rules.fullTools.swept(nil)
		}
	}
	o.restart(t, nil)
	o.f.send(1)
	o.awaitWake(t)
	if !failed.Load() {
		t.Fatal("the first wake decision was not refused a read")
	}
	if calls := o.f.helper.calls(); len(calls) != 1 || calls[0].Context != o.f.chat {
		t.Fatalf("wakes after the rules were read: %v", calls)
	}
}

// The helper runs at the restart and exits without re-admitting: one wake
// follows its exit, with the test clock not advanced.
func TestRestartHelperExitsLaterStartsOnceAtExit(t *testing.T) {
	o := newOpenChatRestart(t, true)
	h := o.restart(t, nil)
	o.decide(t, h, 1)
	if calls := o.f.helper.calls(); len(calls) != 0 {
		t.Fatalf("a wake before the live helper exited: %d", len(calls))
	}
	o.helper.stop(t)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes after the helper's exit: %d", len(calls))
	}
}

// The helper runs at the restart, and the first list of running helpers
// cannot be read. The message waits and the list is read again: nothing is
// started beside the helper, and its exit wakes the chat once.
func TestRestartUnreadHelperListIsReadAgain(t *testing.T) {
	o := newOpenChatRestart(t, true)
	listed := reconnectHelperProcesses
	t.Cleanup(func() { reconnectHelperProcesses = listed })
	var refused atomic.Bool
	again := make(chan struct{})
	var once sync.Once
	reconnectHelperProcesses = func(ctx context.Context, d *applicationDirectory, application string) ([]identity.Process, error) {
		if !refused.Swap(true) {
			return nil, errors.New("the process list is unavailable")
		}
		defer once.Do(func() { close(again) })
		return listed(ctx, d, application)
	}
	h := o.restart(t, nil)
	o.f.send(1)
	select {
	case <-again:
	case <-testWait(t):
		t.Fatalf("the list was not read again; asked %d, wakes %v", o.asked.Load(), o.f.helper.calls())
	}
	if !chatReconnects(t, h.directory, exampleIntegrationApp, o.f.chat) {
		t.Fatal("the running helper's chat counts as closed after one unread list")
	}
	if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 0 {
		t.Fatalf("beside the running helper the runtime asked %d times and woke %d times", n, len(calls))
	}
	o.helper.stop(t)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes after the helper's exit: %d", len(calls))
	}
}

// The helper runs, and the list of running helpers cannot be read past the
// re-admission bound. The message is decided again and starts nothing
// beside the helper; once the list is read, the helper is past its bound
// and the chat is woken once.
func TestRestartUnreadHelperListPastBoundIsNotGone(t *testing.T) {
	o := newOpenChatRestart(t, true)
	listed := reconnectHelperProcesses
	t.Cleanup(func() { reconnectHelperProcesses = listed })
	var readable atomic.Bool
	reconnectHelperProcesses = func(ctx context.Context, d *applicationDirectory, application string) ([]identity.Process, error) {
		if !readable.Load() {
			return nil, errors.New("the process list is unavailable")
		}
		return listed(ctx, d, application)
	}
	h := o.restart(t, nil)
	o.f.later.Add(int64(reconnectBound))
	key, r, _ := o.f.send(1)
	// The host's own progress loop decides the same message; a wake it
	// holds is a decision too.
	if err := h.progressMessageStartSettled(h.ctx, key, r); err == nil || errors.Is(err, errMessageChatHeld) {
		t.Fatalf("a message beside an unread helper list past the bound was decided: %v", err)
	}
	if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 0 {
		t.Fatalf("beside the unread helper the runtime asked %d times and woke %d times", n, len(calls))
	}
	readable.Store(true)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes once the list was read past the bound: %d", len(calls))
	}
}

// The first runtime woke the chat: its helper process runs the turn, and
// the turn's own inbox is not open yet. The runtime restarts before the
// helper re-admits. A second message waits and starts nothing beside the
// running turn, and nobody is asked. The helper's exit ends the turn with
// it: the chat is woken once.
func TestWokenTurnAfterRestartHoldsItsChat(t *testing.T) {
	o := newOpenChatRestartHeld(t, true, func(o *openChatRestart) {
		o.helper.announce(t)
		r, err := o.f.store.readRecord(o.f.run.ctx, o.first)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.f.h.progressMessageStartSettled(o.f.run.ctx, o.first, r); err != nil && !errors.Is(err, errMessageChatHeld) {
			t.Fatal(err)
		}
		if calls := o.f.helper.calls(); len(calls) != 1 || calls[0].Context != o.f.chat {
			t.Fatalf("the first runtime's wakes: %v", calls)
		}
	})
	h := o.restart(t, nil)
	o.decide(t, h, 1)
	if !chatReconnects(t, h.directory, exampleIntegrationApp, o.f.chat) {
		t.Fatal("the chat whose helper runs its woken turn counts as closed after the restart")
	}
	if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 1 {
		t.Fatalf("beside the running turn the runtime asked %d times and woke %d times", n, len(calls))
	}
	o.helper.stop(t)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 2 || calls[1].Context != o.f.chat {
		t.Fatalf("wakes after the helper's exit: %v", calls)
	}
}

// The helper runs and never re-admits: one wake at the helper's
// re-admission bound on the test clock; its late return wakes nothing more.
func TestRestartHungHelperStartsAtBound(t *testing.T) {
	o := newOpenChatRestart(t, true)
	h := o.restart(t, nil)
	o.decide(t, h, 1)
	if calls := o.f.helper.calls(); len(calls) != 0 {
		t.Fatalf("a wake before the bound: %d", len(calls))
	}
	// The bound is the helper's published re-admission backoff, counted
	// from this runtime's start.
	o.f.later.Add(int64(reconnectBound))
	h.directory.mu.Lock()
	h.directory.wakePresenceDeadlineLocked()
	h.directory.mu.Unlock()
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes at the bound: %d", len(calls))
	}
	// The helper coming back late decides nothing again.
	o.helper.open(t, o.f.chat)
	o.decide(t, h, 2)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes after the late helper's return: %d", len(calls))
	}
}

// The helper runs and its end cannot be watched for a reason that does not
// say it ended. The chat waits as reconnecting and is woken once at the
// helper's bound on the test clock.
func TestRestartUnwatchableHelperWaitsForItsBound(t *testing.T) {
	o := newOpenChatRestart(t, true)
	watched := watchReconnectEnd
	t.Cleanup(func() { watchReconnectEnd = watched })
	watchReconnectEnd = func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error) {
		return nil, nil, windows.ERROR_ACCESS_DENIED
	}
	h := o.restart(t, nil)
	o.decide(t, h, 1)
	if !chatReconnects(t, h.directory, exampleIntegrationApp, o.f.chat) {
		t.Fatal("a running helper whose end is not known counts as gone")
	}
	if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 0 {
		t.Fatalf("beside the running helper the runtime asked %d times and woke %d times", n, len(calls))
	}
	o.f.later.Add(int64(reconnectBound))
	h.directory.mu.Lock()
	h.directory.wakePresenceDeadlineLocked()
	h.directory.mu.Unlock()
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes at the bound: %d", len(calls))
	}
}

// The helper holds chat B of the app; the message is for chat A. After the
// restart A waits while the helper may still serve it, and is woken once
// when the helper re-admits with B alone.
func TestRestartOtherChatHelperSettlesAtItsReadmission(t *testing.T) {
	o := newOpenChatRestart(t, true)
	other, err := o.f.store.contextForChat(o.f.run.ctx, o.f.run.d.owner, o.f.program, "chat-2", &msg.ChatBinding{ChatID: "chat-2", ChatTitle: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	o.helper.open(t, other)
	h := o.restart(t, nil)
	o.decide(t, h, 1)
	if calls := o.f.helper.calls(); len(calls) != 0 {
		t.Fatalf("a wake before the helper re-admitted: %d", len(calls))
	}
	o.helper.open(t, other)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 || calls[0].Context != o.f.chat {
		t.Fatalf("wakes after the helper re-admitted its other chat: %v", calls)
	}
}

// During the runtime's life the helper's lease lapses while its process
// runs: the sender reads receiver_lapsed, nothing is woken, and the exit
// of the process wakes the chat once.
func TestLapsedLeaseWithLiveHolderReconnects(t *testing.T) {
	o := newOpenChatRestart(t, true)
	h := o.restart(t, nil)
	o.helper.open(t, o.f.chat)
	o.f.later.Add(int64(time.Minute + time.Second))
	h.directory.mu.Lock()
	h.directory.expireLocked()
	h.directory.mu.Unlock()
	o.decide(t, h, 1)
	if live, why := h.directory.messageReceiverLive(h.ctx, exampleIntegrationApp, o.f.chat); live || why != "receiver_lapsed" {
		t.Fatalf("the sender reads %v %q for the lapsed chat", live, why)
	}
	if n, calls := o.asked.Load(), o.f.helper.calls(); n != 0 || len(calls) != 0 {
		t.Fatalf("the lapsed chat with a live helper asked %d times and woke %d times", n, len(calls))
	}
	o.helper.stop(t)
	o.awaitWake(t)
	if calls := o.f.helper.calls(); len(calls) != 1 {
		t.Fatalf("wakes after the helper's exit: %d", len(calls))
	}
}
