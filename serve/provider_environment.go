package main

import (
	"os"
	"runtime"
	"slices"
	"strings"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The variables a provider this runtime starts reads the endpoints of the
// runtime's lease and table, configuration and router services from (facade
// FAC-R8). The services' clients read none of them; a provider hands each
// endpoint to the client it binds.
const (
	resourceEndpointVar = "ABSTRACTION_RESOURCE_ENDPOINT"
	configEndpointVar   = "ABSTRACTION_CONFIG_ENDPOINT"
	routerEndpointVar   = "ABSTRACTION_ROUTER_ENDPOINT"
	// credentialsEndpointVar names the runtime's credentials service, whose
	// wrap@1 the model host calls (credentials CRED-W1).
	credentialsEndpointVar = "ABSTRACTION_CREDENTIALS_ENDPOINT"
)

// providerEnvironment names this runtime's own services to the providers it
// starts on demand, in the variables each provider reads: the lease
// and table service, configuration and the router, and the runtime itself
// when it does not listen where the installed runtime does. A declaration
// then names no endpoint of this runtime, and an isolated runtime's provider
// holds its leases where that runtime serves them. A provider resolves the
// logging service through the runtime (C1). An argument the declaration carries still wins over the variable in
// a provider that reads both (modelhostd's --resource-endpoint). A runtime on
// installed Mach services (--xpc) names none: its providers find those by name.
// Isolated Mach services supply their own endpoint variables to every child.
// A name this runtime does not set reaches no child (childEnvironment).
//
// Each launch adds the provider's runtime leaf to this environment
// (providerLeaf).
func providerEnvironment(options runtimeFlags, o host.Options) []string {
	var env []string
	add := func(name, value string) {
		if value != "" {
			env = append(env, name+"="+value)
		}
	}
	if o.RightsPolicy != nil {
		if executable, err := os.Executable(); err == nil {
			add(rightsclient.ServerProgramVariable, executable)
		}
	}
	if options.xpc && options.isolated == "" {
		return env
	}
	if o.ResourceTable != nil {
		add(resourceEndpointVar, o.ResourceTableEndpoint)
	}
	add(configEndpointVar, o.ConfigEndpoint)
	add(rightsclient.EndpointVariable, o.RightsEndpoint)
	if o.Router != nil {
		add(routerEndpointVar, o.RouterEndpoint)
	}
	if o.Credentials != nil {
		add(credentialsEndpointVar, o.CredentialsEndpoint)
	}
	if options.endpoint != "" {
		add(runtimeEndpointVar, o.Endpoint)
	}
	return env
}

// runtimeEndpointNames are the variables providerEnvironment may set. A child
// never inherits one this runtime does not set: a value the runtime's own
// parent carried would send the provider to another runtime's services.
var runtimeEndpointNames = []string{
	resourceEndpointVar, configEndpointVar, routerEndpointVar, runtimeEndpointVar, credentialsEndpointVar,
	rightsclient.EndpointVariable, rightsclient.ServerProgramVariable,
}

// hostCredentialPrefix names host credential bindings (ABSTRACTION_CRED_HF,
// ABSTRACTION_CRED_HF_HOSTS). A provider receives a credential through the
// credentials Apply path, never from the runtime's parent environment.
const hostCredentialPrefix = "ABSTRACTION_CRED_"

// childEnvironment is base, the whole parent environment, with each of set
// replacing a variable of the same name, every runtimeEndpointNames variable
// that set does not name removed, and every ABSTRACTION_CRED_ variable of base
// removed. Names compare without case on
// Windows, as its environment does. Every other variable passes through,
// also when set is empty.
func childEnvironment(base, set []string) []string {
	name := func(entry string) string {
		key, _, _ := strings.Cut(entry, "=")
		if runtime.GOOS == "windows" {
			return strings.ToUpper(key)
		}
		return key
	}
	dropped := map[string]bool{}
	// A runtime leaf and a launcher handle are this runtime's own to hand:
	// a value the runtime's own parent carried names another handle.
	for _, n := range append(slices.Clone(runtimeEndpointNames), identity.RuntimeLeafVariable, identity.LauncherVariable) {
		dropped[name(n)] = true
	}
	for _, entry := range set {
		dropped[name(entry)] = true
	}
	out := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		// Windows keeps per-drive directories as "=C:=C:\..."; they have no
		// name to replace and stay.
		if !strings.HasPrefix(entry, "=") && (dropped[name(entry)] || strings.HasPrefix(name(entry), hostCredentialPrefix)) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, set...)
}

// providerChildEnvironment is this process's environment as a provider this
// runtime starts receives it (childEnvironment).
func (p *runtimeProviders) providerChildEnvironment() []string {
	p.mu.Lock()
	set := p.childEnv
	p.mu.Unlock()
	return childEnvironment(os.Environ(), set)
}

// setChildEnvironment records the runtime variables every provider this
// runtime starts afterwards receives.
func (p *runtimeProviders) setChildEnvironment(env []string) {
	p.mu.Lock()
	p.childEnv = append([]string(nil), env...)
	p.mu.Unlock()
}

// applicationEnvironment names this runtime to the application instances
// it starts when it does not listen where the installed runtime does, so an
// isolated runtime's instance talks to that runtime.
func applicationEnvironment(options runtimeFlags, o host.Options) []string {
	if options.endpoint == "" || o.Endpoint == "" || (options.xpc && options.isolated == "") {
		return nil
	}
	return []string{runtimeEndpointVar + "=" + o.Endpoint}
}

// ownedApplicationEnvironment is the environment of an application
// instance this directory's runtime starts.
func (d *applicationDirectory) ownedApplicationEnvironment() []string {
	var set []string
	if p := d.ownedApplicationSet.Load(); p != nil {
		set = *p
	}
	return childEnvironment(os.Environ(), set)
}
