package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// This private prerequisite owns no message receipts and advertises no service.
// Application registration, trusted agent enrollment and presence stay in d.
type nativeInboxBook struct {
	d             *applicationDirectory
	rows          map[string]*nativeInbox
	cancel        context.CancelFunc
	done          chan struct{}
	wake          chan struct{}
	closed        bool
	retired       map[string]*nativeInbox
	retiredClaims map[string]bool
	// enrollment coalesces generation, file and degraded-source checks.
	enrollment *watch.Recheck
	// passes counts completed enrollment passes (tests).
	passes atomic.Int64
	// reinstalling holds the apps whose discovery runs after a pass.
	reinstallMu  sync.Mutex
	reinstalling map[string]bool
}
type nativeInbox struct {
	instance, application, context, status, revision string
	subject                                          rights.Subject
	session                                          string
	process                                          identity.Process
	opened                                           time.Time
	seen                                             time.Time
	pin                                              *identity.Binding
	admission                                        *applicationAgentAdmission
	chatID, chatTitle, sourceInstance, sourceContext string
	launcherBox                                      string
	sourceOnly                                       bool
	title                                            string // Current presence display claim, captured under the directory lock.
	// held is captured with a snapshot under the directory lock: a
	// process-bound Hold kept this row's instance for the row's own process.
	held bool
}

// chatOpen reports whether a row of application holds chat for account.
// The caller holds the directory lock.
// chatProcessLive reports that process still holds an open inbox of this
// chat context.
func (d *applicationDirectory) chatProcessLive(account, contextName, process string) bool {
	if d == nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.nativeInboxes == nil {
		return false
	}
	for _, row := range d.nativeInboxes.rows {
		if row.subject.Account == account && row.context == contextName && messageOwnerProcess(row.process) == process {
			return true
		}
	}
	return false
}

// openChats counts the chats of application whose inbox is open. The caller
// holds the directory lock.
func (b *nativeInboxBook) openChats(application string) int {
	chats := map[string]bool{}
	for _, row := range b.rows {
		if row.application == application && row.chatID != "" {
			chats[row.subject.Account+"\x00"+row.chatID] = true
		}
	}
	return len(chats)
}

func (b *nativeInboxBook) chatOpen(application, account, chat string) bool {
	for _, row := range b.rows {
		if row.application == application && row.subject.Account == account && row.chatID == chat {
			return true
		}
	}
	return false
}

type nativeInboxView struct {
	outcome, holder, revision, context string
	opened                             time.Time
	cause                              error
	// rule names the check that answered forbidden, for the log.
	rule string
	// reason is the answer's fixed reason word; inboxReason derives the
	// caller words from cause when it is empty.
	reason string
	// checkpoint writes the chat's coarse durable last-seen time. The
	// handler runs it after the directory lock is released.
	checkpoint func() error
	// finish retires the address a chat binding left and remembers the
	// claim; openNativeInboxClaim runs it after the directory lock.
	finish func()
	// carryApplication names the app whose kept chats must carry before
	// this open binds.
	carryApplication string
}

var errNativeInboxEvidenceExpired = errors.New("inbox: native evidence expired")
var errNativeInboxEnrollmentDeferred = errors.New("inbox: enrollment check deferred by directory custody")
var errNativeInboxSourceRetired = errors.New("inbox: native source retired")
var errNativeInboxChatsMoving = errors.New("inbox: the app's chats are moving to its current program")
var errNativeInboxClaimRetired = errors.New("inbox: chat claim retired")

func (d *applicationDirectory) tryBackgroundAgentAdmission(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !d.mu.TryLock() {
		return errNativeInboxEnrollmentDeferred
	}
	if err := ctx.Err(); err != nil {
		d.unlock()
		return err
	}
	return nil
}

type nativeInboxPeerCapture interface {
	Alive() (bool, error)
	EvidenceValidUntil() time.Time
	Peer() (*identity.Peer, error)
}

// Inspection failures carry no conclusion about the captured occurrence.
// The identity owner's explicit missing/moved/gone results remain final.
type nativeInboxInspectionError struct{ cause error }

func (e *nativeInboxInspectionError) Error() string { return e.cause.Error() }
func (e *nativeInboxInspectionError) Unwrap() error { return e.cause }

func nativeInboxInspectionFailure(err error) error {
	if errors.Is(err, identity.ErrNoBinding) || errors.Is(err, identity.ErrPeerMoved) || errors.Is(err, identity.ErrPeerGone) {
		return err
	}
	return &nativeInboxInspectionError{cause: err}
}

func nativeInboxPeer(pin *identity.Binding, now time.Time) (*identity.Peer, rights.Subject, string, identity.Process, error) {
	if pin == nil {
		return nil, rights.Subject{}, "", identity.Process{}, identity.ErrNoBinding
	}
	return inspectNativeInboxPeer(pin, now)
}

// nativeInboxRowPeer inspects a receiving row's retained capture. A row whose
// instance a process-bound Hold keeps for that same process stays bound to
// the kernel process the Hold watches: its capture's evidence age does not
// end it while held. Liveness, the pinned process and every fresh caller's
// own evidence still apply.
func nativeInboxRowPeer(pin *identity.Binding, held bool, now time.Time) (*identity.Peer, rights.Subject, string, identity.Process, error) {
	if pin == nil || !held {
		return nativeInboxPeer(pin, now)
	}
	return inspectNativeInboxPeer(heldNativeInboxCapture{pin}, now)
}

type heldNativeInboxCapture struct{ nativeInboxPeerCapture }

func (heldNativeInboxCapture) EvidenceValidUntil() time.Time { return time.Time{} }

// heldNativeInboxLocked reports whether a process-bound Hold keeps the row's
// instance for the process that opened the row, or renewed it last with a
// timed answer whose lease still runs.
func (d *applicationDirectory) heldNativeInboxLocked(row *nativeInbox) bool {
	lease, ok := d.instances[row.instance]
	return ok && lease.heldFor(row.subject.Account, row.process)
}

// heldProcessLocked reports whether a process-bound Hold keeps an instance
// of account announced by process.
func (d *applicationDirectory) heldProcessLocked(account string, process identity.Process) bool {
	for _, lease := range d.instances {
		if lease.heldFor(account, process) {
			return true
		}
	}
	return false
}

func (l applicationLease) heldFor(account string, process identity.Process) bool {
	return (l.hold != nil || l.heldRenewal) && l.announcer != nil && l.owner.Account == account && sameInboxProcess(*l.announcer, process)
}

func inspectNativeInboxPeer(pin nativeInboxPeerCapture, now time.Time) (*identity.Peer, rights.Subject, string, identity.Process, error) {
	live, err := pin.Alive()
	if err != nil {
		return nil, rights.Subject{}, "", identity.Process{}, nativeInboxInspectionFailure(err)
	}
	if !live {
		return nil, rights.Subject{}, "", identity.Process{}, identity.ErrPeerGone
	}
	if until := pin.EvidenceValidUntil(); !until.IsZero() && !now.Before(until) {
		return nil, rights.Subject{}, "", identity.Process{}, errNativeInboxEvidenceExpired
	}
	p, err := pin.Peer()
	if err != nil {
		return nil, rights.Subject{}, "", identity.Process{}, nativeInboxInspectionFailure(err)
	}
	// SubjectOf refuses a low-integrity caller before it checks the
	// program proof.
	s, err := credservice.SubjectFromPeer(p)
	if err != nil {
		return nil, rights.Subject{}, "", identity.Process{}, err
	}
	subject := rights.Subject{Account: s.Account, Program: s.Program}
	// A session or proof failure still returns the established subject, so
	// a caller of another account is refused before an unread fact is
	// considered (ruling 2026-11-28, 1).
	session, state := applicationSessionOf(p)
	if err := sessionReadFailure(state); err != nil {
		return nil, subject, "", identity.Process{}, err
	}
	proc, proof := p.Process.Get()
	if proof < identity.ProofKernel || proc.PID <= 0 || proc.Recycled {
		// Proven below what an inbox needs this time.
		return nil, subject, "", identity.Process{}, callerUnread(callerFactProcess, identity.ErrNotProven)
	}
	return p, subject, session, proc, nil
}

// nativeInboxPeerFailure classifies an inspection failure for InboxOpen and
// InboxOpenChat (ruling 2026-11-28, 1): an occurrence whose binding, liveness,
// evidence, proof or session could not be read this time is unread; a
// transport that never binds a peer and an established refused fact stay
// refused.
func nativeInboxPeerFailure(err error) error {
	var unread *presenceCallerUnread
	var inspection *nativeInboxInspectionError
	switch {
	case errors.As(err, &unread):
		return err
	case errors.Is(err, errPresenceCallerRefused):
		return err
	case errors.As(err, &inspection):
		return callerUnread(callerFactProcess, err)
	case errors.Is(err, errNativeInboxEvidenceExpired), errors.Is(err, identity.ErrPeerGone), errors.Is(err, identity.ErrPeerMoved):
		return callerUnread(callerFactBinding, err)
	case errors.Is(err, identity.ErrNoBinding):
		return bindingReadFailure(err)
	}
	return subjectReadFailure(err)
}

func sameInboxProcess(a, b identity.Process) bool {
	return a.PID == b.PID && a.StartTime.Equal(b.StartTime) && a.Generation == b.Generation && !a.Recycled && !b.Recycled
}

type boxChatClaimFunc func(context.Context, identity.Process, string, string, string) (string, applicationAgentImage, error)

// openNativeInbox retains only the binding of the actual admitted request.
// Every failure releases the new pin; an opened row owns its independent pin.
func (d *applicationDirectory) openNativeInbox(ctx context.Context, call *listen.FramedCall, instance, contextName, status string, stores ...*messageStore) nativeInboxView {
	return d.openNativeInboxClaim(ctx, call, instance, contextName, status, nil, "", stores...)
}

// openNativeInboxClaim opens the caller's inbox, binding a host chat when the
// claim names one. A chat's first bind, or a changed binding, writes its
// binding record outside the application directory lock: the open checks the
// caller under the lock, writes the record after releasing it, then opens
// again under the lock. A renewal of an unchanged binding writes nothing.
// predecessor is the host chat the claimed chat continues, or empty.
func (d *applicationDirectory) openNativeInboxClaim(ctx context.Context, call *listen.FramedCall, instance, contextName, status string, claim *msg.ChatBinding, predecessor string, stores ...*messageStore) nativeInboxView {
	var bind func() error
	view := d.openNativeInboxClaimOnce(ctx, call, instance, contextName, status, claim, predecessor, &bind, false, stores...)
	if view.carryApplication != "" {
		// The app's kept chats move to its current program before any of
		// them binds: the enrollment read runs that carry.
		if d.currentAgentEnrollment(ctx, view.carryApplication).Outcome == applications.OutcomeUnavailable {
			return nativeInboxView{outcome: "unavailable", cause: errNativeInboxChatsMoving}
		}
		bind = nil
		view = d.openNativeInboxClaimOnce(ctx, call, instance, contextName, status, claim, predecessor, &bind, true, stores...)
	}
	if bind == nil {
		return view
	}
	if err := bind(); err != nil {
		return nativeChatBindingFailure(err)
	}
	view = d.openNativeInboxClaimOnce(ctx, call, instance, contextName, status, claim, predecessor, nil, true, stores...)
	if view.finish != nil {
		view.finish()
		view.finish = nil
	}
	return view
}

func nativeChatBindingFailure(err error) nativeInboxView {
	if errors.Is(err, errMessageChatEnrollmentChanged) || errors.Is(err, errMessageChatEnrollmentMissing) ||
		errors.Is(err, errMessageChatEnrollmentUnproven) || errors.Is(err, errMessageChatSucceeded) {
		return nativeInboxView{outcome: "ended", rule: "chat_binding", cause: err}
	}
	return nativeInboxView{outcome: "unavailable", cause: err}
}

// openNativeInboxClaimOnce is one open under the directory lock. With bind
// set, a chat binding that needs a durable write sets *bind and answers
// unavailable; with bind nil the write runs here. Until carried is set, an
// app whose kept chats still wait for their carry answers carryApplication
// and binds nothing.
func (d *applicationDirectory) openNativeInboxClaimOnce(ctx context.Context, call *listen.FramedCall, instance, contextName, status string, claim *msg.ChatBinding, predecessor string, bind *func() error, carried bool, stores ...*messageStore) nativeInboxView {
	if !nativeMessageStatus(status) {
		return nativeInboxView{outcome: "invalid"}
	}
	pin, err := call.RetainProcess()
	if err != nil {
		// The caller's call is gone, or its binding could not be retained
		// this time: that decides nothing about its authority (rulings
		// 2026-11-26, 3 and 2026-11-28, 1).
		if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
			err = callerUnread(callerFactBinding, err)
		} else {
			err = bindingReadFailure(err)
		}
		return nativeInboxView{outcome: presenceCallerOutcome(err), cause: err}
	}
	keep := false
	defer func() {
		if !keep {
			pin.Close()
		}
	}()
	p, subject, session, proc, err := nativeInboxPeer(pin, d.now())
	if err != nil && subject.Account != "" && subject.Account != d.owner {
		return nativeInboxView{outcome: "forbidden", rule: "account", reason: callerAnotherAccount, cause: errPresenceCallerRefused}
	}
	if err != nil {
		err = nativeInboxPeerFailure(err)
		return nativeInboxView{outcome: presenceCallerOutcome(err), cause: err}
	}
	if subject.Account != d.owner {
		return nativeInboxView{outcome: "forbidden", rule: "account", reason: callerAnotherAccount, cause: errPresenceCallerRefused}
	}
	boxScope := ""
	var boxImage applicationAgentImage
	boxed := d.boxChatClaim.Load()
	vendorChat := ""
	if claim != nil {
		vendorChat = claim.ChatID
	}
	if boxed != nil {
		boxScope, boxImage, err = (*boxed)(ctx, proc, subject.Account, session, vendorChat)
		if err != nil || boxScope != "" && claim != nil && claim.Launch != nil {
			return nativeInboxView{outcome: "forbidden", rule: "box_claim", cause: errPresenceCallerRefused}
		}
	}
	var store *messageStore
	if len(stores) != 0 {
		store = stores[0]
	}
	// Look up the application through its actual presence, before consulting the
	// shared enrollment owner. The instance/context never supplies a principal.
	if !d.lock(ctx) {
		return nativeInboxView{outcome: "unavailable", cause: ctx.Err()}
	}
	l, exists := d.instances[instance]
	d.unlock()
	if !exists {
		// The account and program are proven: a program of an app the
		// person turned off learns the reason, which every feature call of
		// that program already carries.
		if application, _, off := d.turnedOffApplication(ctx, subject.Program); off {
			logNotTurnedOn(application, subject.Program)
			return nativeInboxView{outcome: "forbidden", rule: "instance_unknown", reason: appNotTurnedOn}
		}
		return nativeInboxView{outcome: "forbidden", rule: "instance_unknown"}
	}
	subject = d.presenceSubject(ctx, p, subject, l.application)

	view := nativeInboxView{outcome: "forbidden", rule: "instance_changed"}
	var admission applicationAgentAdmission
	var checkpoint func() error
	var bindFinish func()
	carryDue := false
	allowed, err := d.withApplicationAgentCapture(movedHelperPresence(ctx), p, l.application, nil, &admission, func() error {
		if !carried && store != nil && d.chatKeepCarryDue(l.application, admission.Enrollment.Program, admission.enrollmentIdentity) {
			carryDue = true
			return nil
		}
		if book := d.nativeInboxes; book != nil {
			book.expireRetiredLocked()
		}
		lease, exists := d.instances[instance]
		if !exists || lease.agentAdmission != nil && !sameNativeInboxAdmission(*lease.agentAdmission, admission) {
			return nil
		}
		if boxScope != "" && (!boxedConnector(l.application, boxScope) ||
			!oasetup.SamePrograms(boxImage.Program, admission.Image.Program) || boxImage.Key != admission.Image.Key || boxImage.Binding != admission.Image.Binding) {
			return nil
		}
		if d.nativeInboxes != nil && d.nativeInboxes.sourceRetired(subject, proc, contextName) {
			view.outcome = "ended"
			view.rule = "source_retired"
			view.cause = errNativeInboxSourceRetired
			return nil
		}
		if store != nil && vendorChat == "" && validLauncherContext(contextName) {
			connector := nativecli.AgentApplicationBase(l.application) != ""
			typed, err := store.hasTypedChatEnrollment(ctx, subject.Account, admission.Image.Program, contextName, connector)
			if err != nil {
				view = nativeInboxView{outcome: "unavailable", cause: err}
				return nil
			}
			if typed {
				return nil
			}
		}
		targetContext := contextName
		if boxedChatLaunch(p, claim) {
			return nil
		}
		if claim != nil {
			if len(claim.ChatID) > 256 || !utf8.ValidString(claim.ChatID) || !nativeMessageStatus(claim.ChatTitle) {
				view.outcome = "invalid"
				return nil
			}
			for _, ch := range claim.ChatID {
				if unicode.IsControl(ch) {
					view.outcome = "invalid"
					return nil
				}
			}
			if claim.ChatID == "" {
				if claim.ChatTitle != "" || claim.SourceInstance != "" || claim.Launch != nil || predecessor != "" {
					view.outcome = "invalid"
					return nil
				}
			} else {
				if d.nativeInboxes == nil {
					return nil
				}
				if store == nil {
					view.outcome = "unavailable"
					return nil
				}
				if boxScope != "" {
					if err := store.checkLauncherVendorBinding(ctx, subject.Account, admission.Image.Program, claim.ChatID, boxScope); err != nil {
						return nil
					}
				}
				var source *nativeInbox
				for _, row := range d.nativeInboxes.rows {
					if row.instance == claim.SourceInstance && row.context == contextName && row.sourceOnly && row.application == l.application && sameInboxProcess(row.process, proc) && row.subject.Account == subject.Account && oasetup.SamePrograms(row.subject.Program, subject.Program) {
						source = row
						break
					}
				}
				if source == nil || source.chatID != "" && source.chatID != claim.ChatID {
					return nil
				}
				sourceLease, sourceLive := d.instances[claim.SourceInstance]
				if !sourceLive || sourceLease.expiredAt(d.now()) {
					return nil
				}
				// The chat keys under the app's registered program, the image
				// admission verified; the caller's own image decides admission and
				// box custody above.
				account, program := subject.Account, admission.Image.Program
				enrollment := admission.enrollmentIdentity
				if enrollment == "" {
					view = nativeInboxView{outcome: "unavailable"}
					return nil
				}
				// Bind the source before going outside the directory lock, so
				// it cannot write two competing chat claims concurrently.
				source.chatID = claim.ChatID
				// A predecessor that still holds an open inbox keeps it: a
				// fork can leave both chats live.
				if predecessor != "" && (boxScope != "" || d.nativeInboxes.chatOpen(l.application, account, predecessor)) {
					predecessor = ""
				}
				chatAdmission := messageChatAdmission{Identity: enrollment, KeptMs: admission.enrollmentKeptMs, Predecessor: predecessor}
				write := func(ctx context.Context, claimed *msg.ChatBinding) (string, error) {
					return store.contextForAdmittedChat(ctx, account, program, claimed.ChatID, chatAdmission, claimed)
				}
				// Under this lock the binding is written and its finish runs
				// after release.
				writeLocked := func(ctx context.Context, claimed *msg.ChatBinding) (string, error) {
					canonical, finish, err := store.bindAdmittedChat(ctx, account, program, claimed.ChatID, chatAdmission, claimed)
					bindFinish = finish
					return canonical, err
				}
				if boxScope != "" {
					writeLocked = nil
					write = func(ctx context.Context, claimed *msg.ChatBinding) (string, error) {
						scope, image, err := (*boxed)(ctx, proc, account, session, claimed.ChatID)
						if err != nil || scope != boxScope || !oasetup.SamePrograms(image.Program, boxImage.Program) ||
							image.Key != boxImage.Key || image.Binding != boxImage.Binding {
							return "", errPresenceCallerRefused
						}
						return store.contextForAdmittedChatScope(ctx, account, program, claimed.ChatID, scope, enrollment, claimed)
					}
				}
				canonical, remembered := store.rememberChatContext(account, program, claim.ChatID, boxScope, enrollment, claim)
				if !remembered && bind != nil {
					claimed := *claim
					*bind = func() error {
						_, err := write(ctx, &claimed)
						return err
					}
					view.outcome = "unavailable"
					return nil
				}
				if !remembered {
					// The binding changed again between the two opens.
					if writeLocked != nil {
						write = writeLocked
					}
					var err error
					if canonical, err = write(ctx, claim); err != nil {
						view = nativeChatBindingFailure(err)
						return nil
					}
				}
				view.context = canonical
				original := store.chatContextName(account, program, claim.ChatID)
				if canonical == nativecli.LegacyChatReplacement(original) {
					book := d.nativeInboxes
					key := l.application + "\x00" + original
					if old := book.rows[key]; old != nil && old.subject.Account == account && (old.chatID == "" || old.chatID == claim.ChatID) &&
						oasetup.SamePrograms(old.subject.Program, subject.Program) && old.launcherBox == boxScope {
						book.retireLocked(key, old)
					}
				}
				chat := claim.ChatID
				checkpoint = func() error { return store.checkpointChatSeen(ctx, account, program, chat) }
				declared := false
				for _, c := range lease.value.Contexts {
					if c.Name == canonical {
						declared = true
					}
				}
				if !declared {
					view.outcome = "page"
					return nil
				}
				targetContext = canonical
				// An empty title is unknown: the chat keeps its recorded one.
				if claim.ChatTitle == "" {
					if title := store.keptChatTitle(account, program, claim.ChatID); title != "" {
						titled := *claim
						titled.ChatTitle = title
						claim = &titled
					}
				}
			}
		}
		var ownBoxErr error
		launcherApp := boxRosterConnector(l.application, func(app string) bool {
			owned, err := d.registersOwnBoxLocked(ctx, app)
			ownBoxErr = err
			return owned
		})
		if ownBoxErr != nil {
			view = nativeInboxView{outcome: "unavailable", cause: ownBoxErr}
			return nil
		}
		if (launcherApp || boxScope != "") && validLauncherContext(targetContext) {
			if boxScope != "" && vendorChat == "" || boxScope == "" && store != nil &&
				store.checkLauncherBinding(ctx, subject.Account, admission.Image.Program, targetContext, "") != nil {
				return nil
			}
		}
		var previous *nativeInbox
		key := l.application + "\x00" + targetContext
		if d.nativeInboxes != nil {
			previous = d.nativeInboxes.rows[key]
		}
		successor := previous != nil && previous.instance != instance && d.movedHelperLocked(previous.process) != nil && d.movedHelperLocked(proc) == nil
		if previous != nil && previous.instance != instance && d.movedHelperLocked(proc) != nil && d.movedHelperLocked(previous.process) == nil {
			// A moved helper never takes a chat from a process of the current image.
			view = nativeInboxView{outcome: "forbidden", rule: "successor_holds"}
			return nil
		}
		if successor {
			// A process of the current image takes the chat over from the moved
			// helper, which otherwise holds it as another process. The moved
			// helper's row stays out of the way of the open and comes back when
			// the open is refused.
			delete(d.nativeInboxes.rows, key)
		}
		view, keep = d.acquireNativeInboxLocked(pin, subject, session, proc, instance, targetContext, status, nativeChatClaim{claim, contextName})
		if successor {
			if view.outcome == "opened" {
				previous.pin.Close()
				d.nativeInboxes.wakeWatchLocked()
			} else if d.nativeInboxes.rows[key] == nil {
				d.nativeInboxes.rows[key] = previous
			} else {
				previous.pin.Close()
				d.nativeInboxes.wakeWatchLocked()
			}
		}
		if claim != nil && claim.ChatID != "" {
			view.context = targetContext
		}
		if view.outcome == "opened" && lease.agentAdmission == nil {
			lease.agentAdmission = &admission
			d.instances[instance] = lease
			// A chat's helper attached: the app's settings started it.
			d.connections.attached(l.application, proc.StartTime)
		}
		if view.outcome == "opened" {
			row := d.nativeInboxes.rows[key]
			row.admission = lease.agentAdmission
			row.launcherBox = boxScope
			// Startup readiness waits on the directory's existing change signal.
			// Publish after the authenticated inbox admission is attached.
			d.notifyDirectoryLocked()
			if previous == nil || previous.instance != row.instance || previous.revision != row.revision {
				d.recheckMessageReceiverLocked(row.application)
			}
			if successor {
				d.movedHelperTakenOverLocked(previous)
			}
		}
		return nil
	})
	if err != nil {
		return nativeInboxView{outcome: "unavailable", cause: err, finish: bindFinish}
	}
	if !allowed {
		// Only an app with no enrollment in the caller's account is not
		// turned on; every other refusal keeps no reason.
		enrolled, err := d.readRegistrationEnrollments(ctx)
		if err != nil {
			return nativeInboxView{outcome: "unavailable", cause: err, finish: bindFinish}
		}
		if e, ok := enrolled[l.application]; ok && e.Account == subject.Account {
			return nativeInboxView{outcome: "forbidden", rule: "no kept enrollment admits this image", finish: bindFinish}
		}
		logNotTurnedOn(l.application, subject.Program)
		return nativeInboxView{outcome: "forbidden", rule: "no kept enrollment admits this image", reason: appNotTurnedOn, finish: bindFinish}
	}
	if carryDue {
		return nativeInboxView{outcome: "unavailable", carryApplication: l.application}
	}
	if view.outcome == "opened" {
		view.checkpoint = checkpoint
	}
	view.finish = bindFinish
	return view
}

// boxedChatLaunch reports whether a caller inside an OA box (identity
// ID-O1) sends host launch facts. Their cwd names a folder the runtime opens
// for its file key and walks for .git records; a box reaches files only
// through its grants, and the claim is refused (box admission ruling §3
// condition 3). An integration's wake reads the facts.
func boxedChatLaunch(p *identity.Peer, claim *msg.ChatBinding) bool {
	if claim == nil || claim.Launch == nil {
		return false
	}
	_, boxed := identity.BoxSubjectOf(p)
	return boxed
}

func sameNativeInboxAdmission(a, b applicationAgentAdmission) bool {
	return a.Enrollment.Application == b.Enrollment.Application && a.Enrollment.Revision == b.Enrollment.Revision &&
		a.Enrollment.State == b.Enrollment.State && a.Enrollment.Program == b.Enrollment.Program &&
		a.Image.Program == b.Image.Program && a.Image.Key == b.Image.Key && a.Image.Binding == b.Image.Binding && a.Image.Publisher == b.Image.Publisher
}

type nativeChatClaim struct {
	binding       *msg.ChatBinding
	sourceContext string
}

func (d *applicationDirectory) acquireNativeInboxLocked(pin *identity.Binding, subject rights.Subject, session string, proc identity.Process, instance, contextName, status string, claims ...nativeChatClaim) (nativeInboxView, bool) {
	var claim *msg.ChatBinding
	var sourceContext string
	if len(claims) != 0 {
		claim, sourceContext = claims[0].binding, claims[0].sourceContext
	}
	if d.nativeInboxesClosed {
		return nativeInboxView{outcome: "unavailable"}, false
	}
	d.expireLocked()
	l, exists := d.instances[instance]
	if !exists || l.owner.Account != subject.Account || !oasetup.SamePrograms(l.owner.Program, subject.Program) || l.session != session {
		return nativeInboxView{outcome: "forbidden", rule: "instance_owner"}, false
	}
	found := false
	for _, c := range l.value.Contexts {
		if c.Name == contextName {
			found = true
			break
		}
	}
	if !found || contextName == "" {
		return nativeInboxView{outcome: "forbidden", rule: "context_unknown"}, false
	}
	if _, _, _, _, err := nativeInboxPeer(pin, d.now()); err != nil {
		return nativeInboxView{outcome: "forbidden", rule: "peer_evidence"}, false
	}
	b := d.nativeInboxes
	if b == nil {
		watchCtx, cancel := context.WithCancel(context.Background())
		b = &nativeInboxBook{d: d, rows: map[string]*nativeInbox{}, cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1)}
		b.enrollment = watch.NewCheckedRecheck(watchCtx, 0, b.recheckEnrollment)
		d.nativeInboxes = b
		d.inboxEnrollment.Store(b.enrollment)
		go b.watch(watchCtx)
	}
	if b.closed {
		return nativeInboxView{outcome: "unavailable"}, false
	}
	if b.retiredClaims[instance+"\x00"+contextName] {
		return nativeInboxView{outcome: "ended", rule: "claim_retired", cause: errNativeInboxClaimRetired}, false
	}
	if b.sourceRetired(subject, proc, contextName) {
		return nativeInboxView{outcome: "ended", rule: "source_retired", cause: errNativeInboxSourceRetired}, false
	}
	key := l.application + "\x00" + contextName
	var old *nativeInbox
	for _, row := range b.rows {
		if row.context == contextName && oasetup.SamePrograms(row.subject.Program, subject.Program) {
			old = row
			break
		}
	}
	if old != nil && old.instance != instance && old.application == l.application && sameInboxProcess(old.process, proc) && old.session == session && (claim == nil || claim.ChatID == "") {
		// The same native process re-admits its own context under the new
		// instance it just announced, as after a missed renewal. Its older
		// instance's row would otherwise hold the context until that lease
		// lapses, keeping the helper's tools unavailable for up to a minute
		// (owner, R20c 2026-11-10). Another process still finds it held.
		b.dropLocked(old.application+"\x00"+old.context, old)
		b.wakeWatchLocked()
		d.retireOwnInstanceLocked(old.instance, instance)
		old = nil
	}
	if old != nil {
		if old.application != l.application || old.instance != instance || !sameInboxProcess(old.process, proc) {
			if claim == nil || claim.ChatID == "" || old.chatID != claim.ChatID || old.sourceOnly {
				return nativeInboxView{outcome: "held", holder: "app:" + old.application, opened: old.opened}, false
			}
			// Fence this chat claim and its original native source occurrence.
			// Other contexts advertised by the same presence remain independent.
			var retiredSource *nativeInbox
			for _, source := range b.rows {
				if source.sourceOnly && source.instance == old.sourceInstance && source.context == old.sourceContext && (!sameInboxProcess(source.process, proc) || source.context != sourceContext) {
					retained, err := source.pin.RetainProcess()
					if err != nil {
						return nativeInboxView{outcome: "unavailable", cause: err}, false
					}
					copy := *source
					copy.pin = retained
					retiredSource = &copy
					break
				}
			}
			if b.retiredClaims == nil {
				b.retiredClaims = map[string]bool{}
			}
			b.retiredClaims[old.instance+"\x00"+old.context] = true
			if retiredSource != nil {
				if b.retired == nil {
					b.retired = map[string]*nativeInbox{}
				}
				retiredKey := retiredSource.instance + "\x00" + retiredSource.context
				if prior := b.retired[retiredKey]; prior != nil {
					prior.pin.Close()
				}
				b.retired[retiredKey] = retiredSource
			}
			b.dropLocked(old.application+"\x00"+old.context, old)
			b.wakeWatchLocked()
			if sameInboxProcess(old.process, proc) && old.session == session {
				d.retireOwnInstanceLocked(old.instance, instance)
			}
			old = nil
		}
	}
	if old != nil {
		renewed := *old
		renewed.seen = d.now()
		if claim != nil {
			renewed.chatID, renewed.chatTitle, renewed.sourceInstance = claim.ChatID, nativeMessageHeader(claim.ChatTitle), claim.SourceInstance
			renewed.sourceContext = sourceContext
			if claim.ChatID == "" && old.sourceOnly {
				renewed.chatID = old.chatID
				renewed.sourceContext = ""
			}
			renewed.sourceOnly = claim.ChatID == ""
		}
		if old.status != status || claim != nil && old.chatTitle != nativeMessageHeader(claim.ChatTitle) {
			revision, err := applicationToken()
			if err != nil {
				return nativeInboxView{outcome: "unavailable"}, false
			}
			renewed.status, renewed.revision = status, revision
		}
		// Replace the immutable occurrence under the directory lock. A watcher
		// holding the prior row cannot delete this freshly authenticated renewal.
		renewed.pin = pin
		b.rows[key] = &renewed
		old.pin.Close()
		d.reconnectOpenedLocked(l.application, contextName, proc)
		b.wakeWatchLocked()
		// A renewal answers with its own time: the chat's inbox opened once,
		// and the helper's first open time read as stale to a resumed chat.
		return nativeInboxView{outcome: "opened", revision: renewed.revision, opened: renewed.seen}, true
	}
	revision, err := applicationToken()
	if err != nil {
		return nativeInboxView{outcome: "unavailable"}, false
	}
	row := &nativeInbox{instance: instance, application: l.application, context: contextName, status: status, revision: revision, subject: subject, session: session, process: proc, opened: d.now(), seen: d.now(), pin: pin}
	if claim != nil {
		row.chatID, row.chatTitle, row.sourceInstance = claim.ChatID, nativeMessageHeader(claim.ChatTitle), claim.SourceInstance
		row.sourceContext = sourceContext
		if claim.ChatID == "" {
			row.sourceContext = ""
		}
		row.sourceOnly = claim.ChatID == ""
	}
	b.rows[key] = row
	d.reconnectOpenedLocked(l.application, contextName, proc)
	b.wakeWatchLocked()
	return nativeInboxView{outcome: "opened", revision: revision, opened: row.opened}, true
}

// checkNativeInboxOwner preserves the private prerequisite's ownership probe.
func (d *applicationDirectory) checkNativeInboxOwner(ctx context.Context, call *listen.FramedCall, instance, contextName string) bool {
	owned, err := d.withNativeInboxOwner(ctx, call, instance, contextName, nil)
	return err == nil && owned
}

// withNativeInboxOwner keeps the admitted occurrence and current enrollment
// held through consume. The callback runs under the existing directory and
// registration-storage locks; it must not reenter that owner or wait for work.
func (d *applicationDirectory) withNativeInboxOwner(ctx context.Context, call *listen.FramedCall, instance, contextName string, consume func(*nativeInbox) error) (bool, error) {
	return d.withNativeMessageOwner(ctx, call, instance, contextName, nil, consume)
}

func (d *applicationDirectory) withNativeMessageOwner(ctx context.Context, call *listen.FramedCall, instance, contextName string, related []applications.AgentEnrollment, consume func(*nativeInbox) error) (bool, error) {
	return d.withNativeMessageOwnerInfo(ctx, call, instance, contextName, related, nil, consume)
}

func (d *applicationDirectory) withNativeMessageOwnerInfo(ctx context.Context, call *listen.FramedCall, instance, contextName string, related []applications.AgentEnrollment, capture *applicationAgentAdmission, consume func(*nativeInbox) error) (bool, error) {
	pin, err := call.RetainProcess()
	if err != nil {
		return false, err
	}
	defer pin.Close()
	p, subject, session, proc, err := nativeInboxPeer(pin, d.now())
	if err != nil || subject.Account != d.owner {
		return false, identity.ErrNoBinding
	}
	if !d.lock(ctx) {
		return false, ctx.Err()
	}
	l, ok := d.instances[instance]
	d.unlock()
	if !ok {
		return false, nil
	}
	// A moved helper's rows name its app's registered program; the
	// current caller is still compared with the file it runs.
	owner := d.presenceSubject(ctx, p, subject, l.application)
	ctx = movedHelperPresence(ctx)
	owned := false
	if capture == nil {
		capture = new(applicationAgentAdmission)
	}
	_, err = d.withApplicationAgentAdmission(ctx, p, l.application, related, capture, func() error {
		row, err := d.nativeMessageOwnerLocked(pin, instance, contextName, l.application, subject, session, proc, capture, owner)
		if err != nil {
			return err
		}
		owned = row != nil
		if owned && consume != nil {
			return consume(row)
		}
		return nil
	}, len(related) > 0)
	return err == nil && owned, err
}

// nativeMessageOwnerLocked checks the exact sender occurrence without
// updating inbox or presence state. Shared directory custody is sufficient.
func (d *applicationDirectory) nativeMessageOwnerLocked(pin *identity.Binding, instance, contextName, application string, subject rights.Subject, session string, proc identity.Process, capture *applicationAgentAdmission, owners ...rights.Subject) (*nativeInbox, error) {
	// owners, when given, is the subject the rows name: a moved helper's
	// app's registered program. The current caller is compared with subject.
	owner := subject
	if len(owners) != 0 {
		owner = owners[0]
	}
	lease, exists := d.instances[instance]
	if !exists || lease.agentAdmission != nil && !sameNativeInboxAdmission(*lease.agentAdmission, *capture) {
		return nil, nil
	}
	now := d.now()
	_, currentSubject, currentSession, currentProcess, err := nativeInboxPeer(pin, now)
	if err != nil {
		return nil, err
	}
	if currentSubject.Account != subject.Account || !oasetup.SamePrograms(currentSubject.Program, subject.Program) ||
		currentSession != session || !sameInboxProcess(currentProcess, proc) {
		return nil, nil
	}
	b := d.nativeInboxes
	if b == nil || b.closed || b.retiredClaims[instance+"\x00"+contextName] || b.sourceRetired(owner, proc, contextName) {
		return nil, nil
	}
	row := b.rows[application+"\x00"+contextName]
	if row == nil || row.instance != instance || row.subject.Account != owner.Account || !oasetup.SamePrograms(row.subject.Program, owner.Program) ||
		row.session != session || !sameInboxProcess(row.process, proc) || !d.nativeInboxLiveLocked(row, now) {
		return nil, nil
	}
	return row, nil
}

// nativeInboxLiveLocked checks the inbox's own lease and retained evidence.
// Both admission and the presence sweep use this check under directory custody.
func (d *applicationDirectory) nativeInboxLiveLocked(row *nativeInbox, now time.Time) bool {
	lease, ok := d.instances[row.instance]
	if !ok || lease.expiredAt(now) || lease.application != row.application || lease.session != row.session || lease.owner.Account != row.subject.Account || !oasetup.SamePrograms(lease.owner.Program, row.subject.Program) {
		return false
	}
	for _, context := range lease.value.Contexts {
		if context.Name == row.context {
			_, _, _, _, err := nativeInboxRowPeer(row.pin, d.heldNativeInboxLocked(row), now)
			return err == nil
		}
	}
	return false
}

// expireNativeInboxesLocked is called by the presence owner's expiry/withdrawal.
// Liveness and evidence age are separate from historical Peer validity.
func (d *applicationDirectory) expireNativeInboxesLocked() {
	b := d.nativeInboxes
	if b == nil {
		return
	}
	before := len(b.rows) + len(b.retired) + len(b.retiredClaims)
	b.expireRetiredLocked()
	now := d.now()
	for key, row := range b.rows {
		if !d.nativeInboxLiveLocked(row, now) {
			d.reconnectLapsedLocked(row)
			b.dropLocked(key, row)
			d.recheckMessageReceiverLocked(row.application)
		}
	}
	if before != len(b.rows)+len(b.retired)+len(b.retiredClaims) {
		b.wakeWatchLocked()
	}
}

func (b *nativeInboxBook) sourceRetired(subject rights.Subject, proc identity.Process, contextName string) bool {
	for _, source := range b.retired {
		if source.context == contextName && source.subject.Account == subject.Account && oasetup.SamePrograms(source.subject.Program, subject.Program) && sameInboxProcess(source.process, proc) {
			return true
		}
	}
	return false
}

// A presence renewal cannot erase a retired source lifetime. Its retained
// native process capture owns the fence until that exact process is gone.
func (b *nativeInboxBook) expireRetiredLocked() {
	for key, source := range b.retired {
		if retiredNativeInboxGone(source) {
			source.pin.Close()
			delete(b.retired, key)
			b.wakeWatchLocked()
		}
	}
	for key := range b.retiredClaims {
		instance, _, _ := strings.Cut(key, "\x00")
		if _, live := b.d.instances[instance]; !live {
			delete(b.retiredClaims, key)
		}
	}
}

func retiredNativeInboxGone(source *nativeInbox) bool {
	alive, err := source.pin.Alive()
	return err == nil && !alive || errors.Is(err, identity.ErrPeerGone) || errors.Is(err, identity.ErrPeerMoved)
}

func (b *nativeInboxBook) hasExpiredLocked(now time.Time, pins inboxExitSources, fallbackOnly bool) bool {
	for _, lease := range b.d.instances {
		if !fallbackOnly && lease.expiredAt(now) {
			return true
		}
	}
	for _, row := range b.rows {
		if (!fallbackOnly || pins.needsPoll(row)) && !b.d.nativeInboxLiveLocked(row, now) {
			return true
		}
	}
	for _, source := range b.retired {
		if (!fallbackOnly || pins.needsPoll(source)) && retiredNativeInboxGone(source) {
			return true
		}
	}
	for key := range b.retiredClaims {
		instance, _, _ := strings.Cut(key, "\x00")
		if _, live := b.d.instances[instance]; !fallbackOnly && !live {
			return true
		}
	}
	return false
}

// Healthy sweeps share publication custody. Expiry repeats its checks after
// acquiring write custody because an observed lease may have been renewed.
func (b *nativeInboxBook) sweep(ctx context.Context, pins inboxExitSources, fallbackOnly bool) bool {
	if !b.d.lockRead(ctx) {
		return false
	}
	expired := b.hasExpiredLocked(b.d.now(), pins, fallbackOnly)
	b.d.mu.RUnlock()
	if !expired {
		return true
	}
	if !b.d.lock(ctx) {
		return false
	}
	b.d.expireLocked()
	b.d.unlock()
	return true
}

// These recovery intervals apply to unsupported process or file notification
// and to a contended enrollment check, never to a healthy idle source.
const (
	nativeInboxLivenessTick       = 100 * time.Millisecond
	nativeInboxEnrollmentBackstop = 30 * time.Second
)

// watch owns the exact retained-process and enrollment file sources. It arms
// one timer for the next real lease/evidence expiry or an unavailable source.
func (b *nativeInboxBook) watch(ctx context.Context) {
	defer close(b.done)
	pins, enrollment := inboxExitSources{}, inboxEnrollmentSources{}
	defer func() {
		pins.reconcile(ctx, b, nil)
		enrollment.reconcile(b, nil, false)
	}()
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	var liveness, enrollmentAt time.Time
	retryEnrollment := false
	for {
		if !b.d.lockRead(ctx) {
			return
		}
		roster := make(map[*nativeInbox]struct{}, len(b.rows)+len(b.retired))
		for _, row := range b.rows {
			roster[row] = struct{}{}
		}
		for _, row := range b.retired {
			roster[row] = struct{}{}
		}
		files, missingImage := b.enrollmentFilesLocked()
		wall := time.Now()
		realDeadline := b.planWatchLocked(b.d.now())
		b.d.mu.RUnlock()

		exited, pollPins := pins.reconcile(ctx, b, roster)
		if exited {
			if !b.removeExited(ctx, pins) {
				return
			}
			continue
		}
		armed, pollEnrollment := enrollment.reconcile(b, files, retryEnrollment)
		if armed {
			// A full read covers the gap before the native sources were armed.
			b.enrollment.Request()
		}
		retryEnrollment = false
		plan := realDeadline
		if pollPins {
			if liveness.IsZero() {
				liveness = wall.Add(nativeInboxLivenessTick)
			}
			plan.include(liveness.Sub(wall))
		} else {
			liveness = time.Time{}
		}
		if pollEnrollment || missingImage {
			if enrollmentAt.IsZero() {
				enrollmentAt = wall.Add(b.d.nativeInboxEnrollmentBackstop())
			}
		} else {
			enrollmentAt = time.Time{}
		}
		wake := plan
		if !enrollmentAt.IsZero() {
			wake.include(enrollmentAt.Sub(wall))
		}
		var expires <-chan time.Time
		if wake.armed {
			delay := max(0, wake.delay-time.Since(wall))
			if timer == nil {
				timer = time.NewTimer(delay)
			} else {
				timer.Reset(delay)
			}
			expires = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-b.wake:
			if wake.armed {
				timer.Stop()
			}
			continue
		case <-expires:
			if !enrollmentAt.IsZero() && !time.Now().Before(enrollmentAt) {
				enrollmentAt = time.Time{}
				retryEnrollment = true
				b.enrollment.Request()
			}
			if plan.armed && time.Since(wall) >= plan.delay {
				if !liveness.IsZero() && !time.Now().Before(liveness) {
					liveness = time.Time{}
				}
				fallbackOnly := !realDeadline.armed || time.Since(wall) < realDeadline.delay
				if !b.sweep(ctx, pins, fallbackOnly) {
					return
				}
			}
		}
	}
}

type nativeInboxWatchPlan struct {
	delay time.Duration
	armed bool
}

func (p *nativeInboxWatchPlan) include(delay time.Duration) {
	delay = max(0, delay)
	if !p.armed || delay < p.delay {
		p.armed, p.delay = true, delay
	}
}

func (b *nativeInboxBook) planWatchLocked(now time.Time) nativeInboxWatchPlan {
	var plan nativeInboxWatchPlan
	for _, lease := range b.d.instances {
		if lease.hold != nil {
			continue
		}
		plan.include(lease.deadline.Sub(now))
	}
	for _, row := range b.rows {
		if row.pin != nil && !b.d.heldNativeInboxLocked(row) {
			if until := row.pin.EvidenceValidUntil(); !until.IsZero() {
				plan.include(until.Sub(now))
			}
		}
	}
	for key := range b.retiredClaims {
		instance, _, _ := strings.Cut(key, "\x00")
		if _, present := b.d.instances[instance]; !present {
			plan.include(0)
			break
		}
	}
	return plan
}

func (b *nativeInboxBook) wakeWatchLocked() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// recheckEnrollment is the enrollment recheck's pass. A check deferred by
// directory custody runs again after one liveness tick, so a revoke that
// waits for this pass sees its rows retired.
func (b *nativeInboxBook) recheckEnrollment(ctx context.Context) error {
	for {
		if b.checkEnrollment(ctx) {
			b.passes.Add(1)
			b.wakeWatchLocked()
			return nil
		}
		if !oasetup.SleepContext(ctx, nativeInboxLivenessTick) {
			return ctx.Err()
		}
	}
}

// requestNativeInboxEnrollment requests an enrollment pass without waiting.
func (d *applicationDirectory) requestNativeInboxEnrollment() {
	if r := d.inboxEnrollment.Load(); r != nil {
		r.Request()
	}
}

// awaitNativeInboxEnrollment requests an enrollment pass and waits for it
// within ctx. The caller holds no directory lock.
func (d *applicationDirectory) awaitNativeInboxEnrollment(ctx context.Context) error {
	r := d.inboxEnrollment.Load()
	if r == nil {
		return nil
	}
	done := make(chan error, 1)
	go func() { done <- r.RequestAndWait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// inboxEnrollmentPassKey marks an admission made by the native inbox
// enrollment pass. Enrollment writes wait for that pass, and an admission
// inside it leaves them to the pass's end.
type inboxEnrollmentPassKey struct{}

func inboxEnrollmentPass(ctx context.Context) context.Context {
	return context.WithValue(ctx, inboxEnrollmentPassKey{}, true)
}

func inboxEnrollmentPassCall(ctx context.Context) bool {
	marked, _ := ctx.Value(inboxEnrollmentPassKey{}).(bool)
	return marked
}

// discoverReinstalled runs the discovery of each reinstalled app once the
// pass has ended, one run per app at a time. Its enrollment write requests
// the next pass. The app's reconnecting helpers end only when the new
// install's connect.json names another account; a failed enrollment or
// read leaves them waiting within their bound.
func (b *nativeInboxBook) discoverReinstalled(ctx context.Context, apps map[string]bool) {
	for name := range apps {
		b.reinstallMu.Lock()
		if b.reinstalling[name] {
			b.reinstallMu.Unlock()
			continue
		}
		if b.reinstalling == nil {
			b.reinstalling = map[string]bool{}
		}
		b.reinstalling[name] = true
		b.reinstallMu.Unlock()
		go func() {
			defer func() {
				b.reinstallMu.Lock()
				delete(b.reinstalling, name)
				b.reinstallMu.Unlock()
			}()
			if b.d.enrollReinstalled(ctx, name) {
				return
			}
			if !b.d.reinstallNamesAnotherAccount(name) {
				slog.Warn("messages: a reinstalled app is not enrolled yet; its reconnecting chats keep waiting", "app", name)
				return
			}
			if !b.d.lock(ctx) {
				return
			}
			defer b.d.unlock()
			b.d.reconnectsEndedLocked(name, "its app was reinstalled and the new install does not connect it")
		}()
	}
}

type nativeInboxAdmissionCheck struct {
	admission applicationAgentAdmission
	allowed   bool
	err       error
}

// checkEnrollment captures the current admission once per application and
// native program subject; rows sharing both share the owner's answer. Each row
// still answers for its own process capture and presence lease.
func (b *nativeInboxBook) checkEnrollment(ctx context.Context) bool {
	if !b.d.lockRead(ctx) {
		return false
	}
	rows := make(map[string]*nativeInbox, len(b.rows))
	moved := map[string]bool{}
	for key, row := range b.rows {
		rows[key] = row
		if b.d.movedHelperLocked(row.process) != nil {
			moved[key] = true
		}
	}
	b.d.mu.RUnlock()
	reinstalled := map[string]bool{}
	defer b.discoverReinstalled(ctx, reinstalled)
	// An app whose chats are held by running helpers whose rows already
	// ended takes its install's discovery as its rows would: a reinstall
	// that ended the rows before its connect.json and file both stood is
	// found by a later pass.
	for _, name := range b.d.heldReinstalledApps(ctx) {
		reinstalled[name] = true
	}
	checks := map[string]nativeInboxAdmissionCheck{}
	for key, row := range rows {
		p, err := row.pin.Peer()
		var check nativeInboxAdmissionCheck
		if err == nil {
			group := row.application + "\x00" + row.subject.Account + "\x00" + row.subject.Program
			if moved[key] {
				// A moved helper shares its row subject with its successor; its
				// own peer decides its rows.
				group += "\x00" + strconv.Itoa(row.process.PID) + "\x00" + strconv.FormatInt(row.process.StartTime.UnixNano(), 10)
			}
			var seen bool
			if check, seen = checks[group]; !seen {
				check.allowed, check.err = b.d.withApplicationAgentAdmissionLock(inboxEnrollmentPass(movedHelperPresence(ctx)), p, row.application, nil, &check.admission, nil, false, b.d.tryBackgroundAgentAdmission, false)
				if errors.Is(check.err, errNativeInboxEnrollmentDeferred) {
					return false
				}
				if r := (agentReinstalled{}); errors.As(check.err, &r) {
					reinstalled[r.application] = true
				}
				checks[group] = check
			}
		} else {
			check.err = err
		}
		if !b.d.lockRead(ctx) {
			return false
		}
		current := b.rows[key] == row
		healthy := b.matchesEnrollmentLocked(row, check)
		b.d.mu.RUnlock()
		if !current || healthy {
			continue
		}
		if !b.d.lock(ctx) {
			return false
		}
		if !b.matchesEnrollmentLocked(row, check) {
			// A check that could not be read, an admission that changed, or a
			// refusal while the app stays enrolled or is being connected,
			// keeps the running process as a candidate for its chat: the
			// chat moves to the app's current helper. A refusal of an app
			// that is no longer enrolled ends the chat.
			if _, exists := b.d.instances[row.instance]; check.err != nil || check.allowed && exists || b.d.agentAppHeldLocked(row.application) {
				b.d.reconnectRetiredLocked(row, errors.Is(check.err, errAgentImageFollowing), nativeInboxRetireCause(check))
			}
			b.retireLocked(key, row)
		}
		b.d.unlock()
	}
	return true
}

// nativeInboxRetireCause names why the enrollment pass retires a row whose
// process keeps its chat: unreadable for a check that could not be read,
// refused for an admission that refused it, retired for an admission that
// changed or a new file the enrollment follows.
func nativeInboxRetireCause(check nativeInboxAdmissionCheck) string {
	switch {
	case errors.Is(check.err, errAgentImageFollowing):
		return "retired"
	case check.err != nil:
		return "unreadable"
	case !check.allowed:
		return "refused"
	}
	return "retired"
}

func (b *nativeInboxBook) matchesEnrollmentLocked(row *nativeInbox, check nativeInboxAdmissionCheck) bool {
	lease, exists := b.d.instances[row.instance]
	return check.err == nil && check.allowed && exists &&
		(lease.agentAdmission == nil || sameNativeInboxAdmission(*lease.agentAdmission, check.admission))
}

// A late observer only retires the exact occurrence it checked.
// dropLocked closes row's inbox: its pin closes, its row goes, and the
// person's start it reported goes with it.
func (b *nativeInboxBook) dropLocked(key string, row *nativeInbox) {
	row.pin.Close()
	delete(b.rows, key)
	if b.d != nil {
		// The app's row counts its open chats again.
		b.d.connections.wake()
		b.d.personTurns.endInstance(row.application, row.context, row.instance)
		b.d.chatActivities.endInstance(row.application, row.context, row.instance)
	}
}

func (b *nativeInboxBook) retireLocked(key string, row *nativeInbox) {
	if b.rows[key] == row {
		b.dropLocked(key, row)
		b.wakeWatchLocked()
		b.d.recheckMessageReceiverLocked(row.application)
	}
}

// snapshotLocked gives unlocked readers independent custody of each capture.
// Renewal can release its own pin without retiring a reader's snapshot.
func (b *nativeInboxBook) snapshotLocked(application string) ([]nativeInbox, error) {
	var rows []nativeInbox
	for _, row := range b.rows {
		if application != "" && row.application != application {
			continue
		}
		presence, ok := b.d.instances[row.instance]
		if !ok || presence.expiredAt(b.d.now()) {
			continue
		}
		pin, err := row.pin.RetainProcess()
		if err != nil {
			closeNativeInboxSnapshots(rows)
			return nil, err
		}
		copy := *row
		copy.pin = pin
		copy.held = b.d.heldNativeInboxLocked(row)
		rows = append(rows, copy)
	}
	return rows, nil
}

func closeNativeInboxSnapshots(rows []nativeInbox) {
	for _, row := range rows {
		row.pin.Close()
	}
}

// nativeInboxesEnd is a context the runtime's close of the native inboxes
// ends. Its zero value is ready.
type nativeInboxesEnd struct {
	mu     sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
}

func (e *nativeInboxesEnd) context() context.Context {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctx == nil {
		e.ctx, e.cancel = context.WithCancel(context.Background())
	}
	return e.ctx
}

func (e *nativeInboxesEnd) end() {
	e.context()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancel()
}

// nativeWaitContext is ctx ended also by the runtime's close of the native
// inboxes, so a message wait answers at the close instead of at its own end.
func (d *applicationDirectory) nativeWaitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	waiting, cancel := context.WithCancel(ctx)
	if d == nil {
		return waiting, cancel
	}
	stop := context.AfterFunc(d.nativeInboxesEnd.context(), cancel)
	return waiting, func() { stop(); cancel() }
}

func (d *applicationDirectory) closeNativeInboxes() {
	defer d.nativeInboxesEnd.end()
	d.mu.Lock()
	d.nativeInboxesClosed = true
	b := d.nativeInboxes
	if b != nil && !b.closed {
		b.closed = true
		b.cancel()
		for key, source := range b.retired {
			source.pin.Close()
			delete(b.retired, key)
		}
		for key, row := range b.rows {
			b.dropLocked(key, row)
		}
	}
	d.unlock()
	if b != nil {
		<-b.done
		d.inboxEnrollment.CompareAndSwap(b.enrollment, nil)
		b.enrollment.Stop()
	}
}

// Pure private text profile; raw values remain the routing/replay authority.
func nativeMessageText(subject, body, key string) bool {
	return utf8.ValidString(subject) && utf8.RuneCountInString(subject) <= 80 && !strings.ContainsAny(subject, "\r\n\u2028\u2029") && utf8.ValidString(body) && len(body) <= 8192 && utf8.ValidString(key) && len(key) >= 1 && len(key) <= 128
}
func nativeMessageStatus(status string) bool {
	return utf8.ValidString(status) && utf8.RuneCountInString(status) <= 200
}
func nativeMessageHeader(value string) string {
	var out []rune
	for _, r := range value {
		if !hiddenDisplayRune(r) {
			out = append(out, r)
		}
	}
	return string(out)
}
