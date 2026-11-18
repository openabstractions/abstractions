//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

// presenceLoadHost serves the real Applications and Messages host of a
// messages fixture on its own pipe. The fixture enrolls this test image as
// native-agent, so a child started from it is that kept agent.
func presenceLoadHost(t *testing.T, configure ...func(*messagesObserveRun, *applicationsHost)) (*messagesObserveRun, *applicationsHost, string) {
	t.Helper()
	f := messagesObserveFixture(t)
	id, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := mustProviderEndpoint(t, "oa-test-presence-"+id[:16])
	host, err := openApplicationsListener(endpoint, f.run.d, f.run.d.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	host.messages = f.store
	host.messageRights = f.reader.host.messageRights
	for _, setup := range configure {
		setup(f, host)
	}
	host.startApplicationSessions()
	ctx, cancel := context.WithCancel(f.run.ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return f, host, endpoint
}

func TestHeldAgentChatStaysAdmittedPastOriginalLeaseDeadline(t *testing.T) {
	const application, source, chat = "native-agent", "held-source", "held-chat"
	const leaseSpan = 30 * time.Second
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	f, _, endpoint := presenceLoadHost(t, func(f *messagesObserveRun, host *applicationsHost) {
		d := f.run.d
		d.mu.Lock()
		d.now = func() time.Time { return time.Unix(0, clock.Load()) }
		d.unlock()
		policy := host.messageRights
		if err := policy.policy.RegisterAction(ActionApplicationAnnounce); err != nil {
			t.Fatal(err)
		}
		if err := policy.policy.Set(f.self, ActionApplicationAnnounce, "app:"+application, true); err != nil {
			t.Fatal(err)
		}
		host.v3 = &applicationV3Gateway{directory: d, policy: policy}
		host.registrationRights = policy
	})
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	expected := runtimeExpectation(t)
	transport := listen.FrameClient{Endpoint: endpoint, Server: &expected, Sessions: true}
	apps := wire.NewApplicationsClient(transport.WithContext(ctx))
	messages := msg.NewMessagesClient(transport.WithContext(ctx))
	announce := func(name string) string {
		t.Helper()
		out, err := apps.Announce(wire.ApplicationPresence{Application: application, LeaseMs: leaseSpan.Milliseconds(), Contexts: []wire.ApplicationContext{{Name: name}}})
		if err != nil || out.Outcome != wire.ApplicationOutcomeApplied || out.Instance == "" {
			t.Fatalf("announce %s: %+v %v", name, out, err)
		}
		return out.Instance
	}
	sourceInstance := announce(source)
	if got, err := messages.InboxOpenChat(sourceInstance, source, "", msg.ChatBinding{}); err != nil || got.Outcome != msg.OutcomeOpened {
		t.Fatalf("open source: %+v %v", got, err)
	}
	claim := msg.ChatBinding{ChatID: chat, SourceInstance: sourceInstance}
	allocated, err := messages.InboxOpenChat(sourceInstance, source, "", claim)
	if err != nil || allocated.Outcome != msg.OutcomePage || allocated.Context == "" {
		t.Fatalf("allocate chat: %+v %v", allocated, err)
	}
	receiver := announce(allocated.Context)
	open := func(t *testing.T) {
		t.Helper()
		got, err := messages.InboxOpenChat(receiver, source, "", claim)
		if err != nil || got.Outcome != msg.OutcomeOpened || got.Context != allocated.Context {
			t.Fatalf("open canonical chat: %+v %v", got, err)
		}
	}
	listed := func(t *testing.T, want bool) {
		t.Helper()
		page, err := messagesBaseListing(f.other, msg.InboxQuery{})
		if err != nil || page.Outcome != msg.OutcomePage || routingContexts(page.Inboxes)[allocated.Context] != want {
			t.Fatalf("canonical chat listed: %+v %v, want %t", page, err, want)
		}
	}
	open(t)
	listed(t, true)
	d := f.run.d
	hold := func(instance string) (context.CancelFunc, *applicationPresenceHold) {
		t.Helper()
		call, stop := context.WithCancel(t.Context())
		t.Cleanup(stop)
		session, err := transport.OpenSession(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		answered := make(chan error, 1)
		go func() {
			change, err := applications.NewApplicationsSessionClient(call, session).Hold(application, instance, leaseSpan.Milliseconds())
			answered <- fmt.Errorf("Hold returned %+v: %v", change, err)
		}()
		check := time.NewTicker(5 * time.Millisecond)
		defer check.Stop()
		for {
			d.mu.RLock()
			current := d.instances[instance].hold
			d.mu.RUnlock()
			if current != nil {
				return stop, current
			}
			select {
			case <-check.C:
			case err := <-answered:
				t.Fatal(err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	stopSource, heldSource := hold(sourceInstance)
	hold(receiver)
	clock.Add(int64(leaseSpan + time.Second))
	t.Run("renewal", open)
	t.Run("discovery", func(t *testing.T) { listed(t, true) })
	stopSource()
	select {
	case <-heldSource.done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := messages.InboxOpenChat(receiver, source, "", claim); err != nil || got.Outcome != msg.OutcomeForbidden {
		t.Fatalf("canonical chat without its source: %+v %v", got, err)
	}
	listed(t, false)
}

// presenceLoadConfig drives one child of this test image: helpers chat
// connections renewing their presence as the OA helper does.
type presenceLoadConfig struct {
	Endpoint   string
	Helpers    int
	LeaseMs    int64
	RenewalMs  int64
	DurationMs int64
	// Fixed2s replays the helper before this fix: a fixed two-second deadline
	// per call and two source proofs per chat renewal.
	Fixed2s bool
	// SendEveryMs > 0 makes helper 0 send a note to helper 1's chat this
	// often while the load runs, as a chat sends during a burst of helpers.
	SendEveryMs int64
	// Project is the launch folder every chat names, so the sending helper's
	// same-app note stays inside its project.
	Project string
}

type presenceLoadResult struct {
	Calls, DeadlineHits, Losses, Readmissions int64
	SlowCalls                                 int64 // longer than one second
	MaxCallMs                                 int64
	LossSteps                                 map[string]int64
	// Sends counts helper 0's notes; Sent those the runtime accepted;
	// SendFailures names each other answer; MaxSendMs is the slowest
	// Prepare plus Send.
	Sends, Sent, MaxSendMs int64
	SendFailures           map[string]int64
}

// TestPresenceLoadChild is the child side of TestPresenceLoadKeepsChatInboxesAdmitted.
func TestPresenceLoadChild(t *testing.T) {
	raw := os.Getenv("OA_PRESENCE_LOAD_CHILD")
	if raw == "" {
		return
	}
	var cfg presenceLoadConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	run, stop := context.WithTimeout(ctx, time.Duration(cfg.DurationMs)*time.Millisecond) // product wait: the load run's own length
	defer stop()
	var result presenceLoadResult
	var mu sync.Mutex
	result.LossSteps = map[string]int64{}
	result.SendFailures = map[string]int64{}
	var canonical sync.Map // helper index -> its chat's canonical context
	var wg sync.WaitGroup
	for i := range cfg.Helpers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The helper's presence transports allow one lease length, so each
			// call's own lease deadline governs (IPC-D1).
			client := listen.FrameClient{Endpoint: cfg.Endpoint, Sessions: true, Timeout: time.Duration(cfg.LeaseMs) * time.Millisecond}
			h := &presenceLoadHelper{cfg: cfg, client: client, source: fmt.Sprintf("native-load-%02d", i), chat: fmt.Sprintf("load-chat-%02d", i), index: i, canonicals: &canonical}
			h.run(run, ctx)
			mu.Lock()
			defer mu.Unlock()
			result.Sends += h.sends
			result.Sent += h.sent
			result.MaxSendMs = max(result.MaxSendMs, h.maxSendMs)
			for word, n := range h.sendFailures {
				result.SendFailures[word] += n
			}
			result.Calls += h.calls
			result.DeadlineHits += h.deadlineHits
			result.Losses += h.losses
			result.Readmissions += h.readmissions
			result.SlowCalls += h.slow
			result.MaxCallMs = max(result.MaxCallMs, h.maxMs)
			for step, n := range h.steps {
				result.LossSteps[step] += n
			}
		}()
	}
	wg.Wait()
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		t.Fatal(err)
	}
}

type presenceLoadHelper struct {
	cfg                                       presenceLoadConfig
	client                                    listen.FrameClient
	source, chat                              string
	calls, deadlineHits, losses, readmissions int64
	slow, maxMs                               int64
	steps                                     map[string]int64
	sourceInstance, chatInstance, canonical   string
	sourceLease, chatLease                    time.Time
	index                                     int
	canonicals                                *sync.Map
	sends, sent, maxSendMs                    int64
	sendFailures                              map[string]int64
	nextSend                                  time.Time
}

// binding is the chat binding the helper claims, with launch facts when the
// run names a project.
func (h *presenceLoadHelper) binding() msg.ChatBinding {
	binding := msg.ChatBinding{ChatID: h.chat, ChatTitle: h.chat, SourceInstance: h.sourceInstance}
	if h.cfg.Project != "" {
		binding.Launch = &msg.ChatLaunch{Session: h.chat, Origin: msg.ChatOriginDesktop, Cwd: h.cfg.Project, Mode: msg.ChatModeDefault}
	}
	return binding
}

// send is helper 0's note to helper 1's chat: Prepare from its own chat, then
// Send, each within the chat's current lease, as the gateway does.
func (h *presenceLoadHelper) send(ctx context.Context) {
	if h.cfg.SendEveryMs <= 0 || h.index != 0 || h.chatInstance == "" || h.canonical == "" || time.Now().Before(h.nextSend) {
		return
	}
	target, ok := h.canonicals.Load(1)
	if !ok {
		return
	}
	h.nextSend = time.Now().Add(time.Duration(h.cfg.SendEveryMs) * time.Millisecond)
	h.sends++
	fail := func(word string) {
		if h.sendFailures == nil {
			h.sendFailures = map[string]int64{}
		}
		h.sendFailures[word]++
	}
	started := time.Now()
	call, cancel := context.WithDeadline(ctx, h.chatLease)
	defer cancel()
	messages := msg.NewMessagesClient(h.client.WithContext(call))
	note := msg.KindNote
	prepared, err := messages.Prepare(h.chatInstance, h.canonical, msg.PrepareRequest{Receiver: "app:native-agent", Context: target.(string), Kind: &note, Body: fmt.Sprintf("note %d", h.sends)})
	if err != nil {
		fail("prepare_error")
		return
	}
	if prepared.Outcome != msg.OutcomePage || prepared.SendRequest == nil {
		fail("prepare_" + prepared.Outcome.String() + ":" + prepared.Reason)
		return
	}
	request := *prepared.SendRequest
	request.IdempotencyKey = fmt.Sprintf("load-note-%d", h.sends)
	out, err := messages.Send(h.chatInstance, h.canonical, request)
	h.maxSendMs = max(h.maxSendMs, time.Since(started).Milliseconds())
	switch {
	case err != nil:
		fail("send_error")
	case out.Outcome != msg.OutcomeSent:
		fail("send_" + out.Outcome.String() + ":" + out.Reason)
	default:
		h.sent++
	}
}

// call runs one presence call until deadline, or two seconds in Fixed2s.
func (h *presenceLoadHelper) call(ctx context.Context, deadline time.Time, do func(*wire.ApplicationsClient, *msg.MessagesClient) error) error {
	if h.cfg.Fixed2s {
		deadline = time.Now().Add(2 * time.Second) // product wait: the helper's former fixed call budget
	}
	call, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	transport := h.client.WithContext(call)
	started := time.Now()
	err := do(wire.NewApplicationsClient(transport), msg.NewMessagesClient(transport))
	took := time.Since(started)
	h.calls++
	h.maxMs = max(h.maxMs, took.Milliseconds())
	if took > time.Second {
		h.slow++
	}
	if errors.Is(err, context.DeadlineExceeded) || call.Err() != nil && ctx.Err() == nil {
		h.deadlineHits++
	}
	return err
}

func (h *presenceLoadHelper) lose(step string, err error) {
	reason := "error"
	switch {
	case err == nil:
		reason = "late"
	case errors.Is(err, context.DeadlineExceeded):
		reason = "deadline"
	case len(err.Error()) <= 24:
		reason = err.Error()
	}
	step += ":" + reason
	h.losses++
	if h.steps == nil {
		h.steps = map[string]int64{}
	}
	h.steps[step]++
	h.sourceInstance, h.chatInstance = "", ""
}

func (h *presenceLoadHelper) lease() time.Duration {
	return time.Duration(h.cfg.LeaseMs) * time.Millisecond
}

// admitSource announces the helper's own context and opens it.
func (h *presenceLoadHelper) renewSource(ctx context.Context) bool {
	submitted := time.Now()
	deadline := h.sourceLease
	if h.sourceInstance == "" {
		deadline = submitted.Add(h.lease())
	}
	err := h.call(ctx, deadline, func(apps *wire.ApplicationsClient, messages *msg.MessagesClient) error {
		change, err := apps.Announce(wire.ApplicationPresence{Application: "native-agent", Instance: h.sourceInstance, LeaseMs: h.cfg.LeaseMs, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: h.source}}})
		if err != nil {
			return err
		}
		if change.Outcome != wire.ApplicationOutcomeApplied {
			return errors.New(change.Outcome.String())
		}
		h.sourceInstance = change.Instance
		return nil
	})
	if err != nil {
		h.lose("source_announce", err)
		return false
	}
	if !h.proveSource(ctx) {
		return false
	}
	h.sourceLease = submitted.Add(h.lease())
	return true
}

func (h *presenceLoadHelper) proveSource(ctx context.Context) bool {
	deadline := h.sourceLease
	if deadline.IsZero() || deadline.Before(time.Now()) {
		deadline = time.Now().Add(h.lease())
	}
	err := h.call(ctx, deadline, func(_ *wire.ApplicationsClient, messages *msg.MessagesClient) error {
		out, err := messages.InboxOpenChat(h.sourceInstance, h.source, "", msg.ChatBinding{})
		if err == nil && out.Outcome != msg.OutcomeOpened {
			err = errors.New(out.Outcome.String())
		}
		return err
	})
	if err != nil {
		h.lose("source_proof", err)
		return false
	}
	return true
}

// renewChat renews the chat receiver: one source proof (two in Fixed2s),
// Announce and InboxOpenChat, all within the chat's current lease.
func (h *presenceLoadHelper) renewChat(ctx context.Context) bool {
	submitted := time.Now()
	deadline := h.chatLease
	if h.chatInstance == "" {
		deadline = submitted.Add(h.lease())
		err := h.call(ctx, deadline, func(_ *wire.ApplicationsClient, messages *msg.MessagesClient) error {
			out, err := messages.InboxOpenChat(h.sourceInstance, h.source, "", h.binding())
			if err == nil && out.Outcome != msg.OutcomePage && out.Outcome != msg.OutcomeOpened {
				err = errors.New(out.Outcome.String())
			}
			h.canonical = out.Context
			return err
		})
		if err != nil {
			h.lose("chat_allocate", err)
			return false
		}
	}
	if !h.proveSource(ctx) {
		return false
	}
	err := h.call(ctx, deadline, func(apps *wire.ApplicationsClient, _ *msg.MessagesClient) error {
		change, err := apps.Announce(wire.ApplicationPresence{Application: "native-agent", Instance: h.chatInstance, LeaseMs: h.cfg.LeaseMs, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: h.canonical}}})
		if err != nil {
			return err
		}
		if change.Outcome != wire.ApplicationOutcomeApplied {
			return errors.New(change.Outcome.String())
		}
		h.chatInstance = change.Instance
		return nil
	})
	if err != nil {
		h.lose("announce", err)
		return false
	}
	if h.cfg.Fixed2s && !h.proveSource(ctx) {
		return false
	}
	err = h.call(ctx, deadline, func(_ *wire.ApplicationsClient, messages *msg.MessagesClient) error {
		out, err := messages.InboxOpenChat(h.chatInstance, h.source, "", h.binding())
		if err == nil && (out.Outcome != msg.OutcomeOpened || out.Context != h.canonical) {
			err = errors.New(out.Outcome.String())
		}
		return err
	})
	if err != nil {
		h.lose("chat_inbox_open", err)
		return false
	}
	if !time.Now().Before(deadline) {
		h.lose("lease_expired", nil)
		return false
	}
	h.chatLease = submitted.Add(h.lease())
	if h.canonicals != nil {
		h.canonicals.Store(h.index, h.canonical)
	}
	return true
}

// run renews until the load window ends. The window ends the loop between
// renewals; a renewal in flight finishes under its own lease deadlines.
func (h *presenceLoadHelper) run(run, ctx context.Context) {
	renewal := time.Duration(h.cfg.RenewalMs) * time.Millisecond
	admitted := false
	var nextRenewal time.Time
	for run.Err() == nil {
		if h.cfg.SendEveryMs > 0 && h.index == 0 && h.sourceInstance != "" && h.chatInstance != "" && time.Now().Before(nextRenewal) {
			// Between renewals only helper 0's notes run.
			h.send(ctx)
			select {
			case <-run.Done():
			case <-time.After(min(time.Until(nextRenewal), time.Duration(h.cfg.SendEveryMs)*time.Millisecond)):
			}
			continue
		}
		nextRenewal = time.Now().Add(renewal)
		if h.sourceInstance == "" || h.chatInstance == "" {
			// First admission, or re-admission after a loss: new instances,
			// the old leases left to lapse, as the helper does.
			h.sourceInstance, h.chatInstance = "", ""
			if h.renewSource(ctx) && h.renewChat(ctx) {
				if admitted {
					h.readmissions++
				}
				admitted = true
			}
		} else if h.renewSource(ctx) {
			h.renewChat(ctx)
		}
		wait := renewal
		if h.cfg.SendEveryMs > 0 && h.index == 0 {
			h.send(ctx)
			wait = min(wait, time.Duration(h.cfg.SendEveryMs)*time.Millisecond)
		}
		if h.sourceInstance == "" || h.chatInstance == "" {
			wait = time.Second // product wait: the helper's first re-admission delay
		}
		select {
		case <-run.Done():
		case <-time.After(wait):
		}
	}
	// End as the helper does: withdraw both instances within their leases.
	for _, instance := range []struct {
		id    string
		lease time.Time
	}{{h.chatInstance, h.chatLease}, {h.sourceInstance, h.sourceLease}} {
		if instance.id == "" || !time.Now().Before(instance.lease) {
			continue
		}
		withdraw, cancel := context.WithDeadline(ctx, instance.lease)
		_, _ = wire.NewApplicationsClient(h.client.WithContext(withdraw)).Withdraw("native-agent", instance.id)
		cancel()
	}
}

// Forty chat connections renew their presence against the real runtime,
// registry and Messages schema. Every inbox stays admitted for the whole run:
// no presence lapses, no helper loses its admission, and no call is
// abandoned by its caller before the runtime answers. Helpers use the
// production cadence (30-second lease, 10-second renewal), and each durable
// chat binding write takes 500 ms at the store seam, as on a busy disk. The
// default run lasts 45 seconds; OA_PRESENCE_LOAD_MINUTES runs that long,
// OA_PRESENCE_LOAD_SLOW_WRITE_MS sets the write delay, and
// OA_PRESENCE_LOAD_FIXED2S=1 replays the helper's former call pattern.
func TestPresenceLoadKeepsChatInboxesAdmitted(t *testing.T) {
	f, host, endpoint := presenceLoadHost(t)
	var lapses atomic.Int64
	f.run.d.mu.Lock()
	f.run.d.presenceLapsed = func(string, string, string, time.Time) { lapses.Add(1) }
	f.run.d.mu.Unlock()
	cfg := presenceLoadConfig{Endpoint: endpoint, Helpers: 40, LeaseMs: 30000, RenewalMs: 10000, DurationMs: 45000}
	if minutes, err := strconv.Atoi(os.Getenv("OA_PRESENCE_LOAD_MINUTES")); err == nil && minutes > 0 {
		cfg.DurationMs = int64(minutes) * 60000
	}
	slowWrite := 500 * time.Millisecond // product wait: a busy disk's durable write at the store seam
	if ms, err := strconv.Atoi(os.Getenv("OA_PRESENCE_LOAD_SLOW_WRITE_MS")); err == nil && ms >= 0 {
		slowWrite = time.Duration(ms) * time.Millisecond
	}
	var durableWrites atomic.Int64
	f.store.chatWrite = func() {
		durableWrites.Add(1)
		time.Sleep(slowWrite) // product wait: the slowed durable write itself
	}
	cfg.Fixed2s = os.Getenv("OA_PRESENCE_LOAD_FIXED2S") == "1"
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < time.Duration(cfg.DurationMs+cfg.LeaseMs)*time.Millisecond {
		t.Fatal("the test deadline is shorter than the load run")
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPresenceLoadChild$", "-test.count=1", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "OA_PRESENCE_LOAD_CHILD="+string(raw))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err, string(out))
	}
	var result presenceLoadResult
	var decoded bool
	for _, line := range splitLines(out) {
		if json.Unmarshal(line, &result) == nil && result.Calls > 0 {
			decoded = true
			break
		}
	}
	if !decoded {
		t.Fatal("child result missing", string(out))
	}
	summary := fmt.Sprintf("presence load: helpers=%d fixed2s=%t duration=%s calls=%d slow>1s=%d max_call=%dms caller_deadline_hits=%d losses=%d %v readmissions=%d runtime_lapses=%d runtime_abandoned_replies=%d durable_chat_writes=%d slow_write=%s",
		cfg.Helpers, cfg.Fixed2s, time.Duration(cfg.DurationMs)*time.Millisecond, result.Calls, result.SlowCalls, result.MaxCallMs, result.DeadlineHits, result.Losses, result.LossSteps, result.Readmissions, lapses.Load(), host.abandoned.Load(), durableWrites.Load(), slowWrite)
	t.Log(summary)
	if path := os.Getenv("OA_PRESENCE_LOAD_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(summary), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.Fixed2s {
		return
	}
	if result.Losses != 0 || result.DeadlineHits != 0 || lapses.Load() != 0 || host.abandoned.Load() != 0 {
		t.Fatal("a chat inbox lost its admission under load")
	}
}

func splitLines(out []byte) [][]byte {
	var lines [][]byte
	start := 0
	for i, b := range out {
		if b == '\n' {
			lines = append(lines, out[start:i])
			start = i + 1
		}
	}
	return append(lines, out[start:])
}

// A presence call whose caller leaves at its deadline ends in the runtime
// at that deadline: the Announce and InboxOpenChat waiting for the directory
// lock give up their wait, write no reply, and leave no instance behind.
func TestPresenceCallerDeadlineEndsRuntimeWork(t *testing.T) {
	f, host, endpoint := presenceLoadHost(t)
	instance, _ := messagesTypedChatAt(t, f, f.reader, "native-agent", "deadline-chat", "Deadline chat", "source-deadline")
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	client := listen.FrameClient{Endpoint: endpoint, Sessions: true}
	f.run.d.mu.Lock()
	before := len(f.run.d.instances)
	held := true
	defer func() {
		if held {
			f.run.d.mu.Unlock()
		}
	}()
	calls := []func(context.Context) error{
		func(call context.Context) error {
			_, err := wire.NewApplicationsClient(client.WithContext(call)).Announce(wire.ApplicationPresence{Application: "native-agent", LeaseMs: 30000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: "abandoned"}}})
			return err
		},
		func(call context.Context) error {
			_, err := msg.NewMessagesClient(client.WithContext(call)).InboxOpenChat(instance, "source-deadline", "", msg.ChatBinding{})
			return err
		},
	}
	for i, do := range calls {
		call, stop := context.WithTimeout(ctx, 300*time.Millisecond) // product wait: the caller's deadline under test
		err := do(call)
		stop()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("call answered while the directory lock was held", i, err)
		}
		// The handler stops waiting at the caller's deadline while the lock
		// is still held: its reply fails as abandoned.
		for host.abandoned.Load() != int64(i+1) {
			if ctx.Err() != nil {
				t.Fatal("runtime kept working after its caller's deadline", i, host.abandoned.Load())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	held = false
	f.run.d.mu.Unlock()
	if !f.run.d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	after := len(f.run.d.instances)
	f.run.d.unlock()
	if after != before {
		t.Fatal("abandoned Announce left an instance", before, after)
	}
}

// presenceFrame captures the request frame a generated client builds.
type presenceFrame struct{ frame []byte }

func (p *presenceFrame) ExchangeFrame(frame []byte) ([]byte, error) {
	p.frame = frame
	return nil, errors.New("captured")
}

// A presence call carries the end of its lease as timeout_ms (IPC-A1). The
// handler ends there while its caller still waits: the Announce waiting for
// the directory lock gives up, the runtime writes no reply, and no instance
// is left behind.
func TestPresenceTimeoutEndsRuntimeWork(t *testing.T) {
	f, host, endpoint := presenceLoadHost(t)
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	var captured presenceFrame
	//unchecked: the capture refuses every call; only its frame is used
	wire.NewApplicationsClient(&captured).Announce(wire.ApplicationPresence{Application: "native-agent", LeaseMs: 30000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: "timed"}}})
	if captured.frame == nil {
		t.Fatal("no Announce frame")
	}
	f.run.d.mu.Lock()
	before := len(f.run.d.instances)
	held := true
	defer func() {
		if held {
			f.run.d.mu.Unlock()
		}
	}()
	// The transport's own limit and the caller's context both outlast the
	// timeout_ms the call sends.
	client := listen.FrameClient{Endpoint: endpoint, Sessions: true, Timeout: time.Minute}
	call, stop := context.WithTimeout(ctx, 30*time.Second) // product wait: the caller outlasts the timeout_ms it sends
	defer stop()
	sent := time.Now()
	_, err := client.ExchangeFrameTimedContext(call, captured.frame, func(int64) ([]byte, error) {
		timeout := int64(300) // the lease end the call carries
		return wire.RetimedFrame(captured.frame, &timeout)
	})
	took := time.Since(sent)
	if err == nil || call.Err() != nil {
		t.Fatal("the call did not end at its timeout_ms", err, took)
	}
	if took > 3*time.Second {
		t.Fatal("the handler outlived the call's timeout_ms", took)
	}
	for host.abandoned.Load() != 1 {
		if ctx.Err() != nil {
			t.Fatal("the runtime replied past the call's timeout_ms")
		}
		time.Sleep(10 * time.Millisecond) // product wait: the handler's return after the closed exchange
	}
	held = false
	f.run.d.mu.Unlock()
	if !f.run.d.lock(ctx) {
		t.Fatal(ctx.Err())
	}
	after := len(f.run.d.instances)
	f.run.d.unlock()
	if after != before {
		t.Fatal("an Announce past its timeout_ms left an instance", before, after)
	}
}

// presenceOwnCPU is this process's user plus kernel time. The runtime host
// under test runs in this process; the helpers run in a child.
func presenceOwnCPU(t *testing.T) time.Duration {
	t.Helper()
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		t.Fatal(err)
	}
	return time.Duration(kernel.Nanoseconds() + user.Nanoseconds())
}

// The owner's PC, 2026-11-28 (0.8.1, MSG-INBOX-WATCH-LOST-WHILE-CHAT-RUNS):
// one OpenCode server started 13 helpers of one program, the runtime ran at
// about 1.6 cores, chat inbox opens took 1 to 1.5 s, and a Claude chat's
// Prepare and Send answered reply_cancelled. Thirteen helpers of one program
// renew at the production cadence against the real runtime, registry and
// Messages schema while one of them sends a note to another every two
// seconds. Every inbox stays admitted, every note is accepted, and the
// runtime's CPU and the slowest presence call stay within their bounds.
func TestPresenceLoadThirteenHelpersOfOneProgram(t *testing.T) {
	f, host, endpoint := presenceLoadHost(t)
	var lapses atomic.Int64
	f.run.d.mu.Lock()
	f.run.d.presenceLapsed = func(string, string, string, time.Time) { lapses.Add(1) }
	f.run.d.mu.Unlock()
	// The same-app direction: the helpers' chats message each other.
	if err := f.reader.host.messageRights.policy.Set(f.self, ActionApplicationMessage, "app:native-agent", true); err != nil {
		t.Fatal(err)
	}
	cfg := presenceLoadConfig{Endpoint: endpoint, Helpers: 13, LeaseMs: 30000, RenewalMs: 10000, DurationMs: 30000, SendEveryMs: 2000, Project: t.TempDir()}
	f.store.chatWrite = func() {
		time.Sleep(presenceLoadSlowWrite) // product wait: the slowed durable write itself
	}
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) < time.Duration(cfg.DurationMs+cfg.LeaseMs)*time.Millisecond {
		t.Fatal("the test deadline is shorter than the load run")
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestPresenceLoadChild$", "-test.count=1", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "OA_PRESENCE_LOAD_CHILD="+string(raw))
	cmd.Stderr = os.Stderr
	// OA_PRESENCE_LOAD_PROFILE names a folder for the runtime's CPU, block
	// and mutex profiles over the run.
	stopProfile := presenceLoadProfile(t, os.Getenv("OA_PRESENCE_LOAD_PROFILE"))
	cpuBefore, wallBefore := presenceOwnCPU(t), time.Now()
	out, err := cmd.Output()
	cpu, wall := presenceOwnCPU(t)-cpuBefore, time.Since(wallBefore)
	stopProfile()
	if err != nil {
		t.Fatal(err, string(out))
	}
	var result presenceLoadResult
	decoded := false
	for _, line := range splitLines(out) {
		if json.Unmarshal(line, &result) == nil && result.Calls > 0 {
			decoded = true
			break
		}
	}
	if !decoded {
		t.Fatal("child result missing", string(out))
	}
	cores := cpu.Seconds() / wall.Seconds()
	t.Logf("thirteen helpers: calls=%d slow>1s=%d max_call=%dms losses=%d %v lapses=%d abandoned=%d sends=%d sent=%d %v max_send=%dms runtime_cpu=%s over %s (%.3f cores)",
		result.Calls, result.SlowCalls, result.MaxCallMs, result.Losses, result.LossSteps, lapses.Load(), host.abandoned.Load(), result.Sends, result.Sent, result.SendFailures, result.MaxSendMs, cpu.Round(time.Millisecond), wall.Round(time.Millisecond), cores)
	if result.Losses != 0 || result.DeadlineHits != 0 || lapses.Load() != 0 || host.abandoned.Load() != 0 {
		t.Fatal("a chat inbox lost its admission under thirteen helpers")
	}
	if result.Sends < 5 || result.Sent != result.Sends {
		t.Fatal("a note sent during the load was not accepted", result.Sends, result.Sent, result.SendFailures)
	}
	if cores > presenceLoadCoreBound {
		t.Fatalf("the runtime used %.3f cores for thirteen helpers; the bound is %.2f", cores, presenceLoadCoreBound)
	}
	// Only a chat's first bind writes; renewals write nothing and stay fast.
	if result.SlowCalls > int64(cfg.Helpers) {
		t.Fatal("renewals were slower than a second", result.SlowCalls)
	}
	if time.Duration(result.MaxCallMs)*time.Millisecond > presenceLoadCallBound || time.Duration(result.MaxSendMs)*time.Millisecond > presenceLoadSendBound {
		t.Fatal("a presence call or a send was slower than its bound", result.MaxCallMs, result.MaxSendMs)
	}
}

const (
	// presenceLoadSlowWrite is a busy disk's durable chat binding write at the
	// store seam; only first binds write.
	presenceLoadSlowWrite = 500 * time.Millisecond
	// presenceLoadCoreBound is the runtime's CPU over the thirteen-helper run,
	// this test process included. Measured 2026-11-28 under parallel agent
	// load: 0.17 to 0.25 cores; the 0.8.1 runtime on the owner's PC used about
	// 1.6 cores for the same helper count. Twice the worst measurement.
	presenceLoadCoreBound = 0.5
	// presenceLoadCallBound is the slowest presence call. Measured: 0.9 to
	// 1.5 s, a first bind queued behind the other helpers' slowed writes.
	// Twice the worst measurement.
	presenceLoadCallBound = 3 * time.Second
	// presenceLoadSendBound is the slowest Prepare plus Send. Measured: 0.8
	// to 2.4 s while first binds write; a gateway Send waits up to 30 s for
	// its answer, and 0.8.1's reply_cancelled came past that.
	presenceLoadSendBound = 5 * time.Second
)

// presenceLoadProfile starts CPU, block and mutex profiling into folder and
// returns the stop that writes them; with no folder it does nothing.
func presenceLoadProfile(t *testing.T, folder string) func() {
	t.Helper()
	if folder == "" {
		return func() {}
	}
	cpuFile, err := os.Create(filepath.Join(folder, "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(cpuFile); err != nil {
		t.Fatal(err)
	}
	runtime.SetBlockProfileRate(int(time.Millisecond))
	runtime.SetMutexProfileFraction(1)
	return func() {
		pprof.StopCPUProfile()
		cpuFile.Close()
		for _, name := range []string{"block", "mutex"} {
			f, err := os.Create(filepath.Join(folder, name+".pprof"))
			if err != nil {
				t.Fatal(err)
			}
			pprof.Lookup(name).WriteTo(f, 0)
			f.Close()
		}
		runtime.SetBlockProfileRate(0)
		runtime.SetMutexProfileFraction(0)
	}
}
