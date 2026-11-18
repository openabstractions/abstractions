// Package connector is the openabstractions-mcp program: the MCP connector an
// agent host program starts, with its commands and its agent connections.
// The command at mcp-gateway runs it with the installed product (Main).
package connector

import (
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/agentconn"
)

// Product is the installed product's facts this program reads: its engine
// tables and the signer checks on program files.
type Product interface {
	gateway.EngineFacts
	// Signed reports a program file Windows verifies with an embedded signer.
	Signed(program string) bool
}

// Use makes p the Product this program reads.
func Use(p Product) { agentconn.Use(p) }

// Main runs the openabstractions-mcp program with the installed product's
// facts against the runtime it discovers.
func Main(p Product) { agentconn.Main(p) }

// Run runs the openabstractions-mcp program with p's facts against the
// runtime machine names.
func Run(p Product, machine func() *facade.Machine) { agentconn.Run(p, machine) }

// Kind names the chat protocol a helper speaks. It names no app and grants
// nothing.
type Kind = agentconn.Kind

// The kinds a helper's main passes.
const (
	KindMCP    = agentconn.KindMCP
	KindClaude = agentconn.KindClaude
)

// MainAs runs a helper whose main names its chat kind and passes its
// stamped application manifest, against the runtime it discovers. The
// chat's app is the one the runtime registered for this program.
func MainAs(p Product, kind Kind, application []byte) { agentconn.MainAs(p, kind, application) }

// RunAs is MainAs against the runtime machine names.
func RunAs(p Product, machine func() *facade.Machine, kind Kind, application []byte) {
	agentconn.RunAs(p, machine, kind, application)
}
