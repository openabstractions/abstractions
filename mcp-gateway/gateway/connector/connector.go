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
	// SameSignerAs reports a program file Windows verifies with the same
	// embedded signer as reference.
	SameSignerAs(program, reference string) bool
}

// Use makes p the Product this program reads.
func Use(p Product) { agentconn.Use(p) }

// Main runs the openabstractions-mcp program with the installed product's
// facts against the runtime it discovers.
func Main(p Product) { agentconn.Main(p) }

// Run runs the openabstractions-mcp program with p's facts against the
// runtime machine names.
func Run(p Product, machine func() *facade.Machine) { agentconn.Run(p, machine) }
