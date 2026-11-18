// Package agentconn is the openabstractions-mcp program: its commands and the
// agent connection that serves agent and plain app chats.
// Package connector runs it with the installed product.
package agentconn

import (
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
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

// installed is the Product Use received. Until then no file reads as signed.
var installed Product = unsignedProduct{}

type unsignedProduct struct{ gateway.EngineFacts }

func (unsignedProduct) Signed(string) bool               { return false }
func (unsignedProduct) SameSignerAs(string, string) bool { return false }

// Use makes p the Product this program reads. The gateway library phrases
// refusals and setup offers with p's engine tables.
func Use(p Product) {
	installed = p
	gateway.UseEngineFacts(p)
}

// Main runs the openabstractions-mcp program with the installed product's
// facts against the runtime it discovers.
func Main(p Product) { Run(p, facade.Discover) }

// Run runs the openabstractions-mcp program with p's facts against the
// runtime machine names.
func Run(p Product, machine func() *facade.Machine) {
	Use(p)
	gatewayMachine = machine
	main()
}
