package main

import (
	"context"
	"errors"
	"fmt"
	asks "github.com/openabstractions/abstraction-asks/go"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	facadecore "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"
)

type applicationsHost struct {
	// integrations reaches integrations' runtime-owned instances; nil uses
	// the applications@3 gateway.
	integrations integrationInstances
	listener     listen.Listener
	directory    *applicationDirectory
	v3           *applicationV3Gateway
	// connectionChecked is the registration revision of each integration
	// the start check has seen in this runtime.
	connectionChecks  sync.Mutex
	connectionLocks   sync.Map
	connectionChecked map[string]string
	// connectionUnanswered names the apps whose last check got no answer;
	// connectionRetried is the helper file each was checked again for.
	// connectionUnanswered is true while an opening of the Apps page may ask
	// again for that app; a page's ask sets it false until a real event.
	connectionUnanswered map[string]bool
	connectionRetried    map[string]string
	// connectionRecheckPause is each unanswered app's pause before its next
	// check; connectionRecheckTimer names the apps whose pause runs.
	connectionRecheckPause map[string]time.Duration
	connectionRecheckTimer map[string]bool
	// connectionRepairing names the apps whose start check's repair runs.
	connectionRepairing map[string]bool
	// connectionPageAsked is the helper file each page ask was made for.
	connectionPageAsked map[string]string
	// repairReadiness replaces the helper's declared readiness deadline in
	// tests.
	repairReadiness func(name string) time.Duration
	// helperPath replaces the registered program's path in tests.
	helperPath func(name string) string
	// integrationCalls replaces the integration instance in tests.
	integrationCalls integrationCalls
	// removals holds the apps whose entry removal after Turn off runs.
	removals connectionRemovals
	// connectionRemove replaces the installed image's removal run in tests.
	connectionRemove   func(ctx context.Context, name string) error
	registrationRights *runtimeRights
	messages           *messageStore
	messageRights      *runtimeRights
	stopMessageRecheck func()
	// stopProviderConfig stops the provider config grant worker.
	stopProviderConfig   func()
	messageStartSettings func(context.Context, string) (messageStartSettings, error)
	messageStartConfig   messageStartConfigSource
	messagePairing       *runtimePairingState
	messageAudit         *messageAudit
	messageAuditMu       sync.Mutex
	// abandoned counts calls whose caller left before their reply. A presence
	// caller waits until the end of the lease it renews, so on a healthy
	// runtime none of its calls are abandoned.
	abandoned atomic.Int64
	// unreadCaller limits the log of presence calls whose caller facts
	// could not be read (ruling 2026-11-28, 1).
	unreadCaller callerUnreadLog
	// messageStarts counts claimed receiver starts running as their own
	// tasks, so a caller that must observe their outcome can wait for them.
	messageStarts messageStartTasks
	// messageStartsInFlight holds the attempts whose start task still runs
	// in this process; an unsettled attempt among them is never started again.
	messageStartsInFlight sync.Map
	// wokenTurnOwners holds, per wake key of an integration wake whose start
	// task still runs, the inbox owner that declared TurnWake with that key
	// (a wokenTurnOwner; empty until one did).
	wokenTurnOwners sync.Map
	// messageChatWakes holds, per closed chat, the message whose woken turn
	// is starting.
	messageChatWakes sync.Map
	// chatWaiters holds, per chat, the messages waiting behind its turn.
	chatWaitersMu sync.Mutex
	chatWaiters   map[string]map[messageExpiryIdentity]struct{}
	// chatTurns holds the launched process of each closed chat's latest
	// start, read once from the retained records and noted as starts launch.
	chatTurns        map[string]*chatTurn
	chatTurnsScan    sync.Once
	chatTurnsScanErr error
	// messageStartAdmission replaces the admission part of a start's time
	// limit when set; zero keeps messageStartAdmissionBound.
	messageStartAdmission time.Duration
	messageNotices        *runtimeAsks
	// Close seals personStops through personStopMu after cancelling ctx.
	personStopMu sync.Mutex
	personStops  sync.WaitGroup
	// fullToolsWaits are the chats waiting on each full-tools question.
	fullToolsWaits fullToolsWaits
	// wakeFullToolsWatches are the full-tools questions raised for a
	// closed chat's waiting message whose answer is watched.
	wakeFullToolsWatches sync.Map
	messageWatchMu       sync.Mutex
	messageWatches       map[*nativeMessageWatch]struct{}
	// messageWatchMoved closes and is replaced when a watch starts or ends.
	messageWatchMoved chan struct{}
	// messageWatchEnds keeps when each program/context's last watch ended,
	// so a waker between two watches still counts as watching.
	messageWatchEnds map[string]time.Time
	owner            string
	report           func(error)
	slowPresence     slowPresenceLines
	ctx              context.Context
	cancel           context.CancelFunc
	once             sync.Once
	admissionMu      sync.Mutex
	ingressClosed    bool
	workers          sync.WaitGroup
	slots            listen.CallAdmission
	// signIn is the installed runtime's sign-in read (ReadSignInStart).
	signIn signInReader
	// setup holds the one pending setup request (RequestSetup).
	setup setupRequests
	// offerDownload is the runtime Job owner's offer admission, stored once
	// the runtime host listens (ReserveOfferDownload).
	offerDownload atomic.Pointer[offerAdmission]
}

func listenApplications(endpoint string, directory *applicationDirectory, owner string, report func(error)) (*applicationsHost, error) {
	h, err := openApplicationsListener(endpoint, directory, owner, report)
	if err != nil {
		return nil, err
	}
	h.startApplicationSessions()
	return h, nil
}

func openApplicationsListener(endpoint string, directory *applicationDirectory, owner string, report func(error)) (*applicationsHost, error) {
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &applicationsHost{listener: l, directory: directory, owner: owner, report: report, ctx: ctx, cancel: cancel, slots: listen.NewCallAdmission(64)}
	if filepath.IsAbs(directory.dir) {
		h.setup.receiptPath = filepath.Join(directory.dir, "setup-receipt.json")
	}
	return h, nil
}

// Start hello negotiation after the runtime has composed its complete wait
// roster. Hosts without the native application or message owners use timed waits.
func (h *applicationsHost) startApplicationSessions() {
	opts := listen.SessionOptions{MaxSessions: 64, Capabilities: listen.CapabilityTimeout}
	if h.v3 != nil && h.registrationRights != nil && h.messages != nil && h.messageRights != nil {
		h.listener = listen.SessionsWithParkedWait(h.listener, opts)
		return
	}
	h.listener = listen.Sessions(h.listener, opts)
}

func (h *applicationsHost) Close() error {
	var err error
	h.once.Do(func() {
		h.admissionMu.Lock()
		h.ingressClosed = true
		h.admissionMu.Unlock()
		h.cancel()
		// Join any stop admitted before cancellation. The audit and directory
		// stay open until its continuation has left them.
		h.personStopMu.Lock()
		h.personStopMu.Unlock()
		h.personStops.Wait()
		err = h.listener.Close()
		h.workers.Wait()
		if h.stopMessageRecheck != nil {
			h.stopMessageRecheck()
		}
		if h.stopProviderConfig != nil {
			h.stopProviderConfig()
		}
		h.directory.closeNativeInboxes()
		h.directory.agentImages.close()
		h.messageAudit.close()
	})
	return err
}

// Every worker reserves its place before the Close owner can start joining.
func (h *applicationsHost) reserveWorker() bool { return h.reserveWorkers(1) }

func (h *applicationsHost) reserveWorkers(n int) bool {
	h.admissionMu.Lock()
	defer h.admissionMu.Unlock()
	if h.ingressClosed {
		return false
	}
	h.workers.Add(n)
	return true
}

func (h *applicationsHost) Serve(ctx context.Context) error {
	if h.messages != nil && h.messageRights != nil {
		// Rights and directory changes, a receiver's presence change among
		// them, reach the waiting messages of every served host. Close reads
		// the stop after it closed ingress under the same lock.
		h.admissionMu.Lock()
		if !h.ingressClosed && h.stopMessageRecheck == nil {
			h.stopMessageRecheck = h.followMessageChanges(h.ctx)
			// One pass decides what changed between the host's composition
			// and this follow.
			h.messages.progress.publish(true, false)
		}
		h.admissionMu.Unlock()
	}
	if h.messages != nil && h.reserveWorkers(2) {
		go func() {
			defer h.workers.Done()
			h.runMessageChanges()
		}()
		go func() {
			defer h.workers.Done()
			h.runMessageExpiry()
		}()
	}
	//unchecked: Close is idempotent (sync.Once); this async cancellation callback has no caller to report the error to, and Serve's own deferred Close below is the same no-op afterward
	stop := context.AfterFunc(ctx, func() { h.Close() })
	defer stop()
	defer func() {
		if h.v3 != nil {
			if err := h.v3.close(); err != nil && h.report != nil {
				h.report(err)
			}
		}
	}()
	defer h.Close()
	// Parked waits occupy both a handler and a kept session. Leave room
	// in both budgets for an ordinary request that can make a wait ready.
	parkedSlots := make(chan struct{}, cap(h.slots)/2)
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || h.ctx.Err() != nil {
				return nil
			}
			return err
		}
		release, admitted := h.slots.Take(conn)
		if !admitted {
			continue
		}
		if !h.reserveWorker() {
			//unchecked: release an accepted transport that lost the race with Close
			conn.Close()
			release()
			return nil
		}
		go func() {
			defer h.workers.Done()
			defer release()
			defer conn.Close()
			// The call runs until its caller's deadline, its close or
			// shutdown; the receiver limits only stalled I/O (IPC-D6).
			callCtx, cancel := context.WithCancel(h.ctx)
			defer cancel()
			left := false
			call, err := listen.ReceiveFramed(callCtx, conn, listen.Program, 1<<20)
			if call != nil {
				defer call.Close()
			}
			var contract, method string
			var parked bool
			if err == nil {
				contract, method, parked, err = facadecore.ParkedServiceMethod(call.Frame)
			}
			if err == nil && parked {
				err = h.exchangeParkedApplicationFrame(call, contract, method, parkedSlots)
				left = errors.Is(err, context.DeadlineExceeded)
			}
			if err == nil && !parked {
				budget := callCtx
				// A caller gone or past its timeout_ms reads no reply.
				caller, done := wire.CallContext(call.WaitContext(), call.Frame)
				var reply []byte
				if reply, err = h.exchangeApplicationFrame(budget, call); err == nil {
					// Check the absolute deadline even if its timer has yet to cancel the context.
					deadline, bounded := caller.Deadline()
					left = caller.Err() != nil || bounded && !time.Now().Before(deadline)
					if !left {
						err = replyLogged(call.WaitContext(), call, reply)
					}
				}
				done()
			}
			if left || err != nil && applicationsCallerLeft(err) {
				h.abandoned.Add(1)
			} else if err != nil && h.report != nil && h.ctx.Err() == nil {
				h.report(fmt.Errorf("applications: %w", err))
			}
		}()
	}
}

// applicationsCallBudget bounds the admission of a parked applications call
// that names no budget of its own. Tests shorten it.
var applicationsCallBudget = (maxObserveWait + 5000) * time.Millisecond

// durableFinishBudget is the least time the rest of a durable change has once
// its first write has committed: local record writes, question retirement,
// permit invalidation and the audit flush.
const durableFinishBudget = 10 * time.Second

// durableFinish is the context the rest of a durable change runs under once
// its first write has committed. It keeps ctx's values and drops the caller's
// cancellation: a caller who leaves mid-change leaves no record half-written,
// and the caller's deadline governs only waiting. It ends at ctx's deadline or
// durableFinishBudget from now, whichever is later, or when the host that
// serves the call closes.
func durableFinish(ctx context.Context) (context.Context, context.CancelFunc) {
	return durableFinishWithin(ctx, durableFinishBudget)
}

// durableFinishWithin is durableFinish with least in place of
// durableFinishBudget.
func durableFinishWithin(ctx context.Context, least time.Duration) (context.Context, context.CancelFunc) {
	end := time.Now().Add(least)
	if deadline, ok := ctx.Deadline(); ok && deadline.After(end) {
		end = deadline
	}
	finish, cancel := context.WithDeadline(context.WithoutCancel(ctx), end)
	if lifetime, ok := ctx.Value(hostLifetimeKey{}).(context.Context); ok {
		stop := context.AfterFunc(lifetime, cancel)
		return finish, func() { stop(); cancel() }
	}
	return finish, cancel
}

// hostLifetimeKey carries the serving host's lifetime on each call's context
// for durableFinish. The stores recover a change a shutdown cuts.
type hostLifetimeKey struct{}

// applicationsCallerLeft reports a reply that failed because its caller had
// already closed the connection: an agent helper whose own short wait ended.
// That is the caller's choice, and the host log stays quiet about it.
func applicationsCallerLeft(err error) bool {
	return errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) || errors.Is(err, syscall.EPIPE) || errors.Is(err, context.Canceled)
}

// Expiry has its own next-due timer. A publication wakes it to incorporate
// new hints. Neither live progress nor foreground calls drive this worker.
func (h *applicationsHost) runMessageExpiry() {
	timer := time.NewTimer(0)
	timer.Stop()
	defer timer.Stop()
	failing := ""
	for h.ctx.Err() == nil {
		var due <-chan time.Time
		if at, ok := h.messages.nextExpiry(); ok {
			timer.Reset(max(0, at.Sub(h.messages.now())))
			due = timer.C
		}
		select {
		case <-h.ctx.Done():
			return
		case <-h.messages.expiry.wake:
		case <-due:
			failing = h.messageExpiryTick(failing)
		}
		timer.Stop()
	}
}

// messageProgressBudget retains the existing expiry cleanup pass bound.
const messageProgressBudget = 2 * time.Second

func (h *applicationsHost) messageExpiryTick(failing string) string {
	return h.reportMessageTick(failing, "expiry cleanup", func(ctx context.Context) error {
		h.messages.sweepMessageLoops(ctx)
		return h.messages.runExpiryStep(ctx, h.recoverLegacyMessageStart)
	})
}

// reportMessageTick bounds one pass of the expiry owner.
func (h *applicationsHost) reportMessageTick(failing, owner string, pass func(context.Context) error) string {
	work, done := context.WithTimeout(h.ctx, messageProgressBudget)
	err := pass(work)
	if err != nil && work.Err() != nil {
		// Expiry can map an expired budget to its own unavailable outcome.
		err = errors.Join(err, work.Err())
	}
	done()
	return h.reportMessageResult(failing, owner, err)
}

// reportMessageResult reports a failure once per class and the first
// recovery. The caller owns the operation and its lifetime.
func (h *applicationsHost) reportMessageResult(failing, owner string, err error) string {
	if h.ctx.Err() != nil {
		return failing
	}
	if err != nil {
		err = messageProgressReportable(err)
		if err == nil {
			return failing
		}
	}
	if err == nil {
		if failing != "" && h.report != nil {
			h.report(fmt.Errorf("messages: %s recovered", owner))
		}
		return ""
	}
	class := messageProgressFailureClass(err)
	if class != failing && h.report != nil {
		h.report(fmt.Errorf("messages: %s unavailable: %s", owner, class))
	}
	return class
}

// messageProgressFailureClass names a progress failure for the host log. The
// progress path builds its errors from fixed text; a file or system call error
// is named by its operation and cause without its paths.
func messageProgressFailureClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "pass budget exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var path *fs.PathError
	if errors.As(err, &path) {
		return "file " + path.Op + ": " + path.Err.Error()
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		return "file " + link.Op + ": " + link.Err.Error()
	}
	var call *os.SyscallError
	if errors.As(err, &call) {
		return "system call " + call.Syscall + ": " + call.Err.Error()
	}
	class := strings.ReplaceAll(err.Error(), "\n", "; ")
	if len(class) > 160 {
		cut := 160
		for cut > 0 && !utf8.RuneStart(class[cut]) {
			cut--
		}
		class = class[:cut]
	}
	return class
}

// applicationsReceiver binds each call's caller from the connection's Program
// proof. Its ctx ends when the caller leaves, at the caller's timeout_ms, or
// at the call's budget. A presence call's deadline is the end of the lease it
// renews, and work after it holds the directory lock for nobody.
type applicationsReceiver struct {
	host *applicationsHost
	call *listen.FramedCall
	ctx  context.Context
}

func (r *applicationsReceiver) caller() rights.Subject {
	peer, err := r.call.Peer()
	if err != nil {
		return rights.Subject{}
	}
	return r.verifiedCaller(peer)
}

func (r *applicationsReceiver) verifiedCaller(peer *identity.Peer) rights.Subject {
	subject, err := credservice.SubjectFromPeer(peer)
	if err != nil || subject.Account != r.host.owner || r.call.Recheck() != nil {
		return rights.Subject{}
	}
	return rights.Subject{Account: subject.Account, Program: subject.Program}
}

func (r *applicationsReceiver) Register(v wire.ApplicationDescriptor) (wire.ApplicationChange, error) {
	// The publisher is the code signer of the peer this call bound; the
	// question about a self-registration shows it.
	var publisher asks.Publisher
	var caller rights.Subject
	if peer, err := r.call.Peer(); err == nil {
		publisher = peerPublisher(peer)
		caller = r.verifiedCaller(peer)
	}
	ctx := r.ctx
	if peer, err := r.call.Peer(); err == nil {
		// The name check reads whether this peer is an elevated caller.
		ctx = rightspolicy.WithBoundPeer(ctx, peer)
		ctx = withHeldPanelCaller(ctx, func() bool { return r.panelRegistrar(caller, peer) })
	}
	change, created := r.host.directory.registerWithCreationChecked(ctx, caller, publisher, v, r.call.Recheck)
	if created && change.Outcome == wire.ApplicationOutcomeApplied && r.host.registrationRights != nil {
		r.addPanelRegistrationPermissions(caller, v.Name)
	}
	return change, nil
}

func (r *applicationsReceiver) Remove(name string) (wire.ApplicationChange, error) {
	return r.host.directory.remove(r.ctx, r.caller(), name), nil
}
func (r *applicationsReceiver) AskConfirmation(name string) (wire.ApplicationChange, error) {
	return r.host.directory.askConfirmation(r.ctx, r.caller(), name), nil
}
func (r *applicationsReceiver) Announce(v wire.ApplicationPresence) (wire.ApplicationChange, error) {
	defer r.host.reportSlowPresence("announce", time.Now())
	peer, err := r.call.Peer()
	caller, session, err := presenceCaller(r.ctx, peer, err, r.call.Recheck, r.host.owner)
	if err != nil {
		// A fact this call could not read decides nothing about the
		// program's authority; an established fact the runtime does not
		// accept is refused (ruling 2026-11-28, 1).
		r.host.reportUnreadCaller("announce", err)
		if presenceCallerOutcome(err) == "unavailable" {
			return appChange(wire.ApplicationOutcomeUnavailable, ""), nil
		}
		return appChange(wire.ApplicationOutcomeForbidden, presenceCallerReason(err)), nil
	}
	var process *identity.Process
	if proc, proof := peer.Process.Get(); proof >= identity.ProofKernel && proc.PID > 0 && !proc.Recycled {
		process = &proc
	}
	caller = r.host.directory.presenceSubject(r.ctx, peer, caller, v.Application)
	change := r.host.directory.announceFromProcess(r.ctx, caller, session, process, v)
	r.host.connectionEvent()
	return change, nil
}
func (r *applicationsReceiver) Withdraw(name, instance string) (wire.ApplicationChange, error) {
	peer, err := r.call.Peer()
	caller, session, err := presenceCaller(r.ctx, peer, err, r.call.Recheck, r.host.owner)
	if err != nil {
		r.host.reportUnreadCaller("withdraw", err)
		if presenceCallerOutcome(err) == "unavailable" {
			return appChange(wire.ApplicationOutcomeUnavailable, ""), nil
		}
		caller, session = rights.Subject{}, ""
	}
	if session != "" {
		caller = r.host.directory.presenceSubject(r.ctx, peer, caller, name)
	}
	return r.host.directory.withdrawInSession(r.ctx, caller, session, name, instance), nil
}
func (r *applicationsReceiver) Observe(cursor string, waitMs int64) (wire.ApplicationPage, error) {
	return r.host.directory.observe(r.ctx, r.caller(), cursor, waitMs), nil
}
func (r *applicationsReceiver) ListStarts(cursor string, limit int64) (wire.ApplicationStartPage, error) {
	return r.host.directory.listStarts(r.ctx, r.caller(), cursor, limit), nil
}
func (r *applicationsReceiver) Activate(application string) (wire.ApplicationActivationResult, error) {
	caller := r.caller()
	peer, err := r.call.Peer()
	var session string
	var ok bool
	if err == nil {
		session, ok = applicationSession(peer)
	}
	if !ok {
		caller = rights.Subject{}
		session = ""
	}
	return r.host.directory.activateInSession(r.ctx, caller, session, application), nil
}
