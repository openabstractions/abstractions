package main

import (
	"errors"
	"os"
	"strings"
	"sync"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The agent connection pages say in one plain sentence what stops a
// connection and what to do next; the closed stage code and the error stay
// in Technical details (agent-ux report 2026-11-22: Codex showed the code
// "installed_gateway", Claude looped on "Connection setup is unavailable").

// agentHomeIsolated is whether this Panel runs on an isolated test home,
// where connecting agents needs the installed OpenAbstractions. Tests
// replace it.
var agentHomeIsolated = func() bool {
	home, err := setup.CurrentHome()
	return err == nil && home.Isolated
}

// agentSetupBlocker is the sentence for a failure that comes from
// OpenAbstractions' own installation rather than from the agent: an
// isolated home, the agent's integration not installed, or
// OpenAbstractions' own connection helper missing. It answers ""
// for every other failure.
func agentSetupBlocker(err error, agent string) string {
	if agentHomeIsolated() {
		return "Connecting " + agent + " needs the installed OpenAbstractions. Open OpenAbstractions from the Start menu, then select Check again."
	}
	if errors.Is(err, setup.ErrNoInstalledAgentImage) {
		return "OpenAbstractions for " + agent + " isn't installed. Add it from Apps, then turn it on."
	}
	if err != nil && errors.Is(err, os.ErrNotExist) {
		return "OpenAbstractions is missing its connection helper. Reinstall OpenAbstractions, then select Check again."
	}
	return ""
}

// agentAttention keeps, by party, the sentence of the last connection
// failure an agent page met, so the Catalog and Apps rows say Needs
// attention instead of a plain Not connected. A read that works clears it.
// It lives as long as the Panel.
var agentAttention sync.Map

// noteAgentAttention records party's failure sentence; "" clears it.
func noteAgentAttention(party, sentence string) {
	if sentence == "" {
		agentAttention.Delete(party)
		return
	}
	agentAttention.Store(party, sentence)
}

// agentAttentionFor is party's recorded failure sentence, or "".
func agentAttentionFor(party string) string {
	if value, ok := agentAttention.Load(party); ok {
		sentence, _ := value.(string)
		return sentence
	}
	return ""
}

// firstSentence is the reason part of a guidance sentence: its text up to
// the first ". ", which drops the next step a page's own button offers.
func firstSentence(text string) string {
	if at := strings.Index(text, ". "); at > 0 {
		return text[:at+1]
	}
	return text
}

// connectFailed records a Connect that failed: the Catalog and Apps rows
// read Needs attention with its reason, and Activity gets one line for the
// attempt (agent-ux 2026-11-22).
func (p *servicePanel) connectFailed(party, title, sentence string) {
	noteAgentAttention(party, sentence)
	p.appActivity.add(applicationActivity{App: title, What: "Connect stopped. " + firstSentence(sentence), Outcome: "Not connected"})
}

// disconnectDone records the outcome of a Disconnect press as one Activity
// line in the words of the action the person chose.
func (p *servicePanel) disconnectDone(title string, err error) {
	if err != nil {
		p.appActivity.add(applicationActivity{App: title, What: "Disconnect stopped. " + title + " is still connected to OpenAbstractions.", Outcome: "Connected"})
		return
	}
	p.appActivity.add(applicationActivity{App: title, What: "Disconnected " + title + " from OpenAbstractions.", Outcome: "Not connected"})
}
