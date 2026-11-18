package connector

import "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"

// RefusesSuccessor reports a published connector that may not succeed this
// process's moved image: on a signed build, one the moved image's publisher
// did not sign.
func RefusesSuccessor(candidate, moved string) bool {
	return agentconn.RefusesSuccessor(candidate, moved)
}
