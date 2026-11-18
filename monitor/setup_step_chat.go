package main

import (
	"github.com/openabstractions/abstraction-facade/go/grants"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Chat permissions Setup wrote. The runtime writes the requesting app's
// rule after the person answers Set up to its RequestSetup for code (ruling
// 2026-12-05 batch 2, item 6, serve/setup_request_chat.go). This Panel wrote
// the rules of earlier Setup answers (owner, 2026-11-01). Activity lists
// both with Undo (activity_setup_grants.go).

// setupChatProvenance is the reason the rights service records for the
// chat permission Setup writes (RuleRecord.Why); Activity lists Setup's
// permissions by it, with Undo.
const setupChatProvenance = "setup"

// setupWrote reports a standing permit with Setup's provenance set by this
// Panel (grants.ProductWrote) or by OpenAbstractions' runtime of the same
// account: the only rules Setup may count as its own, list with Undo or
// remove.
func setupWrote(record *rightsclient.RuleRecord, self rightsclient.Subject) bool {
	if grants.ProductWrote(record, self, setupChatProvenance) {
		return true
	}
	if record == nil || !record.Rule.Permit || record.Why != setupChatProvenance || record.SetBy.Account != self.Account {
		return false
	}
	for _, own := range ownProgramTitles() {
		if own.title == oaProductTitle && product.SameProgram(own.program, record.SetBy.Program) {
			return true
		}
	}
	return false
}
