//go:build windows

package main

import (
	"context"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// A key the person types into OpenAbstractions' own key popup and allows is
// saved at once: the installed presenter, matched by file identity over a
// real named-pipe peer, stores the key with no rights.change question.
func TestPresenterKeyStoreAppliesWithoutQuestion(t *testing.T) {
	c, r := changeGateUnit(t, true)
	exe := testProgram(t)
	held, err := openPanelImage(context.Background(), fileid.Self, exe, fileid.FollowLocalLinks)
	if err != nil {
		t.Fatal(err)
	}
	r.panels.presenters = append(r.panels.presenters, held)
	r.panels.presenterPaths = append(r.panels.presenterPaths, exe)
	peer, _ := applicationV3NativePeer(t)
	by, err := rightsSubjectOf(peer)
	if err != nil {
		t.Fatal(err)
	}
	if !r.isOperator(by.Program) {
		r.operators = append(r.operators, by.Program)
	}
	creds := &runtimeCredentials{runtimeRights: r}
	ok, question := creds.operatorGate(context.Background(), peer, cwire.Subject{Account: by.Account, Program: by.Program},
		"Store", credentials.ActionSecretRotate, rotateRequestFixture("openai", "secret"), "openai")
	if !ok || question != "" {
		t.Fatalf("the presenter's store was held: %v %q", ok, question)
	}
	records, _, err := c.asks.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range records {
		if q.Pending() {
			t.Fatalf("a question is pending after the presenter's store: %+v", q)
		}
	}
	for _, method := range []string{"Rotate", "Revoke"} {
		ok, question := creds.operatorGate(context.Background(), peer, cwire.Subject{Account: by.Account, Program: by.Program},
			method, credentials.ActionSecretRotate, rotateRequestFixture("openai", "secret"), "openai")
		if ok || question == "" {
			t.Fatalf("the presenter's %s applied without a question: %v %q", method, ok, question)
		}
	}
	ok, question = c.operatorGate(context.Background(), peer, by, gatedCall{
		contract: "abstraction.inference/operator@1", method: "SetGateway", request: []byte("open"),
		words: "open the inference gateway on 127.0.0.1:8080", action: "inference.host.manage", resource: "gateway:127.0.0.1:8080"})
	if ok || question == "" {
		t.Fatalf("the presenter's SetGateway applied without a question: %v %q", ok, question)
	}
}
