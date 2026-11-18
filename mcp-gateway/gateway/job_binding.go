package gateway

import (
	"slices"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	facade "github.com/openabstractions/abstraction-facade/go/client"
)

// savedJobBinding is the job service binding a handle record keeps, in the
// JSON form every handle record has carried since 0.9.0.
type savedJobBinding struct {
	Provider           string   `json:"provider"`
	Contract           string   `json:"contract"`
	Endpoint           string   `json:"endpoint"`
	LogicalOwner       string   `json:"logical_owner"`
	RequiredGuarantees []string `json:"required_guarantees,omitempty"`
	ResultRetentionMs  int64    `json:"result_retention_ms,omitempty"`
}

// savedJobBindingOf is the record of a job binding resolved with the required
// guarantees, and of the history window its request key's epoch came from.
func savedJobBindingOf(b facade.Binding, required []string, window facade.HistoryWindow) savedJobBinding {
	ref := b.Reference()
	return savedJobBinding{Provider: ref.Provider, Contract: ref.Contract, Endpoint: ref.Endpoint, LogicalOwner: window.LogicalOwner,
		RequiredGuarantees: slices.Clone(required), ResultRetentionMs: window.ResultRetentionMs}
}

// reference is the service reference Machine.RestoreBinding binds again.
func (s savedJobBinding) reference() facade.ServiceReference {
	return facade.ServiceReference{Provider: s.Provider, Capability: "abstraction.job", Contract: s.Contract, Guarantees: slices.Clone(s.RequiredGuarantees),
		Scope: facade.ScopeLocal, Transport: resolution.LocalTransport, Endpoint: s.Endpoint}
}
