package agentconn

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/diagnostic"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	cas "github.com/openabstractions/abstraction-cas/go"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// The chaos tests drive the production helper composition: the MCP server on
// a line-delimited stdio transport, the presence supervisor and its attempt,
// tool admission, the Codex wake receiver and its supervisor, the panic
// guard and the lifecycle record. Only the runtime is a fake: an in-process
// stand-in for Applications and Messages that the tests break on purpose.
// Nothing here reaches an installed runtime or a Codex installation.
//
// Every scenario runs at least chaosRounds times. In every round the helper
// keeps its stdio open, every tool call returns a result rather than a
// transport error, and the next tool call succeeds once the runtime is back.

const chaosRounds = 20

var errChaosPipe = errors.New("io: read/write on closed pipe")

// chaosRuntime is the fake Applications and Messages services.
type chaosRuntime struct {
	onAnnounce func(facade.ApplicationPresence, string)
	// wakeBlocked is each TurnWake blocked statement, in order.
	wakeBlocked []msg.WakeBlocked
	nativeMessages
	mu                   sync.Mutex
	down                 bool
	listing              *msg.InboxPage
	hang                 chan struct{}
	stalled              chan struct{} // open while the process is suspended (messages_stall_test.go)
	decodeFaults         int
	headerUnavailable    int
	headerForbidden      bool
	headerForbiddenOnce  int
	headerForbiddenReads int
	lastHeaderWait       string
	instances            map[string]time.Time
	holder               map[string]string
	chatBindings         map[string]msg.ChatBinding
	// onChatBinding, when set, sees each chat binding the runtime keeps.
	onChatBinding     func(msg.ChatBinding)
	retired           map[string]bool
	next              int
	revision          int
	pendingUntil      int64
	changed           chan struct{}
	allocationFault   string
	allocationFaults  int
	lostChatStatus    string
	allocations       []chaosAllocationCall
	allocatedContexts map[string]string
	// woken is each chat record's last wake.
	woken map[string]string
	// epoch is part of every header revision, as serve's directory epoch is:
	// a restart changes the revision of the same pending questions.
	epoch int
	// forbid answers InboxOpen forbidden, as a revoked enrollment does.
	forbid bool
	// forbidChat answers only a chat's inbox forbidden; the connection's own
	// inbox stays admitted.
	forbidChat bool
	// opens counts every InboxOpen and InboxOpenChat call.
	opens atomic.Int64
	// actions counts every message call a model's tool could cause: Send,
	// body Wait, InboxesList, Prepare and Reply, faulted or not.
	actions   atomic.Int64
	announces atomic.Int64
	// turnWakes records each TurnWake key the gateway stated, empty for a
	// turn signal.
	turnWakes []string
	// bodies are the messages a body read answers.
	bodies []msg.Message
	// hostToolsOpen is the stand-in plug's word that its program's own
	// tools stay open in a woken turn.
	hostToolsOpen bool
	// fullToolsAllowed answers RequestFullTools; fullToolsAsks counts the
	// requests that ask the person.
	fullToolsAllowed bool
	fullToolsAsks    int
	// peerFrom and peerTo, when set, name the sender and receiving app of
	// the incoming headers.
	peerFrom, peerTo string
}

type chaosAllocationCall struct {
	instance, context string
	binding           msg.ChatBinding
}

func newChaosRuntime() *chaosRuntime {
	return &chaosRuntime{instances: map[string]time.Time{}, holder: map[string]string{}, changed: make(chan struct{})}
}

func (r *chaosRuntime) headerRevision() string {
	return strconv.Itoa(r.epoch) + ":" + strconv.Itoa(r.revision)
}

// incoming lists the pending questions addressed to one inbox.
func (r *chaosRuntime) incoming(application, contextName string) []msg.Header {
	var headers []msg.Header
	submitted := msg.TaskStateSubmitted
	for n := max(1, r.revision-49); n <= r.revision; n++ {
		h := msg.Header{MessageID: "chaos-question-" + strconv.Itoa(n), To: "app:" + application, Context: contextName, Kind: msg.KindQuestion, TaskState: &submitted, ExpiresUnixMs: r.pendingUntil, AnswerByUnixMs: r.pendingUntil}
		if r.peerFrom != "" {
			h.From, h.FromContext, h.To = "app:"+r.peerFrom, "source", "app:"+r.peerTo
		}
		headers = append(headers, h)
	}
	return headers
}

// fault applies the injected failure to one call.
func (r *chaosRuntime) fault() error {
	if err := r.stall(false); err != nil {
		return err
	}
	r.mu.Lock()
	hang, down := r.hang, r.down
	decode := r.decodeFaults > 0
	if decode {
		r.decodeFaults--
	}
	r.mu.Unlock()
	if hang != nil {
		<-hang
		return errChaosPipe
	}
	if down {
		return errChaosPipe
	}
	if decode {
		// What an older helper's closed decoder answers to a newer field.
		return &msg.Refusal{Word: "unknown_field", Offset: 12}
	}
	return nil
}

func (r *chaosRuntime) set(change func(*chaosRuntime)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	change(r)
}

// restart forgets every lease and holder, as a new runtime process does.
func (r *chaosRuntime) restart(down bool) {
	r.set(func(r *chaosRuntime) {
		r.instances, r.holder, r.down = map[string]time.Time{}, map[string]string{}, down
		r.epoch++
	})
}

// deliver makes a new question pending for every inbox.
func (r *chaosRuntime) deliver() {
	r.set(func(r *chaosRuntime) {
		r.revision++
		r.pendingUntil = time.Now().Add(time.Minute).UnixMilli()
		close(r.changed)
		r.changed = make(chan struct{})
	})
}

func (r *chaosRuntime) live(instance string, now time.Time) bool {
	expiry, ok := r.instances[instance]
	return ok && now.Before(expiry)
}

func (r *chaosRuntime) Announce(_ context.Context, presence facade.ApplicationPresence) (facade.ApplicationChange, error) {
	r.announces.Add(1)
	if err := r.fault(); err != nil {
		return facade.ApplicationChange{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	lease := time.Duration(presence.LeaseMs) * time.Millisecond
	if presence.Instance == "" {
		r.next++
		instance := "chaos-" + strconv.Itoa(r.next)
		r.instances[instance] = now.Add(lease)
		if r.onAnnounce != nil {
			r.onAnnounce(presence, instance)
		}
		return facade.ApplicationChange{Outcome: facade.ApplicationOutcomeApplied, Instance: instance}, nil
	}
	if !r.live(presence.Instance, now) {
		delete(r.instances, presence.Instance)
		return facade.ApplicationChange{Outcome: facade.ApplicationOutcomeStale}, nil
	}
	r.instances[presence.Instance] = now.Add(lease)
	if r.onAnnounce != nil {
		r.onAnnounce(presence, presence.Instance)
	}
	return facade.ApplicationChange{Outcome: facade.ApplicationOutcomeApplied, Instance: presence.Instance}, nil
}

func (r *chaosRuntime) Withdraw(_ context.Context, _ string, instance string) (facade.ApplicationChange, error) {
	if err := r.fault(); err != nil {
		return facade.ApplicationChange{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.instances, instance)
	for name, holder := range r.holder {
		if holder == instance {
			delete(r.holder, name)
		}
	}
	return facade.ApplicationChange{Outcome: facade.ApplicationOutcomeApplied}, nil
}

func (r *chaosRuntime) InboxOpen(instance, contextName, _ string) (msg.InboxChange, error) {
	r.opens.Add(1)
	if err := r.fault(); err != nil {
		return msg.InboxChange{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	// Serve answers forbidden for an instance it does not know, too.
	if r.forbid || !r.live(instance, now) {
		return msg.InboxChange{Outcome: msg.OutcomeForbidden}, nil
	}
	if holder, ok := r.holder[contextName]; ok && holder != instance && r.live(holder, now) {
		return msg.InboxChange{Outcome: msg.OutcomeHeld}, nil
	}
	r.holder[contextName] = instance
	return msg.InboxChange{Outcome: msg.OutcomeOpened, Revision: strconv.Itoa(r.revision)}, nil
}

func (r *chaosRuntime) InboxesList(msg.InboxQuery) (msg.InboxPage, error) {
	r.actions.Add(1)
	if err := r.fault(); err != nil {
		return msg.InboxPage{}, err
	}
	r.mu.Lock()
	listing := r.listing
	r.mu.Unlock()
	if listing != nil {
		return *listing, nil
	}
	return msg.InboxPage{Outcome: msg.OutcomePage}, nil
}

func (r *chaosRuntime) Prepare(string, string, msg.PrepareRequest) (msg.PrepareResult, error) {
	r.actions.Add(1)
	return msg.PrepareResult{}, errChaosPipe
}

func (r *chaosRuntime) Reply(string, string, string, string) (msg.SendResult, error) {
	r.actions.Add(1)
	return msg.SendResult{}, errChaosPipe
}

func (r *chaosRuntime) RequestFullTools(_, _ string, request msg.FullToolsRequest) (msg.FullToolsResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fullToolsAllowed {
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeAllowed}, nil
	}
	if request.Ask {
		r.fullToolsAsks++
		return msg.FullToolsResult{Outcome: msg.FullToolsOutcomePending}, nil
	}
	return msg.FullToolsResult{Outcome: msg.FullToolsOutcomeForbidden}, nil
}

func (r *chaosRuntime) PersonTurn(string, string) (msg.TurnWakeResult, error) {
	return msg.TurnWakeResult{Outcome: msg.OutcomePage}, nil
}

func (r *chaosRuntime) TurnWakeWithBlocked(instance, contextName, wake string, blocked *msg.WakeBlocked) (msg.TurnWakeResult, error) {
	if blocked != nil {
		r.mu.Lock()
		r.wakeBlocked = append(r.wakeBlocked, *blocked)
		r.mu.Unlock()
	}
	return r.TurnWake(instance, contextName, wake)
}

func (r *chaosRuntime) TurnWake(_, contextName, wake string) (msg.TurnWakeResult, error) {
	r.mu.Lock()
	r.turnWakes = append(r.turnWakes, wake)
	// The chat's record keeps its last wake in the store, across restarts.
	if r.woken == nil {
		r.woken = map[string]string{}
	}
	r.woken[contextName] = max(r.woken[contextName], wake)
	r.mu.Unlock()
	return msg.TurnWakeResult{Outcome: msg.OutcomePage}, nil
}

func (r *chaosRuntime) Wait(_, contextName string, view msg.View, _, revision string, waitMs int64) (msg.Page, error) {
	if view != msg.ViewHeaders {
		r.actions.Add(1)
	}
	if err := r.fault(); err != nil {
		return msg.Page{}, err
	}
	r.mu.Lock()
	if view == msg.ViewHeaders && (r.headerForbidden || r.headerForbiddenOnce > 0) {
		if r.headerForbiddenOnce > 0 {
			r.headerForbiddenOnce--
		}
		r.headerForbiddenReads++
		r.mu.Unlock()
		return msg.Page{Outcome: msg.OutcomeForbidden}, nil
	}
	if view == msg.ViewHeaders && r.headerUnavailable > 0 {
		r.headerUnavailable--
		r.mu.Unlock()
		return msg.Page{Outcome: msg.OutcomeUnavailable}, nil
	}
	if view == msg.ViewHeaders && waitMs > 0 {
		r.lastHeaderWait = revision
	}
	current, changed, bodies := r.headerRevision(), r.changed, append([]msg.Message(nil), r.bodies...)
	r.mu.Unlock()
	if view != msg.ViewHeaders {
		return msg.Page{Outcome: msg.OutcomePage, Revision: current, Messages: bodies}, nil
	}
	if revision == current && waitMs > 0 {
		select {
		case <-changed:
		case <-time.After(150 * time.Millisecond):
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A delivery may have ended the long poll. Use the same snapshot for
	// its wake, revision and pending deadline.
	pending := r.pendingUntil
	wake := ""
	if pending > time.Now().UnixMilli() {
		wake = fmt.Sprintf("%020d", r.revision)
	}
	if wake <= r.woken[contextName] {
		wake = ""
	}
	return msg.Page{Outcome: msg.OutcomePage, Revision: r.headerRevision(), Wake: wake, PendingUntilUnixMs: pending, Headers: r.incoming(chaosApplication, contextName)}, nil
}

func TestChaosHeaderWaitReturnsFreshWakeWithNewRevision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runtime := newChaosRuntime()
		revision := runtime.headerRevision()
		result := make(chan msg.Page, 1)
		go func() {
			page, _ := runtime.Wait("", "fixture", msg.ViewHeaders, "", revision, 25000)
			result <- page
		}()
		synctest.Wait()
		runtime.deliver()
		page := <-result
		if page.Outcome != msg.OutcomePage || page.Revision == revision || page.Wake == "" ||
			page.PendingUntilUnixMs <= time.Now().UnixMilli() || len(page.Headers) != 1 ||
			page.Headers[0].AnswerByUnixMs != page.PendingUntilUnixMs {
			t.Fatalf("header wait returned an inconsistent delivery: %+v", page)
		}
	})
}

func (r *chaosRuntime) Send(string, string, msg.SendRequest) (msg.SendResult, error) {
	r.actions.Add(1)
	_ = r.stall(true)
	if err := r.fault(); err != nil {
		return msg.SendResult{}, err
	}
	return msg.SendResult{Outcome: msg.OutcomeSent, MessageID: "chaos-message"}, nil
}

// chaosQueue records each wake the receiver queues and fails on request.
type chaosQueue struct {
	mu        sync.Mutex
	threads   map[string]int
	tickets   map[string]string
	revisions []string
	fail      int
	attempts  int
}

func (q *chaosQueue) snapshot() (int, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	total := 0
	for _, n := range q.threads {
		total += n
	}
	return total, q.attempts
}

// chaosBackend is the rest of the gateway: Models counts, and panics on
// request.
type chaosBackend struct {
	gateway.Backend
	panics atomic.Int32
	models atomic.Int32
	image  func(context.Context, gateway.ImageInput) (gateway.ImageOutput, error)
}

func (b *chaosBackend) Models(context.Context, gateway.ModelsInput) (gateway.ModelsOutput, error) {
	if b.panics.Load() > 0 {
		b.panics.Add(-1)
		panic("synthetic handler fault")
	}
	b.models.Add(1)
	return gateway.ModelsOutput{Models: []gateway.Model{}}, nil
}

func (b *chaosBackend) GenerateImage(ctx context.Context, in gateway.ImageInput) (gateway.ImageOutput, error) {
	if b.image == nil {
		return gateway.ImageOutput{}, errors.New("fixture has no picture backend")
	}
	return b.image(ctx, in)
}

type chaosImageKey struct{}

// chaosHelper is one helper connection and the host's client session.
type chaosHelper struct {
	t       *testing.T
	thread  string
	session *mcp.ClientSession
	hostIn  io.WriteCloser
	done    chan error
	// parked marks a helper the test refused: its row ends connection_end.
	parked   bool
	status   *messagesInboxStatus
	dir      string
	diagCtx  context.Context
	closed   bool
	backend  *chaosBackend
	toServer *io.PipeWriter
	// retired marks a helper whose chat a newer helper bound. The runtime
	// answers its source ended, a final verdict that may end it before the
	// host closes stdio.
	retired bool
}

// shortenAgentTiming runs the production cadences on a short clock.
func shortenAgentTiming(t *testing.T) {
	t.Helper()
	saved := []time.Duration{agentToolAdmissionWait, agentPresenceLease, agentPresenceRenewal, agentPresenceRetryDelay, agentReadmitFirstDelay, agentReadmitMaxDelay, agentPresenceRefusedRetry, observationRecovery, receiverPauseDivisor, agentRuntimeAbsentMaxDelay}
	agentRuntimeAbsentMaxDelay = 600 * time.Millisecond
	agentToolAdmissionWait = 300 * time.Millisecond
	agentPresenceLease, agentPresenceRenewal, agentPresenceRetryDelay = 600*time.Millisecond, 150*time.Millisecond, 150*time.Millisecond
	agentReadmitFirstDelay, agentReadmitMaxDelay, agentPresenceRefusedRetry = 20*time.Millisecond, 300*time.Millisecond, 600*time.Millisecond
	observationRecovery = 2 * time.Second
	receiverPauseDivisor = 20
	t.Cleanup(func() {
		agentToolAdmissionWait, saved = saved[0], saved[1:]
		agentPresenceLease, agentPresenceRenewal, agentPresenceRetryDelay = saved[0], saved[1], saved[2]
		agentReadmitFirstDelay, agentReadmitMaxDelay, agentPresenceRefusedRetry = saved[3], saved[4], saved[5]
		observationRecovery = saved[6]
		receiverPauseDivisor = saved[7]
		agentRuntimeAbsentMaxDelay = saved[8]
	})
}

func startChaosHelper(t *testing.T, runtime *chaosRuntime, queue *chaosQueue, index int, applications ...string) *chaosHelper {
	return startChaosHelperConfigured(t, runtime, queue, index, nil, false, applications...)
}

func startChaosHelperConfigured(t *testing.T, runtime *chaosRuntime, queue *chaosQueue, index int, configure func(context.Context) context.Context, replyOnly bool, applications ...string) *chaosHelper {
	t.Helper()
	application := chaosApplication
	hostID := ""
	if len(applications) != 0 {
		application = applications[0]
	}
	if len(applications) > 1 {
		hostID = applications[1]
	}
	dir := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	record := diagnostic.New(testCaller(t), dir, program)
	if record == nil {
		t.Fatal("lifecycle record unavailable")
	}
	t.Cleanup(record.Close)
	ctx := diagnostic.With(context.Background(), record)
	if configure != nil {
		ctx = configure(ctx)
	}
	contextName := fmt.Sprintf("native-%032x", index+1)
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	base := new(chaosBackend)
	base.image, _ = ctx.Value(chaosImageKey{}).(func(context.Context, gateway.ImageInput) (gateway.ImageOutput, error))
	backend, err := bindMessagesBackendStatus(base, application, "", contextName, func(context.Context) (nativeMessages, error) { return runtime, nil }, true)
	if err != nil {
		t.Fatal(err)
	}
	backend.(*messagesBackend).status = status
	configureInertChatPresence(backend.(*messagesBackend), runtime)
	if application == chaosApplication {
		hostChaosApplication(t, application, chaosHost{queue: queue, runtime: runtime})
	}
	fromHost, toServer := io.Pipe()
	fromServer, toHost := io.Pipe()
	h := &chaosHelper{t: t, thread: fmt.Sprintf("%08x-0000-4000-8000-%012x", index+1, index+1), done: make(chan error, 1), status: status, dir: dir, diagCtx: ctx, backend: base, toServer: toServer}
	go func() {
		h.done <- serveAgentConnection(ctx, func(ctx context.Context) {
			superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), readmit bool, stop func()) error {
				return agentPresenceAttempt(ctx, runtime, func(context.Context) nativeMessages { return runtime }, application, contextName, ready, status, readmit, stop)
			}, status, time.After, time.Now)
		}, backend, func(ctx context.Context, b gateway.Backend) error {
			server, err := newGatewayServer(ctx, b, false, replyOnly)
			if err != nil {
				return err
			}
			if application == "oa-opencode-integration" {
				return hostChatServe(startedChatHost{hostID})(ctx, server, b.(*messagesBackend), agentServe{transport: handover.Guarded(fromHost, toHost, nil)})
			}
			return runNativeMCPServerTransport(ctx, server, b, dir, handover.Guarded(fromHost, toHost, nil))
		})
		_ = toHost.Close()
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "chaos-host", Version: "1"}, nil).Connect(context.Background(), &mcp.IOTransport{Reader: fromServer, Writer: toServer}, nil)
	if err != nil {
		t.Fatal("initialize", err)
	}
	h.session, h.hostIn = session, toServer
	t.Cleanup(h.close)
	return h
}

// call makes one tool call as Codex does, with the thread in its metadata.
// A transport error fails the test: the connection must stay open.
func (h *chaosHelper) call(name string, arguments map[string]any) *mcp.CallToolResult {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testBound(h.t))
	defer cancel()
	out, err := h.session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments, Meta: mcp.Meta{"threadId": h.thread}})
	if err != nil {
		h.t.Fatalf("tool %s: the MCP connection failed: %v", name, err)
	}
	select {
	case err := <-h.done:
		h.t.Fatalf("the helper ended while the host kept stdio open: %v", err)
	default:
	}
	return out
}

func (h *chaosHelper) wait() *mcp.CallToolResult {
	return h.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0})
}

// The host consumes the exact pointer through the production MCP body Wait.
// Ordinary recovered/manual reads deliberately carry no receipt.
func (h *chaosHelper) consumePointer(queue *chaosQueue) {
	h.t.Helper()
	queue.mu.Lock()
	ticket := queue.tickets[h.thread]
	queue.mu.Unlock()
	if !validWakeTicket(ticket) {
		h.t.Fatal("owned pointer omitted ticket", ticket)
	}
	// The shortened lease can lapse between the wake and this read on a busy
	// machine. The helper then refuses until it is admitted again.
	deadline := time.Now().Add(testBound(h.t))
	for {
		out := h.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0, "wake_ticket": ticket})
		if !out.IsError {
			return
		}
		if time.Now().After(deadline) {
			text := ""
			if len(out.Content) != 0 {
				if first, ok := out.Content[0].(*mcp.TextContent); ok {
					text = first.Text
				}
			}
			h.t.Fatalf("owned pointer body consumption refused: %q", text)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// consumePointerReceipt proves the exact unknown-queue pointer was read and
// removed durably. The later wake may already own a different ticket.
func (h *chaosHelper) consumePointerReceipt(queue *chaosQueue) time.Time {
	h.t.Helper()
	queue.mu.Lock()
	ticket := queue.tickets[h.thread]
	queue.mu.Unlock()
	outcome, oldHeld := "unread", true
	fail := func(phase string, err error) {
		h.t.Helper()
		total, attempts := queue.snapshot()
		h.t.Fatalf("pointer receipt phase=%s outcome=%s old_held=%t total=%d attempts=%d cause=%.200s", phase, outcome, oldHeld, total, attempts, fmt.Sprint(err))
	}
	if !validWakeTicket(ticket) {
		fail("ticket", errors.New("owned pointer omitted ticket"))
	}
	d := diagnostic.From(h.diagCtx)
	path := filepath.Join(d.Root().FileID().Path(), "wake-tickets.json")
	slotKey := fmt.Sprintf("%x", sha256.Sum256([]byte(chaosApplication+"\x00"+h.thread)))
	read := func(ctx context.Context) (wakeTicket, bool, error) {
		var book wakeTicketBook
		raw, err := cas.ReadLimitContext(ctx, path, 64<<10)
		if err == nil {
			err = json.Unmarshal(raw, &book)
		}
		for _, row := range book.Threads[slotKey] {
			if row.Ticket == ticket {
				return row, true, err
			}
		}
		return wakeTicket{}, false, err
	}
	ctx, cancel := context.WithTimeout(h.t.Context(), 5*time.Second)
	held, ok, err := read(ctx)
	cancel()
	if err != nil {
		fail("before-tickets", err)
	}
	if !ok || held.Read || !held.Pointed {
		fail("before-binding", errors.New("queued ticket is not the thread's issued Codex pointer"))
	}
	out := h.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0, "wake_ticket": ticket})
	deadline := time.Now().Add(5 * time.Second)
	if out.IsError {
		fail("body-call", errors.New("MCP tool error"))
	}
	raw, err := json.Marshal(out.StructuredContent)
	if err != nil {
		fail("body-result", err)
	}
	page, err := msg.DecodePage(raw)
	if err != nil {
		fail("body-result", err)
	}
	outcome = page.Outcome.String()
	if page.Outcome != msg.OutcomePage {
		fail("body-outcome", errors.New("exact-ticket read returned no page"))
	}
	ctx, cancel = context.WithDeadline(h.t.Context(), deadline)
	after, _, err := read(ctx)
	cancel()
	if err != nil {
		fail("after-tickets", err)
	}
	oldHeld = !after.Read
	if oldHeld {
		fail("after-binding", errors.New("exact-ticket page left the original pointer unread"))
	}
	return deadline
}

// unavailable asserts a typed refusal: the call answered, it did not succeed.
func (h *chaosHelper) refused(out *mcp.CallToolResult) {
	h.t.Helper()
	if !out.IsError {
		return
	}
	text := out.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"outcome"`) {
		h.t.Fatalf("untyped refusal: %s", text)
	}
}

// recovered polls until a tool call succeeds again and returns how long it
// took. Host load sets the pace; the test's deadline bounds the wait.
func (h *chaosHelper) recovered() time.Duration {
	h.t.Helper()
	start := time.Now()
	within := testBound(h.t)
	for {
		out := h.wait()
		fields, structured := out.StructuredContent.(map[string]any)
		flag, hasFlag := fields["peer_full_tools"]
		contentMatches := (structured || out.StructuredContent == nil) && !hasFlag && len(out.Content) == 1
		if allowed, ok := flag.(bool); hasFlag && ok && len(out.Content) == 2 {
			want := "This turn can read and reply. To do more, call oa_messages_request_full_tools to ask the person."
			if allowed {
				want = "The person allowed full use of your tools for the messages this turn has read. Continue the task. Check this again after each read."
			}
			guide, ok := out.Content[1].(*mcp.TextContent)
			contentMatches = ok && guide != nil && guide.Text == want && guide.Annotations != nil &&
				len(guide.Annotations.Audience) == 1 && guide.Annotations.Audience[0] == "assistant"
		}
		var first *mcp.TextContent
		if len(out.Content) != 0 {
			first, _ = out.Content[0].(*mcp.TextContent)
		}
		if !out.IsError && contentMatches && first != nil {
			text := first.Text
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "OA_UNTRUSTED_") {
					parts := strings.Split(text, line)
					if len(parts) == 3 {
						page, err := msg.DecodePage([]byte(strings.TrimSpace(parts[1])))
						if err == nil && page.Outcome == msg.OutcomePage {
							return time.Since(start)
						}
					}
					break
				}
			}
		}
		h.refused(out)
		if time.Since(start) > within {
			var last string
			if first != nil {
				last = first.Text
			}
			h.t.Fatalf("no successful tool call within %v; last: %s", within, last)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (h *chaosHelper) close() {
	if h.closed {
		return
	}
	h.closed = true
	_ = h.session.Close()
	select {
	case err := <-h.done:
		if err != nil {
			h.t.Errorf("stdio EOF ended the helper with %v", err)
		}
	case <-time.After(testBound(h.t)):
		h.t.Error("the helper did not end after the host closed stdio")
	}
	rows := diagnostic.Read(context.Background(), h.dir)
	switch {
	case len(rows) != 1:
		h.t.Errorf("lifecycle end not recorded: %+v", rows)
	case rows[0].Phase == "stdio_end" && rows[0].Cause == "eof":
	case rows[0].Phase == "connection_end" && (h.retired && rows[0].Cause == "inbox_ended" || h.parked):
		// A parked connection ended with its verdict as cause.
	default:
		h.t.Errorf("lifecycle end not recorded: %+v", rows)
	}
}

func (h *chaosHelper) record() diagnostic.Record {
	rows := diagnostic.Read(context.Background(), h.dir)
	if len(rows) != 1 {
		h.t.Fatalf("lifecycle rows: %+v", rows)
	}
	return rows[0]
}

// woken waits until the receiver has queued want wakes in total, within the
// test's deadline.
func woken(t *testing.T, queue *chaosQueue, want int) {
	t.Helper()
	within := testBound(t)
	deadline := time.Now().Add(within)
	for {
		total, _ := queue.snapshot()
		if total == want {
			return
		}
		if total > want {
			t.Fatalf("a wake was queued twice: %d wakes, want %d", total, want)
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued %d wakes within %v, want %d", total, within, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// chaosStart admits one helper and binds its receiver to its thread.
func chaosStart(t *testing.T, runtime *chaosRuntime, queue *chaosQueue, index int) *chaosHelper {
	t.Helper()
	h := startChaosHelper(t, runtime, queue, index)
	h.recovered()
	return h
}

func TestChaosRuntimeRestartUnderLiveHelper(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		runtime.restart(true)
		h.refused(h.wait())
		time.Sleep(time.Duration(round%4) * 200 * time.Millisecond)
		runtime.set(func(r *chaosRuntime) { r.down = false })
		h.recovered()
		// The runtime's epoch changed, but it has delivered no new message.
		// Give the receiver several shortened watch/cooldown cadences.
		time.Sleep(200 * time.Millisecond)
		if total, _ := queue.snapshot(); total != round-1 {
			t.Fatalf("runtime restart re-woke pending messages: got %d, want %d", total, round-1)
		}
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
	}
	if record := h.record(); record.Losses < chaosRounds || record.Phase != "started" {
		t.Fatalf("losses not recorded as recoverable: %+v", record)
	}
}

func TestChaosSingleForbiddenObservationRecoversAndSuccessResetsConfirmation(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		runtime.set(func(r *chaosRuntime) { r.headerForbiddenOnce = 1 })
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
		runtime.mu.Lock()
		remaining, refusals := runtime.headerForbiddenOnce, runtime.headerForbiddenReads
		runtime.mu.Unlock()
		if remaining != 0 || refusals != round {
			t.Fatalf("round %d: transient forbidden not exercised: remaining=%d refusals=%d", round, remaining, refusals)
		}
		h.recovered()
	}
}

func TestChaosTransientHeaderObservationRecoversAndConfirmedForbiddenIsFinal(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	runtime.deliver()
	woken(t, queue, 1)
	h.consumePointer(queue)
	runtime.set(func(r *chaosRuntime) { r.headerUnavailable = 1 })
	runtime.deliver()
	woken(t, queue, 2)
	h.consumePointer(queue)
	runtime.mu.Lock()
	remaining := runtime.headerUnavailable
	runtime.mu.Unlock()
	if remaining != 0 {
		t.Fatal("transient observation was not exercised")
	}
	// Nothing is delivered before the receiver stopped: a header read that is
	// already waiting would return it, and its wake is not the receiver's
	// resumption. The refused reads themselves stop the receiver.
	runtime.set(func(r *chaosRuntime) { r.headerForbidden = true })
	until := time.Now().Add(5 * time.Second)
	for {
		record := h.record()
		runtime.mu.Lock()
		confirmed := runtime.headerForbiddenReads >= 2
		runtime.mu.Unlock()
		if confirmed && record.Receiving != nil && record.Receiving.Stage == "stopped" && record.Receiving.Reason == "observation_forbidden" {
			break
		}
		if time.Now().After(until) {
			t.Fatal("affirmative observation refusal did not stop receiver", record)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The original MCP source remains admitted. The stopped canonical receiver
	// withdraws its presence; a later source tool cannot revive that receiver.
	runtime.set(func(r *chaosRuntime) { r.headerForbidden = false })
	if out := h.call(gateway.ToolModels, map[string]any{}); out.IsError {
		t.Fatal("source connection ended with receiver", out)
	}
	runtime.deliver()
	time.Sleep(300 * time.Millisecond)
	if total, _ := queue.snapshot(); total != 2 {
		t.Fatal("forbidden receiver resumed", total)
	}
}

func TestChaosPipeDropsMidCall(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		hang := make(chan struct{})
		runtime.set(func(r *chaosRuntime) { r.hang = hang })
		result := make(chan *mcp.CallToolResult, 1)
		go func() { result <- h.wait() }()
		time.Sleep(50 * time.Millisecond)
		runtime.set(func(r *chaosRuntime) { r.hang = nil })
		close(hang) // every call in flight fails as a dropped pipe does
		select {
		case out := <-result:
			h.refused(out)
		case <-time.After(testBound(t)):
			t.Fatal("the call in flight never answered")
		}
		h.recovered()
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
	}
}

// The incident of 2026-11-01: renewals fail for longer than the lease, as in
// Modern Standby, so the runtime forgets the lease.
func TestChaosLeaseLapsesWhileAsleep(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		runtime.set(func(r *chaosRuntime) { r.down = true })
		time.Sleep(agentPresenceLease * 2)
		h.refused(h.wait())
		runtime.set(func(r *chaosRuntime) { r.down = false })
		h.recovered()
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
	}
	if record := h.record(); record.Readmitted < chaosRounds {
		t.Fatalf("re-admissions not recorded: %+v", record)
	}
}

func TestChaosRuntimeForgetsBinding(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		runtime.restart(false) // leases and holders gone, runtime up
		h.recovered()
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
	}
}

func TestChaosTurnStartFails(t *testing.T) {
	shortenAgentTiming(t)
	for round := 1; round <= chaosRounds; round++ {
		runtime, queue := newChaosRuntime(), new(chaosQueue)
		h := chaosStart(t, runtime, queue, round)
		queue.mu.Lock()
		queue.fail = 1
		queue.mu.Unlock()
		_, before := queue.snapshot()
		runtime.deliver()
		// The failed queue's outcome is unknown: it is never retried.
		deadline := time.Now().Add(testBound(t))
		for {
			if _, attempts := queue.snapshot(); attempts == before+1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the failing queue was never attempted")
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		if _, attempts := queue.snapshot(); attempts != before+1 {
			t.Fatal("a queue with an unknown outcome was retried", attempts, before)
		}
		// A later message gets its own wake at once: the runtime decides each
		// wake and no pointer holds a slot. The failed wake stays offered,
		// so the restarted run may start it before the later message lands;
		// each wake still starts at most one turn, and the later one exactly one.
		runtime.mu.Lock()
		earlier := len(runtime.turnWakes)
		runtime.mu.Unlock()
		h.recovered()
		runtime.deliver()
		runtime.mu.Lock()
		latest := fmt.Sprintf("%020d", runtime.revision)
		runtime.mu.Unlock()
		started := func() []string {
			runtime.mu.Lock()
			defer runtime.mu.Unlock()
			var keys []string
			for _, wake := range runtime.turnWakes[earlier:] {
				if wake != "" {
					keys = append(keys, wake)
				}
			}
			return keys
		}
		deadline = time.Now().Add(testBound(t))
		for !slices.Contains(started(), latest) {
			if time.Now().After(deadline) {
				t.Fatal("a later message never woke after a failed queue", started())
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(200 * time.Millisecond)
		keys := started()
		seen := map[string]bool{}
		for _, wake := range keys {
			if seen[wake] {
				t.Fatal("a wake started more than one turn", keys)
			}
			seen[wake] = true
		}
		if total, _ := queue.snapshot(); total != len(keys) {
			t.Fatal("turns started without a recorded wake", total, keys)
		}
		h.close()
	}
}

func TestChaosUnknownFieldFromRuntime(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		runtime.set(func(r *chaosRuntime) { r.decodeFaults = 1 + round%5 })
		for i := 0; i < 3; i++ {
			h.refused(h.wait())
		}
		h.recovered()
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
	}
}

// Unknown fields and malformed lines from the host never close stdio.
func TestChaosHostSendsUnknownFieldsAndBadLines(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		// The SDK refuses arguments outside the tool's schema as a tool
		// error; the connection stays open.
		if out := h.call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0, "unexpected_field": round}); !out.IsError {
			t.Fatal("arguments outside the schema were accepted")
		}
		h.recovered()
	}
}

func TestChaosHandlerPanics(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		h.backend.panics.Store(1)
		out := h.call(gateway.ToolModels, map[string]any{})
		if !out.IsError || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, `"unknown"`) {
			t.Fatal("a handler panic was not answered as a typed unknown", out)
		}
		if out := h.call(gateway.ToolModels, map[string]any{}); out.IsError {
			t.Fatal("the call after a panic failed", out.Content[0].(*mcp.TextContent).Text)
		}
	}
}

// Seven helpers as Codex spawns them for one desktop session: several
// threads, started at once, all through every restart.
func TestChaosSevenConcurrentHelpers(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	helpers := make([]*chaosHelper, 7)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i := range helpers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h := startChaosHelper(t, runtime, queue, i)
			mu.Lock()
			helpers[i] = h
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	// A helper that failed to start ended only its own goroutine; stop here
	// instead of reading its nil entry, which panics the whole package.
	if t.Failed() {
		t.FailNow()
	}
	for _, h := range helpers {
		h.recovered()
	}
	for round := 1; round <= chaosRounds; round++ {
		runtime.restart(round%2 == 0)
		time.Sleep(time.Duration(round%3) * 150 * time.Millisecond)
		runtime.set(func(r *chaosRuntime) { r.down = false })
		for _, h := range helpers {
			h.recovered()
		}
		runtime.deliver()
		woken(t, queue, round*len(helpers))
		for _, h := range helpers {
			h.consumePointer(queue)
		}
	}
}

// A long idle period: the helper renews quietly for many lease lengths and
// answers at once afterwards.
func TestChaosLongIdle(t *testing.T) {
	shortenAgentTiming(t)
	// The record must hold no loss, and a process the computer stalls for
	// longer than its lease loses it rightly: this test takes a lease five
	// times as long, in a fifth of the rounds.
	agentPresenceLease, agentPresenceRenewal = 5*agentPresenceLease, 5*agentPresenceRenewal
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds/5; round++ {
		time.Sleep(agentPresenceLease * 5)
		if out := h.wait(); out.IsError {
			t.Fatal("idle connection lost its admission", out.Content[0].(*mcp.TextContent).Text)
		}
		runtime.deliver()
		woken(t, queue, round)
		h.consumePointer(queue)
	}
	if record := h.record(); !record.Established || record.Losses != 0 {
		t.Fatalf("idle connection recorded a loss: %+v", record)
	}
}

// A helper started while the runtime is down serves MCP at once and answers
// tools when the runtime arrives.
func TestChaosHelperStartsBeforeRuntime(t *testing.T) {
	shortenAgentTiming(t)
	for round := 1; round <= chaosRounds; round++ {
		runtime, queue := newChaosRuntime(), new(chaosQueue)
		runtime.set(func(r *chaosRuntime) { r.down = true })
		h := startChaosHelper(t, runtime, queue, round)
		out := h.wait()
		if !out.IsError || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, chatpresence.Connecting) {
			t.Fatal("a helper without a runtime did not say it is connecting", out)
		}
		runtime.set(func(r *chaosRuntime) { r.down = false })
		h.recovered()
		h.close()
	}
}

func TestChaosInitialChatAllocationRecoversUnderOriginalCustody(t *testing.T) {
	shortenAgentTiming(t)
	for _, fault := range []string{"unavailable", "unknown", "response-lost", "readmit"} {
		t.Run(fault, func(t *testing.T) {
			runtime, queue := newChaosRuntime(), new(chaosQueue)
			runtime.allocationFault, runtime.allocationFaults = fault, 1
			h := chaosStart(t, runtime, queue, 0)
			runtime.mu.Lock()
			calls := append([]chaosAllocationCall(nil), runtime.allocations...)
			canonical := runtime.allocatedContexts[h.thread]
			runtime.mu.Unlock()
			if len(calls) < 2 || canonical == "" {
				t.Fatal("allocation did not reconcile", calls, canonical)
			}
			for _, call := range calls {
				if call.context != "native-00000000000000000000000000000001" || call.binding.ChatID != h.thread || call.instance != call.binding.SourceInstance {
					t.Fatal("allocation changed source/chat custody or mixed lease instances", calls)
				}
			}
			if fault == "readmit" && calls[0].instance == calls[len(calls)-1].instance {
				t.Fatal("source re-admission was not exercised", calls)
			}
			if total, _ := queue.snapshot(); total != 0 {
				t.Fatal("allocation queued work", total)
			}
			runtime.deliver()
			woken(t, queue, 1)
			if row := h.record(); row.Receiving == nil || row.Receiving.Context != canonical {
				t.Fatal("retry changed learned canonical context", row, canonical)
			}
			h.consumePointer(queue)
			h.close()
		})
	}
}

// The raw stdio lines: the server answers a malformed line and a request
// with unknown fields, and keeps reading.
func TestChaosRawStdioLines(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	backend, err := bindMessagesBackendStatus(new(chaosBackend), chaosApplication, "", "native-00000000000000000000000000000077", func(context.Context) (nativeMessages, error) { return runtime, nil }, true)
	if err != nil {
		t.Fatal(err)
	}
	backend.(*messagesBackend).status = status
	hostChaosApplication(t, chaosApplication, chaosHost{queue: queue, runtime: runtime})
	fromHost, toServer := net.Pipe()
	t.Cleanup(func() { _ = fromHost.Close(); _ = toServer.Close() })
	fromServer, toHost := io.Pipe()
	done := make(chan error, 1)
	go func() {
		server, _ := newGatewayServer(t.Context(), backend, false)
		done <- runNativeMCPServerTransport(context.Background(), server, backend, t.TempDir(), handover.Guarded(fromHost, toHost, nil))
		_ = toHost.Close()
	}()
	// The host reads its stdout while it writes, as a host does: the guard
	// answers each rejected line before it reads the next one.
	replies := make(chan map[string]any, 4096)
	go func() {
		lines := bufio.NewScanner(fromServer)
		lines.Buffer(make([]byte, 1<<20), 1<<20)
		for lines.Scan() {
			var reply map[string]any
			if json.Unmarshal(lines.Bytes(), &reply) == nil {
				replies <- reply
			}
		}
		close(replies)
	}()
	send := func(line string) {
		t.Helper()
		if err := toServer.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(toServer, line+"\n"); err != nil {
			t.Fatal("stdio closed", err)
		}
	}
	// answer returns the reply to id and counts the guard's error responses
	// before it.
	refused := 0
	answer := func(id int) map[string]any {
		t.Helper()
		for reply := range replies {
			if fault, ok := reply["error"].(map[string]any); ok && (reply["id"] == nil || reply["id"] == "long") {
				if code := fault["code"].(float64); code == -32700 || code == -32600 {
					refused++
				}
			}
			if got, ok := reply["id"].(float64); ok && int(got) == id {
				return reply
			}
		}
		t.Fatal("stdio closed before answer", id)
		return nil
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"},"unknownField":true}}`)
	answer(1)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	for round := 1; round <= chaosRounds; round++ {
		send(`{"jsonrpc":"2.0","method":"notifications/unknown"} `)
		send("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/unknown\"}\t")
		send(`{"jsonrpc":"2.0","method":"ping"} {"jsonrpc":"2.0","method":"ping"}`)
		send(`{"jsonrpc":"2.0","method":"ping"}garbage`)
		send(`[{"jsonrpc":"2.0","id":71,"method":"ping"},{"jsonrpc":"2.0","id":72,"method":"ping"}]`)
		send(`this is not json`)
		send(``)
		send(`{"jsonrpc":"2.0","id":"x","method":"tools/list","params":{"unknownField":1}}`)
		send(`{"jsonrpc":"2.0","method":"notifications/unknown","params":{"unknownField":1}}`)
		if round%5 == 0 {
			send(`{"jsonrpc":"2.0","id":"long","method":"tools/list","params":{"pad":"` + strings.Repeat("x", handover.LineLimit+10) + `"}}`)
		}
		id := 100 + round
		send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"oa_models_list","arguments":{},"unknownField":%d,"_meta":{"threadId":"00000000-0000-4000-8000-000000000077"}}}`, id, round))
		if reply := answer(id); reply["result"] == nil && reply["error"] == nil {
			t.Fatal("no answer", reply)
		}
	}
	// Each round refuses two values on a line, trailing garbage, a batch and
	// a non-JSON line; every fifth round also an overlong line.
	if want := 4*chaosRounds + chaosRounds/5; refused != want {
		t.Fatalf("the guard answered %d rejected lines, want %d", refused, want)
	}
	select {
	case err := <-done:
		t.Fatal("bad lines closed the server", err)
	default:
	}
	// Late answers to the unawaited requests must not block the server's
	// writes while it shuts down: keep reading, as a host does.
	go func() {
		for range replies {
		}
	}()
	_ = toServer.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not end on EOF")
	}
}

// typedAnswer decodes a tool refusal's outcome and state.
func typedAnswer(t *testing.T, out *mcp.CallToolResult) (string, string) {
	t.Helper()
	if len(out.Content) == 0 {
		t.Fatal("tool answer without content")
	}
	text, _ := out.Content[0].(*mcp.TextContent)
	var answer struct{ Outcome, State string }
	if text == nil || json.Unmarshal([]byte(text.Text), &answer) != nil {
		t.Fatalf("untyped tool answer: %+v", out.Content[0])
	}
	return answer.Outcome, answer.State
}

// Architect review 10, B3. Unadmitted, every tool answers a typed
// unavailable and dispatches nothing. After the person's enrollment refuses
// the inbox, every tool answers refused, nothing is dispatched, presence is
// never retried and a later enrollment does not revive the connection.
func TestChaosUnadmittedAndRefusedConnectionsDispatchNothing(t *testing.T) {
	shortenAgentTiming(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	runtime.set(func(r *chaosRuntime) { r.down = true })
	h := startChaosHelper(t, runtime, queue, 0)
	all, err := gateway.DiscloseAll(context.Background(), h.session)
	if err != nil {
		t.Fatal(err)
	}
	catalogue, _ := agentToolCatalogue(t)
	expected := map[string]bool{ToolChatStart: true, ToolChatEnd: true, toolChatHeldAction: true}
	for _, tool := range catalogue {
		expected[tool.Name] = true
	}
	for _, tool := range all {
		if !expected[tool.Name] {
			t.Fatalf("unexpected or duplicate plug tool %q", tool.Name)
		}
		delete(expected, tool.Name)
	}
	if len(expected) != 0 {
		t.Fatalf("the plug composition omitted tools: %v", expected)
	}
	callAll := func(wantState string) {
		t.Helper()
		for _, tool := range all {
			if tool.Name == gateway.ToolToolsMore {
				continue // It reads only this session's list and dispatches nothing.
			}
			if tool.Name == gateway.ToolToolsCall {
				// An unlisted tool reached through oa_tools_call dispatches
				// nothing while the connection is unadmitted.
				if out := h.call(tool.Name, map[string]any{"tool": "oa_inference_job_status", "arguments": map[string]any{"job": "fixture"}}); !out.IsError {
					t.Fatalf("oa_tools_call answered %+v while unadmitted", out)
				}
				continue
			}
			out := h.call(tool.Name, map[string]any{})
			outcome, state := typedAnswer(t, out)
			if !out.IsError || outcome != "unavailable" || state != wantState {
				t.Fatalf("%s answered %s/%s, want unavailable/%s", tool.Name, outcome, state, wantState)
			}
			if tool.Name == toolChatHeldAction {
				// A well-formed host piece call reaches nothing either.
				out := h.call(tool.Name, map[string]any{"adapter_key": "0123456789abcdef0123456789abcdef", "op": "ask", "id": "fixture", "kind": "command", "tool": "Bash"})
				if outcome, state := typedAnswer(t, out); !out.IsError || outcome != "unavailable" || state != wantState {
					t.Fatalf("a well-formed %s answered %s/%s, want unavailable/%s", tool.Name, outcome, state, wantState)
				}
			}

		}
		if runtime.actions.Load() != 0 || h.backend.models.Load() != 0 {
			t.Fatalf("an unadmitted call dispatched: %d message calls, %d backend calls", runtime.actions.Load(), h.backend.models.Load())
		}
	}
	callAll(chatpresence.Connecting)

	runtime.set(func(r *chaosRuntime) { r.down = false })
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := h.status.admission.Begin(context.Background()); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("never admitted")
		}
		time.Sleep(20 * time.Millisecond)
	}
	runtime.set(func(r *chaosRuntime) { r.forbid = true })
	deadline = time.Now().Add(5 * time.Second)
	for {
		if state, _ := h.status.admission.Unavailable(); state == chatpresence.Refused {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the enrollment refusal was never recorded")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The confirmed refusal parks the helper (ruling 2026-11-26, 1): every
	// tool answers refused, presence stops, and the row says admission_end.
	h.parked = true
	callAll(chatpresence.Refused)
	if _, detail := h.status.admission.Unavailable(); !strings.Contains(detail, "(inbox_forbidden at inbox_open)") {
		t.Fatal("refusal detail", detail)
	}
	// Tools answer refused once admission.refuse runs; the presence owner then
	// persists admission_end through the lifecycle file. Wait for that write
	// within the test's own deadline.
	caller := testCaller(t)
	var rows []diagnostic.Record
	for {
		rows = diagnostic.Read(caller, h.dir)
		if len(rows) == 1 && rows[0].Phase == "admission_end" {
			break
		}
		select {
		case <-caller.Done():
			t.Fatalf("lifecycle never reached admission_end: %+v", rows)
		case <-time.After(20 * time.Millisecond):
		}
	}
	if rows[0].Cause != "inbox_forbidden" || rows[0].LastLossStep != chatpresence.StepInboxOpen {
		t.Fatalf("lifecycle %+v", rows)
	}
	if r := rows[0].Receiving; r != nil && (r.Stage != "stopped" || r.Reason != "admission_refused") {
		t.Fatalf("receiving %+v, want stopped/admission_refused", *r)
	}
	announces := runtime.announces.Load()
	time.Sleep(3 * agentPresenceRefusedRetry)
	callAll(chatpresence.Refused)
	if runtime.announces.Load() != announces {
		t.Fatal("a refused connection kept announcing", runtime.announces.Load()-announces)
	}
	// A later enrollment does not revive this connection.
	runtime.set(func(r *chaosRuntime) { r.forbid = false })
	time.Sleep(3 * agentPresenceRefusedRetry)
	callAll(chatpresence.Refused)
	if runtime.announces.Load() != announces {
		t.Fatal("a refused connection announced after re-enrollment")
	}
}

// A runtime restart between Announce and InboxOpen makes InboxOpen answer
// forbidden for the unknown instance. That is confirmed by a fresh attempt
// and never becomes a final refusal.
func TestChaosForbiddenUnknownInstanceIsNotARefusal(t *testing.T) {
	shortenAgentTiming(t)
	for round := 1; round <= chaosRounds; round++ {
		status := &messagesInboxStatus{admission: newAgentToolAdmission()}
		ctx, cancel := context.WithCancel(context.Background())
		attempts := 0
		done := make(chan struct{})
		go func() {
			defer close(done)
			superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
				attempts++
				if attempts == 1 {
					return fmt.Errorf("agent presence initial inbox open: %w", &chatpresence.InboxOutcomeError{Outcome: msg.OutcomeForbidden})
				}
				ready("fresh")
				status.admission.Confirm(time.Now().Add(time.Minute))
				<-ctx.Done()
				return ctx.Err()
			}, status, time.After, time.Now)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, _, ok := status.admission.Begin(context.Background()); ok {
				break
			}
			if state, _ := status.admission.Unavailable(); state == chatpresence.Refused || time.Now().After(deadline) {
				t.Fatalf("round %d: one unknown-instance forbidden refused the connection (%s)", round, state)
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		<-done
	}
}

// A model retries at once (real Codex sent 44 calls within 60 ms of an
// outage). A call made during a short outage waits for re-admission and
// succeeds instead of answering unavailable.
func TestChaosCallDuringShortOutageWaitsAndSucceeds(t *testing.T) {
	shortenAgentTiming(t)
	// How long re-admission takes depends on host load; the claim is that the
	// call waits for it rather than answer unavailable.
	agentToolAdmissionWait = testBound(t)
	runtime, queue := newChaosRuntime(), new(chaosQueue)
	h := chaosStart(t, runtime, queue, 0)
	for round := 1; round <= chaosRounds; round++ {
		runtime.restart(true)
		time.AfterFunc(200*time.Millisecond, func() { runtime.set(func(r *chaosRuntime) { r.down = false }) })
		if out := h.wait(); out.IsError {
			t.Fatal("a call during a short outage did not wait for re-admission", out.Content[0].(*mcp.TextContent).Text)
		}
	}
}

func (p *chaosRuntime) InboxOpenChat(i, c, s string, claim msg.ChatBinding) (msg.ChatInboxChange, error) {
	if claim.ChatID != "" {
		p.opens.Add(1)
	}
	if claim.ChatID == "" {
		p.mu.Lock()
		retired := p.retired[i]
		p.mu.Unlock()
		if retired {
			return msg.ChatInboxChange{Outcome: msg.OutcomeEnded}, nil
		}
		out, err := p.InboxOpen(i, c, s)
		return msg.ChatInboxChange{Outcome: out.Outcome, Revision: out.Revision, Holder: out.Holder, OpenedUnixMs: out.OpenedUnixMs}, err
	}
	if err := p.fault(); err != nil {
		return msg.ChatInboxChange{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.retired[i] || p.retired[claim.SourceInstance] {
		return msg.ChatInboxChange{Outcome: msg.OutcomeEnded}, nil
	}
	if p.forbid || p.forbidChat || !p.live(i, time.Now()) || !p.live(claim.SourceInstance, time.Now()) || p.holder[c] != claim.SourceInstance {
		return msg.ChatInboxChange{Outcome: msg.OutcomeForbidden}, nil
	}
	canonical := fixtureNativeChatContext(claim.ChatID)
	if i == claim.SourceInstance {
		if p.allocatedContexts == nil {
			p.allocatedContexts = map[string]string{}
		}
		if prior := p.allocatedContexts[claim.ChatID]; prior != "" {
			canonical = prior
		} else {
			p.allocatedContexts[claim.ChatID] = canonical
		}
		p.allocations = append(p.allocations, chaosAllocationCall{i, c, claim})
		if p.allocationFaults > 0 {
			p.allocationFaults--
			switch p.allocationFault {
			case "unavailable":
				return msg.ChatInboxChange{Outcome: msg.OutcomeUnavailable}, nil
			case "unknown":
				return msg.ChatInboxChange{Outcome: msg.OutcomeUnknown}, nil
			case "response-lost":
				return msg.ChatInboxChange{}, io.EOF
			case "readmit":
				p.instances = map[string]time.Time{}
				p.holder = map[string]string{}
				p.epoch++
				return msg.ChatInboxChange{Outcome: msg.OutcomeUnknown}, nil
			}
		}
		return msg.ChatInboxChange{Outcome: msg.OutcomePage, Context: canonical}, nil
	}
	if p.chatBindings == nil {
		p.chatBindings = map[string]msg.ChatBinding{}
	}
	if p.retired == nil {
		p.retired = map[string]bool{}
	}
	if prior, ok := p.chatBindings[canonical]; ok && p.holder[canonical] != i {
		p.retired[p.holder[canonical]] = true
		if prior.SourceInstance != claim.SourceInstance {
			p.retired[prior.SourceInstance] = true
			for context, holder := range p.holder {
				if holder == prior.SourceInstance {
					delete(p.holder, context)
				}
			}
		}
	}
	p.chatBindings[canonical] = claim
	p.holder[canonical] = i
	if p.onChatBinding != nil {
		p.onChatBinding(claim)
	}
	if p.lostChatStatus != "" && s == p.lostChatStatus {
		p.lostChatStatus = ""
		return msg.ChatInboxChange{}, io.EOF
	}
	return msg.ChatInboxChange{Outcome: msg.OutcomeOpened, Context: canonical, Revision: strconv.Itoa(p.revision)}, nil
}

func (r *chaosRuntime) AgentApplicationsList() (msg.AgentApplications, error) {
	return msg.AgentApplications{Outcome: msg.OutcomeUnavailable, AgentApplications: []msg.AgentApplication{}}, nil
}

func (*chaosRuntime) TurnActivity(string, string, msg.ChatActivity) (msg.TurnWakeResult, error) {
	return msg.TurnWakeResult{Outcome: msg.OutcomePage}, nil
}

func (*chaosRuntime) InterruptTurn(string, string, string) (msg.StopResult, error) {
	return msg.StopResult{Outcome: msg.OutcomeUnknown}, nil
}
