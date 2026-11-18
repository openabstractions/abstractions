//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// OpenCode's box reaches its chats through box-chats@1 with the separately
// enrolled oa-opencode-integration helper, until the OpenCode integration
// enrolls as app:opencode (ruling 2026-12-12 P5).
func init() {
	boxChatsResolvers = append(boxChatsResolvers, openCodeSessionBoxChats)
	boxChatsStarts = append(boxChatsStarts, retireEarlierOpenCode)
}

// retireEarlierOpenCode removes what earlier OpenCode launchers left in the
// account: the fixed profile with its access lists, recorded under the
// runtime's resolved state, and the unredacted helper log. A runtime with a
// private state folder leaves the account's profile and log alone.
func retireEarlierOpenCode(options runtimeFlags) {
	if options.privateState {
		return
	}
	root, err := boxRoot(options.stateDir)
	if err != nil {
		complain("The earlier OpenCode sandbox is left for the next start: the runtime state folder is unknown:", err)
		return
	}
	retireEarlierOpenCodeIn(filepath.Dir(root))
}

// retireEarlierOpenCodeIn retires the earlier OpenCode profile recorded
// under state and the earlier helper log; tests replace it.
var retireEarlierOpenCodeIn = func(state string) {
	retireFixedOpenCodeProfile(state)
	removeLegacyOpenCodeHelperLog()
}

// openCodeMessagingTools are the helper tools a box reaches: OA messaging and
// the plugin's host chat start. Every other helper tool acts as OpenCode
// outside the box (asks answers, applications, the API, inference, jobs,
// pictures and video) and is refused; the box reaches those services as its
// own subject.
var openCodeMessagingTools = map[string]bool{
	"oa_opencode_session_start":      true,
	"oa_messages_inbox_open":         true,
	"oa_messages_inboxes_list":       true,
	"oa_messages_prepare":            true,
	"oa_messages_reply":              true,
	"oa_messages_request_access":     true,
	"oa_messages_request_full_tools": true,
	"oa_messages_send":               true,
	"oa_messages_wait":               true,
	"oa_messages_read":               true,
	"oa_messages_watch":              true,
}

// openCodeHelperName is the file name of an enrolled OpenCode helper.
var openCodeHelperName = regexp.MustCompile(`(?i)^oa-opencode-integration(?:-[0-9a-f]{64})?\.exe$`)

// openCodeBoxChats is the kept OpenCode launcher's box: its chats are served
// by the separately enrolled oa-opencode-integration helper until the
// OpenCode integration serves box-chats@1 itself.
var openCodeBoxChats = boxChatsApp{box: openCodeBoxApplication, helper: openCodeMessagingApplication,
	helperName: openCodeHelperName, args: []string{"--" + nativecli.RuntimeOwnedOpenCodeFlag},
	chatEnv: "OA_OPENCODE_HOST_CHAT_ID", helperEnv: "OA_OPENCODE_ADAPTER_KEY", client: "oa-opencode-native-plugin", tools: openCodeMessagingTools}

// openCodeSessionBoxChats resolves OpenCode's box.
func openCodeSessionBoxChats(app string) (boxChatsApp, bool) {
	return openCodeBoxChats, app == openCodeBoxApplication
}

// removeLegacyOpenCodeHelperLog removes the file, and its one earlier
// generation, where earlier launchers and plugins appended the helpers'
// standard error unredacted. Only regular files in a plain folder go: a
// link or junction is never followed.
func removeLegacyOpenCodeHelperLog() {
	roaming, err := layout.AccountRoamingAppData()
	if err != nil {
		return
	}
	folder := filepath.Join(roaming, "OpenAbstractions", "mcp-gateway")
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return
	}
	for _, name := range []string{"opencode-helpers.log", "opencode-helpers.log.1"} {
		path := filepath.Join(folder, name)
		if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
			//unchecked: a file that stays is removed by the next launch
			_ = os.Remove(path)
		}
	}
}

// recordedOpenCodeProfile reads the profile an earlier OpenCode sandbox
// record names. ok is false unless the record is a regular file in a plain
// folder that parses; a link or junction is never followed.
func recordedOpenCodeProfile(manifest string) (profile string, ok bool) {
	for _, at := range []string{filepath.Dir(manifest), manifest} {
		info, err := os.Lstat(at)
		if err != nil || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || at == manifest && !info.Mode().IsRegular() {
			return "", false
		}
	}
	data, err := os.ReadFile(manifest)
	if err != nil {
		return "", false
	}
	var record struct {
		Profile string `json:"profile"`
	}
	if json.Unmarshal(data, &record) != nil {
		return "", false
	}
	return record.Profile, true
}

// retireFixedOpenCodeProfile removes the fixed oa.app.opencode profile of
// earlier releases when the runtime starts (KIT-S7, box admission ruling
// §1): the kit removal restores every access list its manifest recorded and
// deletes the profile (KIT-S5); with no manifest, a profile left behind is
// deleted. A manifest naming any other profile is logged and kept as
// sandbox.json.done, and that profile is left alone. A removal that fails leaves the profile for the next start to
// retry and says so; the runtime admits the fixed profile nowhere.
func retireFixedOpenCodeProfile(state string) {
	say := func(format string, args ...any) { complain(fmt.Sprintf(format, args...)) }
	manifest := filepath.Join(openCodeAuthorityDir(state), "sandbox.json")
	profile, err := sandbox.ApplicationProfileName("opencode", "")
	if err != nil {
		return
	}
	if _, err := os.Lstat(manifest); err == nil {
		if recorded, ok := recordedOpenCodeProfile(manifest); ok && recorded != profile {
			// Only the fixed profile is retired here: a record naming any
			// other profile is kept, contents intact, under a done name.
			say("The earlier OpenCode sandbox record names the profile %q, not %s; it is left alone.", recorded, profile)
			if err := os.Rename(manifest, manifest+".done"); err != nil {
				say("The earlier sandbox record could not be marked done (%v); the next start tries again.", err)
			}
			return
		}
		removal, err := sandbox.Remove(manifest, false)
		if err != nil {
			say("The earlier OpenCode sandbox could not be removed yet (%v); the next start tries again.", err)
			return
		}
		say("Removed the earlier OpenCode sandbox and restored every access list it changed.")
		for _, changed := range removal.Changed {
			say("The access list of %s was changed by someone else since the earlier sandbox granted it; it keeps that change.", changed)
		}
		return
	} else if !errors.Is(err, os.ErrNotExist) {
		say("The earlier OpenCode sandbox's record could not be read (%v); the next start tries again.", err)
		return
	}
	sid, err := sandbox.ProfileSID(profile)
	if err != nil || !sandbox.ProfileExists(sid) {
		return
	}
	if err := sandbox.DeleteProfile(profile); err != nil {
		say("The earlier OpenCode sandbox could not be removed yet (%v); the next start tries again.", err)
		return
	}
	say("Removed the earlier OpenCode sandbox.")
}
