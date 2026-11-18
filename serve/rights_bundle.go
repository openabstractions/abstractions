package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"strings"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// bundleReply is the JSON document `rights grant --for` prints.
type bundleReply struct {
	Command  string        `json:"command"`
	Bundle   string        `json:"for"`
	Outcome  string        `json:"outcome"`
	Revision string        `json:"revision,omitempty"`
	Subject  *probeSubject `json:"subject"`
	Why      string        `json:"why"`
	Rules    []grants.Rule `json:"rules"`
	Landed   []grants.Rule `json:"landed"`
	Stopped  *grants.Rule  `json:"stopped,omitempty"`
	Current  *ruleJSON     `json:"current,omitempty"`
	// Request and Expires name the change request that stopped the bundle.
	Request string `json:"request,omitempty"`
	Expires string `json:"expires,omitempty"`
}

func splitList(s string) []string {
	var out []string
	for _, item := range strings.Split(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// rightsBundle requests every rule of a bundle as one RequestSetRules call
// for the named program (RIGHTS-O17): the person reads one question and Allow
// writes all of the rules or none. The command waits as its caller named.
// A runtime without RequestSetRules needs an update; the command never falls
// back to a request per rule or to a direct edit.
func rightsBundle(machine *client.Machine, source endpointSource, call func() (context.Context, context.CancelFunc), command, bundle string, rule rightsRule, rules []grants.Rule, revision, why string, ttl, wait time.Duration, asJSON bool, output io.Writer) error {
	command += " --for " + bundle
	operator, err := resolveOperator(machine, source, call, command)
	if err != nil {
		return err
	}
	return requestBundle(operator, command, bundle, rule.subject(), rules, revision, why, ttl, wait, timeoutOf(call), asJSON, output)
}

// setOperator is the rights operator surface a set request uses.
type setOperator interface {
	RequestSetRulesContext(context.Context, rightswire.SetRulesChange, int64) (rightswire.SetRulesRequest, error)
	ObserveChangeRequestContext(context.Context, string, int64) (rightswire.ChangeRequestState, error)
}

// requestSet requests set and follows it within wait as requestChange does.
func requestSet(operator setOperator, set rightswire.SetRulesChange, wait, timeout time.Duration) (rightswire.ChangeRequestState, error) {
	return followChange(operator.ObserveChangeRequestContext, func(ctx context.Context, waitMs int64) (rightswire.ChangeRequestState, error) {
		reply, err := operator.RequestSetRulesContext(ctx, set, waitMs)
		return reply.State, err
	}, wait, timeout)
}

// requestBundle sends one bundle's set request through operator and prints
// its outcome.
func requestBundle(operator setOperator, command, bundle string, subject rights.Subject, rules []grants.Rule, revision, why string, ttl, wait, timeout time.Duration, asJSON bool, output io.Writer) error {
	reply := bundleReply{Command: command, Bundle: bundle, Subject: subjectOf(subject), Why: why, Rules: rules, Landed: []grants.Rule{}}
	set := rightswire.SetRulesChange{ExpectedRevision: revision, TTLMs: ttl.Milliseconds(), Why: why}
	for _, r := range rules {
		set.Rules = append(set.Rules, rights.PolicyRule{Subject: subject, Action: r.Action, Resource: r.Resource, Permit: true})
	}
	state, err := requestSet(operator, set, wait, timeout)
	var failure error
	switch {
	case err != nil && unknownChangeMethod(err):
		reply.Outcome = "unavailable"
		failure = &oasetup.ExitError{Code: oasetup.ExitRefusedCall, Err: fmt.Errorf("%s: OpenAbstractions needs an update to ask for these permissions in one question; nothing changed", command)}
	case err != nil:
		reply.Outcome = "uncertain"
		failure = changeUncertain(command, err)
	default:
		reply.Outcome, reply.Revision, reply.Request, reply.Expires = state.Outcome.String(), state.Revision, state.ID, state.Expires
		failure = changeFailure(command, state)
		if state.Outcome == rightswire.ChangeRequestOutcomeApplied {
			reply.Landed = rules
		}
	}
	return bundlePrint(output, asJSON, reply, failure)
}

// timeoutOf is the per-call budget the call function gives.
func timeoutOf(call func() (context.Context, context.CancelFunc)) time.Duration {
	ctx, cancel := call()
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		return 10 * time.Second
	}
	return time.Until(deadline)
}

func bundlePrint(output io.Writer, asJSON bool, reply bundleReply, failure error) error {
	if asJSON {
		if err := writeJSON(output, reply); err != nil {
			return err
		}
		return failure
	}
	// Every write into b below targets a strings.Builder, which never errors;
	// the only write that can fail is the io.WriteString to output at the end.
	var b strings.Builder
	//unchecked: strings.Builder never errors
	fmt.Fprintf(&b, "%s: %s for %s running %s", reply.Command, reply.Outcome, reply.Subject.Account, reply.Subject.Program)
	if reply.Revision != "" {
		//unchecked: strings.Builder never errors
		fmt.Fprintf(&b, "; policy revision now %s", reply.Revision)
	}
	//unchecked: strings.Builder never errors
	b.WriteString("\n")
	for _, r := range reply.Landed {
		//unchecked: strings.Builder never errors
		fmt.Fprintf(&b, "  permit %s on %s (why %q)\n", r.Action, r.Resource, reply.Why)
	}
	if reply.Stopped != nil {
		//unchecked: strings.Builder never errors
		fmt.Fprintf(&b, "  stopped at %s on %s: %s", reply.Stopped.Action, reply.Stopped.Resource, reply.Outcome)
		if reply.Current != nil {
			//unchecked: strings.Builder never errors
			fmt.Fprintf(&b, "; current rule: %s", ruleWord(reply.Current.Permit))
		}
		//unchecked: strings.Builder never errors
		b.WriteString("\n")
	}
	if _, err := io.WriteString(output, b.String()); err != nil {
		return err
	}
	return failure
}
