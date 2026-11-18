package gateway

import (
	"encoding/json"
	"strings"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	downloads "github.com/openabstractions/abstraction-download/go/abstraction/download/operators"
	inference "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	speeds "github.com/openabstractions/abstraction-inference/go/abstraction/inference/speeds"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	logging "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go/abstraction/router"
	storage "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// Each migrated definition supplies its complete generated catalogue and codec
// join. Slice 1 admits readonly Rights/Logging and operator profiles.
var apiCatalogue = buildAPIMethods()

func apiMethods() []apiMethod { return apiCatalogue }

func buildAPIMethods() []apiMethod {
	var out []apiMethod
	add := func(contract, method, class, trait, key, doc, args, result string, invoke func(apiTransport, string, string, []byte) ([]byte, error), serviceError func(error) ([]byte, bool)) {
		operator := strings.Contains(contract, "/operator@") || strings.Contains(contract, "-operator@")
		routerGuide := contract == "abstraction.router/router@1" && (method == "Models" || method == "Hosts" || method == "ObserveHosts")
		// A program reads its own storage room; the store-wide view stays with the Panel.
		storageRoom := contract == "abstraction.storage/content-writer@1" && method == "Usage"
		// Model speeds are read under the inference operator's admission.
		speedsRead := contract == "abstraction.inference/speeds@1"
		// A program reads the first-use questions about its own program.
		ownQuestions := contract == "abstraction.asks/permission@1" && method == "ObserveOwnQuestions"
		if class != "read" || !(routerGuide || storageRoom || operator || speedsRead || ownQuestions || strings.HasPrefix(contract, "abstraction.rights/") || strings.HasPrefix(contract, "abstraction.logging/")) {
			return
		}
		out = append(out, apiMethod{Contract: contract, Method: method, Class: class, Trait: trait, IdempotencyKey: key, Documentation: doc, ArgumentsSchema: json.RawMessage(args), ResultSchema: json.RawMessage(result), invoke: invoke, serviceError: serviceError})
	}
	for _, m := range rights.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return rights.MCPInvoke(t, c, m, a) }, rights.MCPServiceError)
	}
	for _, m := range logging.MCPMethods() {
		// The installed CLI owns this readback under its native caller identity.
		if m.Contract == "abstraction.logging/reader@2" && m.Method == "ReadComplete" {
			continue
		}
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return logging.MCPInvoke(t, c, m, a) }, logging.MCPServiceError)
	}
	for _, m := range asks.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return asks.MCPInvoke(t, c, m, a) }, asks.MCPServiceError)
	}
	for _, m := range inference.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return inference.MCPInvoke(t, c, m, a) }, inference.MCPServiceError)
	}
	for _, m := range speeds.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return speeds.MCPInvoke(t, c, m, a) }, speeds.MCPServiceError)
	}
	for _, m := range job.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return job.MCPInvoke(t, c, m, a) }, job.MCPServiceError)
	}
	for _, m := range downloads.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return downloads.MCPInvoke(t, c, m, a) }, downloads.MCPServiceError)
	}
	for _, m := range router.MCPMethods() {
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return router.MCPInvoke(t, c, m, a) }, router.MCPServiceError)
	}
	for _, m := range storage.MCPMethods() {
		if !strings.HasPrefix(m.Contract, "abstraction.storage/content-writer@") {
			continue
		}
		add(m.Contract, m.Method, m.Class, m.Trait, m.IdempotencyKey, m.Documentation, m.ArgumentsSchema, m.ResultSchema, func(t apiTransport, c, m string, a []byte) ([]byte, error) { return storage.MCPInvoke(t, c, m, a) }, storage.MCPServiceError)
	}
	return out
}
