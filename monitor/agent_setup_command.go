package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type agentCommand func(context.Context, string, ...string) ([]byte, error)

// runAgentSetup runs one setup command with OpenAbstractions' own gateway,
// which saves helper in the agent's settings. The gateway opens the held
// helper for its identity and never starts it. Every agent's setup command
// runs through here.
func runAgentSetup(ctx context.Context, gateway func(context.Context) (heldAgentImage, error), helper heldAgentImage, command agentCommand, args ...string) (raw []byte, err error) {
	manager, err := holdAgentGateway(ctx, gateway)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, manager.Close()) }()
	args = append(args, "--helper-program", helper.Program(), "--helper-key", helper.FileKey())
	raw, err = command(ctx, manager.Program(), args...)
	return raw, errors.Join(err, manager.Check(ctx), helper.Check(ctx))
}

// holdAgentGateway holds the installed gateway, checked.
func holdAgentGateway(ctx context.Context, gateway func(context.Context) (heldAgentImage, error)) (heldAgentImage, error) {
	if gateway == nil {
		return nil, errors.New("installed connection management unavailable")
	}
	manager, err := gateway(ctx)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		return nil, errors.New("installed connection management unavailable")
	}
	if err := manager.Check(ctx); err != nil {
		return nil, errors.Join(err, manager.Close())
	}
	return manager, nil
}

// errAgentLinkNotSaved is a setup command that succeeded while the agent's
// settings do not hold the link it reported.
var errAgentLinkNotSaved = errors.New("the agent's settings hold no saved link to the installed connector")

// agentSetupReasons are the closed reasons a gateway setup command gives in
// its OA_AGENT_SETUP_ERROR line, each with the sentence the person reads.
// {agent} is the agent's name.
var agentSetupReasons = map[string]string{
	"record":        "OpenAbstractions' saved record of the {agent} connection doesn't match this account. Disconnect {agent}, then connect again.",
	"settings_file": "OpenAbstractions couldn't read {agent}'s settings file. Check that file, then connect again.",
	"foreign_entry": "{agent}'s settings already have an OpenAbstractions entry that something else changed. Remove that entry in {agent}, then connect.",
	"cli":           "{agent} stopped with an error while OpenAbstractions changed its settings. Open {agent}, then connect again.",
	"not_saved":     "{agent} didn't save the OpenAbstractions connection. Connect again.",
	"helper":        "The installed OpenAbstractions connector changed while {agent} was connecting. Connect again.",
	"deadline":      "{agent} took too long to answer. Connect again.",
	"other":         "OpenAbstractions couldn't save its connection in {agent}'s settings. Connect again.",
}

// setupOperationPrefix marks a setup command's failure in
// panelConfigurationError.pluginOperation, followed by the agent.
const setupOperationPrefix = "setup_"

func agentSetupSentence(agent, reason string) string {
	return strings.ReplaceAll(agentSetupReasons[reason], "{agent}", product.AgentConnectionTitle(agent))
}

// agentConnectFailure is the one plain sentence for a Connect that failed:
// the command's own reason, what is missing from this computer, or that the
// agent kept no link.
func agentConnectFailure(err error, title string) string {
	if sentence := panelConfigurationSentence(err); sentence != "" {
		return sentence
	}
	if sentence := agentSetupBlocker(err, title); sentence != "" {
		return sentence
	}
	switch {
	case errors.Is(err, errAgentLinkNotSaved):
		return strings.ReplaceAll(agentSetupReasons["not_saved"], "{agent}", title)
	case errors.Is(err, errAgentNameHeld):
		return "An older OpenAbstractions connector still holds " + title + "'s name. Remove it in Apps, then connect again."
	}
	return "OpenAbstractions couldn't connect " + title + ". Select Check again."
}

// logConnectFailure writes one line for a failed Connect with its cause.
func logConnectFailure(title, sentence string, err error) {
	log.Printf("%s Connect: failed: %s cause: %v", title, sentence, err)
}

// Reasons a page offers Reconnect for a saved link.
const (
	reconnectOlderConnector = "older_connector" // settings start an earlier helper
	reconnectNotEnrolled    = "not_enrolled"    // OpenAbstractions no longer knows it
)

// agentReconnectReason is why the saved link to program needs Reconnect, or
// empty. enrolled reads the helper's enrollment; a read that fails leaves
// the page as it was.
func agentReconnectReason(ctx context.Context, party setup.AgentParty, program string, enrolled func(context.Context, string) (bool, error)) string {
	if startsEarlierHelper(party, program) {
		return reconnectOlderConnector
	}
	if enrolled == nil {
		return ""
	}
	if held, err := enrolled(ctx, program); err == nil && !held {
		return reconnectNotEnrolled
	}
	return ""
}

// startsEarlierHelper reports a saved link whose program is gone or differs
// from the helper party's installer placed. Tests replace it. Platforms that
// keep per-user helper copies have no installed helper to compare.
var startsEarlierHelper = func(party setup.AgentParty, program string) bool {
	if agentPerUserCopies(runtime.GOOS) {
		return false
	}
	if _, err := os.Lstat(program); errors.Is(err, os.ErrNotExist) {
		return true
	}
	installed, ok := setup.InstalledAgentImagePath(party)
	if !ok {
		return false
	}
	if _, err := os.Lstat(installed); err != nil {
		return false
	}
	return !fileid.SamePathName(filepath.Clean(program), filepath.Clean(installed))
}

// agentEnrolled reads whether party's helper at program is enrolled.
func (p *servicePanel) agentEnrolled(base string) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, program string) (bool, error) {
		native, err := p.agentEnrollmentForPanel(ctx)
		if err != nil {
			return false, err
		}
		var result applications.AgentEnrollmentResult
		if result, err = native.ReadAgentEnrollment(ctx, agentProgramApplication(program, base)); err != nil {
			return false, err
		}
		return agentEnrollmentHeld(result)
	}
}
