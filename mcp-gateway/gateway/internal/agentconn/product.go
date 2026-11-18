// Package agentconn is the openabstractions-mcp program: its commands and the
// agent connection that serves agent and plain app chats.
// Package connector runs it with the installed product.
package agentconn

import (
	"encoding/json"

	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// Product is the installed product's facts this program reads: its engine
// tables and the signer checks on program files.
type Product interface {
	gateway.EngineFacts
	// Signed reports a program file Windows verifies with an embedded signer.
	Signed(program string) bool
}

// installed is the Product Use received. Until then no file reads as signed.
var installed Product = unsignedProduct{}

type unsignedProduct struct{ gateway.EngineFacts }

func (unsignedProduct) Signed(string) bool { return false }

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

// The kind and app manifest name the program's main passed, if it named
// them.
var (
	ownKind         Kind
	ownKindGiven    bool
	ownManifestName string
)

// RunAs is Run for a helper whose main names its chat kind and passes its
// stamped application manifest. The chat's app then comes from the
// runtime's record of this program.
func RunAs(p Product, machine func() *facade.Machine, kind Kind, application []byte) {
	ownKind, ownKindGiven = kind, true
	var doc struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(application, &doc); err == nil {
		ownManifestName = doc.Name
	}
	Run(p, machine)
}

// MainAs is RunAs against the runtime it discovers.
func MainAs(p Product, kind Kind, application []byte) { RunAs(p, facade.Discover, kind, application) }

// chatHelperBase is the per-kind name the program's chat routes under, or ""
// for a plain app connection.
func chatHelperBase(program string) string {
	if ownKindGiven {
		return ownKind.helperBase()
	}
	return dedicatedAgentApplication(program)
}
