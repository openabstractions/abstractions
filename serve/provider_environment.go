package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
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
	// contentEndpointVar names the runtime's content store, whose
	// content-reader@1 the model host reads stored chat text from.
	contentEndpointVar = "ABSTRACTION_CONTENT_ENDPOINT"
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
	// The runtime's program serves every endpoint named below; a provider
	// names it as the expected server of each.
	if executable, err := os.Executable(); err == nil {
		add(rightsclient.ServerProgramVariable, executable)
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
	add(contentEndpointVar, o.StorageEndpoint)
	if options.endpoint != "" {
		add(runtimeEndpointVar, o.Endpoint)
	}
	if options.engineCheck {
		// The author of the package under check reads its engine's lines.
		add(engineproc.CheckOutputVariable, "1")
	}
	if options.engineCheck && options.stateDir != "" {
		account := filepath.Join(options.stateDir, "a")
		//unchecked: a provider that finds no account folder says so in its records
		_ = os.MkdirAll(account, 0o700)
		env = append(env, checkAccountEnvironment(runtime.GOOS, account)...)
	}
	return env
}

// checkAccountEnvironment points the account's data folders of a provider
// that engine check's runtime starts into the check's own state folder:
// the variables the storage layout reads them from on goos. A provider
// that stages an engine or writes records there leaves the account's own
// folders as they were, and starts with exactly its declared arguments.
func checkAccountEnvironment(goos, account string) []string {
	switch goos {
	case "windows":
		return []string{"LOCALAPPDATA=" + account}
	case "darwin":
		return []string{"HOME=" + account}
	}
	return []string{"XDG_DATA_HOME=" + filepath.Join(account, "data"), "XDG_STATE_HOME=" + filepath.Join(account, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(account, "cache")}
}

// runtimeEndpointNames are the variables providerEnvironment may set. A child
// never inherits one this runtime does not set: a value the runtime's own
// parent carried would send the provider to another runtime's services.
var runtimeEndpointNames = []string{
	resourceEndpointVar, configEndpointVar, routerEndpointVar, runtimeEndpointVar, credentialsEndpointVar, contentEndpointVar,
	rightsclient.EndpointVariable, rightsclient.ServerProgramVariable, engineproc.CheckOutputVariable, residencyEndpointVar, residencyServerProgramVar,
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
	dropped := map[string]bool{}
	// A runtime leaf and a launcher handle are this runtime's own to hand:
	// a value the runtime's own parent carried names another handle.
	for _, n := range append(slices.Clone(runtimeEndpointNames), identity.RuntimeLeafVariable, identity.LauncherVariable) {
		dropped[environmentName(n)] = true
	}
	for _, entry := range set {
		dropped[environmentName(entry)] = true
	}
	out := make([]string, 0, len(base)+len(set))
	for _, entry := range base {
		// Windows keeps per-drive directories as "=C:=C:\..."; they have no
		// name to replace and stay.
		if !strings.HasPrefix(entry, "=") && (dropped[environmentName(entry)] || strings.HasPrefix(environmentName(entry), hostCredentialPrefix)) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, set...)
}

// providerChildEnvironment is this process's environment as a provider this
// runtime starts receives it (childEnvironment).
func (p *runtimeProviders) providerChildEnvironment() []string {
	return p.providerChildEnvironmentFor("")
}

// providerChildEnvironmentFor is the environment of the child of the
// declaration named name: providerChildEnvironment with the runtime's model
// residency named in residencyEndpointVar and residencyServerProgramVar
// while the runtime supervises one that is enabled and runnable. The
// residency's own child receives neither.
func (p *runtimeProviders) providerChildEnvironmentFor(name string) []string {
	p.mu.Lock()
	set := slices.Clone(p.childEnv)
	p.mu.Unlock()
	if name != residencyName {
		if lender := p.residencySupervisor(); lender != nil && lender.endpoint != "" && filepath.IsAbs(lender.file.Declaration.Program) {
			set = append(set, residencyEndpointVar+"="+lender.endpoint, residencyServerProgramVar+"="+lender.file.Declaration.Program)
		}
	}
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

// childGetenv reads name as the providers this runtime starts see it: the
// value the runtime sets for them, else this process's own. On engine
// check's runtime the account folders are the check's (checkAccountEnvironment).
func (p *runtimeProviders) childGetenv(name string) string {
	if p == nil {
		return os.Getenv(name)
	}
	p.mu.Lock()
	env := p.childEnv
	p.mu.Unlock()
	for i := len(env) - 1; i >= 0; i-- {
		if _, value, ok := strings.Cut(env[i], "="); ok && environmentName(env[i]) == environmentName(name) {
			return value
		}
	}
	return os.Getenv(name)
}

// environmentName is the variable name of an environment entry as the
// system compares it: without case on Windows.
func environmentName(entry string) string {
	key, _, _ := strings.Cut(entry, "=")
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}
