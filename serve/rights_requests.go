package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// Rights changes from the command line are requests (rights RIGHTS-O17,
// architect ruling A of 2026-11-22): the person confirms each in a popup the
// runtime words, and the command waits within --wait for the answer. A
// command running elevated is exempt while the elevated-callers default is
// on, and its change applies at once.

// untilSettled is the wait of a change command whose caller named no
// --wait: it follows its request until the request settles.
const untilSettled time.Duration = -1

// maxChangeCall is the longest single wait the runtime serves.
const maxChangeCall = 30 * time.Second

// changeOperator is the rights operator surface a change request uses.
type changeOperator interface {
	RequestChangeContext(context.Context, rightswire.PolicyChange, int64) (rightswire.ChangeRequestState, error)
	ObserveChangeRequestContext(context.Context, string, int64) (rightswire.ChangeRequestState, error)
}

// requestChange requests change and waits within wait for it to settle,
// following the request in calls of at most maxChangeCall. timeout is each
// call's own budget beside its wait. A lost reply is uncertain.
func requestChange(operator changeOperator, change rightswire.PolicyChange, wait, timeout time.Duration) (rightswire.ChangeRequestState, error) {
	return followChange(operator.ObserveChangeRequestContext, func(ctx context.Context, waitMs int64) (rightswire.ChangeRequestState, error) {
		return operator.RequestChangeContext(ctx, change, waitMs)
	}, wait, timeout)
}

// followChange sends one change request and observes it until it settles or
// wait ends, as requestChange describes.
func followChange(observe func(context.Context, string, int64) (rightswire.ChangeRequestState, error), send func(context.Context, int64) (rightswire.ChangeRequestState, error), wait, timeout time.Duration) (rightswire.ChangeRequestState, error) {
	slice := changeSlices(wait)
	first := slice()
	ctx, cancel := context.WithTimeout(context.Background(), first+timeout)
	state, err := send(ctx, first.Milliseconds())
	cancel()
	for err == nil && state.Outcome == rightswire.ChangeRequestOutcomePending {
		next := slice()
		if next <= 0 {
			break
		}
		ctx, cancel := context.WithTimeout(context.Background(), next+timeout)
		state, err = observe(ctx, state.ID, next.Milliseconds())
		cancel()
	}
	return state, err
}

// changeSlices gives the wait of each next call within wait: at most
// maxChangeCall, and none once wait has ended. untilSettled never ends.
func changeSlices(wait time.Duration) func() time.Duration {
	if wait == untilSettled {
		return func() time.Duration { return maxChangeCall }
	}
	deadline := time.Now().Add(wait)
	return func() time.Duration { return min(max(time.Until(deadline), 0), maxChangeCall) }
}

// changeFailure is the error a settled request ends a change command with,
// or nil when it applied.
func changeFailure(command string, state rightswire.ChangeRequestState) error {
	switch state.Outcome {
	case rightswire.ChangeRequestOutcomeApplied:
		return nil
	case rightswire.ChangeRequestOutcomePending:
		return &oasetup.ExitError{Code: oasetup.ExitWaiting, Err: fmt.Errorf("%s: pending: confirm it in the OpenAbstractions popup before %s; follow it with: openabstractions rights requests --follow %s", command, state.Expires, state.ID)}
	case rightswire.ChangeRequestOutcomeRefused:
		return refusal(command, "refused", "the person answered Not now; nothing changed")
	case rightswire.ChangeRequestOutcomeExpired:
		return refusal(command, "expired", "nobody answered within ten minutes; nothing changed")
	case rightswire.ChangeRequestOutcomeForbidden:
		return rightsOperatorRefusal(command, "forbidden", "")
	}
	return refusal(command, state.Outcome.String(), "")
}

// changeUncertain is the error for a lost reply.
func changeUncertain(command string, err error) error {
	if unknownChangeMethod(err) {
		return &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: this runtime predates change requests; update OpenAbstractions, or make the change in the Panel", command)}
	}
	return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: outcome uncertain; run openabstractions rights requests before another change: %w", command, err)}
}

// unknownChangeMethod reports a runtime that does not serve change requests.
func unknownChangeMethod(err error) bool {
	var service *rightswire.ServiceError
	return errors.As(err, &service) && service.Code == rightswire.ServiceErrorCodeUnknownMethod
}

// changeWords prints a request's id and expiry beside its outcome.
func pendingWords(state rightswire.ChangeRequestState) string {
	switch state.Outcome {
	case rightswire.ChangeRequestOutcomePending:
		return fmt.Sprintf("; request %s waits for the person until %s", state.ID, state.Expires)
	case rightswire.ChangeRequestOutcomeApplied:
		if state.Exempt {
			return fmt.Sprintf("; request %s applied as administrator", state.ID)
		}
		return fmt.Sprintf("; request %s allowed", state.ID)
	}
	if state.ID != "" {
		return "; request " + state.ID
	}
	return ""
}

// requestJSON is one change request as rights requests prints it.
type requestJSON struct {
	ID       string    `json:"id"`
	Outcome  string    `json:"outcome"`
	Revision string    `json:"revision,omitempty"`
	Expires  string    `json:"expires,omitempty"`
	Exempt   bool      `json:"exempt,omitempty"`
	Kind     string    `json:"kind,omitempty"`
	Rule     *ruleJSON `json:"rule,omitempty"`
	Name     string    `json:"name,omitempty"`
	On       *bool     `json:"on,omitempty"`
	Action   string    `json:"action,omitempty"`
	// Program, Address and Rules are a declaration's program, server address
	// and exact rule set.
	Program string     `json:"program,omitempty"`
	Address string     `json:"address,omitempty"`
	Rules   []ruleJSON `json:"rules,omitempty"`
}

func requestOf(state rightswire.ChangeRequestState) requestJSON {
	out := requestJSON{ID: state.ID, Outcome: state.Outcome.String(), Revision: state.Revision, Expires: state.Expires, Exempt: state.Exempt}
	if change := state.Change; change != nil {
		out.Kind, out.Name, out.Action = change.Kind.String(), change.Name, change.Action
		if change.Rule != nil {
			rule := ruleOf(*change.Rule)
			out.Rule = &rule
		}
		out.Program, out.Address = change.Program, change.Address
		for _, rule := range change.Rules {
			out.Rules = append(out.Rules, ruleOf(rule))
		}
		if change.Kind == rightswire.ChangeKindSetDefault {
			on := change.On
			out.On = &on
		}
	}
	return out
}

// setRequestOf is one set request as rights requests prints it.
func setRequestOf(set rightswire.SetRulesRequest) requestJSON {
	out := requestOf(set.State)
	out.Kind = "set_rules"
	if set.Change != nil {
		for _, rule := range set.Change.Rules {
			out.Rules = append(out.Rules, ruleOf(rule))
		}
	}
	return out
}

type requestsReply struct {
	Command  string        `json:"command"`
	Outcome  string        `json:"outcome"`
	Requests []requestJSON `json:"requests,omitempty"`
}

// rightsRequests lists this program's change requests, or follows one within
// wait.
func rightsRequests(machine *client.Machine, source endpointSource, call func() (context.Context, context.CancelFunc), command, follow string, wait time.Duration, asJSON bool, output io.Writer) error {
	operator, err := resolveOperator(machine, source, call, command)
	if err != nil {
		return err
	}
	reply := requestsReply{Command: command}
	if follow != "" {
		var state rightswire.ChangeRequestState
		slice := changeSlices(wait)
		for {
			next := slice()
			ctx, cancel := context.WithTimeout(context.Background(), next+timeoutOf(call))
			state, err = operator.ObserveChangeRequestContext(ctx, follow, next.Milliseconds())
			cancel()
			if err != nil || state.Outcome != rightswire.ChangeRequestOutcomePending || slice() <= 0 {
				break
			}
		}
		if err != nil {
			return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
		}
		reply.Outcome = state.Outcome.String()
		if state.ID != "" {
			reply.Requests = []requestJSON{requestOf(state)}
		}
		failure := changeFailure(command, state)
		if state.Outcome == rightswire.ChangeRequestOutcomeUnknown {
			failure = refusal(command, "unknown", "no request "+follow+" from this program; the runtime keeps requests in memory until it restarts")
		}
		return printRequests(output, asJSON, reply, failure)
	}
	ctx, cancel := call()
	page, err := operator.ListChangeRequestsContext(ctx)
	cancel()
	if err != nil {
		if unknownChangeMethod(err) {
			return changeUncertain(command, err)
		}
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	reply.Outcome = page.Outcome.String()
	ctx, cancel = call()
	sets, err := operator.ListSetRulesRequestsContext(ctx)
	cancel()
	if err != nil && !unknownChangeMethod(err) {
		return &oasetup.ExitError{Code: oasetup.ExitNotResolved, Err: fmt.Errorf("%s: %w", command, err)}
	}
	// A runtime before RequestSetRules holds no set requests.
	for _, set := range sets.Requests {
		reply.Requests = append(reply.Requests, setRequestOf(set))
	}
	for _, state := range page.Requests {
		reply.Requests = append(reply.Requests, requestOf(state))
	}
	var failure error
	if page.Outcome != rightswire.PolicyPageOutcomePage {
		failure = rightsOperatorRefusal(command, page.Outcome.String(), "")
	}
	return printRequests(output, asJSON, reply, failure)
}

func printRequests(output io.Writer, asJSON bool, reply requestsReply, failure error) error {
	if asJSON {
		if err := writeJSON(output, reply); err != nil {
			return err
		}
		return failure
	}
	if len(reply.Requests) == 0 {
		if _, err := fmt.Fprintf(output, "%s: %s; no requests\n", reply.Command, reply.Outcome); err != nil {
			return err
		}
		return failure
	}
	table := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
	fmt.Fprintln(table, "REQUEST\tSTATE\tCHANGE\tEXPIRES")
	for _, r := range reply.Requests {
		what := r.Kind
		switch {
		case r.Rule != nil:
			what += " " + r.Rule.Action + " on " + r.Rule.Resource + " for " + shortProgramName(r.Rule.Subject.Program)
		case r.Kind == "set_rules" && len(r.Rules) > 0:
			what += fmt.Sprintf(" %d permits for %s", len(r.Rules), shortProgramName(r.Rules[0].Subject.Program))
		case r.Name != "" && r.Kind == "declaration":
			what += fmt.Sprintf(" %s (%d rules)", r.Name, len(r.Rules))
		case r.Name != "":
			what += " " + r.Name
		case r.Action != "":
			what += " " + r.Action
		}
		//unchecked: table buffers in memory; the write to the underlying output surfaces at Flush, which is checked below
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", r.ID, r.Outcome, what, r.Expires)
	}
	if err := table.Flush(); err != nil {
		return err
	}
	return failure
}

// requestRuleChange is grant and revoke as a change request.
func requestRuleChange(operator *rights.Operator, command string, rule rights.PolicyRule, revision string, revoke bool, why string, ttl time.Duration, wait, timeout time.Duration) (rightswire.ChangeRequestState, error) {
	change := rightswire.PolicyChange{Kind: rightswire.ChangeKindSetRule, ExpectedRevision: revision, Rule: &rule, TTLMs: ttl.Milliseconds(), Why: why}
	if revoke {
		rule.Permit = false
		change = rightswire.PolicyChange{Kind: rightswire.ChangeKindRevokeRule, ExpectedRevision: revision, Rule: &rule}
	}
	state, err := requestChange(operator, change, wait, timeout)
	if err != nil {
		return state, changeUncertain(command, err)
	}
	return state, nil
}

// The command's caller owns how long to follow its accepted edit. Tests that
// exercise a later answer use an expired caller for this phase.
var followPendingEdit = followPendingEditFromCaller

// followPendingEditFromCaller follows a provider or inference edit turned
// into a change request (architect ruling (3) of 2026-11-22).
func followPendingEditFromCaller(ctx context.Context, machine *client.Machine, command, reason string) (bool, error) {
	id, ok := strings.CutPrefix(reason, "pending:")
	if !ok || id == "" {
		return false, nil
	}
	state := rightswire.ChangeRequestState{Outcome: rightswire.ChangeRequestOutcomePending, ID: id, Expires: "it expires"}
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		return true, pendingEditStopped(command, state, ctx.Err())
	}
	for state.Outcome == rightswire.ChangeRequestOutcomePending {
		if err := ctx.Err(); err != nil {
			return true, pendingEditStopped(command, state, err)
		}
		next := maxChangeCall
		if deadline, ok := ctx.Deadline(); ok {
			next = min(next, time.Until(deadline))
		}
		if next < time.Millisecond {
			return true, pendingEditStopped(command, state, ctx.Err())
		}
		observed, err := operator.ObserveChangeRequestContext(ctx, id, next.Milliseconds())
		if err != nil {
			if cause := callerEnded(ctx); cause != nil {
				return true, pendingEditStopped(command, state, cause)
			}
			return true, changeUncertain(command, err)
		}
		state = observed
	}
	return true, changeFailure(command, state)
}

// callerEnded is the caller's cancellation, or context.DeadlineExceeded once
// the caller's deadline has passed. A call's native I/O reports that deadline
// before the context's timer marks ctx done, and the request stays pending in
// either ordering.
func callerEnded(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func pendingEditStopped(command string, state rightswire.ChangeRequestState, cause error) error {
	if errors.Is(cause, context.Canceled) {
		return &oasetup.ExitError{Code: oasetup.ExitInterrupted, Err: fmt.Errorf("%s was interrupted while following the pending change. It remains available through openabstractions rights requests --follow %s (%w)", command, state.ID, cause)}
	}
	if state.Expires == "" {
		state.Expires = "it expires"
	}
	return changeFailure(command, state)
}
