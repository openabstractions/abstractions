package main

import (
	"maps"
	"runtime"
	"strings"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// boxChatsSuffix names the box chats listener beside the runtime endpoint
// (abstraction.facade/box-chats@1). A box's guest data reaches it as
// {oa.box_chats.endpoint}.
const boxChatsSuffix = "-box-chats"

func boxChatsEndpoint(runtime string) string { return runtime + boxChatsSuffix }

func runtimeBoxChatsEndpoint(options runtimeFlags) (string, error) {
	endpoint, err := runtimeEndpointName(options)
	return boxChatsEndpoint(endpoint), err
}

// runtimeEndpointName is the runtime's own endpoint, which the box chats
// endpoint follows.
func runtimeEndpointName(options runtimeFlags) (string, error) {
	endpoint := options.endpoint
	if endpoint == "" {
		var err error
		if endpoint, err = options.defaultEndpoint("runtime-v1"); err != nil {
			return "", err
		}
	}
	return endpoint, nil
}

// boxChatsApp is the app a boxed caller's chats belong to: the box's app,
// the application whose enrolled image serves each chat as its helper, and
// how that helper starts.
type boxChatsApp struct {
	box, helper string
	// helperName, when set, is the only file name the enrolled helper
	// image may have.
	helperName func(file string) bool
	// args start the helper for one chat; chatEnv and helperEnv name the
	// variables carrying the host chat and the helper's private key.
	args               []string
	chatEnv, helperEnv string
	// client is the MCP client name the runtime gives the helper.
	client string
	// tools are the helper tools a box reaches.
	tools map[string]bool
}

func (a boxChatsApp) same(b boxChatsApp) bool { return a.box == b.box && a.helper == b.helper }

// boxChatTools are the helper tools every box reaches: the gateway's one
// list of messages tools a box may call (ruling 2026-12-13 3.3).
var boxChatTools = func() map[string]bool {
	tools := map[string]bool{}
	for _, name := range gateway.MessagesBoxToolNames() {
		tools[name] = true
	}
	return tools
}()

// boxChatHelperFlag starts an app's own helper image for one boxed chat.
const boxChatHelperFlag = "--box-chat"

// genericBoxChats is any app whose kept box declares host. Its helper is
// the catalogue connector of the box app when the catalogue lists it, and
// the box app's own enrolled image otherwise; the helper's file name must
// belong to that helper's family.
func genericBoxChats(app string) (boxChatsApp, bool) {
	if app == "" || strings.ContainsAny(app, "\x00/\\") {
		return boxChatsApp{}, false
	}
	tools := maps.Clone(boxChatTools)
	for _, name := range gateway.MessagesBoxFormerToolNames(app) {
		tools[name] = true
	}
	chats := boxChatsApp{box: app, helper: app, args: []string{boxChatHelperFlag},
		chatEnv: "OA_BOX_CHAT_ID", helperEnv: "OA_BOX_HELPER", client: "oa-box-chats", tools: tools}
	// Only a catalogue connector has a file name rule: another developer's
	// box app keeps its chats whatever its program file is called.
	if helper := integrations.HelperOf(app); helper != "" {
		chats.helper = helper
		chats.helperName = helperImageName(helper, runtime.GOOS)
	}
	return chats, true
}

// helperImageName reports whether a file name belongs to helper's family on
// platform: the catalogue's own helper names, with the content suffix of a
// published image (64 hex digits on Windows, the catalogue's 32 on macOS and
// Linux) and Windows' .exe.
func helperImageName(helper, platform string) func(string) bool {
	return func(file string) bool {
		stem := file
		if platform == "windows" {
			if len(stem) < 4 || !strings.EqualFold(stem[len(stem)-4:], ".exe") {
				return false
			}
			stem = strings.ToLower(stem[:len(stem)-4])
			if stem == helper {
				return true
			}
			hex := strings.TrimPrefix(stem, helper+"-")
			return hex != stem && len(hex) == 64 && strings.Trim(hex, "0123456789abcdef") == ""
		}
		return integrations.FamilyOn(stem, platform) == helper
	}
}
