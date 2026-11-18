//go:build windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
)

// TestModelsHostServesAnInventedEnginesPackage installs a package whose
// provider facet and engine no core code names, with no hosted model. `models
// host` gives it one beside a model an earlier start hosted in role "model",
// the list shows both and each turn answers. A second model
// hosted while the provider runs answers its next request; unhost takes a
// model out of the list.
func TestModelsHostServesAnInventedEnginesPackage(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	imageIsOurs(t, true)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	var object string
	pkg := stageLlamaPackage(t, tools, func(runtime, model, config, state string) []string {
		_, object, _ = strings.Cut(model, "=")
		return []string{"--runtime-program", runtime, "--config", config, "--state", state, "--idle", "10m"}
	})
	path := filepath.Join(pkg.root, packageDeclarationFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	facet := &spec.Providers[0]
	facet.Name, facet.Endpoint = "invented", facet.Endpoint+"-invented"
	// A model an earlier start hosted, in the record's role "model".
	store, _, _ := strings.Cut(object, "/")
	facet.Models = []registration.ScopedModel{{Modality: "chat", Model: "earlier:1b"}}
	facet.Recipes = []registration.ModelRecipe{{Model: "earlier:1b", Engine: "invented-engine", Modalities: []string{"chat"},
		Objects: []registration.RecipeObject{{Role: "model", Store: store, Object: strings.TrimPrefix(object, store+"/")}}}}
	facet.Engines = []registration.EngineFact{{ID: "invented-engine", Name: "Invented Engine"}}
	if err := os.WriteFile(path, registration.EncodeRegistrationSpec(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, pkg.program) }

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	addListedInventorySource(t, options.endpoint, pkg)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "120s"}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var logs, diagnostics strings.Builder
		logsErr := logsCommand(append(endpoint[:2:2], "--timeout", "20s"), &logs, &diagnostics)
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "invented") || strings.Contains(line, "engine package") || strings.Contains(line, "modelhostd") {
				t.Log(line)
			}
		}
		t.Logf("logs: %v %s", logsErr, diagnostics.String())
	})
	awaitProviderState(t, options.endpoint, "invented", "the invented package", func(_ fwire.DeclarationState, listed bool) (bool, string) {
		return listed, ""
	})
	host := func(command string, args ...string) {
		t.Helper()
		var output, diagnostics strings.Builder
		if err := modelsHostCommand(command, append(append(args, endpoint...), object), &output, &diagnostics); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, diagnostics.String())
		}
	}
	hosts := func() string {
		t.Helper()
		var output, diagnostics strings.Builder
		if err := modelsCommand(append([]string{"hosts"}, endpoint...), &output, &diagnostics); err != nil {
			t.Fatalf("models hosts: %v\n%s", err, diagnostics.String())
		}
		return output.String()
	}
	self := testProgram(t)
	setCompleteRule(t, options.endpoint, identity.NormalizeSubjectProgram(self), "invented", true)
	turn := func(model string) {
		t.Helper()
		chat, err := client.New(options.endpoint).ResolveInferenceChat(t.Context(), client.Requirements{})
		if err != nil {
			t.Fatal(err)
		}
		// A launch the record starts may still be activating; the turn asks
		// again on that answer until the test's deadline.
		type answer struct {
			reply inferenceclient.Reply
			err   error
		}
		got := startPastActivation(t, func() answer {
			reply, err := chat1Complete(t.Context(), chat, inferenceclient.Request{Model: model, Options: &inferenceclient.Options{MaxOutput: 16},
				Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Say hi."}}}}})
			return answer{reply, err}
		}, func(r answer) bool {
			return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
		})
		reply, err := got.reply, got.err
		if err != nil {
			t.Fatalf("complete %s: %v", model, err)
		}
		if reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) == "" {
			t.Fatalf("the turn for %s read %s %s, text %q", model, reply.Outcome, reply.Reason, replyText(reply))
		}
	}

	// A new record names the part's own role, weights, beside the earlier
	// one on the same line.
	host("models host", "--as", "first:1b")
	if list := hosts(); !strings.Contains(list, "first:1b") || !strings.Contains(list, "earlier:1b") {
		t.Fatalf("models hosts does not list first:1b beside earlier:1b:\n%s", list)
	}
	if recipes := inventedFacet(t, options.endpoint, pkg.program).Recipes; !slices.ContainsFunc(recipes, func(r registration.ModelRecipe) bool {
		return r.Model == "first:1b" && r.Objects[0].Role == "weights"
	}) {
		t.Fatalf("recipes: %+v", recipes)
	}
	turn("first:1b")
	turn("earlier:1b")

	host("models host", "--as", "second:1b")
	turn("second:1b")

	// Unhost of the object takes out every name bound to it.
	host("models unhost")
	if list := hosts(); strings.Contains(list, ":1b") {
		t.Fatalf("after unhost the list holds:\n%s", list)
	}
}
