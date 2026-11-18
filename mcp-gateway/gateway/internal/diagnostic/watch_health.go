package diagnostic

// WatchHealthText is the status text of a host's background watch claim, or empty for an unknown claim.
func WatchHealthText(claim string) string {
	switch claim {
	case "watching":
		return "Background Messages: watching (host claim)"
	case "recovering":
		return "Background Messages: recovering (host claim)"
	case "stopped_forbidden":
		return "Background Messages stopped: admission refused (host claim)"
	case "stopped_protocol":
		return "Background Messages stopped: protocol invalid (host claim)"
	case "stopped_context":
		return "Background Messages stopped: connection changed (host claim)"
	case "paused":
		return "Background Messages: paused (host claim)"
	default:
		return ""
	}
}
