package main

import (
	"strings"

)

const openCodeMessagesSuffix = "-opencode-session-messages"
const openCodeMessagingApplication = "oa-opencode-integration"
const openCodeBoxApplication = "opencode"


func openCodeMessagesEndpoint(runtime string) string { return runtime + openCodeMessagesSuffix }

func runtimeOpenCodeParentEndpoint(messages string) string {
	return strings.TrimSuffix(messages, openCodeMessagesSuffix)
}

func runtimeOpenCodeMessagesEndpoint(options runtimeFlags) (string, error) {
	endpoint := options.endpoint
	if endpoint == "" {
		var err error
		endpoint, err = options.defaultEndpoint("runtime-v1")
		if err != nil {
			return "", err
		}
	}
	return openCodeMessagesEndpoint(endpoint), nil
}
