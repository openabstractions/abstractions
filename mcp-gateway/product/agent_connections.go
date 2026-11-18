package product

// AgentConnectionTitle is the Catalog display title for an assistant
// connection. Routing and update participation have their own owners.
func AgentConnectionTitle(party string) string {
	switch party {
	case "codex":
		return "Codex"
	case "claude":
		return "Claude"
	case "opencode":
		return "OpenCode"
	}
	return ""
}

// AgentConnectionParties lists every assistant connection with a title.
func AgentConnectionParties() []string {
	return []string{"codex", "claude", "opencode"}
}

// AgentConnectionUpdateOrder lists the assistant connections the helper
// update batch serves, in batch order. Codex's integration updates itself.
// The updater still checks the existing enrollment for each connection.
func AgentConnectionUpdateOrder() []string {
	return []string{"claude", "opencode"}
}

// InstalledAgentConnectionParty identifies the bundle-owned stock application
// whose connection combines host registration with the native helper's Keep.
func InstalledAgentConnectionParty() string { return "opencode" }

// InstalledAgentConnectionCLI names the fixed vendor and installer commands.
// Read is the private read-only command, outside the Panel flag set.
func InstalledAgentConnectionCLI() (read, connect, prepare string) {
	return "--read-opencode-connection", "connect-opencode", "prepare-opencode-integration"
}
