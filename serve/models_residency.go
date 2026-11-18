package main

import (
	"os"
	"path/filepath"
	"runtime"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Model residency (oa:residency) is the model host's lender: residencyd
// holds model memory and lends it to modelhostd and pytorchd through
// abstraction.storage/loan@1 on the per-account endpoint residency
// (provider kit KIT-MR1, KIT-MR15; architect ruling R1 of 2026-11-24).
// `models host` declares it ahead of modelhost whenever residencyd sits
// beside modelhostd, and withdraws it with the last of modelhost and
// pytorch. The runtime starts it as soon as it serves
// (providerSupervisor.start), since no runtime route carries loan@1.
const (
	// residencyName is its declaration's name (product.Residency).
	residencyName = product.Residency
	// storageLoan is the contract residencyd serves.
	storageLoan = "abstraction.storage/loan@1"
	// resourceMemory is the abstraction.resource resource residencyd counts
	// each lent section in (resource KnownResources; KIT-MR2).
	resourceMemory = "memory"
	// argHoldResidency and argBorrower are residencyd serve's flags.
	argHoldResidency = "--hold"
	argBorrower      = "--borrower-program"
)

// residencyBeside reports whether residencyd is installed in the folder of
// the model host's program, as the ModelHost feature places it.
func residencyBeside(program string) bool {
	return residencyProgramBeside(program) != ""
}

// residencyProgramBeside is residencyd in the folder of the model host's
// program, or "" when there is none.
func residencyProgramBeside(program string) string {
	if program == "" || !filepath.IsAbs(program) {
		return ""
	}
	name := residencyProgram
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(filepath.Dir(filepath.Clean(program)), name)
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return path
}

// residencyState is residencyd's state folder: residency inside the model
// host's, beside pytorch's. A model host with no named state folder keeps
// modelhostd's default, OpenAbstractions/providers/modelhost.
func residencyState(settings hostSettings) string {
	if settings.state != "" {
		return filepath.Join(settings.state, residencyName)
	}
	providers, err := layout.DefaultProviderStateRoot()
	if err != nil {
		return ""
	}
	return filepath.Join(providers, modelHostName, residencyName)
}

// residencyCard is the card residencyd allocates device parts on and counts
// them in: the card modelhost's declaration holds, card:0 when it names
// none (architect ruling R1 of 2026-11-24).
func residencyCard(settings hostSettings) string {
	if settings.card == "" {
		return ResourceCard("0")
	}
	return ResourceCard(settings.card)
}

// residencyArguments is residencyd's declared serve line: its fixed
// endpoint, its state folder, the memory it counts its sections in, the
// card it holds device parts on (KIT-MR9), the engine providers it lends to
// and the store configurations the model host reads, so both resolve one
// manifest alike.
func residencyArguments(settings hostSettings, state string) []string {
	arguments := []string{"serve", argEndpoint, residencyEndpoint, argState, state, argHoldResidency, resourceMemory,
		argHoldResidency, residencyCard(settings), argBorrower, settings.program}
	// pytorchd borrows as the Diffusers provider's declaration names it, or
	// as the installation placed it beside modelhostd.
	pytorch := settings.torch.program
	if pytorch == "" {
		name := pytorchProgram
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		beside := filepath.Join(filepath.Dir(filepath.Clean(settings.program)), name)
		if info, err := os.Stat(beside); err == nil && info.Mode().IsRegular() {
			pytorch = beside
		}
	}
	if pytorch != "" && !samePrograms(pytorch, settings.program) {
		arguments = append(arguments, argBorrower, pytorch)
	}
	for _, config := range settings.configs {
		arguments = append(arguments, argConfig, config)
	}
	return arguments
}

// residencyDeclaration is residency's declaration beside the model host's,
// or nil when no residencyd sits beside modelhostd or its state folder has
// no place.
// Its resources name the card it holds; memory, which no declaration's
// resources name, follows from its contract (lenderHolds).
func residencyDeclaration(settings hostSettings) *wire.Declaration {
	program := residencyProgramBeside(settings.program)
	state := residencyState(settings)
	if program == "" || state == "" {
		return nil
	}
	return &wire.Declaration{Name: residencyName, Program: identity.NormalizeSubjectProgram(filepath.Clean(program)),
		Arguments: residencyArguments(settings, state), Endpoint: residencyEndpoint, Transport: wire.DeclarationTransportNative,
		Contracts: []string{storageLoan}, Guarantees: []string{inference.GuaranteeLocalOnly}, Resources: []string{residencyCard(settings)}, Models: []string{},
		Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider}
}

// permitLenderRules is the one writer of model residency's rules on the
// resources it counts its holdings in, memory and its card:<n>, with why
// "provider add": abstraction.resource/hold, which each holding's lease
// needs, and abstraction.resource/lend, which its lease-group calls need
// (KIT-MR14, resource RES-L11; architect ruling R1 of 2026-11-24). An
// existing rule, a deny included, stays as it is.
func (o *inferenceOperator) permitLenderRules(by rwire.Subject, program string, resources []string) []error {
	var rules []installationRule
	for _, resource := range resources {
		rules = append(rules, installationRule{resourceservice.ActionHold, resource}, installationRule{resourceservice.LendAction, resource})
	}
	return o.permitProviderRules(by, program, rules)
}
