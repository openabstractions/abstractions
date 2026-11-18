package plug

// EntryName is the MCP server entry an agent host's configuration holds: the
// entry that starts the plug.
const EntryName = "OpenAbstractions"

// MetaTitle is the _meta key an agent host puts on oa_chat_start: the chat's
// title. A Host's ChatOf reads it.
const MetaTitle = "openabstractions/chat_title"

// Installed is an agent host's command-line program: its executable and the
// installation it belongs to across updates.
type Installed struct {
	Path    string
	Install string
}

// Result is one finished run of an agent host's command line.
type Result struct {
	Code           int
	Output, Errors []byte
}
