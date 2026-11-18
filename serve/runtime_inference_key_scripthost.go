package main

import (
	"context"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	gateway "github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A key for a script host (architect ruling 40 addendum, 2026-11-24, point
// 3). The Panel window's "Connect an app by address" is the person's own
// action and shows the warning beside the key. Any other caller of
// operator@1 IssueKey, the generated MCP tool and the command line among
// them, mints a key for a script host only once the person has allowed that
// script host to use their models: the program holds a permit for
// abstraction.inference/complete on a server the key's requests reach.
// Without one, IssueKey raises that first-use question, which only the person
// answers and which carries the script-host warning (asks.PersonOnly,
// asks.ScriptHostWarning), and waits for the answer within the caller's
// deadline. A key minted for a script host repeats the warning in its
// result's reason.

// keyQuestionWait bounds IssueKey's wait for the person's answer, the one
// wait every OA call that waits on the person uses; the caller's deadline
// bounds it further.
var keyQuestionWait = gateway.DefaultQuestionWait

// keyDecideMargin is the part of the caller's deadline IssueKey keeps after
// its wait for the decision that follows it and the mint.
const keyDecideMargin = 500 * time.Millisecond

// scriptHostKeyRefusal is why IssueKey refuses a key for the script host
// program to caller, or "" when the key may be minted. A refusal reads
// pending:<id> while the person has not answered the question <id>,
// rights:denied after a Don't allow, no_host when no server the key's
// requests reach is listed, and unavailable when no decision or question can
// be made. publisher is the evidence IssueKey read for a packaged program's
// image, and empty for any other program.
func (o *inferenceOperator) scriptHostKeyRefusal(ctx context.Context, caller inference.Subject, program, credential string, publisher asks.Publisher) string {
	r := o.credentials.runtimeRights
	if r == nil || r.policy == nil {
		return "unavailable"
	}
	by := rwire.Subject{Account: caller.Account, Program: caller.Program}
	if (&rightsChanges{r: r}).direct(ctx, boundPeer(ctx, by)) {
		return ""
	}
	subject := rwire.Subject{Account: caller.Account, Program: program}
	var asking []string
	denied, undecided := false, false
	if o.router != nil {
		for _, h := range o.router.Hosts() {
			if h == nil || (credential == "" && h.Hosted) || (credential != "" && (!h.Hosted || h.Credential != credential)) {
				continue
			}
			resource := inference.ResourceHost(h.Name)
			switch r.decide(ctx, subject, inference.ActionComplete, resource).Outcome {
			case rwire.DecisionOutcomePermitted:
				return ""
			case rwire.DecisionOutcomeDenied:
				denied = true
			case rwire.DecisionOutcomeNotGranted:
				asking = append(asking, resource)
			default:
				undecided = true
			}
		}
	}
	switch {
	case len(asking) == 0 && denied:
		return "rights:denied"
	case len(asking) == 0 && undecided:
		return "unavailable"
	case len(asking) == 0:
		return "no_host"
	case r.firstUse == nil || r.awaitQuestions == nil:
		return "unavailable"
	}
	resource := asking[0]
	// The question's publisher is the program file's own, or for a packaged
	// program the evidence its image gave (IssueKey).
	evidence := programPublisher(program)
	if publisher != (asks.Publisher{}) {
		evidence = func() asks.Publisher { return publisher }
	}
	id := r.firstUse(ctx, subject, evidence, inference.ActionComplete, resource)
	if id == "" {
		return "unavailable"
	}
	// The wait ends keyDecideMargin before the caller's deadline, which the
	// decision after it and the mint need.
	until := time.Now().Add(keyQuestionWait)
	if deadline, ok := ctx.Deadline(); ok && deadline.Add(-keyDecideMargin).Before(until) {
		until = deadline.Add(-keyDecideMargin)
	}
	wait, cancel := context.WithDeadline(ctx, until)
	r.awaitQuestions(wait, subject, []string{id})
	cancel()
	switch r.decide(ctx, subject, inference.ActionComplete, resource).Outcome {
	case rwire.DecisionOutcomePermitted:
		return ""
	case rwire.DecisionOutcomeDenied:
		return "rights:denied"
	}
	return "pending:" + id
}

// programPublisher is the publisher evidence of the program file itself, the
// question's publisher when the program is not the caller (ASK-A6). A file
// that cannot be verified gives none.
func programPublisher(program string) func() asks.Publisher {
	return func() asks.Publisher {
		code, proof, err := identity.VerifyFile(program, nil)
		if err != nil || proof <= identity.ProofNone {
			return asks.Publisher{}
		}
		return asks.CodePublisher(code)
	}
}
