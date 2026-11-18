//go:build windows

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"testing"

	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// keptModelHost is Setup's model host declared through `models host` and
// kept by the person, on the runtime's registry and config owners.
type keptModelHost struct {
	run      *selfRegisteredRun
	registry *runtimeRegistry
	caller   inference.Subject
	native   modelHostOperatorNative
	key      string
	program  string
	settings hostSettings
	models   []hostedModel
}

func newKeptModelHost(t *testing.T, adjust ...func(*hostSettings)) *keptModelHost {
	t.Helper()
	return newKeptModelHostIn(t, t.TempDir(), adjust...)
}

// newKeptModelHostIn is newKeptModelHost with modelhostd placed in dir.
func newKeptModelHostIn(t *testing.T, dir string, adjust ...func(*hostSettings)) *keptModelHost {
	t.Helper()
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current native transport")
	}
	program := recordingModelHost(t, dir)
	t.Setenv("STANDIN_ARGS", filepath.Join(t.TempDir(), "executed"))
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	r, caller := registryObserverFixture(t)
	r.operator.credentials.runtimeRights.applications = run.d
	rights := r.operator.credentials.runtimeRights
	if err := rights.policy.RegisterAction(host.ConfigKeyReadAction); err != nil {
		t.Fatal(err)
	}
	run.d.programConfigKeyKnown = func(key string) bool {
		return slices.ContainsFunc(configwire.ConfigKeyDescriptors(), func(v configwire.KeyDescriptor) bool { return v.Key == key })
	}
	run.d.programConfigKeep = rights.keepProviderConfig
	run.d.programConfigRemove = rights.removeProviderConfig
	run.d.programConfigReconcile = rights.retireProviderConfigChecked
	t.Cleanup(run.d.followProviderConfig(run.ctx))
	r.providers.registrationDirectory = func() *applicationDirectory { return run.d }
	r.providers.installation = ""
	endpoint := shortMediationEndpoint(t)
	served, err := listenRegistry(endpoint, r, caller.Account, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- served.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = served.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	native := modelHostOperatorNative{listen.FrameClient{Endpoint: endpoint, Timeout: openTestWait(t), MaxFrame: 1 << 20, Server: &listen.ServerExpectation{Principal: principal, Program: self}}}
	k := &keptModelHost{run: run, registry: r, caller: caller, native: native, program: program,
		settings: hostSettings{program: program, endpoint: "configured-native", engine: filepath.Join(t.TempDir(), "llama-server.exe")},
		models:   []hostedModel{{Name: "m", Store: "store", Object: "object"}}}
	for _, a := range adjust {
		a(&k.settings)
	}
	k.declare(t, k.settings)
	page, err := native.Registrations(t.Context(), "", 64)
	if err != nil || len(page.Registrations) != 1 {
		t.Fatalf("pending readback: %+v %v", page, err)
	}
	k.key = page.Registrations[0].Key
	k.keep(t)
	return k
}

// declare writes the model host through Setup's `models host` path.
func (k *keptModelHost) declare(t *testing.T, settings hostSettings) {
	t.Helper()
	writer, err := newModelHostRegistryWriter(t.Context(), &modelHostOperatorFixture{}, k.native)
	if err != nil {
		t.Fatal(err)
	}
	w := newWaiting(openTestWait(t))
	defer w.stop()
	var out bytes.Buffer
	if err := declareHost(w, writer, wire.DeclarationList{}, settings, k.models, "models host", &out, false, "configured"); err != nil {
		t.Fatal(err)
	}
}

// keep answers the pending Keep question.
func (k *keptModelHost) keep(t *testing.T) {
	t.Helper()
	question := programKeepQuestion(t, k.run, k.key)
	answer(t, k.run.f, question.ID, "keep")
	waitDirectory(t, k.run.d, func() bool {
		row, ok := programRegistrationNow(k.run.d, k.key)
		return ok && row.State == registration.StateEnabled && !k.pending()
	})
	// The Keep becomes visible before its follower releases the held image.
	waitUnfollowed(t, k.run.k, question.ID)
	if !k.designated(t) {
		t.Fatal("the kept model host is not designated for model_context")
	}
}

func (k *keptModelHost) pending() bool {
	ctx := context.Background()
	if !k.run.d.lock(ctx) {
		return true
	}
	defer k.run.d.unlock()
	return k.run.d.v3.programApprovals[k.key].Pending
}

// designated reports whether the runtime designates the model host's image
// to read model_context (CFG-X1), the proof each read rechecks.
func (k *keptModelHost) designated(t *testing.T) bool {
	t.Helper()
	rows, err := k.run.d.providerConfigCandidates(t.Context(), k.program, "model_context")
	return err == nil && len(rows) == 1
}

func (k *keptModelHost) facet(t *testing.T) (registration.Registration, registration.ProviderFacet) {
	t.Helper()
	row, ok := programRegistrationNow(k.run.d, k.key)
	if !ok || len(row.Spec.Providers) != 1 {
		t.Fatalf("model host registration: %+v %v", row, ok)
	}
	return row, cloneProviderFacet(row.Spec.Providers[0])
}

func recipeEqual(a, b registration.ModelRecipe) bool {
	x, err := registrationEncoded(registration.EncodeModelRecipe, &a)
	y, err2 := registrationEncoded(registration.EncodeModelRecipe, &b)
	return err == nil && err2 == nil && bytes.Equal(x, y)
}

// A runtime edit that widens the declaration leaves the Keep behind, and the
// read is refused until the person keeps it again.
func TestModelHostWideningEditLeavesTheKeepBehind(t *testing.T) {
	for name, widen := range map[string]func(*registration.ProviderFacet){
		"activation": func(f *registration.ProviderFacet) { f.Activation = registration.ActivationAttach },
		"config key": func(f *registration.ProviderFacet) { f.ConfigKeys = append(f.ConfigKeys, "prompt_cache_persist") },
		"engine path": func(f *registration.ProviderFacet) {
			f.Arguments = append(f.Arguments, argEngineArg, "--ctx-size=8192")
		},
	} {
		t.Run(name, func(t *testing.T) {
			k := newKeptModelHost(t)
			_, facet := k.facet(t)
			widen(&facet)
			k.replaceFacet(t, facet)
			if k.carried(t) || k.designated(t) {
				t.Fatal("a widening edit carried the Keep")
			}
		})
	}
}

// replaceFacet writes facet as the model host's declaration, as a caller's
// declaration.
func (k *keptModelHost) replaceFacet(t *testing.T, facet registration.ProviderFacet) {
	t.Helper()
	file := providerFacetCompatibility(k.program, facet)
	_, revision, err := k.registry.providers.read()
	if err != nil {
		t.Fatal(err)
	}
	if change := k.registry.providers.replace(revision, file); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("replace: %+v", change)
	}
}

// carried reports whether the person's Keep names the registration's current
// epoch.
func (k *keptModelHost) carried(t *testing.T) bool {
	t.Helper()
	if !k.run.d.lock(t.Context()) {
		t.Fatal("registry lock")
	}
	defer k.run.d.unlock()
	record, ok := k.run.d.v3.programRecord(k.key)
	kept := k.run.d.v3.programApprovals[k.key].KeptGeneration
	return ok && kept != "" && kept == record.Epoch
}

// withAnotherModel is facet with one more hosted model and nothing else.
func withAnotherModel(facet registration.ProviderFacet) registration.ProviderFacet {
	facet = cloneProviderFacet(facet)
	extra := hostedModel{Name: "extra", Store: "store", Object: "extra-object"}
	rest, _, at := splitServeAllowlist(facet.Arguments)
	_, entries, _ := splitServeAllowlist(facet.Arguments)
	entries = append(entries, argModel, extra.argument())
	facet.Arguments = slices.Concat(rest[:at], entries, rest[at:])
	facet.Models = append(facet.Models, registration.ScopedModel{Modality: "chat", Model: extra.Name})
	return facet
}

// A caller-supplied declaration never carries a Keep, even one that changes
// only the allowlist.
func TestModelHostCallerDeclarationCarriesNoKeep(t *testing.T) {
	k := newKeptModelHost(t)
	_, facet := k.facet(t)
	k.replaceFacet(t, withAnotherModel(facet))
	if k.carried(t) || k.designated(t) {
		t.Fatal("a caller-supplied allowlist change carried the Keep")
	}
}

// A store configuration the kept declaration does not name needs a new Keep.
func TestModelHostNewStoreConfigurationNeedsAKeep(t *testing.T) {
	configured := filepath.Join(t.TempDir(), "kept", "inventoryd.json")
	withConfig := func(s *hostSettings) { s.configs = []string{configured} }

	added := newKeptModelHost(t, withConfig)
	_, facet := added.facet(t)
	rest, entries, at := splitServeAllowlist(facet.Arguments)
	entries = append(entries, argConfig, filepath.Join(t.TempDir(), "new-store", "inventoryd.json"))
	facet.Arguments = slices.Concat(rest[:at], entries, rest[at:])
	added.replaceFacet(t, facet)
	if added.carried(t) || added.designated(t) {
		t.Fatal("a new store configuration carried the Keep")
	}
}
