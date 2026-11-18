package startprofile

import (
	"runtime"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// Former is a start profile that OpenAbstractions 0.9.0 and the 0.9.1
// previews stored in an agent helper's registered start recipe. Removed in
// 0.10.0.
type Former struct {
	Name string
	// ChatSettingsWake: a turn this profile woke ran with the chat's own
	// settings.
	ChatSettingsWake bool
	// ReceivesBeforeChatNamed: the helper's open inbox received messages
	// before its chat was named; otherwise only while it watched.
	ReceivesBeforeChatNamed bool
}

// formerProfiles holds the profiles those releases stored, keyed by the
// declaration names and helper names they registered.
var formerProfiles = map[string]Former{
	"claude":                {Name: "claude-v1", ReceivesBeforeChatNamed: true},
	"oa-claude-integration": {Name: "claude-v1", ReceivesBeforeChatNamed: true},
	"codex":                 {Name: "codex-v1", ChatSettingsWake: true},
	"oa-codex-integration":  {Name: "codex-v1", ChatSettingsWake: true},
}

// FormerOf is the start profile an earlier release stored for application:
// a declaration name, a helper name, or on systems that publish versioned
// helper images, a helper image name (integrations.Family).
func FormerOf(application string) (Former, bool) { return formerOn(application, runtime.GOOS) }

func formerOn(application, platform string) (Former, bool) {
	if p, ok := formerProfiles[application]; ok {
		return p, true
	}
	if family := integrations.FamilyOn(application, platform); family != "" {
		if p, ok := formerProfiles[family]; ok {
			return p, true
		}
	}
	return Former{}, false
}

func formerName(name string) bool {
	for _, p := range formerProfiles {
		if p.Name == name {
			return true
		}
	}
	return false
}
