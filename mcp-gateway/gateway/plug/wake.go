package plug

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/manifest"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// wakePolicy is what the plug's own Panel manifest says about woken turns:
// the program versions the integration was tested on, and whether a woken
// turn can limit the program's own tools.
type wakePolicy struct {
	tested          *registration.TestedVersions
	limitsHostTools bool
	statesTurnStart bool
	// signer is the publisher every turn's program must be signed by.
	signer string
}

// panelWakePolicy reads the wake policy from the plug's Panel manifest.
func panelWakePolicy(panel registration.PanelManifest) wakePolicy {
	var p wakePolicy
	if panel.AgentHost != nil {
		p.tested, p.signer = panel.AgentHost.Tested, panel.AgentHost.Signer
	}
	if panel.Wake != nil {
		p.limitsHostTools = panel.Wake.LimitsHostTools
		p.statesTurnStart = panel.Wake.StatesTurnStart
	}
	return p
}

// The reasons a wake outcome carries.
const (
	reasonNoTurn    = "no_turn"
	reasonUntested  = "untested"
	reasonHostTools = "host_tools"
	reasonChat      = "chat"
	reasonProgram   = "program"
	// reasonBusy: the program is open or runs a turn, and the message waits.
	reasonBusy = "busy"
	// reasonNotStarted: the turn could not be prepared now, and none began.
	reasonNotStarted = "not_started"
)

// wake answers the runtime's wake verb: it decodes the WakeRequest, decides
// the typed outcome and carries it in the activation answer.
func (i *plugInstance) wake(ctx context.Context, arguments json.RawMessage) applications.HostActivationResult {
	return activationResult(i.wakeTurn(ctx, arguments))
}

// wakeTurn starts a turn in the closed chat whose mailbox is the request's
// context, with the request's pointer. With limit_host_tools true the turn
// starts only when the plug keeps that limit on the installed program
// version, which must lie inside the plug's tested range.
func (i *plugInstance) wakeTurn(ctx context.Context, arguments json.RawMessage) messages.WakeResult {
	answer := func(outcome messages.WakeOutcome, reason string) messages.WakeResult {
		return messages.WakeResult{Outcome: outcome, Reason: reason}
	}
	request, err := messages.DecodeWakeRequest(arguments)
	if err != nil || request == nil || request.Chat.ChatID == "" {
		return answer(messages.WakeOutcomeInvalid, "")
	}
	chat := request.Chat
	if chat.Launch != nil && (chat.Launch.Session != chat.ChatID || !filepath.IsAbs(chat.Launch.Cwd)) {
		chat.Launch = nil
	}
	if request.LimitHostTools && !i.policy.limitsHostTools {
		return answer(messages.WakeOutcomeUnsupported, reasonHostTools)
	}
	program, err := hostCall(ctx, "Program", i.host.Program)
	switch {
	case errors.Is(err, ErrNotFound):
		return answer(messages.WakeOutcomeNotFound, reasonProgram)
	case err != nil:
		return answer(messages.WakeOutcomeUnavailable, "")
	}
	if request.LimitHostTools && !manifest.InTested(i.policy.tested, program.Version) {
		return answer(messages.WakeOutcomeUnsupported, reasonUntested)
	}
	// The turn starts with a pointer whose ticket the chat's connection
	// confirms when the turn reads with it.
	pointer, err := agentconn.HostWakePointer(ctx, i.application, i.state, request.Context, chat.ChatID, request.Pointer)
	switch {
	case errors.Is(err, agentconn.ErrWakeIssued):
		// A repeat of this wake: its ticket started the turn, because a turn
		// that did not start gave its ticket back.
		return answer(messages.WakeOutcomeAccepted, "")
	case err != nil:
		slog.WarnContext(ctx, "agent plug wake ticket unavailable", "error", err.Error())
		return answer(messages.WakeOutcomeUnavailable, "")
	}
	started := false
	defer func() {
		if started {
			return
		}
		// The ticket goes back also when the caller ended the wake.
		if err := agentconn.HostWakeWithdraw(context.WithoutCancel(ctx), i.application, i.state, request.Context, chat.ChatID, request.Pointer); err != nil {
			slog.WarnContext(ctx, "agent plug wake ticket kept", "error", err.Error())
		}
	}()
	// A turn this instance started still runs: the message waits for it,
	// also before the program shows as open.
	i.turnMu.Lock()
	defer i.turnMu.Unlock()
	if i.turns > 0 {
		slog.InfoContext(ctx, "agent plug wake waits: the program is open or runs a turn")
		return answer(messages.WakeOutcomeUnavailable, reasonBusy)
	}
	turn := Turn{Inbox: request.Context, Pointer: pointer, Resume: &Resume{Chat: chat, HostChat: chat.ChatID}, HostChat: chat.ChatID}
	command, err := hostCall(ctx, "TurnCommand", func(ctx context.Context) (Command, error) { return i.host.TurnCommand(ctx, turn) })
	switch {
	case errors.Is(err, ErrUnsupported):
		return answer(messages.WakeOutcomeUnsupported, reasonNoTurn)
	case errors.Is(err, ErrNotFound):
		// A host that finds its program again inside TurnCommand answers
		// ErrNotFound when the program went away since Program; that ends
		// no chat.
		if _, err := hostCall(ctx, "Program", i.host.Program); err != nil {
			if errors.Is(err, ErrNotFound) {
				return answer(messages.WakeOutcomeNotFound, reasonProgram)
			}
			return answer(messages.WakeOutcomeUnavailable, "")
		}
		return answer(messages.WakeOutcomeNotFound, reasonChat)
	case errors.Is(err, ErrBusy):
		slog.InfoContext(ctx, "agent plug wake waits: the program is open or runs a turn")
		return answer(messages.WakeOutcomeUnavailable, reasonBusy)
	case err != nil:
		slog.InfoContext(ctx, "agent plug wake started no turn", "error", err.Error())
		return answer(messages.WakeOutcomeUnavailable, reasonNotStarted)
	}
	removeQueuedWakes(ctx, i.host, chat.ChatID, pointer, func(ctx context.Context, ticket string) (bool, error) {
		return agentconn.HostWakeIssued(ctx, i.application, i.state, request.Context, chat.ChatID, ticket)
	})
	woken := &wokenTurn{done: make(chan struct{})}
	start := i.start
	if start == nil {
		start = func(ctx context.Context, command Command) error {
			ended := func(end TurnEnd) {
				woken.finish(end)
				i.turnMu.Lock()
				i.turns--
				i.turnMu.Unlock()
			}
			if err := startTurnThen(ctx, command, turnResultOf(i.host), i.policy.signer, ended); err != nil {
				return err
			}
			if !command.HandsOver {
				i.turns++
			}
			return nil
		}
	}
	if err := start(ctx, command); err != nil {
		slog.WarnContext(ctx, "agent plug turn did not start", "program", command.Program, "error", err.Error())
		return answer(messages.WakeOutcomeUnavailable, "")
	}
	started = true
	if !command.HandsOver {
		i.keepWokenTurnLocked(wokenChat{inbox: request.Context, chat: chat.ChatID}, request.Pointer, woken)
	}
	return answer(messages.WakeOutcomeAccepted, "")
}

// wokenChat names one chat a wake reached: the request's context and chat.
type wokenChat struct{ inbox, chat string }

// wokenTurn is a turn this instance's wake started, for wake_end: done
// closes when the turn has ended, and end then says how.
type wokenTurn struct {
	pointer string
	done    chan struct{}
	once    sync.Once
	end     TurnEnd
}

func (t *wokenTurn) finish(end TurnEnd) {
	t.once.Do(func() {
		t.end = end
		close(t.done)
	})
}

// keepWokenTurnLocked records turn as the chat's latest woken turn,
// started for pointer; it replaces the chat's earlier one. The caller holds
// turnMu.
func (i *plugInstance) keepWokenTurnLocked(chat wokenChat, pointer string, turn *wokenTurn) {
	turn.pointer = pointer
	if i.wokenTurns == nil {
		i.wokenTurns = map[wokenChat]*wokenTurn{}
	}
	i.wokenTurns[chat] = turn
}

// reasonUnknownTurn: this instance started no turn for the request.
const reasonUnknownTurn = "unknown_turn"

// wakeEnd answers the runtime's wake_end verb for the turn this instance's
// wake started for the request's context, chat and pointer. It waits until
// that turn has ended, then answers applied for success and unavailable with
// the end's word otherwise; every call for one turn gets the same answer.
// Any other request answers unavailable unknown_turn at once. It reports
// false when ctx ended first: the turn keeps running and the call gets no
// answer.
func (i *plugInstance) wakeEnd(ctx context.Context, arguments json.RawMessage) (applications.HostActivationResult, bool) {
	unknown := applications.HostActivationResult{Outcome: applications.HostActivationOutcomeUnavailable, Reason: reasonUnknownTurn}
	request, err := messages.DecodeWakeRequest(arguments)
	if err != nil || request == nil || request.Chat.ChatID == "" {
		slog.InfoContext(ctx, "agent plug wake_end answers unknown_turn: the request names no chat")
		return unknown, true
	}
	i.turnMu.Lock()
	turn := i.wokenTurns[wokenChat{inbox: request.Context, chat: request.Chat.ChatID}]
	i.turnMu.Unlock()
	if turn == nil || turn.pointer != request.Pointer {
		slog.InfoContext(ctx, "agent plug wake_end answers unknown_turn: this plug started no turn for the request's chat and pointer", "chat", request.Chat.ChatID, "started", turn != nil)
		return unknown, true
	}
	select {
	case <-turn.done:
	case <-ctx.Done():
		return applications.HostActivationResult{}, false
	}
	if turn.end == TurnSucceeded {
		return applications.HostActivationResult{Outcome: applications.HostActivationOutcomeApplied}, true
	}
	return applications.HostActivationResult{Outcome: applications.HostActivationOutcomeUnavailable, Reason: turn.end.String()}, true
}

// activationResult carries a wake outcome in the wake verb's answer:
// accepted is applied, unavailable stays unavailable, and every other
// outcome is refused. The reason is the outcome's word, followed by a colon
// and its reason when it has one.
func activationResult(r messages.WakeResult) applications.HostActivationResult {
	if r.Outcome == messages.WakeOutcomeAccepted {
		return applications.HostActivationResult{Outcome: applications.HostActivationOutcomeApplied}
	}
	reason := r.Outcome.String()
	if r.Reason != "" {
		reason += ":" + r.Reason
	}
	if r.Outcome == messages.WakeOutcomeUnavailable {
		return applications.HostActivationResult{Outcome: applications.HostActivationOutcomeUnavailable, Reason: reason}
	}
	return applications.HostActivationResult{Outcome: applications.HostActivationOutcomeRefused, Reason: reason}
}
