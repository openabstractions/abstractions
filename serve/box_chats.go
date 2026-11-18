package main

import (
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"regexp"
	"strings"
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
	helperName *regexp.Regexp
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

// genericBoxChats is any app whose kept box declares host: its own enrolled
// image is the helper (ruling 2026-12-12 adapters-out-of-runtime 3.5).
func genericBoxChats(app string) (boxChatsApp, bool) {
	if app == "" || strings.ContainsAny(app, "\x00/\\") {
		return boxChatsApp{}, false
	}
	return boxChatsApp{box: app, helper: app, args: []string{boxChatHelperFlag},
		chatEnv: "OA_BOX_CHAT_ID", helperEnv: "OA_BOX_HELPER", client: "oa-box-chats", tools: boxChatTools}, true
}
