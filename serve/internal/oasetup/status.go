package oasetup

import (
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
)

// Start and status require the same installed runtime contracts.
func runtimeContracts() [][2]string {
	var result [][2]string
	for _, request := range resolution.DefaultStatusRequests() {
		result = append(result, [2]string{request.Capability, request.Contracts[0]})
	}
	return result
}
