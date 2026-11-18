package agentconn

// boxChatFlag starts an app's helper image for one boxed chat the runtime
// started: the generic box-chats@1 helper start, whose chat and helper key
// arrive as OA_BOX_CHAT_ID and OA_BOX_HELPER.
const boxChatFlag = "box-chat"

// The variables a generic box chat helper start carries.
const (
	boxChatEnvironment   = "OA_BOX_CHAT_ID"
	boxHelperEnvironment = "OA_BOX_HELPER"
)

// adoptBoxChat serves a generic box chat start as the helper's
// runtime-owned start: the chat and helper key move to the variables that
// start reads. It answers true; the runtime-owned start's own checks then
// refuse a start whose program, chat or key does not qualify.
func adoptBoxChat(getenv func(string) string, setenv func(string, string) error) bool {
	//unchecked: a value that fails to set reads empty, and the start refuses it
	_ = setenv(helperChatEnvironment, getenv(boxChatEnvironment))
	//unchecked: as above
	_ = setenv(helperAdapterEnvironment, getenv(boxHelperEnvironment))
	return true
}
