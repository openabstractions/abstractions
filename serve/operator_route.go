package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"

	asks "github.com/openabstractions/abstraction-asks/go"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// operatorRoute is the one gate for an act that changes who may do what or
// cannot be undone, the rights gate's route for the bound caller. An elevated caller acts at once. The
// Panel window acts directly unless the act asks the Panel too, as the
// Panel's gated acts do. Every other caller's act
// is held for one question: Allow performs exactly that act once and
// writes no rule. The route names no app and keeps no program list.

// heldAct is one act the gate holds for the person.
type heldAct struct {
	// key names the act. A repeated identical act from the same program
	// while its question is open joins it.
	key string
	// words complete the rights.change question, "Let <requester>
	// <words>?".
	words string
	// detail is the act in person words, the question's details line.
	detail string
	// action and resource name the act in the runtime's log.
	action, resource string
	// outcome reads what perform returned: "" when the act was done, or
	// the outcome word when it was not. Nil reads every result as done.
	outcome func(result any) string
	// panelAsked holds the Panel window's act for the question too: a press
	// in its web view proves no person's input.
	panelAsked bool
}

// appWords names a program as a person reads it: a registered app by its
// registered title, any other program by its file title. A shared
// interpreter runs whatever script it is given and reads "a script". A title
// that could not be read on ctx is logged, and the program reads by its file title.
func (c *rightsChanges) appWords(ctx context.Context, program string) string {
	if identity.SharedInterpreterFileName(program) {
		return scriptRequester
	}
	if c != nil && c.title != nil {
		title, err := c.title(ctx, program)
		if err != nil {
			slog.Warn("runtime: an app's registered title could not be read; it reads by its file title", "program", program, "error", err)
		}
		if title != "" && !ownWords(title) {
			return title
		}
	}
	return asks.AskerDisplay(program)
}

// ownWords reports a title that reads as OpenAbstractions' own requester
// words once folded with the applications service's confusable table: it
// names OpenAbstractions anywhere, or is "the command line" or "an unknown
// program". Such an app reads by its file title.
func ownWords(title string) bool {
	return appservice.TitleContains(title, "openabstractions") ||
		appservice.SameFoldedName(title, "the command line") || appservice.SameFoldedName(title, unknownRequester)
}

// sizeGB is a size in decimal gigabytes with one decimal, "9.2 GB".
func sizeGB(n int64) string {
	return strconv.FormatFloat(float64(n)/1e9, 'f', 1, 64) + " GB"
}

// scriptRequester names a shared interpreter in a question.
const scriptRequester = "a script"

// panelRequester names the Panel window's held act in its question.
const panelRequester = "the OpenAbstractions Panel"

// Refusals of a held act. Each is the caller's reason as it reads.
var (
	errHeldNotNow      = errors.New("you chose Not now")
	errHeldExpired     = errors.New("the question expired")
	errHeldWithdrawn   = errors.New("the call ended before the answer")
	errHeldUnavailable = errors.New("the question could not be asked")
	errHeldNoPresenter = errors.New("This needs your yes on this PC's screen. Run it as administrator to do it without a question.")
)

// heldFull is errHeldUnavailable when a limit on open questions refused
// the question: it reads as that limit's own sentence.
type heldFull struct{ why error }

func (f heldFull) Error() string   { return f.why.Error() }
func (f heldFull) Unwrap() []error { return []error{errHeldUnavailable, f.why} }

// operatorChanges is the runtime's change gate, nil before configureChanges
// composed it.
func (r *runtimeRights) operatorChanges() *rightsChanges {
	if r == nil {
		return nil
	}
	return r.changes
}

// personRoute reports whether the bound caller's act is the person's
// without a question: an elevated caller's.
func (c *rightsChanges) personRoute(ctx context.Context, peer *identity.Peer, by rwire.Subject) bool {
	return c != nil && peer != nil && c.exempt(ctx, peer, by)
}

// operatorRoute performs act through the bound caller's route and returns
// what perform returned. perform runs at most once per act: on an elevated
// call or a direct Panel window's call at once, with that route, or on the
// person's Allow, with routeAllowed, for the first of the calls joined on
// the question. A call that ends before the answer leaves; the question is
// withdrawn when the last one leaves, and a later answer does nothing.
func (c *rightsChanges) operatorRoute(ctx context.Context, peer *identity.Peer, by rwire.Subject, act heldAct, perform func(context.Context, changeRoute) any) (any, error) {
	if c == nil || peer == nil {
		return nil, errHeldUnavailable
	}
	if c.exempt(ctx, peer, by) {
		done := perform(ctx, routeExempt)
		c.recordAct(by, c.requesterOf(peer, by), act, routeExempt, done)
		return done, nil
	}
	panel := c.direct(ctx, peer)
	if panel && !act.panelAsked {
		return perform(ctx, routeDirect), nil
	}
	if c.asks == nil {
		return nil, errHeldUnavailable
	}
	if c.presenter == nil || !c.presenter() {
		return nil, errHeldNoPresenter
	}
	who := requester{words: panelRequester, program: by.Program}
	if !panel {
		who = c.requesterOf(peer, by)
	}
	detail := act.detail
	if through := who.through(); through != "" {
		detail += ". " + through
	}
	asked := &changeQuestion{key: asks.RightsChangeKey, yes: "allow", slots: map[string]string{
		"requester": slotWords(who.words), "change": slotWords(act.words), "program": programSlot(who.program),
		"action": slotWords(detail), "resource": "-"}}
	slog.Info("operator act held for the person", "program", by.Program, "action", act.action, "resource", act.resource)
	// A held act's key names the caller and the act; it carries no policy
	// change, and an empty change has no key of its own.
	key := "held\x00" + by.Account + "\x00" + identity.NormalizeSubjectProgram(by.Program) + "\x00" + act.key
	req, outcome, full := c.admitKeyed(by, who, key, rwire.PolicyChange{}, func(context.Context) (rwire.ChangeRequestOutcome, string) {
		return rwire.ChangeRequestOutcomeApplied, ""
	}, asked, true, nil)
	if outcome != rwire.ChangeRequestOutcomePending || req == nil {
		if full != nil {
			return nil, heldFull{full}
		}
		return nil, errHeldUnavailable
	}
	select {
	case <-req.done:
	case <-ctx.Done():
		c.leaveHeld(req)
		return nil, errHeldWithdrawn
	}
	c.mu.Lock()
	settled := req.outcome
	c.mu.Unlock()
	switch settled {
	case rwire.ChangeRequestOutcomeApplied:
		if ctx.Err() != nil {
			return nil, errHeldWithdrawn
		}
		req.performed.Do(func() {
			req.result = perform(ctx, routeAllowed)
			c.recordAct(by, who, act, routeAllowed, req.result)
		})
		return req.result, nil
	case rwire.ChangeRequestOutcomeRefused:
		return nil, errHeldNotNow
	case rwire.ChangeRequestOutcomeExpired:
		return nil, errHeldExpired
	}
	return nil, errHeldUnavailable
}

// leaveHeld counts one call off req. The last call to leave a pending
// request withdraws its question, outside the lock.
func (c *rightsChanges) leaveHeld(req *changeRequest) {
	c.mu.Lock()
	req.waiting--
	last := req.waiting == 0 && req.outcome == rwire.ChangeRequestOutcomePending
	c.mu.Unlock()
	if last {
		//unchecked: settle reads the record next, whatever the withdrawal did
		_, _, _ = c.asks.book.RetirePendingApplicationAuthorized(req.question, func() error { return nil })
	}
}

// operatorActEvent is the oa_event of the gate's Activity line for a held
// act it performed as the person's.
const operatorActEvent = "rights.operator.act"

// recordAct writes the gate's one Activity line for an act it ran as the
// person's, at once for an elevated caller or after the person's Allow,
// with its outcome: done, or the word of what stopped it. Every caller of
// operatorRoute gets the line from here.
func (c *rightsChanges) recordAct(by rwire.Subject, who requester, act heldAct, route changeRoute, result any) {
	c.r.elevated.mu.Lock()
	sink := c.r.elevated.logs
	c.r.elevated.mu.Unlock()
	if sink == nil {
		return
	}
	outcome := ""
	if act.outcome != nil {
		outcome = act.outcome(result)
	}
	how, after := "allowed", " after your Allow"
	if route == routeExempt {
		how, after = "elevated", " running as administrator"
	}
	msg := "Done for " + who.words + after
	if outcome != "" {
		msg = "Not done for " + who.words + after + ": " + outcome
	} else {
		outcome = "done"
	}
	attrs := map[string]string{"oa_event": operatorActEvent, "program": by.Program, "requester": who.words, "requester_program": who.program,
		"act": act.detail, "action": act.action, "resource": act.resource, "route": how, "outcome": outcome, "line": newChangeCode()}
	if through := who.through(); through != "" {
		attrs["through"] = through
	}
	if err := sink.Write(logstore.Record{Schema: logstore.SchemaVersion, Time: logstore.At(c.now()), Level: logstore.LevelInfo, Msg: msg, Attrs: attrs}); err != nil {
		runtimeDiagnostic(logstore.LevelWarn, "runtime: operator act log: "+err.Error())
	}
}
