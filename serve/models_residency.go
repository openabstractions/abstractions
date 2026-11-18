package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Model residency (oa:residency) is the model host's lender: residencyd
// holds model memory and lends it to modelhostd and the engine providers
// that read model files through storage, over abstraction.storage/loan@1 on
// the per-account endpoint residency (provider kit KIT-MR1, KIT-MR15).
// `models host` declares it ahead of modelhost whenever residencyd sits
// beside modelhostd, and withdraws it with the model host. The runtime
// starts it as soon as it serves (providerSupervisor.start), since no
// runtime route carries loan@1.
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
// host's. A model host with no named state folder keeps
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
func residencyArguments(settings hostSettings, state string, borrowers []string) []string {
	arguments := []string{"serve", argEndpoint, residencyEndpoint, argState, state, argHoldResidency, resourceMemory,
		argHoldResidency, residencyCard(settings)}
	for _, borrower := range borrowers {
		arguments = append(arguments, argBorrower, borrower)
	}
	for _, config := range settings.configs {
		arguments = append(arguments, argConfig, config)
	}
	if settings.modelStore != "" {
		arguments = append(arguments, argModelStore, settings.modelStore)
	}
	return arguments
}

// residencyBorrowers are the programs residencyd lends to: the model host's
// program, then the program of every registered native provider residency
// lends to (residencyLendsTo). With no model host named, the tools folder is
// the folder of the declared residencyd. A loan still needs the Rights
// decision the runtime makes for the borrowing program.
func residencyBorrowers(list wire.DeclarationList, host string) []string {
	tools := ""
	if host != "" {
		tools = filepath.Dir(filepath.Clean(host))
	}
	for _, state := range list.Declarations {
		if d := state.Declaration; tools == "" && d.Name == residencyName && filepath.IsAbs(d.Program) {
			tools = filepath.Dir(filepath.Clean(d.Program))
		}
	}
	var borrowers []string
	add := func(program string) {
		if residencyLendsTo(program, tools) && !slices.ContainsFunc(borrowers, func(p string) bool { return oasetup.SamePrograms(p, program) }) {
			borrowers = append(borrowers, program)
		}
	}
	add(host)
	for _, state := range list.Declarations {
		d := state.Declaration
		// The model host borrows as host, the program keyWrapHosts names.
		if d.Name == residencyName || d.Name == modelHostName || d.Transport != wire.DeclarationTransportNative {
			continue
		}
		if residencyLendsToDeclaration(d.Contracts) {
			add(d.Program)
		}
	}
	return borrowers
}

// residencyLendsToDeclaration reports a declaration residency lends to by
// what it serves: abstraction.storage/content-reader@1.
func residencyLendsToDeclaration(contracts []string) bool {
	return slices.Contains(contracts, contentReaderContract)
}

// residencyLendsTo is the one rule for the programs residency lends to: an
// engine program OpenAbstractions installed, a regular file in the tools
// folder that holds the model host and residencyd, and never a script host.
// residencyd lends to that folder's programs when no borrower is named.
func residencyLendsTo(program, tools string) bool {
	if program == "" || tools == "" || !filepath.IsAbs(program) || !identity.ValidSubjectProgram(program) {
		return false
	}
	if !identity.SameSubjectProgram(filepath.Dir(filepath.Clean(program)), filepath.Clean(tools)) {
		return false
	}
	if identity.ScriptHostProgram(program, identity.Code{}) {
		return false
	}
	// A link in the folder is another program's file.
	info, err := os.Lstat(program)
	return err == nil && info.Mode().IsRegular()
}

// contentReaderContract is the contract an engine provider that reads model
// files through storage serves.
const contentReaderContract = "abstraction.storage/content-reader@1"

// withBorrower is a residency serve line that names program after its last
// borrower, or the line as it is when it names program already.
func withBorrower(arguments []string, program string) []string {
	at := slices.Index(arguments, argBorrower)
	for i := 0; i+1 < len(arguments); i++ {
		if arguments[i] == argBorrower {
			if oasetup.SamePrograms(arguments[i+1], program) {
				return arguments
			}
			at = i + 2
		}
	}
	if at < 0 {
		at = len(arguments)
	}
	return slices.Concat(arguments[:at], []string{argBorrower, program}, arguments[at:])
}

// residencyDeclaration is residency's declaration beside the model host's:
// residencyd beside the model host's program, else beside the runtime's
// own program; nil when there is none or its state folder has no place.
// Its resources name the card it holds; memory, which no declaration's
// resources name, follows from its contract (lenderHolds).
func residencyDeclaration(settings hostSettings, borrowers []string) *wire.Declaration {
	program := residencyProgramBeside(settings.program)
	if program == "" {
		// An installed engine package's model host lies apart from the
		// runtime; residencyd is the one beside the runtime's own program.
		if self, err := os.Executable(); err == nil {
			program = residencyProgramBeside(self)
		}
	}
	state := residencyState(settings)
	if program == "" || state == "" {
		return nil
	}
	return &wire.Declaration{Name: residencyName, Program: identity.NormalizeSubjectProgram(filepath.Clean(program)),
		Arguments: residencyArguments(settings, state, borrowers), Endpoint: residencyEndpoint, Transport: wire.DeclarationTransportNative,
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
