package main

import (
	"strings"
	"sync"

	asks "github.com/openabstractions/abstraction-asks/go"
	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// questionSource is the model source a first-use question names, or "".
func questionSource(action, resource string) string {
	switch action {
	case grants.ModelLookupAction:
		return resource
	case grants.CompleteAction:
		name, _ := strings.CutPrefix(resource, "host:")
		return name
	case grants.LendAction:
		name, _ := strings.CutPrefix(resource, "engine:")
		return name
	}
	return ""
}

// sourceRegistrantLine is the details line for a source an app registered:
// "Registered by <App> · <publisher>", with "an unknown app" and "Unknown
// publisher" where they cannot be read, and no publisher while its check
// runs. A source OpenAbstractions set up, or
// one no app registered, has none.
func (t *programTitler) sourceRegistrantLine(name string) string {
	if t == nil || name == "" {
		return ""
	}
	line, found := "", false
	for _, state := range t.providers {
		if state.Declaration.Name != name || state.Readiness == fwire.DeclarationReadinessDisabled || shippedProvider(state) {
			continue
		}
		if found {
			// Two live declarations of one name name no single app.
			return "Registered by an unknown app \u00b7 Unknown publisher"
		}
		found = true
		app, program, held := "", state.Declaration.Program, ""
		if h := state.Declaration.Host; h != nil && h.Hosted {
			declarer := t.hostDeclarer(state.DeclaredBy)
			if declarer == "operator" || declarer == "openabstractions" {
				return ""
			}
			program = ""
			if registered, ok := strings.CutPrefix(declarer, "app:"); ok {
				app = t.registeredTitle(registered)
				program = t.registeredProgram(registered)
				held = registered
			}
		} else {
			app = t.manifestTitle(program)
		}
		if appservice.ReservedApplicationTitle(app) && !integrations.OwnTitle(held, program, app) {
			app = ""
		}
		if app = product.CleanTitle(app); app == "" {
			app = "an unknown app"
		}
		line = "Registered by " + app
		if publisher := sourcePublisher(program); publisher != "" {
			line += " \u00b7 " + publisher
		}
	}
	return line
}

// registeredProgram is the program of the local app named name, or "".
func (t *programTitler) registeredProgram(name string) string {
	for _, entry := range t.registered {
		if entry.Scope == fwire.ScopeLocal && entry.Descriptor.Name == name {
			return entry.Descriptor.Program
		}
	}
	return ""
}

// sourcePublisher is the verified signer of program, "Unknown publisher"
// once a finished check found none, or "" while no check has finished. It
// never waits: the first call starts the check in the background.
var sourcePublisher = func(program string) string {
	if program == "" {
		return "Unknown publisher"
	}
	if known, ok := sourcePublishers.Load(programCacheKey(program)); ok {
		return known.(string)
	}
	checkSourcePublisher(program)
	return ""
}

// checkSourcePublisher starts one background check of program's signer.
func checkSourcePublisher(program string) {
	if program == "" {
		return
	}
	key := programCacheKey(program)
	if _, started := sourcePublisherChecks.LoadOrStore(key, true); !started {
		go func() {
			sourcePublishers.Store(key, verifiedPublisher(program))
		}()
	}
}

// warmSourcePublishers starts the checks for the programs that declared
// sources, so a question finds the signer known.
func (t *programTitler) warmSourcePublishers() {
	if t == nil {
		return
	}
	for _, state := range t.providers {
		if !shippedProvider(state) {
			checkSourcePublisher(state.Declaration.Program)
		}
	}
	for _, entry := range t.registered {
		if entry.Scope == fwire.ScopeLocal {
			checkSourcePublisher(entry.Descriptor.Program)
		}
	}
}

// sourcePublishers and sourcePublisherChecks hold the checks by program
// file (programCacheKey), so a replaced file is checked again.
var sourcePublishers, sourcePublisherChecks sync.Map

// verifiedPublisher reads program's signature: its trusted signer, or
// "Unknown publisher".
func verifiedPublisher(program string) string {
	code, _, err := identity.VerifyFile(program, nil)
	if err != nil {
		return "Unknown publisher"
	}
	if publisher := asks.CodePublisher(code); publisher.Trusted && publisher.Subject != "" {
		return publisher.Subject
	}
	return "Unknown publisher"
}
