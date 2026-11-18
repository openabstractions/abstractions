package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"

	asks "github.com/openabstractions/abstraction-asks/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The operator gate holds an operator call that widens what a program or
// another computer may do, or replaces or destroys a saved secret. The Panel
// window and an elevated caller apply at once. Any other operator program's
// call raises one rights.change question and answers with its id; after the
// person's Allow, the same call from the same program with the same request
// applies once, within the question's lifetime. Not now and expiry change
// nothing. A call from a program that is no operator program passes: its
// rights were the person's own grant.

// gatedCall is one operator call as the gate binds it.
type gatedCall struct {
	// contract and method name the call; request is its canonical request,
	// bound by its digest.
	contract, method string
	request          []byte
	// words complete the question, "Let <requester> <words>?".
	words string
	// action and resource are the call's registered action and resource.
	action, resource string
}

// presenterKeyStore reports OpenAbstractions' own question window saving the
// key the person typed into it. Every other gated call from that window
// raises the question as it does for any other program.
func (c *rightsChanges) presenterKeyStore(ctx context.Context, peer *identity.Peer, call gatedCall) bool {
	return call.contract == "abstraction.credentials/holder" && call.method == "Store" &&
		!c.r.engineCheck && c.r.isPresenterPeer(ctx, peer)
}

// gateKey binds a held call to the program, the contract, the method and
// the request digest.
func gateKey(by rwire.Subject, call gatedCall) string {
	sum := sha256.Sum256(call.request)
	return "gate\x00" + by.Account + "\x00" + identity.NormalizeSubjectProgram(by.Program) + "\x00" +
		call.contract + "\x00" + call.method + "\x00" + hex.EncodeToString(sum[:])
}

// operatorGate reports whether call applies now. When it does not, question
// is the pending rights.change question; an empty question with ok false is
// a question that could not be asked.
func (c *rightsChanges) operatorGate(ctx context.Context, peer *identity.Peer, by rwire.Subject, call gatedCall) (ok bool, question string) {
	if c == nil || peer == nil {
		return false, ""
	}
	if !c.r.isOperator(by.Program) || c.direct(ctx, peer) || c.presenterKeyStore(ctx, peer, call) {
		return true, ""
	}
	if c.exempt(ctx, peer, by) {
		c.recordAct(by, c.requesterOf(peer, by), c.gateAct(call), routeExempt, nil)
		return true, ""
	}
	if c.asks == nil || c.r.engineCheck {
		return false, ""
	}
	key := gateKey(by, call)
	now := c.now()
	c.mu.Lock()
	for _, held := range c.requests {
		if held.key != key {
			continue
		}
		if held.outcome == rwire.ChangeRequestOutcomeApplied && !held.used && now.Before(held.expires) {
			held.used = true
			c.mu.Unlock()
			c.recordAct(by, c.requesterOf(peer, by), c.gateAct(call), routeAllowed, nil)
			return true, ""
		}
	}
	c.mu.Unlock()
	who := c.requesterOf(peer, by)
	detail := call.words
	if through := who.through(); through != "" {
		detail += ". " + through
	}
	asked := &changeQuestion{key: asks.RightsChangeKey, yes: "allow", slots: map[string]string{
		"requester": slotWords(who.words), "change": slotWords(call.words), "program": programSlot(who.program),
		"action": slotWords(call.action), "resource": slotWords(call.resource)}}
	req, outcome, _ := c.admitKeyed(by, who, key, rwire.PolicyChange{}, func(context.Context) (rwire.ChangeRequestOutcome, string) {
		return rwire.ChangeRequestOutcomeApplied, ""
	}, asked, false, nil)
	if outcome != rwire.ChangeRequestOutcomePending || req == nil {
		return false, ""
	}
	slog.Info("operator call waits for the person", "program", by.Program, "action", call.action, "resource", call.resource, "question", req.question, "detail", detail)
	return false, req.question
}

func (c *rightsChanges) gateAct(call gatedCall) heldAct {
	return heldAct{key: call.method, words: call.words, detail: call.words, action: call.action, resource: call.resource}
}

// savedKeyVerbs words a holder change in the question.
var savedKeyVerbs = map[string]string{"Store": "save the key '%s'", "Rotate": "rotate the saved key '%s'", "Revoke": "delete the saved key '%s'"}

// operatorGate is the credentials host's OperatorGate.
func (c *runtimeCredentials) operatorGate(ctx context.Context, peer *identity.Peer, subject cwire.Subject, method, action string, request []byte, name string) (bool, string) {
	if c == nil || c.runtimeRights == nil {
		return true, ""
	}
	changes := c.runtimeRights.operatorChanges()
	if changes == nil {
		return true, ""
	}
	verb, known := savedKeyVerbs[method]
	if !known {
		verb = "change the saved key '%s'"
	}
	return changes.operatorGate(ctx, peer, rwire.Subject{Account: subject.Account, Program: subject.Program}, gatedCall{
		contract: "abstraction.credentials/holder", method: method, request: request,
		words: fmt.Sprintf(verb, name), action: action, resource: "credential:" + name})
}
