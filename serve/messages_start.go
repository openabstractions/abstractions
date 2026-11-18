package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-identity/remote"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

type messageStartAttempt struct {
	Resource, Attempt, State string
	At                       int64
	AuditDone                bool
	// Folder is the woken conversation's folder label as its launcher
	// reported it at start, for the Activity row; never a path.
	Folder string `json:",omitempty"`
	// Delivery is how the addressed session received the turn, once the
	// launcher reported it: copy, desktop_queue, read_only or resumed.
	Delivery string `json:",omitempty"`
	// Reason is why a start that did not end ready ended as it did. A
	// refused start recorded without one predates it and is tried again.
	Reason string `json:",omitempty"`
	// RulesAt, on a work_not_allowed record, is the position of the
	// person's rules read after the pass that recorded it made its rights
	// reads (startReplaces).
	RulesAt *rightspolicy.DecisionPosition `json:",omitempty"`
	// Again is when an unsettled start may run again, and Tries how many
	// times it ran without a final answer. A start that timed out, met a
	// busy reservation or an app that has not bound yet waits for it.
	Again int64 `json:",omitempty"`
	Tries int   `json:",omitempty"`
	// Unreached counts the wakes in a row whose helper did not get ready in
	// time; it spaces their retries and counts toward no other gap.
	Unreached int `json:",omitempty"`
	// PresenceRetried marks unreached wakes that a presence change of the
	// app already started at once; until a wake reaches the helper, further
	// presence changes leave them at their gap.
	PresenceRetried bool `json:",omitempty"`
	// HostPID and HostStarted (Unix nanoseconds) name the app process the
	// start launched, so a later try never starts a second one while it runs,
	// also after the runtime restarted.
	HostPID     int   `json:",omitempty"`
	HostStarted int64 `json:",omitempty"`
}

// messageStartWaiting is a start whose app already has the chat open: the
// message waits for that chat's own reading, and no second start runs.
const messageStartWaiting = "waiting"

// messageStartAppClosed is the reason of a waiting start whose app ended
// right after OA started it.
const messageStartAppClosed = "app_closed"

// startedHostRunning reports whether the app process a start launched still
// runs; a test replaces it.
var startedHostRunning = identity.ProcessInstanceRunning

// errMessageStartLater asks the progress loop to try a start again later.
var errMessageStartLater = errors.New("messages: the start is tried again later")

// messageStartFinalRefusal reports a refusal that only the person, a removed
// app or a withdrawn permission ends a start with.
func messageStartFinalRefusal(reason string) bool {
	switch reason {
	case "running", "starting", "registration_changed", "reservation", "cancelled", "chat", "wake:" + msg.WakeOutcomeUnavailable.String():
		return false
	}
	return true
}

// messageStartAgainAt is when an unsettled start runs again after tries
// attempts: further apart each time, capped like the progress loop.
func messageStartAgainAt(now int64, tries int) int64 {
	return messageProgressRetryAt(now, max(tries, 1))
}

// messageWokenFirstGap is the gap after a closed chat's first woken turn
// that ended and left its message unread.
const messageWokenFirstGap = 4 * time.Minute

// messageWokenAgainAt is when a closed chat's turn starts again after tries
// ended turns that left the message unread: the gap from the last start
// doubles each time, with no cap of its own. The person's hourly setting
// limits on top.
func messageWokenAgainAt(lastStart int64, tries int) int64 {
	shift := min(max(tries, 1)-1, 30)
	return lastStart + (messageWokenFirstGap << shift).Milliseconds()
}

// messageStartHeldAgainAt is when a start refused "starting" is decided
// again: when the attempt that held it expires, or after the shortest
// retention when that time is not known.
func messageStartHeldAgainAt(now, heldUntil time.Time) int64 {
	if !heldUntil.After(now) {
		heldUntil = now.Add(activationRetentionFloor)
	}
	// The remaining hold is measured on the monotonic clock and added to
	// the wall clock, so a step of the wall clock cannot make it due early.
	return now.UnixMilli() + heldUntil.Sub(now).Milliseconds()
}

// againMessageStart decides an unsettled start: nil when a new attempt may
// run, errMessageStartLater while it waits, and the chat's own reading when
// it is open. A program of the receiver that still runs is never started a
// second time.
func (h *applicationsHost) againMessageStart(ctx context.Context, key string, r *messageRecord, reached func() (bool, error)) (*messageRecord, error) {
	now := h.messages.now().UnixMilli()
	if now < r.Start.Again {
		return nil, errMessageStartLater
	}
	if _, running := h.messageStartsInFlight.Load(r.Start.Attempt); running {
		return nil, errMessageStartLater
	}
	if open, err := reached(); err == nil && open {
		return nil, h.settleMessageStart(ctx, key, r, func(start *messageStartAttempt) { start.State = messageStartWaiting })
	}
	woken := false
	if request, err := decodeRetainedMessageRequest(r.Spec); err == nil {
		woken = messageCanonicalChatContext(request.Context)
	}
	if woken && r.Start.HostPID > 0 && startedHostRunning(identity.Process{PID: r.Start.HostPID, StartTime: time.Unix(0, r.Start.HostStarted)}) {
		// Waiting for the chat's running turn is no try; its end wakes the
		// chat's messages. A woken chat's integration helper runs all the
		// time and answers busy itself, so its running holds nothing here.
		return nil, errMessageChatHeld
	}
	if running, err := h.inboxReceiverRunning(ctx, r); !woken && (err != nil || running || r.Start.HostPID > 0 && startedHostRunning(identity.Process{PID: r.Start.HostPID, StartTime: time.Unix(0, r.Start.HostStarted)})) {
		if err := h.settleMessageStart(ctx, key, r, func(start *messageStartAttempt) {
			start.Tries++
			start.Again = messageStartAgainAt(now, start.Tries)
		}); err != nil {
			return nil, err
		}
		return nil, errMessageStartLater
	}
	// A closed chat's woken turn ends by itself, so its ended process says
	// nothing about an app closed right after its start: the start is
	// decided again under its tries and hourly reservation.
	if r.Start.HostPID > 0 && !woken {
		// The app OA started has ended without opening the chat. Starting it
		// again would flash a window each time; the message waits until the
		// person opens the app, which opens the chat's inbox.
		log.Printf("messages: %s closed right after OA started it for message %s; the message waits until the app is opened", r.Receiver, key)
		// Senders and the Panel read the reason until the chat takes a turn.
		if request, err := decodeRetainedMessageRequest(r.Spec); err == nil {
			receiving := messageStateReceiver(r, request)
			if err := h.messages.recordChatWakeBlockedReason(ctx, receiving.Account, receiving.Program, receiving.Context, msg.WakeBlockedAppClosed); err != nil && h.report != nil {
				h.report(fmt.Errorf("messages: chat wake blocked record: %w", err))
			}
		}
		return nil, h.settleMessageStart(ctx, key, r, func(start *messageStartAttempt) {
			start.State, start.Reason, start.Again = messageStartWaiting, messageStartAppClosed, 0
		})
	}
	log.Printf("messages: starting %s again for message %s after %d unsettled attempts", r.Receiver, key, r.Start.Tries)
	if h.directory != nil {
		if err := h.directory.releaseMessageStart(ctx, r.Start.Attempt); err != nil {
			return nil, err
		}
	}
	// The record keeps this attempt until the next claim replaces it, so
	// the ended turns stay counted across a restart.
	fresh, err := h.messages.readRecord(ctx, key)
	if err != nil || fresh == nil {
		return nil, err
	}
	return fresh, nil
}

// settleMessageStart edits this record's current start and writes its audit.
func (h *applicationsHost) settleMessageStart(ctx context.Context, key string, r *messageRecord, edit func(*messageStartAttempt)) error {
	if err := h.messages.updateMessageNotice(ctx, key, r.Token, func(current *messageRecord) {
		if current.Start != nil && current.Start.Attempt == r.Start.Attempt {
			edit(current.Start)
			current.Start.AuditDone = false
		}
	}); err != nil {
		return err
	}
	current, err := h.messages.readRecord(ctx, key)
	if err != nil || current == nil {
		return err
	}
	return h.flushMessageStartAudit(ctx, key, current)
}

// The delivery words stored records may carry from earlier releases. A
// desktop_queue turn runs in the person's desktop app, where OA cannot stop
// it; a read_only turn was a headless resume while the app was closed.
const (
	messageStartDesktopQueue  = "desktop_queue"
	messageStartReadOnly      = "read_only"
	messageStartDeliveredCopy = "copy"
	// messageStartResumed: a closed chat answered in place while no host
	// process ran.
	messageStartResumed = "resumed"
)

func validMessageStartDelivery(mode string) bool {
	return mode == messageStartDesktopQueue || mode == messageStartReadOnly || mode == messageStartDeliveredCopy || mode == messageStartResumed
}

// messageStartFolderLimit bounds the retained label; the launcher sends the
// folder's last segment only.
const messageStartFolderLimit = 256

// Start states that run no turn. The person and the hop limit set stopped and
// hop_limit, and the question waits for an open inbox. work_not_allowed is a
// message whose chat's program runs every woken turn with all its own tools
// and whose sender the person has not let give it work. It is decided again
// at each pass, and the person's Allow starts a turn for it.
const (
	messageStartStopped        = "stopped"
	messageStartHopLimit       = "hop_limit"
	messageStartWorkNotAllowed = "work_not_allowed"
)

type messageStartCharge struct {
	Key, Token string
	At         int64
}

func validMessageStart(start *messageStartAttempt, kind msg.Kind) bool {
	_, resource := grants.MessageStartResource(start.Resource)
	return (kind == msg.KindQuestion || kind == msg.KindNote) && resource && oasetup.AgentHex(start.Attempt, 32) && start.At > 0 && len(start.State) <= 64 && len(start.Folder) <= messageStartFolderLimit && utf8.ValidString(start.Folder) && (start.Delivery == "" || validMessageStartDelivery(start.Delivery))
}

func messageStartAttemptID(key, token string) string {
	return messageDigest(key + "\x00" + token + "\x00receiver-start")
}

// messageStartWording is the consent sentence a start permit is granted
// under: the question's words with the receiver's display name as a slot the
// popup fills in, and the catalogue's disclosure, both owned by grants. The
// resource binds it with the receiver's program, enrollment and recipe, so a
// permit granted under an earlier sentence no longer matches and the person
// is asked again once (VISION 2026-10-31), while renaming the app's title
// asks nothing. One permit per direction covers attach and the recipe's own
// conversation alike.
func messageStartWording() string {
	verb, object := grants.MessageStartWords(grants.MessageStartDisplaySlot)
	definition, _ := grants.PermissionDefinition(grants.ApplicationMessageStartAction)
	return verb + "\x00" + object + "\x00" + grants.MessageStartBody(grants.MessageStartDisplaySlot) + "\x00" + definition.Disclosure
}

// messageStartPreviousWording is the consent sentence permits were granted
// under before the 2026-11-10 popup wording.
func messageStartPreviousWording() string {
	verb, object := grants.MessageStartPreviousWords(grants.MessageStartDisplaySlot)
	definition, _ := grants.PermissionDefinition(grants.ApplicationMessageStartAction)
	return verb + "\x00" + object + "\x00" + definition.Disclosure
}

// A start permit names the receiver by the name its grants are under and
// binds the question's sentence. The sender is the rule's subject. Which
// programs hold the two names is decided by the registry's admission and the
// rights' subject moves, and every start revalidates the sender's capture
// and the receiver's program, enrollment, registration and recipe before it
// runs.
func messageStartResource(receiver string) string {
	return messageStartResourceWorded(receiver, messageStartWording())
}

func messageStartResourceWorded(receiver, wording string) string {
	raw, _ := json.Marshal([]any{"start", wording})
	return "app:" + receiver + "/start:" + messageDigest(string(raw))
}

// messagePairedStartResource admits a paired PC's sender by its
// runtime's pinned subject and current pairing generation, never by the
// program name it claims. A new pairing asks again.
func messagePairedStartResource(peerKey, generation, receiver string) string {
	raw, _ := json.Marshal([]any{"paired", peerKey, generation, messageStartWording()})
	return "app:" + receiver + "/start:" + messageDigest(string(raw))
}

// earlierPairedStartResource is a paired PC's start resource as 0.9.0
// and its previews computed it.
func earlierPairedStartResource(peerKey, generation string, target applicationMessageStartRequest) string {
	raw, _ := json.Marshal(append(append([]any{"paired", peerKey, generation}, earlierStartTarget(target)...), messageStartWording()))
	return "app:" + target.Application + "/start:" + messageDigest(string(raw))
}

// messageStartFamily is the prefix of every start resource naming receiver.
func messageStartFamily(receiver string) string { return "app:" + receiver + "/start:" }

// earlierStartTarget is the receiver as 0.9.0 and its previews bound it into
// a start permit: its program, enrollment, registration and recipe.
func earlierStartTarget(target applicationMessageStartRequest) []any {
	return []any{target.Application, target.Program, target.ProgramKey, target.EnrollmentRevision, target.PermitRegistration, target.PermitRecipe, target.Session, target.Context}
}

// earlierStartLegacyTarget is the receiver as permits named it before the
// saved command identity was left out.
func earlierStartLegacyTarget(target applicationMessageStartRequest) []any {
	return []any{target.Application, target.Program, target.ProgramKey, target.EnrollmentRevision, target.RegistrationBinding, target.ProfileFingerprint, target.Session, target.Context}
}

// earlierStartResourceWorded is a start resource as 0.9.0 and its previews
// computed it under wording.
func earlierStartResourceWorded(source applications.CapturedAgentApplication, target applicationMessageStartRequest, wording string) string {
	raw, _ := json.Marshal(append(append([]any{source}, earlierStartTarget(target)...), wording))
	return "app:" + target.Application + "/start:" + messageDigest(string(raw))
}

// earlierStartLegacyResource is the resource of a permit granted before the
// sentence was bound. It is read only so that a person's "Never allow" under
// the earlier sentence stays in force; it never admits a start.
func earlierStartLegacyResource(source applications.CapturedAgentApplication, target applicationMessageStartRequest) string {
	raw, _ := json.Marshal(append([]any{source}, earlierStartLegacyTarget(target)...))
	return "app:" + target.Application + "/start:" + messageDigest(string(raw))
}

// messageStartConsent names who may start a receiver and under which
// resource. current re-proves that sender before dispatch.
type messageStartConsent struct {
	subject  rights.Subject
	resource string
	// earlier are the resources earlier releases computed for this sender
	// and receiver. They are read only for a person's Never allow.
	earlier []string
	current func(context.Context) error
}

func (h *applicationsHost) messageStartConsent(ctx context.Context, r *messageRecord, target applicationMessageStartRequest) (messageStartConsent, bool) {
	consent, err := h.captureMessageStartConsent(ctx, r, target)
	return consent, err == nil
}

func (h *applicationsHost) captureMessageStartConsent(ctx context.Context, r *messageRecord, target applicationMessageStartRequest) (messageStartConsent, error) {
	if p := r.Actor.Remote; p != nil {
		// The subject is the receiver-derived pinned key; Application and
		// ProgramLabel are the paired runtime's claims and decide nothing.
		if r.Actor.Program != remote.SubjectPrefix+p.PeerKey || !remote.ValidSubjectProgram(r.Actor.Program) {
			return messageStartConsent{}, errMessageStartIneligible
		}
		current := func(checkCtx context.Context) error {
			return messageGeneration(checkCtx, h.messagePairing, p.PeerKey, p.Generation)
		}
		if err := current(ctx); err != nil {
			// A stale generation is a definite mismatch. The same
			// errPairingState value can also wrap a native read failure.
			if errors.Is(err, errPairingRevision) {
				return messageStartConsent{}, errMessageStartIneligible
			}
			return messageStartConsent{}, err
		}
		return messageStartConsent{subject: rights.Subject{Account: r.Actor.Account, Program: r.Actor.Program}, resource: messagePairedStartResource(p.PeerKey, p.Generation, target.Application),
			earlier: []string{earlierPairedStartResource(p.PeerKey, p.Generation, target)}, current: current}, nil
	}
	var sourceImage applicationAgentImage
	source := h.directory.currentAgentEnrollmentImage(ctx, r.Actor.Application, &sourceImage)
	if source.Outcome == applications.OutcomeUnavailable {
		return messageStartConsent{}, errors.New("messages: startup sender enrollment unavailable")
	}
	if source.Enrollment == nil || source.Enrollment.State != applications.AgentEnrollmentStateEnrolled || !oasetup.SamePrograms(sourceImage.Program, r.Actor.Program) {
		return messageStartConsent{}, errMessageStartIneligible
	}
	captured := capturedMessageAgent(*source.Enrollment, sourceImage)
	subject := rights.Subject{Account: r.Actor.Account, Program: r.Actor.ObservedProgram}
	if subject.Program == "" {
		subject.Program = r.Actor.Program
	}
	return messageStartConsent{subject: subject, resource: messageStartResource(target.Application), earlier: []string{earlierStartResourceWorded(captured, target, messageStartWording()),
		earlierStartResourceWorded(captured, target, messageStartPreviousWording()), earlierStartLegacyResource(captured, target)}, current: func(checkCtx context.Context) error {
		var image applicationAgentImage
		native := h.directory.currentAgentEnrollmentImage(checkCtx, r.Actor.Application, &image)
		if native.Outcome == applications.OutcomeUnavailable {
			return errors.New("messages: startup sender enrollment unavailable")
		}
		if native.Enrollment == nil || capturedMessageAgent(*native.Enrollment, image) != captured {
			return errors.New("messages: startup sender changed")
		}
		return nil
	}}, nil
}

// messageStartDecision decides a start permit for consent. A start runs only
// when it is permitted under the current sentence. While it is not granted,
// earlierDenied reports a "Never allow" given under an earlier form, which
// stays in force: nobody is asked again. A permit given under an earlier
// sentence does not carry over and is asked again once.
// messageStartClaiming, when set, runs as a pass that decided its start
// permitted is about to claim it. Only tests set it.
var messageStartClaiming func(key string)

// messageRulesPosition is the current position of the person's rules, read
// ahead of a pass's rights reads. It reports false when the rules cannot be
// read or keep no order.
func (h *applicationsHost) messageRulesPosition(ctx context.Context) (rightspolicy.DecisionPosition, bool) {
	if h.messageRights == nil || h.messageRights.policy == nil {
		return rightspolicy.DecisionPosition{}, false
	}
	at, err := h.messageRights.policy.DecisionPositionContext(ctx)
	return at, err == nil && at.Epoch != ""
}

// startReplaces reports whether a pass whose rights reads started at from,
// and which read the message's start as read (nil when it read none), may
// replace the work_not_allowed record prior with its claim. A pass that read
// that very record replaces it: its rules reads came after the record's.
// Otherwise prior's position decides: the pass's reads started at or after
// the position read once the recording pass had made its reads, in the same
// order of the rules. A pass that read older rules, a record without a
// position (rules without an order, a record from an earlier release, an
// open chat's record) or one from another order of the rules (a file reset
// or replaced since) is no replacement; a pass that reads the record is.
// No Allow is lost: the pass a commit triggers starts after that commit.
func startReplaces(prior, read *messageStartAttempt, from rightspolicy.DecisionPosition, known bool) bool {
	if read != nil && read.Attempt == prior.Attempt && read.State == prior.State && read.At == prior.At {
		return true
	}
	return prior.RulesAt != nil && known && from.NotBefore(*prior.RulesAt)
}

func (h *applicationsHost) messageStartDecision(ctx context.Context, consent messageStartConsent) (decision rights.Decision, earlierDenied bool) {
	decision = h.messageRights.decide(ctx, consent.subject, grants.ApplicationMessageStartAction, consent.resource)
	if decision.Outcome != rights.DecisionOutcomeNotGranted {
		return decision, false
	}
	for _, earlier := range consent.earlier {
		if earlier != "" && h.messageRights.decide(ctx, consent.subject, grants.ApplicationMessageStartAction, earlier).Outcome == rights.DecisionOutcomeDenied {
			return decision, true
		}
	}
	return decision, false
}

// messageStartSubject is the subject a start permit is decided for, as
// messageStartConsent names it.
func messageStartSubject(actor messageActor) string {
	if actor.Remote == nil && actor.ObservedProgram != "" {
		return actor.ObservedProgram
	}
	return actor.Program
}

func (s *messageStore) currentMessageStartCharge(ctx context.Context, key string, r *messageRecord) error {
	raw, err := cas.ReadLimitContext(ctx, s.pairPath(r.Actor, r.Receiver), messageIndexLimit)
	if err != nil {
		return err
	}
	p, err := readMessagePair(raw)
	if err != nil {
		return err
	}
	for _, charge := range p.Starts {
		if charge.Key == key && charge.Token == r.Token {
			return nil
		}
	}
	return errors.New("messages: startup pair admission ended")
}

// Active launch attempts are recorded on the pair so each is charged once;
// the pair keeps no count limit of its own. Loop detection and the wake hop
// limit stop agents that wake each other, and the person's hourly setting
// bounds starts.
func (s *messageStore) chargeMessageStart(ctx context.Context, key string, r *messageRecord) (bool, error) {
	allowed := false
	now := s.now().UnixMilli()
	err := cas.ChangeLimitContext(ctx, s.pairPath(r.Actor, r.Receiver), messageIndexLimit, func(raw []byte) ([]byte, error) {
		p, err := readMessagePair(raw)
		if err != nil {
			return nil, err
		}
		for _, charge := range p.Starts {
			if charge.Key == key && charge.Token == r.Token {
				allowed = true
				return raw, nil
			}
		}
		if err = s.recoverPair(ctx, &p, now); err != nil {
			return nil, err
		}
		current, err := s.readRecord(ctx, key)
		if err != nil || current == nil || current.Alias || current.Token != r.Token {
			return nil, errors.New("messages: startup canonical charge unavailable")
		}
		if len(p.Starts) >= messageIndexEntries {
			// The oldest recorded starts drop out so the pair stays readable
			// and the newest still count.
			log.Printf("messages: start records of one pair reached %d; the oldest drop out", messageIndexEntries)
			p.Starts = slices.Clone(p.Starts[len(p.Starts)-messageIndexEntries+1:])
		}
		p.Starts = append(p.Starts, messageStartCharge{key, r.Token, now})
		allowed = true
		return json.Marshal(p)
	})
	return allowed, err
}

var errMessageStartIneligible = errors.New("messages: startup is ineligible")

func retryMessageStart(err error) error {
	if errors.Is(err, errMessageStartIneligible) {
		return nil
	}
	return err
}

func (h *applicationsHost) messageStartEligible(ctx context.Context, key string, r *messageRecord) error {
	current, err := h.messages.readRecord(ctx, key)
	if err != nil {
		return err
	}
	if current == nil || current.Token != r.Token || current.Alias || current.Control || current.Acked || current.ExpiresUnixMs <= h.messages.now().UnixMilli() {
		return errMessageStartIneligible
	}
	request, err := decodeRetainedMessageRequest(current.Spec)
	if err != nil {
		return err
	}
	if current.Actor.Remote != nil && !messageCanonicalChatContext(request.Context) {
		return errMessageStartIneligible
	}
	settings, err := h.readMessageStartSettings(ctx, strings.TrimPrefix(request.To, "app:"))
	if err != nil {
		return err
	}
	if !settings.permits(request.Kind) || request.Kind == msg.KindQuestion && request.AnswerByUnixMs <= h.messages.now().UnixMilli() {
		return errMessageStartIneligible
	}
	state, permitted, err := h.reconcileMessageState(ctx, key, current)
	if err != nil {
		return err
	}
	if !permitted || state.Held || state.Refused || messageTerminal(state.TaskState) {
		return errMessageStartIneligible
	}
	return ctx.Err()
}

func (h *applicationsHost) progressMessageStart(ctx context.Context, key string, r *messageRecord) (err error) {
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		return err
	}
	// A paired sender may wake an existing conversation only; the recipe's own
	// headless start stays with native senders on this PC.
	if !messageStartKind(request.Kind.String()) || r.Actor.Remote != nil && !messageCanonicalChatContext(request.Context) || r.Alias || r.Control {
		return nil
	}
	// The rules this pass reads stand at or after this position.
	rulesFrom, rulesKnown := h.messageRulesPosition(ctx)
	canonical := messageCanonicalChatContext(request.Context)
	application := strings.TrimPrefix(request.To, "app:")
	attach := request.Context
	if !canonical {
		attach = ""
	}
	var replaced messageStartAttempt
	reached := func() (bool, error) {
		if attach == "" {
			return h.inboxReceiverRunning(ctx, r)
		}
		return h.directory.messageContextOpen(ctx, application, attach)
	}
	if r.Start != nil && canonical && r.Start.State == messageStartWaiting {
		// The message waited for its chat, open or running a turn. Once the
		// chat has closed with the message unread, the chat is woken again.
		if open, err := reached(); err == nil && !open {
			if err := h.settleMessageStart(ctx, key, r, func(start *messageStartAttempt) {
				start.State, start.Again = "unknown", h.messages.now().UnixMilli()
			}); err != nil {
				return err
			}
			if fresh, err := h.messages.readRecord(ctx, key); err == nil && fresh != nil {
				r = fresh
			}
		}
	}
	if r.Start != nil && canonical && r.Start.State == "ready" && r.Start.HostPID > 0 {
		// The turn OA launched for a closed chat has ended, its process gone,
		// and left this message unread: that counts as one try, and the chat
		// is woken again after a gap that doubles from its last start. An
		// integration's turn runs under its helper and leaves no process of
		// its own here; its message waits for the chat as before.
		if _, running := h.messageStartsInFlight.Load(r.Start.Attempt); !running && !startedHostRunning(identity.Process{PID: r.Start.HostPID, StartTime: time.Unix(0, r.Start.HostStarted)}) {
			if open, err := reached(); err == nil && !open {
				if err := h.settleMessageStart(ctx, key, r, func(start *messageStartAttempt) {
					start.State, start.Reason, start.HostPID, start.HostStarted = "unknown", "", 0, 0
					start.Tries++
					start.Again = messageWokenAgainAt(start.At, start.Tries)
				}); err != nil {
					return err
				}
				if fresh, err := h.messages.readRecord(ctx, key); err == nil && fresh != nil {
					r = fresh
				}
			}
		}
	}
	if r.Start != nil && (r.Start.State == "unknown" && r.Start.Again != 0 || r.Start.State == "refused" && r.Start.Reason == "") {
		fresh, err := h.againMessageStart(ctx, key, r, reached)
		if err != nil || fresh == nil {
			return err
		}
		if fresh.Start == nil || fresh.Start.Attempt != r.Start.Attempt {
			return nil
		}
		// The new claim replaces this attempt and keeps its tries.
		replaced = *fresh.Start
		copied := *fresh
		copied.Start = nil
		r = &copied
	}
	if r.Start != nil && r.Start.State == messageStartWorkNotAllowed && replaced.Attempt == "" {
		// Decided again: a claim replaces this attempt.
		replaced = *r.Start
		copied := *r
		copied.Start = nil
		r = &copied
	}
	if r.Start != nil && r.Start.State != "" {
		if canonical {
			log.Printf("messages: no wake for %s chat %s: a start was already decided (%s)", request.To, request.Context, r.Start.State)
		}
		return h.flushMessageStartAudit(ctx, key, r)
	}
	coldClaimed := false
	if canonical {
		// Canonical notices follow this decision, including a disabled recipe
		// or ineligible start. An unrelated live chat is no wake.
		defer func() {
			if !coldClaimed {
				err = errors.Join(err, h.progressMessageNotifications(ctx, key, r))
			}
		}()
	}
	// Where starts are limited to existing chats, only a retained chat is
	// woken; the question to any other context waits for its inbox.
	if h.directory != nil && h.directory.messageStartChatsOnly && !canonical {
		return nil
	}
	// An attach context starts its own session even while other sessions of
	// the same agent run; only an open inbox for that session suppresses it.
	// skip logs why a message to a known chat starts no turn, so the log
	// answers what a sender's send does not.
	skip := func(why string) error {
		if canonical {
			log.Printf("messages: no wake for %s chat %s: %s", application, attach, why)
		}
		return nil
	}
	// A running receiver or an open session needs no start. The in-memory
	// presence check precedes the eligibility check, whose fresh consent read
	// verifies both agents' images, so a pass over many pending questions to a
	// running receiver performs none. A presence error waits for eligibility.
	if running, err := reached(); err == nil && running {
		return skip("the chat is open")
	}
	if canonical {
		// The chat waits at most until the message ends.
		until := r.ExpiresUnixMs
		if request.AnswerByUnixMs > 0 && request.AnswerByUnixMs < until {
			until = request.AnswerByUnixMs
		}
		reconnecting, err := h.directory.chatReconnecting(ctx, application, attach, time.UnixMilli(until))
		if err != nil {
			return err
		}
		if reconnecting {
			return skip("the chat's helper is reconnecting")
		}
	}
	if err := h.messageStartEligible(ctx, key, r); err != nil {
		if errors.Is(err, errMessageStartIneligible) {
			return skip("the message is not eligible")
		}
		return err
	}
	settings, err := h.readMessageStartSettings(ctx, application)
	if err != nil || !settings.permits(request.Kind) {
		if err == nil {
			return skip("start settings refuse " + request.Kind.String())
		}
		return err
	}
	// Presence is read again after the eligibility read, as before.
	if running, err := reached(); err != nil || running {
		if err == nil {
			return skip("the chat is open")
		}
		return err
	}
	target, err := h.directory.prepareMessageStart(ctx, application)
	if err != nil {
		if errors.Is(err, errMessageStartIneligible) {
			return skip("no start target: " + err.Error())
		}
		return err
	}
	if target.Integration != nil && !canonical {
		// An integration's wake reaches an existing chat only.
		return nil
	}
	session, known := applicationAttachSession{}, attach == ""
	wakeAsks := false
	// A woken turn's level is the level of the earliest waiting message the
	// chat can hold; runLead is that
	// message. A message the chat cannot hold starts no turn.
	turnFull, runLead := false, ""
	if canonical && target.Integration != nil {
		if err := target.Integration.proofUnknown; err != nil {
			// A proof that could not be read now is no answer: the start
			// is decided again later, and nobody is asked.
			return fmt.Errorf("messages: the declaration of %s could not be proven now: %w", application, err)
		}
		receiving := messageStateReceiver(r, request)
		holdsReply := target.Integration.holdsReplyOnly()
		// The declaration read when the start was prepared decides the
		// turn's level and its wake.
		wake := receiverWake{declared: target.Integration}
		turnFull = h.messageToolLevel(ctx, r, receiving.Account, application, target.Descriptor.Program, wake)
		runLead = key
		if turnFull || holdsReply {
			leadKey, _, leadFull, found, err := h.chatRunLead(ctx, receiving, target.Descriptor.Program, holdsReply, wake)
			if err != nil {
				return fmt.Errorf("messages: earliest waiting message of %s: %w", application, err)
			}
			if found {
				turnFull, runLead = leadFull, leadKey
			}
		}
		// An integration wakes its own chats. The decision reads the
		// integration's published host version; outside tested, or with
		// wake off, the question waits for the chat and nobody is asked.
		on, askFullTools, err := h.decideIntegrationWake(ctx, r, application, target.Session, target, turnFull)
		if err != nil {
			// A wake decision that could not be read is no decision: the
			// message is decided again when its app changes or the read
			// succeeds.
			return fmt.Errorf("messages: wake decision for %s: %w", application, err)
		}
		if !on && !askFullTools {
			return skip("wake is off for this sender")
		}
		// A wake that is off only for the sender's full-tools rule goes on
		// through the start's other checks; the person is asked once they
		// all permit the start.
		wakeAsks = !on
		session, known = applicationAttachSession{Context: attach}, true
		// Activity names the chat's folder by its last element, read from
		// the chat binding this runtime keeps; an unreadable binding leaves
		// it unnamed.
		if chat, err := h.messages.wakeChat(ctx, h.directory.owner, r.Receiver, attach); err != nil {
			log.Printf("messages: no folder for %s chat %s in Activity: %v", application, attach, err)
		} else if chat.Launch != nil && chat.Launch.Cwd != "" {
			session.Folder = filepath.Base(chat.Launch.Cwd)
		}
	}
	targetCounts := false
	if known {
		if targetCounts, err = h.messages.inboxProgramCounts(ctx, r.Actor.Account, target.Program, request.Context, r.Receiver); err != nil {
			return retryMessageStart(err)
		}
	}
	if !known || attach == "" && target.Context != request.Context || !targetCounts {
		return skip("the start target is not this chat's program")
	}
	if err := target.Validate(ctx); err != nil {
		return retryMessageStart(err)
	}
	consent, err := h.captureMessageStartConsent(ctx, r, target)
	if err != nil {
		return retryMessageStart(err)
	}
	resource, subject := consent.resource, consent.subject
	if !messageChainWakes(r) {
		// A turn this far down a chain of woken turns wakes nobody; Activity
		// shows the refusal with the chain, and the question waits for an
		// open inbox. No person is asked for a start that would not run.
		attempt := &messageStartAttempt{Resource: resource, Attempt: messageStartAttemptID(key, r.Token), At: h.messages.now().UnixMilli(), Folder: session.Folder, State: messageStartHopLimit}
		if err := h.messages.updateMessageNotice(ctx, key, r.Token, func(current *messageRecord) {
			if current.Start == nil {
				current.Start = attempt
			}
		}); err != nil {
			return err
		}
		// The sender and the Panel read why no app opens, until the chat
		// takes a turn.
		if request, err := decodeRetainedMessageRequest(r.Spec); err == nil {
			receiving := messageStateReceiver(r, request)
			if err := h.messages.recordChatWakeBlockedReason(ctx, receiving.Account, receiving.Program, receiving.Context, msg.WakeBlockedHopLimit); err != nil && h.report != nil {
				h.report(fmt.Errorf("messages: chat wake blocked record: %w", err))
			}
		}
		current, err := h.messages.readRecord(ctx, key)
		if err != nil || current == nil {
			return err
		}
		return h.flushMessageStartAudit(ctx, key, current)
	}
	decision, earlierDenied := h.messageStartDecision(ctx, consent)
	if decision.Outcome == rights.DecisionOutcomeUnavailable {
		return errors.New("messages: startup permission unavailable")
	}
	if wakeAsks {
		// A reply-only message in a chat whose program keeps its own tools
		// starts no turn and raises no start question. A local sender the
		// start permit does not refuse gets the full-tools question once;
		// the person's Allow starts a turn through this start path, start
		// permit included.
		if r.Actor.Remote == nil && !earlierDenied && (decision.Outcome == rights.DecisionOutcomePermitted || decision.Outcome == rights.DecisionOutcomeNotGranted) {
			h.askWakeFullTools(ctx, r, application, target)
		}
		if err := h.recordWorkNotAllowed(ctx, key, r, resource, session.Folder, true); err != nil {
			return err
		}
		return skip("wake is off for this sender")
	}
	if decision.Outcome == rights.DecisionOutcomeNotGranted {
		if earlierDenied {
			return nil
		}
		if r.Actor.Remote != nil {
			// Attach from a paired PC stays off until the person here
			// allows it, in a question naming that computer.
			if _, err := h.pairedPermissionQuestion(ctx, subject, grants.ApplicationMessageStartAction, resource, r.Actor.Remote.PeerKey, r.Actor.Remote.PeerLabel, r.Actor.Remote.ProgramLabel, nil); err != nil && h.report != nil {
				h.report(err)
			}
			return nil
		}
		if h.messageRights.firstUse != nil {
			h.messageRights.firstUse(ctx, subject, func() asks.Publisher { return asks.Publisher{} }, grants.ApplicationMessageStartAction, resource)
		}
		return nil
	}
	if decision.Outcome != rights.DecisionOutcomePermitted {
		return nil
	}
	// A closed chat has at most one woken turn at a time, and it reads every
	// waiting message. The chat is reserved here, in the step that decides
	// the launch; another message to it is tried again later, when the turn
	// has read it or the chat is open. The reservation ends with the start
	// task, so a turn that fails or never becomes ready, and a runtime
	// restart, leave the chat free for its next start.
	chatWake := ""
	handedOff := false
	var reserved *byte
	if canonical {
		chatWake = r.Receiver + "\x00" + attach
		// A woken turn outlives a runtime restart: a retained start of this
		// chat whose launched process still runs holds the chat too. An
		// integration's wake records its own helper host, not the turn, so
		// only a launched start is read here.
		waiter := messageExpiryIdentity{key, r.Token}
		if target.Integration == nil {
			pid, started, err := h.chatTurnRunning(ctx, r.Receiver, attach, key)
			if err != nil {
				return err
			}
			if pid > 0 {
				log.Printf("messages: %s chat %s has a woken turn running; message %s waits for it", application, attach, key)
				if !h.waitChatTurn(chatWake, waiter, pid, started) {
					return errMessageStartLater
				}
				return errMessageChatHeld
			}
		}
		// Each pass holds its own token, so only the pass that took the
		// reservation ends it.
		token := new(byte)
		if _, taken := h.messageChatWakes.LoadOrStore(chatWake, token); taken {
			log.Printf("messages: %s chat %s has a woken turn starting; message %s waits for it", application, attach, key)
			h.addChatWaiter(chatWake, waiter)
			if _, still := h.messageChatWakes.Load(chatWake); !still {
				// The turn ended while this message was being added.
				h.releaseChatWaiters(chatWake)
			}
			return errMessageChatHeld
		}
		reserved = token
		defer func() {
			if !handedOff {
				h.endChatWake(chatWake, token)
			}
		}()
	}
	// An integration's helper takes one wake at a time. A message for
	// another chat of a helper whose wake is running waits as its record and
	// is handed back to the progress loop when that wake has its answer.
	helperWake := ""
	var helperToken *byte
	if canonical && target.Integration != nil {
		receiving := messageStateReceiver(r, request)
		helperWake = "helper\x00" + receiving.Account + "\x00" + target.Session + "\x00" + application
		token := new(byte)
		if _, taken := h.messageChatWakes.LoadOrStore(helperWake, token); taken {
			log.Printf("messages: %s has a wake running; message %s waits for it", application, key)
			h.addChatWaiter(helperWake, messageExpiryIdentity{key, r.Token})
			if _, still := h.messageChatWakes.Load(helperWake); !still {
				h.releaseChatWaiters(helperWake)
			}
			return errMessageChatHeld
		}
		helperToken = token
		defer func() {
			if !handedOff {
				h.endChatWake(helperWake, token)
			}
		}()
	}
	if messageStartClaiming != nil {
		messageStartClaiming(key)
	}
	attempt := &messageStartAttempt{Resource: resource, Attempt: messageStartAttemptID(key, r.Token), At: h.messages.now().UnixMilli(), Folder: session.Folder}
	if err = h.messages.updateMessageNotice(ctx, key, r.Token, func(current *messageRecord) {
		var read *messageStartAttempt
		if replaced.Attempt != "" {
			read = &replaced
		}
		switch prior := current.Start; {
		case prior == nil:
			current.Start = attempt
		case prior.State == messageStartWorkNotAllowed && prior.Attempt == attempt.Attempt:
			// This pass decided the start permitted, whatever record it read
			// first (startReplaces).
			if startReplaces(prior, read, rulesFrom, rulesKnown) {
				attempt.Tries, attempt.Unreached, attempt.PresenceRetried = prior.Tries, prior.Unreached, prior.PresenceRetried
				current.Start = attempt
			}
		case read != nil && prior.Attempt == read.Attempt && prior.State == read.State && prior.At == read.At:
			// Only the exact start this pass read: a claim another pass made
			// since stays, so one Allow wakes the chat once.
			attempt.Tries, attempt.Unreached, attempt.PresenceRetried = replaced.Tries, replaced.Unreached, replaced.PresenceRetried
			current.Start = attempt
		}
	}); err != nil {
		return err
	}
	current, err := h.messages.readRecord(ctx, key)
	if err != nil || current == nil || current.Start == nil {
		return err
	}
	if current.Start.Resource != resource || current.Start.State != "" {
		if canonical && current.Start.State == messageStartWorkNotAllowed {
			log.Printf("messages: no wake for %s chat %s: work_not_allowed stands; this pass read neither that record nor rules committed after it", application, attach)
		}
		return nil
	}
	charged, err := h.messages.chargeMessageStart(ctx, key, current)
	if err != nil || !charged {
		return err
	}
	// Retain uncertainty before handing an effect to Applications. A competing
	// progress worker or a restarted process observes this same canonical claim.
	// The claim carries its retry time: a start whose task never records an
	// outcome, because its time ran out or the runtime stopped, is decided
	// again once the start's own time limit has passed.
	claimed := false
	again := h.messages.now().Add(h.messageStartBound(target)).UnixMilli()
	if err = h.messages.updateMessageNotice(ctx, key, r.Token, func(record *messageRecord) {
		if record.Start != nil && record.Start.Attempt == current.Start.Attempt && record.Start.State == "" {
			record.Start.State = "unknown"
			record.Start.Again = again
			claimed = true
		}
	}); err != nil || !claimed {
		return err
	}
	coldClaimed = true
	// From the claim on, the start is a runtime-owned task under its own bound
	// (architect reviews 41 and 43). The claim already excludes a second start,
	// so the claiming pass returns at once: the host keeps handling
	// expiry, notifications and other starts, and a Wait or listing call is
	// never held for the receiver's readiness. Host shutdown ends the task.
	// The asynchronous outcome owns a fresh canonical edge even if it
	// lands before the pass that claimed the attempt returns.
	caller := context.WithValue(ctx, messageProgressScopeKey{}, messageProgressScope{})
	settle, settled := messageStartSettle(h.ctx, caller, h.messageStartBound(target))
	h.messageStarts.begin()
	inFlight := current.Start.Attempt
	h.messageStartsInFlight.Store(inFlight, struct{}{})
	handedOff = true
	// A woken turn whose helper offers wake_end is waited for before the
	// attempt leaves the in-flight set.
	var turnEnd func(context.Context) bool
	var wokenWake string
	// turnMayRun is a wake whose helper may have started its turn.
	turnMayRun := false
	// turnHeldUntil is the lease end of the chat's started woken turn at
	// another level, which this wake waits behind; zero when it waits for
	// none.
	var turnHeldUntil time.Time
	// sameHeld is a wake at the level of a woken turn the chat already runs.
	sameHeld := false
	go func() {
		defer h.messageStarts.end()
		defer h.messageStartsInFlight.Delete(inFlight)
		chatHeld := chatWake != ""
		defer func() {
			if chatHeld {
				h.endChatWake(chatWake, reserved)
			}
		}()
		defer settled()
		defer h.endChatWake(helperWake, helperToken)
		if err := func(ctx context.Context) error {
			current := current
			var err error
			claimedRecord, err := h.messages.readRecord(ctx, key)
			if err != nil || claimedRecord == nil {
				return err
			}
			if err = h.flushMessageStartAudit(ctx, key, claimedRecord); err != nil {
				return err
			}
			profileCheck := target.Validate
			// The consent resource above names the recipe, never the session, so one
			// permit per direction covers every session of the agent.
			target.Kind, target.Attempt, target.Message, target.Target = request.Kind.String(), current.Start.Attempt, key+":"+r.Token, attach
			target.ExpiresUnixMs = r.ExpiresUnixMs
			target.PerHour = settings.PerHour
			if target.Integration != nil {
				receiving := messageStateReceiver(current, request)
				// A started woken turn of this chat keeps its level until it
				// ends. A wake at another level waits as a busy one does. A
				// wake at the same level keeps that turn's level, and takes it
				// over with a lease of its own once its helper may start a turn.
				heldFull, heldUntil, held := h.messages.startedTurn(ctx, receiving)
				sameHeld = held && heldFull == turnFull
				if held && heldFull != turnFull {
					turnHeldUntil = heldUntil
				} else {
					// The wake verb's pointer is this message's wake key in
					// the receiving chat's inbox, which its helper reads as
					// its ticket.
					if target.Wake, err = h.messageWakeKey(ctx, key, current, request); err != nil {
						return err
					}
					wokenWake = target.Wake
					h.beginWokenTurn(wokenWake, time.Now())
					// The turn reads at its level from the wake on, also
					// after a restart of the runtime. The record covers the
					// wake once the helper has answered, below.
					if !held {
						if err := h.messages.startWokenTurn(ctx, receiving, target.Wake, "", turnFull); err != nil {
							// No turn starts without its level on record.
							h.messages.turnLevels.endOf(messageWakeBinding(receiving), target.Wake)
							return err
						}
					}
					h.messages.turnLevels.keepKey(target.Wake, turnFull)
				}
			}
			target.Origin = messageWakeChain(current)
			target.Validate = func(checkCtx context.Context) error {
				fresh, err := h.messages.readRecord(checkCtx, key)
				if err != nil {
					return err
				}
				if fresh == nil || fresh.Token != r.Token || fresh.Start == nil || fresh.Start.Attempt != target.Attempt || fresh.Start.Resource != resource || (fresh.Start.State != "unknown" && fresh.Start.State != "ready") {
					return errors.New("messages: canonical startup attempt changed")
				}
				if err := profileCheck(checkCtx); err != nil {
					return err
				}
				if err := h.messageStartEligible(checkCtx, key, current); err != nil {
					return err
				}
				policy, err := h.readMessageStartSettings(checkCtx, application)
				if err != nil || messageStartRateTighter(policy.PerHour, target.PerHour) {
					return errors.New("messages: startup settings changed")
				}
				if err := h.messages.currentMessageStartCharge(checkCtx, key, current); err != nil {
					return err
				}
				if err := consent.current(checkCtx); err != nil {
					return err
				}
				if h.messageRights.decide(checkCtx, subject, grants.ApplicationMessageStartAction, resource).Outcome != rights.DecisionOutcomePermitted {
					return errors.New("messages: startup consent ended")
				}
				return nil
			}
			target.Continue = func(checkCtx context.Context) error {
				// A read or rights outage is no stop; only the person's decisions are.
				if fresh, err := h.messages.readRecord(checkCtx, key); err == nil && fresh != nil && fresh.Start != nil && fresh.Start.Attempt == target.Attempt && fresh.Start.State == messageStartStopped {
					return errors.New("messages: woken turn stopped by the person")
				}
				switch h.messageRights.decide(checkCtx, subject, grants.ApplicationMessageStartAction, resource).Outcome {
				case rights.DecisionOutcomeNotGranted, rights.DecisionOutcomeDenied:
					return errors.New("messages: start permit withdrawn")
				}
				return nil
			}
			// The outcome records need no caller deadline: they may land
			// after this progress pass has returned.
			delivered := context.WithoutCancel(ctx)
			target.Launched = func(pid int, started time.Time) {
				if err := h.messages.updateMessageNotice(delivered, key, r.Token, func(record *messageRecord) {
					if record.Start != nil && record.Start.Attempt == target.Attempt && record.Start.State == "unknown" && record.Start.HostPID == 0 {
						record.Start.HostPID, record.Start.HostStarted = pid, started.UnixNano()
					}
				}); err != nil && h.report != nil {
					h.report(fmt.Errorf("messages: recording the launched app: %w", err))
				}
				if target.Integration == nil {
					h.noteChatTurn(chatWake, key, pid, started)
				}
			}
			var result applicationMessageStartResult
			if target.Integration != nil {
				if turnHeldUntil.IsZero() {
					result = h.wakeMessageReceiver(ctx, target)
				} else {
					log.Printf("messages: %s chat %s runs a woken turn at the other tool level until it ends or %s; message %s waits for it", application, attach, turnHeldUntil.UTC().Format(time.RFC3339), key)
					result = applicationMessageStartResult{State: "refused", Reason: "turn_level", Busy: true}
				}
				turnEnd = result.TurnEnd
				turnMayRun = !result.Unreached && !result.NoStart && !result.Busy && result.State != "refused"
				if sameHeld && turnMayRun {
					// A second turn at the running turn's level may run: it
					// holds that level on a lease of its own.
					if err := h.messages.startWokenTurn(ctx, messageStateReceiver(current, request), target.Wake, "", turnFull); err != nil && h.report != nil {
						h.report(fmt.Errorf("messages: woken turn level: %w", err))
					}
				}
				if result.HostPID > 0 {
					h.noteWokenTurnLaunch(wokenWake, identity.Process{PID: result.HostPID, StartTime: result.HostStarted})
				}
				// The helper has answered: its next wake may run.
				h.endChatWake(helperWake, helperToken)
			} else {
				result = h.directory.startMessageReceiver(ctx, target)
			}
			if result.State != "ready" {
				log.Printf("messages: start of %s for message %s ended %s: %s", application, key, result.State, result.Reason)
			}
			// A start that may have queued its pointer covers this wake in the
			// chat's record, so no helper wakes the chat for it again.
			if target.Wake != "" && result.State != "refused" {
				receiving := messageStateReceiver(current, request)
				if err := h.messages.recordChatWake(delivered, receiving.Account, receiving.Program, receiving.Context, target.Wake, turnFull); err != nil && h.report != nil {
					h.report(fmt.Errorf("messages: chat wake record: %w", err))
				}
			}
			// A chat its agent program no longer has ends its retained
			// record; its waiting messages stay until they expire.
			if target.Integration != nil && result.ChatGone && result.GoneChat != "" {
				receiving := messageStateReceiver(current, request)
				if err := h.messages.endRetainedChat(delivered, receiving.Account, receiving.Program, receiving.Context, result.GoneChat); err != nil && h.report != nil {
					h.report(fmt.Errorf("messages: ending a chat its program no longer has: %w", err))
				}
			}
			// A chat whose program cannot start a turn is marked until a
			// later wake succeeds; senders and listings show it.
			if target.Integration != nil && (result.Unsupported || result.State == "ready") {
				receiving := messageStateReceiver(current, request)
				if err := h.messages.recordChatWakeBlocked(delivered, receiving.Account, receiving.Program, receiving.Context, result.Unsupported); err != nil && h.report != nil {
					h.report(fmt.Errorf("messages: chat wake blocked record: %w", err))
				}
			} else if target.Integration != nil && result.Blocked != "" {
				// OA could not start or reach the chat's helper, or its wake
				// call failed: senders and listings show why.
				receiving := messageStateReceiver(current, request)
				if err := h.messages.recordChatWakeBlockedReason(delivered, receiving.Account, receiving.Program, receiving.Context, result.Blocked); err != nil && h.report != nil {
					h.report(fmt.Errorf("messages: chat wake blocked record: %w", err))
				}
			}
			if target.Integration == nil && result.HostPID > 0 && !result.HostStarted.IsZero() {
				h.noteChatTurn(chatWake, key, result.HostPID, result.HostStarted)
			}
			// A wake that started no turn counts toward its chat's gap; an
			// accepted wake ends the count and the not_started mark.
			waits := 0
			if chatWake != "" && target.Integration != nil {
				receiving := messageStateReceiver(current, request)
				var err error
				switch {
				case result.NoStart || result.Busy:
					waits, err = h.messages.countChatNoTurn(delivered, receiving.Account, receiving.Program, receiving.Context, current.AcceptedAt, result.NoStart)
				case result.State == "ready":
					err = h.messages.clearChatAgain(delivered, receiving.Account, receiving.Program, receiving.Context)
				}
				if err != nil && h.report != nil {
					h.report(fmt.Errorf("messages: chat wake count: %w", err))
				}
			}
			waited := false
			again := int64(0)
			// The outcome is written even when the start's own time ran out.
			if err = h.messages.updateMessageNotice(delivered, key, r.Token, func(record *messageRecord) {
				if record.Start != nil && record.Start.Attempt == target.Attempt && record.Start.State == "unknown" {
					record.Start.Again = 0
					if !result.Unreached {
						record.Start.Unreached, record.Start.PresenceRetried = 0, false
					}
					record.Start.State, record.Start.Reason = result.State, result.Reason
					// An integration's process is its helper host, not
					// the turn, so only a launched start records it.
					if target.Integration == nil && result.HostPID > 0 && !result.HostStarted.IsZero() {
						record.Start.HostPID, record.Start.HostStarted = result.HostPID, result.HostStarted.UnixNano()
					}
					switch {
					case result.State == "refused" && result.Reason == "running":
						record.Start.State = messageStartWaiting
					case result.State == "refused" && result.Reason == "starting":
						// A kept start of the receiver with an unknown
						// outcome holds its place: nothing was tried, so no
						// try counts. The start is decided again when that
						// attempt expires.
						record.Start.State = "unknown"
						record.Start.Again = messageStartHeldAgainAt(h.messages.now(), result.HeldUntil)
					case chatWake != "" && target.Integration != nil && result.Unreached:
						// The wake never reached the helper's answer: no
						// turn began and no try counts. It runs again soon,
						// further apart while it keeps failing. Once that
						// distance reaches its cap, the woken turn's gap
						// spaces the tries further.
						waited = true
						record.Start.Unreached++
						again = messageStartAgainAt(h.messages.now().UnixMilli(), record.Start.Unreached)
						if beyond := record.Start.Unreached - messageProgressRetryDoublings - 1; beyond > 0 {
							again = messageWokenAgainAt(h.messages.now().UnixMilli(), beyond)
						}
						record.Start.State, record.Start.Again = "unknown", again
					case chatWake != "" && target.Integration != nil && (result.NoStart || result.Busy):
						// No turn began: no try. The chat is woken again at
						// its program's next presence change, or after the
						// gap its consecutive no-turn wakes give.
						waited = true
						again = messageWokenAgainAt(h.messages.now().UnixMilli(), waits)
						if !turnHeldUntil.IsZero() {
							// A wake behind another level's turn runs again by
							// that turn's lease end at the latest.
							again = min(again, turnHeldUntil.UnixMilli())
						}
						record.Start.State, record.Start.Again = "unknown", again
					case chatWake != "" && (result.State == "unknown" || result.State == "refused" && !messageStartFinalRefusal(result.Reason)):
						// A closed chat's turn that ended without an answer
						// counts as one try; the gap doubles from its start.
						record.Start.State = "unknown"
						record.Start.Tries++
						record.Start.Again = messageWokenAgainAt(record.Start.At, record.Start.Tries)
					case result.State == "unknown" || result.State == "refused" && !messageStartFinalRefusal(result.Reason):
						// No final answer: the start runs again later,
						// never while the program it started still runs.
						record.Start.State = "unknown"
						record.Start.Tries++
						record.Start.Again = messageStartAgainAt(h.messages.now().UnixMilli(), record.Start.Tries)
					}
					record.Start.AuditDone = false
				}
			}); err != nil {
				return err
			}
			if waited {
				at := time.UnixMilli(again).UTC().Format(time.RFC3339)
				if result.Unreached {
					log.Printf("messages: %s chat %s: the wake did not reach its helper (%s); message %s is tried again at %s", application, attach, result.Reason, key, at)
				} else if result.NoStart {
					log.Printf("messages: %s chat %s started no turn (not_started, the integration logs its cause); message %s is tried again at %s or at the program's next presence change", application, attach, key, at)
				} else {
					log.Printf("messages: %s chat %s is open or has a turn running; message %s waits for it until %s or the program's next presence change", application, attach, key, at)
				}
				if h.directory != nil {
					if err := h.directory.returnMessageStart(delivered, target.Attempt); err != nil && h.report != nil {
						h.report(err)
					}
				}
			}
			if !turnHeldUntil.IsZero() {
				// The turn's end hands this message back at once.
				receiving := messageStateReceiver(current, request)
				h.addChatWaiter(messageTurnWaitKey(receiving), messageExpiryIdentity{key, r.Token})
				if heldFull, _, still := h.messages.startedTurn(delivered, receiving); !still || heldFull == turnFull {
					// The turn ended while this message was being added.
					h.releaseTurnWaiters(delivered, receiving)
				}
			}
			current, err = h.messages.readRecord(delivered, key)
			if err != nil || current == nil {
				return err
			}
			return h.flushMessageStartAudit(delivered, key, current)
		}(settle); err != nil && h.report != nil {
			h.report(err)
		}
		if turnEnd != nil {
			// The attempt waits for the woken turn. The chat's hold lasts
			// until the turn's page is handled, so another message of the
			// chat starts no second turn meanwhile; the deferred release
			// ends it on every path.
			settled()
			h.finishWokenTurn(turnEnd, wokenWake, r.ExpiresUnixMs)
			receiving := messageStateReceiver(r, request)
			if err := h.messages.endWokenTurn(h.ctx, receiving); err != nil && h.report != nil {
				h.report(fmt.Errorf("messages: woken turn end: %w", err))
			}
			h.offerNextRun(receiving, application, target.Descriptor.Program, target.Integration.holdsReplyOnly(), runLead, receiverWake{declared: target.Integration})
		} else if wokenWake != "" && !turnMayRun {
			// The wake started no turn: the level it set ends. A turn another
			// wake began keeps its level.
			if err := h.messages.endWokenTurnOf(h.ctx, messageStateReceiver(r, request), wokenWake); err != nil && h.report != nil {
				h.report(fmt.Errorf("messages: woken turn end: %w", err))
			}
		}
		if wokenWake != "" {
			h.wokenTurnOwners.Delete(wokenWake)
		}
	}()
	return nil
}

// messageStartTasks counts claimed starts running as their own tasks. Unlike
// a WaitGroup, a new task may begin while a caller waits for idle.
type messageStartTasks struct {
	mu      sync.Mutex
	running int
	idle    *sync.Cond
}

func (t *messageStartTasks) begin() {
	t.mu.Lock()
	t.running++
	t.mu.Unlock()
}

func (t *messageStartTasks) end() {
	t.mu.Lock()
	t.running--
	if t.idle != nil {
		t.idle.Broadcast()
	}
	t.mu.Unlock()
}

// wait returns once no claimed start task runs.
func (t *messageStartTasks) wait() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.idle == nil {
		t.idle = sync.NewCond(&t.mu)
	}
	for t.running > 0 {
		t.idle.Wait()
	}
}

// messageStartAdmissionBound covers a claimed start's admission rechecks:
// enrollment images, consent, registration and the hourly reservation.
const messageStartAdmissionBound = 10 * time.Second

// messageStartSettle is the context a claimed start runs and records its
// outcome under: the receiver's readiness timeout plus the admission bound,
// independent of the claiming pass's deadline, and ended by the host's
// shutdown.
// errMessageChatHeld is a message waiting behind its chat's woken turn. It
// is no failed attempt: the turn's end wakes the progress loop for it.
var errMessageChatHeld = errors.New("messages: the chat's woken turn holds the start")

// addChatWaiter records a message waiting behind a chat's turn.
func (h *applicationsHost) addChatWaiter(chat string, id messageExpiryIdentity) {
	h.chatWaitersMu.Lock()
	defer h.chatWaitersMu.Unlock()
	if h.chatWaiters == nil {
		h.chatWaiters = map[string]map[messageExpiryIdentity]struct{}{}
	}
	if h.chatWaiters[chat] == nil {
		h.chatWaiters[chat] = map[messageExpiryIdentity]struct{}{}
	}
	h.chatWaiters[chat][id] = struct{}{}
}

// releaseChatWaiters hands the chat's waiting messages back to the progress
// loop.
func (h *applicationsHost) releaseChatWaiters(chat string) {
	h.chatWaitersMu.Lock()
	waiting := h.chatWaiters[chat]
	delete(h.chatWaiters, chat)
	h.chatWaitersMu.Unlock()
	if len(waiting) == 0 || h.messages == nil {
		return
	}
	ids := make([]messageExpiryIdentity, 0, len(waiting))
	for id := range waiting {
		ids = append(ids, id)
	}
	h.messages.progress.publish(false, false, ids...)
}

// endChatWake ends a pass's reservation of a chat and wakes the messages
// that waited behind it.
func (h *applicationsHost) endChatWake(chat string, token *byte) {
	if token == nil || !h.messageChatWakes.CompareAndDelete(chat, token) {
		return
	}
	h.releaseChatWaiters(chat)
}

// chatTurn is the launched process of a closed chat's latest start, as the
// retained records name it.
type chatTurn struct {
	key      string
	pid      int
	started  time.Time
	watching bool
}

// noteChatTurn records the process a start of this runtime launched for a
// closed chat.
func (h *applicationsHost) noteChatTurn(chat, key string, pid int, started time.Time) {
	if chat == "" || pid <= 0 || started.IsZero() {
		return
	}
	h.chatWaitersMu.Lock()
	defer h.chatWaitersMu.Unlock()
	if h.chatTurns == nil {
		h.chatTurns = map[string]*chatTurn{}
	}
	h.chatTurns[chat] = &chatTurn{key: key, pid: pid, started: started}
}

// waitChatTurn records a message waiting behind a turn that outlived a
// runtime restart. One wait per turn process serves every waiting message,
// and the process's end, or the runtime's stop, ends it. It reports false
// when the process's end cannot be awaited here.
func (h *applicationsHost) waitChatTurn(chat string, id messageExpiryIdentity, pid int, started time.Time) bool {
	h.chatWaitersMu.Lock()
	turn := h.chatTurns[chat]
	if turn == nil || turn.pid != pid || !turn.started.Equal(started) {
		h.chatWaitersMu.Unlock()
		return false
	}
	watching := turn.watching
	turn.watching = true
	h.chatWaitersMu.Unlock()
	if !watching {
		ended, err := identity.WatchProcessInstanceEnd(h.ctx, identity.Process{PID: pid, StartTime: started})
		if err != nil {
			h.chatWaitersMu.Lock()
			turn.watching = false
			h.chatWaitersMu.Unlock()
			return false
		}
		go func() {
			select {
			case <-ended:
			case <-h.ctx.Done():
				return
			}
			h.chatWaitersMu.Lock()
			if h.chatTurns[chat] == turn {
				delete(h.chatTurns, chat)
			}
			h.chatWaitersMu.Unlock()
			if _, starting := h.messageChatWakes.Load(chat); !starting {
				h.releaseChatWaiters(chat)
			}
		}()
	}
	h.addChatWaiter(chat, id)
	h.chatWaitersMu.Lock()
	ended := h.chatTurns[chat] != turn
	h.chatWaitersMu.Unlock()
	if ended {
		// The turn ended while this message was being added.
		h.releaseChatWaiters(chat)
	}
	return true
}

// chatTurnRunning names the launched process, still running, of the latest
// start of a retained message to this receiver's chat other than except.
// The retained records are read once, at the first need after the runtime
// starts; this runtime's own starts are noted as they launch.
func (h *applicationsHost) chatTurnRunning(ctx context.Context, receiver, chat, except string) (int, time.Time, error) {
	h.chatTurnsScan.Do(func() { h.chatTurnsScanErr = h.scanChatTurns(ctx) })
	if h.chatTurnsScanErr != nil {
		return 0, time.Time{}, h.chatTurnsScanErr
	}
	name := receiver + "\x00" + chat
	h.chatWaitersMu.Lock()
	defer h.chatWaitersMu.Unlock()
	turn := h.chatTurns[name]
	if turn == nil || turn.key == except {
		return 0, time.Time{}, nil
	}
	if !startedHostRunning(identity.Process{PID: turn.pid, StartTime: turn.started}) {
		delete(h.chatTurns, name)
		return 0, time.Time{}, nil
	}
	return turn.pid, turn.started, nil
}

// scanChatTurns reads the retained records for the launched processes of
// closed chats' starts.
func (h *applicationsHost) scanChatTurns(ctx context.Context) error {
	entries, err := os.ReadDir(filepath.Dir(h.messages.recordPath("x")))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		key, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		r, err := h.messages.readRecord(ctx, key)
		if err != nil || r == nil || r.Start == nil || r.Start.HostPID <= 0 {
			continue
		}
		request, err := decodeRetainedMessageRequest(r.Spec)
		if err != nil || !messageCanonicalChatContext(request.Context) {
			continue
		}
		started := time.Unix(0, r.Start.HostStarted)
		if startedHostRunning(identity.Process{PID: r.Start.HostPID, StartTime: started}) {
			h.noteChatTurn(r.Receiver+"\x00"+request.Context, key, r.Start.HostPID, started)
		}
	}
	return nil
}

// messageStartBound is the start's own time limit: admission plus the
// program's declared readiness time.
func (h *applicationsHost) messageStartBound(target applicationMessageStartRequest) time.Duration {
	bound := messageStartAdmissionBound
	if h.messageStartAdmission > 0 {
		bound = h.messageStartAdmission
	}
	if activation := target.Descriptor.Activation; activation != nil && activation.ReadinessTimeoutMs > 0 {
		bound += time.Duration(activation.ReadinessTimeoutMs) * time.Millisecond
	}
	return bound
}

func messageStartSettle(lifetime, caller context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(caller), bound)
	if lifetime == nil {
		return ctx, cancel
	}
	stop := context.AfterFunc(lifetime, cancel)
	return ctx, func() { stop(); cancel() }
}

func messageStartAuditPending(audit *messageAuditEntry, start *messageStartAttempt) bool {
	return audit != nil && start != nil && start.State != "" && !start.AuditDone
}

var errLegacyStartAuditContradiction = errors.New("messages: conflicting retained startup audit")

// Reconcile only the actual retained Start audit. A legacy tombstone can
// predate the redundant Acceptance route. Use it when present, and leave an
// unreadable or conflicting observation pending without writing Activity.
func (h *applicationsHost) recoverLegacyMessageStart(ctx context.Context, id messageExpiryIdentity) (bool, error) {
	if !h.messageAuditMu.TryLock() {
		return false, nil
	}
	defer h.messageAuditMu.Unlock()
	s := h.messages
	r, err := s.readRecord(ctx, id.key)
	if err != nil {
		var syntax *json.SyntaxError
		var shape *json.UnmarshalTypeError
		if errors.Is(err, errInvalidExpiredMessage) || errors.Is(err, cas.ErrTooLarge) || errors.As(err, &syntax) || errors.As(err, &shape) {
			return false, errLegacyStartAuditContradiction
		}
		return false, err
	}
	if r == nil || r.Token != id.token || !messageStartAuditPending(r.Audit, r.Start) {
		return true, nil
	}
	if r.Profile != "messages-expired@1" {
		return false, errLegacyStartAuditContradiction
	}
	if err := h.appendMessageStartAudit(ctx, id.key, r); err != nil {
		return false, err
	}
	current, err := s.readRecord(ctx, id.key)
	return err == nil && (current == nil || current.Token != id.token || !messageStartAuditPending(current.Audit, current.Start)), err
}

func (s *messageStore) validateLegacyMessageStart(ctx context.Context, id messageExpiryIdentity, r *messageRecord) error {
	audit := r.Audit
	kind, _ := msg.ParseKind(audit.Kind)
	destination, named := messageApplicationResource(audit.To)
	permitApp, permitted := grants.MessageStartResource(r.Start.Resource)
	switch r.Start.State {
	case "unknown", "ready", "refused", messageStartStopped, messageStartHopLimit, messageStartWorkNotAllowed:
	default:
		return errLegacyStartAuditContradiction
	}
	if r.Profile != "messages-expired@1" || r.Alias || r.Control || r.Lost ||
		!validMessageOrigin([]string{r.ID}) || r.AcceptedAt <= 0 || r.ExpiresUnixMs <= r.AcceptedAt ||
		!oasetup.AgentHex(r.Pair, 32) || !validMessageStart(r.Start, kind) || r.Start.Attempt != messageStartAttemptID(id.key, id.token) ||
		audit.ID != r.ID || audit.At != r.AcceptedAt || audit.ExpiresUnixMs != r.ExpiresUnixMs ||
		!oasetup.AgentHex(audit.Epoch, 16) || !oasetup.AgentHex(audit.Digest, 32) || audit.Account == "" || len(audit.Account) > 4096 ||
		audit.FromProgram == "" || len(audit.FromProgram) > 4096 || audit.ToProgram == "" || len(audit.ToProgram) > 4096 ||
		audit.From == "" || !named || !permitted || destination != permitApp || !applicationContextName.MatchString(audit.FromContext) ||
		!applicationContextName.MatchString(audit.ToContext) || audit.MetadataOnly || audit.Reference != nil ||
		audit.ReturnContext != "" && !applicationContextName.MatchString(audit.ReturnContext) ||
		audit.Origin != "" && !validMessageOrigin(strings.Split(audit.Origin, ",")) {
		return errLegacyStartAuditContradiction
	}
	if r.Actor != (messageActor{}) && !messageStartAuditMatchesActor(audit, r.Actor) {
		return errLegacyStartAuditContradiction
	}
	// An older tombstone can omit Actor while its sidecar keeps Acceptance.
	// The route corroborates the audit. The row still uses the tombstone's
	// subject, which those releases left empty.
	raw, err := cas.ReadLimitContext(ctx, s.statePath(id.key, id.token), messageStateLimit)
	if errors.Is(err, cas.ErrTooLarge) {
		return errLegacyStartAuditContradiction
	}
	if err != nil {
		return err
	}
	if raw != nil {
		var state messageState
		if messageStoredJSON(raw, &state) != nil || state.Profile != "messages-state@1" || state.Token != id.token {
			return errLegacyStartAuditContradiction
		}
		if route := state.Acceptance; route != nil {
			prepared := route.Audit
			if !acceptedMessageRouteValid(route, id.key, id.token) || route.Forward != nil ||
				route.ID != r.ID || route.Pair != r.Pair || route.Kind != kind || route.AcceptedAt != r.AcceptedAt ||
				route.ExpiresUnixMs != r.ExpiresUnixMs || r.ContextID != "" && route.ContextID != r.ContextID ||
				r.Actor != (messageActor{}) && !reflect.DeepEqual(route.Actor, r.Actor) || !messageStartAuditMatchesActor(audit, route.Actor) ||
				route.Receiver != audit.ToProgram || route.To != audit.To || route.Context != audit.ToContext ||
				prepared == nil || !messageStartAuditMatchesActor(prepared, route.Actor) ||
				prepared.ID != audit.ID || prepared.Epoch != audit.Epoch || prepared.Digest != audit.Digest ||
				prepared.At != audit.At || prepared.ExpiresUnixMs != audit.ExpiresUnixMs || prepared.Kind != audit.Kind ||
				prepared.To != audit.To || prepared.ToProgram != audit.ToProgram || prepared.ToContext != audit.ToContext ||
				prepared.ReturnContext != audit.ReturnContext || prepared.Origin != audit.Origin {
				return errLegacyStartAuditContradiction
			}
		}
	}
	return nil
}

func messageStartAuditMatchesActor(audit *messageAuditEntry, actor messageActor) bool {
	subject := messageStartSubject(actor)
	if audit.Account != actor.Account || audit.FromProgram != actor.Program || audit.FromContext != actor.Context ||
		audit.From != messageSenderLabel(actor) || subject == "" || len(subject) > 4096 {
		return false
	}
	if actor.Chat != nil || actor.Remote != nil && actor.Remote.ReturnContext != "" {
		return audit.ReturnContext == actor.returnContext()
	}
	return audit.ReturnContext == ""
}

func (h *applicationsHost) flushMessageStartAudit(ctx context.Context, key string, r *messageRecord) error {
	if !messageStartAuditPending(r.Audit, r.Start) {
		return nil
	}
	s := h.messages
	id := messageExpiryIdentity{key, r.Token}
	if r.Profile == "messages-expired@1" && s.expiry.startAuditParked(id, s.now()) {
		return nil
	}
	h.messageAuditMu.Lock()
	defer h.messageAuditMu.Unlock()
	current, err := s.readRecord(ctx, key)
	if err != nil {
		return err
	}
	if current == nil || current.Token != r.Token || !messageStartAuditPending(current.Audit, current.Start) {
		return nil
	}
	if current.Profile == "messages-expired@1" && s.expiry.startAuditParked(id, s.now()) {
		return nil
	}
	err = h.appendMessageStartAudit(ctx, key, current)
	if errors.Is(err, errLegacyStartAuditContradiction) {
		s.expiry.mu.Lock()
		s.expiry.parkStartAudit(id, s.now())
		s.expiry.mu.Unlock()
	}
	return err
}

// The caller holds messageAuditMu for the canonical read, append and receipt.
func (h *applicationsHost) appendMessageStartAudit(ctx context.Context, key string, r *messageRecord) error {
	if h.messageAudit == nil {
		return errors.New("messages: startup activity unavailable")
	}
	retained := r.Profile == "messages-expired@1"
	if retained {
		if err := h.messages.validateLegacyMessageStart(ctx, messageExpiryIdentity{key, r.Token}, r); err != nil {
			return err
		}
	}
	entry := *r.Audit
	entry.ID += ":start"
	entry.Outcome, entry.UpdatedAt = "receiver_start_"+r.Start.State, r.Start.At
	// The row names the woken conversation by its folder label and carries
	// the exact start permit, so the person can revoke this direction from it
	// through the Panel's existing rights edit.
	entry.ToFolder, entry.Delivery = r.Start.Folder, r.Start.Delivery
	entry.PermitProgram, entry.PermitAction, entry.PermitResource = messageStartSubject(r.Actor), grants.ApplicationMessageStartAction, r.Start.Resource
	record := messageAuditRecord(&entry)
	if retained {
		// Use the ordinary attributed sink and its redaction. Its shrink
		// ladder may otherwise report success after dropping the receipt.
		for _, projection := range []logstore.Record{record, logstore.Redact(record)} {
			line, err := projection.Encode()
			if err != nil || len(line) > logstore.DefaultMaxLine {
				return errLegacyStartAuditContradiction
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if err := h.messageAudit.write(record); err != nil {
		return err
	}
	return h.messages.markMessageStartAudit(ctx, key, r.Token, *r.Start)
}

// The sink append may cross expiry. This receipt can change only AuditDone
// for the same retained attempt and observation, including its delivery mode.
// The normal live-only writer still owns all changes to the start itself.
func (s *messageStore) markMessageStartAudit(ctx context.Context, key, token string, observed messageStartAttempt) error {
	written := false
	err := cas.ChangeLimitContext(ctx, s.recordPath(key), messageRecordLimit, func(raw []byte) ([]byte, error) {
		var head struct{ Profile, Token string }
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, err
		}
		if head.Token != token {
			return raw, nil
		}
		mark := func(audit *messageAuditEntry, current *messageStartAttempt) bool {
			if !messageStartAuditPending(audit, current) || *current != observed {
				return false
			}
			current.AuditDone = true
			written = true
			return true
		}
		switch head.Profile {
		case "messages-record@1":
			var current messageRecord
			if err := messageStoredJSON(raw, &current); err != nil {
				return nil, err
			}
			if mark(current.Audit, current.Start) {
				return json.Marshal(current)
			}
		case "messages-expired@1":
			var expired messageExpiredRecord
			if err := messageStoredJSON(raw, &expired); err != nil {
				return nil, err
			}
			if mark(expired.Audit, expired.Start) {
				return json.Marshal(expired)
			}
		}
		return raw, nil
	})
	if err == nil && written {
		s.advance()
	}
	return err
}

// endRetainedChat removes the retained record of chat at canonical, so it
// is no longer listed or woken. A record at canonical that names another
// chat stays. A later InboxOpenChat from the same chat binds it again. Its
// queued messages are left in place.
func (s *messageStore) endRetainedChat(ctx context.Context, account, program, canonical, chat string) error {
	rows, err := s.retainedChats(ctx, account, program)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Context != canonical || row.Chat != chat || row.Archived || row.LauncherBox != "" || row.Chat == "" {
			continue
		}
		path := s.chatBindingPath(s.chatRecordKey(row))
		raw, err := cas.ReadLimitContext(ctx, path, messageChatBindingLimit)
		if err != nil || raw == nil {
			return err
		}
		s.chatsMu.Lock()
		delete(s.chats, s.chatKey(account, program, row.Chat))
		s.chatWrites.Add(1)
		s.chatsMu.Unlock()
		err = cas.Remove(path, raw)
		s.forgetRetained()
		log.Printf("messages: the agent program no longer has chat %s, so its retained record ended", canonical)
		return err
	}
	return nil
}
