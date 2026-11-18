package main

import (
	"errors"
	"os"
	"strings"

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

// firstSentence is the reason part of a guidance sentence: its text up to
// the first ". ", which drops the next step a page's own button offers.
func firstSentence(text string) string {
	if at := strings.Index(text, ". "); at > 0 {
		return text[:at+1]
	}
	return text
}
