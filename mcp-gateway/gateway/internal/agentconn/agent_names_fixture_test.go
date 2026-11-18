package agentconn

import "github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"

// Backends built as literals in these tests hold no listing; they name the
// agent apps as the shipped catalogue's registrations title them.
func init() { heldAgentNames = integrations.Names{} }
