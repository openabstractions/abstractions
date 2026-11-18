package integrations

// formerReceiverWords are the words an earlier release's catalogue let a
// person use for an agent beyond its title and name, keyed by the word with
// the entry's name as value. A helper on macOS and Linux, and one talking to
// a runtime before 0.9.1, still sends these words as the helper's name. They
// leave in 0.10.0, when the runtime resolves every word from the agent's
// application manifest.
var formerReceiverWords = map[string]string{
	"Claude Code": "claude",
	"claude code": "claude",
}
