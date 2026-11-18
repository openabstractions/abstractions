package main

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// engineSourceBytes is router@1's capacity for Engine.source and
// ModelEngine.source. One longer source refuses the whole Models and Hosts
// reply (unavailable, bound:reply_bytes).
const engineSourceBytes = 83

// engineSource is the provenance an engine fact carries for the registration
// binding that declared it: "provider:" and the binding's digest. A binding
// ID is 84 bytes, one over the router's source capacity; a source of any
// other form that would exceed it is named by its own SHA-256.
func engineSource(binding string) string {
	if digest, ok := strings.CutPrefix(binding, "provider-binding-v1:"); ok {
		binding = "provider:" + digest
	}
	if len(binding) > engineSourceBytes {
		sum := sha256.Sum256([]byte(binding))
		return "provider:" + hex.EncodeToString(sum[:])
	}
	return binding
}

// setProviderEngineGuide runs at the accepted registration owner, beside the
// same configuration that constructs the host. It reads no engine files and
// starts no provider. Unrecognised registrations keep their facts unknown.
func setProviderEngineGuide(host *router.Host, file providerFile) {
	projectProviderEngineGuide(host, file.ProviderFacet, engineSource(file.bindingID()))
}

func projectProviderEngineGuide(host *router.Host, facet *registration.ProviderFacet, source string) {
	if facet == nil {
		return
	}
	for _, engine := range facet.Engines {
		host.Engines = append(host.Engines, router.Engine{ID: engine.ID, Name: engine.Name, Version: engine.Version, Source: source})
	}
	for _, recipe := range facet.Recipes {
		for _, object := range recipe.Objects {
			host.EngineObjects = append(host.EngineObjects, router.ModelObject{Store: object.Store, Object: object.Object,
				Name: recipe.Model, Digest: object.Digest, Role: object.Role,
				Engines: []router.ModelEngine{{Host: host.Name, Model: recipe.Model, Engine: recipe.Engine,
					Profiles: append([]string{}, recipe.Modalities...), Role: object.Role, Source: source}}})
		}
	}
}

// projectHostedObjects names, for a model host declaration whose
// registration carries no recipe for a hosted model, that model's store
// object as the router's engine fact: the same recipe modelhostd's own
// declaration derives (hostdeclaration.Facts), llama.cpp serving the
// object as its model. A declaration written before recipes existed then
// tells the listing which copy of a model the engine serves (R34 live test
// D10). An object named by store and object id never gates installation.
func projectHostedObjects(host *router.Host, hosted []hostedModel, models, profiles []string, source string) {
	_, byProfile := router.DeclaredModels(models, profiles)
	projected := false
	for _, m := range hosted {
		if m.Store == "" || m.Object == "" || declaresRecipe(host, m.Name) {
			continue
		}
		var served []string
		for _, profile := range profiles {
			if slices.Contains(byProfile[profile], m.Name) {
				served = append(served, profile)
			}
		}
		if len(served) == 0 {
			continue
		}
		host.EngineObjects = append(host.EngineObjects, router.ModelObject{Store: m.Store, Object: m.Object, Name: m.Name, Role: "model",
			Engines: []router.ModelEngine{{Host: host.Name, Model: m.Name, Engine: hostedEngineID, Profiles: served, Role: "model", Source: source}}})
		projected = true
	}
	if projected && !slices.ContainsFunc(host.Engines, func(e router.Engine) bool { return e.ID == hostedEngineID }) {
		host.Engines = append(host.Engines, router.Engine{ID: hostedEngineID, Name: hostedEngineName(), Source: source})
	}
}

// setDescribedEngineBindings sets each engine's binding and reason from the
// provider's last endpoint description (architect ruling 2026-11-28 B,
// amendment): the first service that states engine.<id>.binding names that
// engine's. A stated binding for an engine the registration does not declare
// is left out, and an engine with none stated shows none. The facts are
// display and grant nothing.
func setDescribedEngineBindings(host *router.Host, described []wire.ServiceState) {
	stated := describedEngineBindings(described)
	for i := range host.Engines {
		b := stated[host.Engines[i].ID]
		host.Engines[i].Binding, host.Engines[i].BindingReason = b.Binding, b.BindingReason
	}
}

// describedEngineBindings is each engine's stated binding by id, the first
// service's statement winning.
func describedEngineBindings(described []wire.ServiceState) map[string]router.Engine {
	out := map[string]router.Engine{}
	for _, service := range described {
		for _, e := range router.ParseEngineBindingCapabilities(service.Capabilities) {
			if _, seen := out[e.ID]; !seen {
				out[e.ID] = e
			}
		}
	}
	return out
}

// modelHostOutputLimits are the output token limits of a model host
// declaration's chat models: the limit the oa-engine.json of the engine
// package holding program states in its profile key output. A program
// outside a package root states none.
func modelHostOutputLimits(program string, models, profiles []string) map[string]int64 {
	return chatOutputLimits(models, profiles, modelhost.PackageOutput(packageManifest(program)))
}

// chatOutputLimits names limit for each chat model the declaration lists,
// nil when limit states none.
func chatOutputLimits(models, profiles []string, limit int64) map[string]int64 {
	if limit <= 0 {
		return nil
	}
	_, byProfile := router.DeclaredModels(models, profiles)
	out := map[string]int64{}
	for _, name := range byProfile[router.ProfileChat] {
		out[name] = limit
	}
	return out
}

// hostedEngineID is the engine id modelhostd's declaration names llama.cpp by.
const hostedEngineID = "llamacpp"

// hostedEngineName is the chat engine's title as its engine package declares
// it, else the hosted engine id.
func hostedEngineName() string {
	if title, ok := product.EngineName(product.ModelHost); ok {
		return title
	}
	return hostedEngineID
}
