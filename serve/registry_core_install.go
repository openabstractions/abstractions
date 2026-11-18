package main

import (
	"path/filepath"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

// An installed core provider may resume under installer authority. An
// unanswered change or removal still belongs to its existing review owner.
// Application and remote declarations never receive installer authority.
func (s *applicationV3Registrations) canRebindMachineCoreProgram(key string, record registration.Registration) bool {
	return machineCoreProviderSpec(record.Spec) && !s.programPending(key, record)
}

func machineCoreProviderSpec(spec registration.RegistrationSpec) bool {
	return len(spec.Providers) != 0 && len(spec.Applications) == 0 && len(spec.Servers) == 0 && len(spec.Remotes) == 0
}

func (s *applicationV3Registrations) rebindMachineCoreProgram(key string, image applicationV3Source, digest string) {
	// The previous person's Keep remains in Asks history. The replacement
	// receives no authorization tied to that answer.
	delete(s.programApprovals, key)
	image.ImageSHA256 = digest
	image.MachineCore = true
	s.keepProgramSource(key, image)
}

// The installed model host's compiled chat declaration reads model_context
// and the Faster replies settings (hostdeclaration.ChatConfigKeys).
// Retained operator ConfigKeys cannot add anything to the installation rules.
func machineCoreModelContext(source applicationV3Source, facet registration.ProviderFacet) bool {
	return source.MachineCore && identity.SamePathName(filepath.Base(source.Program), "modelhostd.exe") &&
		facet.Name == hostdeclaration.ProviderName && hostdeclaration.ReadsContext(facet)
}
