package main

import (
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// catalogueClaim decides the name and title of an app registering itself
// against Setup's catalogue. A name that folds to a catalogue
// app's name (applications.SameFoldedName) registers only from a program
// proving that app's publisher, otherwise forbidden "program". A title that
// reads as a catalogue app's name (applications.TitleReadsAs) needs the same
// proof, otherwise invalid "title", so no other program's questions read as
// that app's. Every other name and title is first come, applied "". Both
// registration paths and their migrations call it; a roster declaration's
// own rule governs its exact name on applications@3.
func catalogueClaim(name, title string, code identity.Code, proof identity.Proof) (wire.ApplicationOutcome, string) {
	parties := product.AgentConnectionUpdateOrder()
	for _, party := range parties {
		if appservice.SameFoldedName(name, party) && !catalogueProgramProven(code, proof, cataloguePublisher(party)) {
			return wire.ApplicationOutcomeForbidden, "program"
		}
	}
	for _, party := range parties {
		titled := appservice.TitleReadsAs(title, party) || appservice.TitleReadsAs(title, product.AgentConnectionTitle(party))
		if titled && !catalogueProgramProven(code, proof, cataloguePublisher(party)) {
			return wire.ApplicationOutcomeInvalid, "title"
		}
	}
	return wire.ApplicationOutcomeApplied, ""
}

// cataloguePublisher is the signer a catalogue app's program proves: the
// catalogue's vendor pin (product.OfficialAgentProgram), or OA's own signer
// for an entry OA publishes (OA's own agent integrations). An unsigned
// runtime has no signer of its own, and then no program proves such an entry.
func cataloguePublisher(party string) string {
	if official, ok := product.OfficialAgentProgram(party); ok {
		return official.Signer
	}
	signer, _ := catalogueOwnSigner()
	return signer
}

// catalogueOwnSigner reads OA's own signer. Tests replace it.
var catalogueOwnSigner = runtimeSigner

// catalogueProgramProven reports a program the platform proved signed by
// signer. Tests whose fixture stands in for an official program replace it.
var catalogueProgramProven = func(code identity.Code, proof identity.Proof, signer string) bool {
	return signer != "" && code.Trusted && proof == identity.ProofBound && code.Subject == signer
}
