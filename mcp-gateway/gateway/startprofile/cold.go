package startprofile

import (
	"errors"
	"path/filepath"
	"regexp"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// Launch returns the Claude launch a retained Claude chat names.
func Launch(c *Resume) (*msg.ChatLaunch, error) {
	bad := func() (*msg.ChatLaunch, error) { return nil, errors.New("owned cold resume correlation unavailable") }
	claim, err := c.Claim()
	if err != nil || c.Host == "" || claim.Launch == nil || claim.ChatID != claim.Launch.Session {
		return bad()
	}
	launch := claim.Launch
	if !filepath.IsAbs(launch.Cwd) || identity.LocalPath(launch.Cwd) != nil {
		return bad()
	}
	switch launch.Origin {
	case msg.ChatOriginDesktop, msg.ChatOriginCli:
	default:
		return bad()
	}
	switch launch.Mode {
	case msg.ChatModePlan, msg.ChatModeReadOnly, msg.ChatModeDefault, msg.ChatModeAcceptEdits:
	default:
		return bad()
	}
	return launch, nil
}

// codexThread is the form of a Codex thread ID the Codex queue accepts.
var codexThread = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Thread returns the Codex thread a retained Codex chat names. Codex supplies
// no launch facts, so the selection is the thread ID alone: no launch and no
// folder key. The runtime only queues a turn into that existing thread.
func Thread(c *Resume) (string, error) {
	bad := func() (string, error) { return "", errors.New("owned cold thread selection unavailable") }
	claim, err := c.Claim()
	if err != nil || c.Host != "" || claim.Launch != nil || !codexThread.MatchString(claim.ChatID) {
		return bad()
	}
	return claim.ChatID, nil
}

// Valid accepts either selection form: a launch or a thread.
func Valid(c *Resume) error {
	if _, err := Launch(c); err == nil {
		return nil
	}
	_, err := Thread(c)
	return err
}

// ParseColdResumeMetadata returns the selection an owned start carries.
func ParseColdResumeMetadata(meta map[string]any) (*Resume, error) {
	return ParseResume(meta, Valid)
}
