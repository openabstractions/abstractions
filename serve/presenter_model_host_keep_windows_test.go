//go:build windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// upgradedModelHost is a model host the person kept, with modelhostd in the
// per-machine installation's folder and the installed Presenter the runtime
// admits beside it.
func upgradedModelHost(t *testing.T) (*keptModelHost, string) {
	t.Helper()
	tools := installedPerMachine(t)
	saved := standingOriginalName
	t.Cleanup(func() { standingOriginalName = saved })
	standingOriginalName = func(string) string { return "" }
	k := newKeptModelHostIn(t, tools)
	presenter := filepath.Join(tools, "OpenAbstractions Presenter.exe")
	if err := os.WriteFile(presenter, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	k.registry.providers.admittedOperator = func(component, program string) bool {
		return component == "oa:presenter" && samePrograms(program, presenter)
	}
	rights := k.registry.operator.credentials.runtimeRights
	if err := rights.policy.Set(rwire.Subject{Account: rights.owner, Program: presenter}, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	return k, presenter
}

// withEngine is facet serving with engine, as the Presenter's start duty
// declares the installation's pinned engine after an upgrade.
func withEngine(t *testing.T, facet registration.ProviderFacet, engine string) registration.ProviderFacet {
	t.Helper()
	facet = cloneProviderFacet(facet)
	i := slices.Index(facet.Arguments, argEngine)
	if i < 0 || i+1 >= len(facet.Arguments) {
		t.Fatalf("no engine in %v", facet.Arguments)
	}
	facet.Arguments[i+1] = engine
	return facet
}

// reregister registers facet again as caller, through the typed registry
// the Presenter's plan writes to.
func (k *keptModelHost) reregister(t *testing.T, caller string, facet registration.ProviderFacet) registration.Change {
	t.Helper()
	row, _ := k.facet(t)
	spec := row.Spec
	spec.Providers = []registration.ProviderFacet{facet}
	return k.registry.registerProgram(t.Context(), inference.Subject{Account: k.caller.Account, Program: caller}, row.Revision, false, spec, fileid.Self)
}

// Preview 0.9.0-preview.20261206.3's upgrade from 0.8.1: the Presenter's
// start duty registered the kept model host again with the upgrade's pinned
// engine, and the runtime asked the person "Let modelhostd work with
// OpenAbstractions?". The admitted Presenter declares modelhost with
// standing, and a re-registration that adds no model, config key or resource
// keeps the person's Keep: no question, and model_context stays designated.
func TestPresenterReregistersAKeptModelHostWithNoQuestion(t *testing.T) {
	t.Run("upgrade", func(t *testing.T) {
		k, presenter := upgradedModelHost(t)
		_, facet := k.facet(t)
		out := k.reregister(t, presenter, withEngine(t, facet, filepath.Join(t.TempDir(), "llama-server.exe")))
		if out.Outcome != registration.OutcomeApplied || out.Reason != "" {
			t.Fatalf("the Presenter's re-registration: %+v", out)
		}
		if row, _ := k.facet(t); row.State != registration.StateEnabled || k.pending() || !k.carried(t) || !k.designated(t) {
			t.Fatalf("the upgrade left the Keep behind: %+v pending=%v", row, k.pending())
		}
	})
	// A model, a runtime program or a video model the person never kept
	// waits for the Keep.
	for name, widen := range map[string]func(registration.ProviderFacet) registration.ProviderFacet{
		"added model": withAnotherModel,
		"added runtime program": func(f registration.ProviderFacet) registration.ProviderFacet {
			f = cloneProviderFacet(f)
			f.Arguments = append(f.Arguments, argRuntimeProgram, filepath.Join(t.TempDir(), "other.exe"))
			return f
		},
		"added video model": func(f registration.ProviderFacet) registration.ProviderFacet {
			f = cloneProviderFacet(f)
			f.Arguments = append(f.Arguments, argVideoKind, videoKindSdCpp, argVideoModel, "store/video-object")
			return f
		},
	} {
		t.Run(name, func(t *testing.T) {
			k, presenter := upgradedModelHost(t)
			_, facet := k.facet(t)
			if out := k.reregister(t, presenter, widen(facet)); out.Outcome != registration.OutcomeApplied || out.Reason != "approval:pending" {
				t.Fatalf("the Presenter's %s: %+v", name, out)
			}
			if !k.pending() || k.carried(t) {
				t.Fatalf("an %s carried the Keep", name)
			}
		})
	}
	// A Presenter image the runtime does not admit has no standing.
	t.Run("not admitted", func(t *testing.T) {
		k, presenter := upgradedModelHost(t)
		k.registry.providers.admittedOperator = func(string, string) bool { return false }
		_, facet := k.facet(t)
		if out := k.reregister(t, presenter, withEngine(t, facet, filepath.Join(t.TempDir(), "llama-server.exe"))); out.Reason != "approval:pending" {
			t.Fatalf("an unadmitted Presenter's re-registration: %+v", out)
		}
		if !k.pending() || k.carried(t) {
			t.Fatal("an unadmitted Presenter carried the Keep")
		}
	})
}

// as081 turns the kept model host into the record preview
// 0.9.0-preview.20261206.4's upgrade from 0.8.1 left before the Presenter
// started: 0.8.1's serve line, which had no --key-wrap (36634647cd), and its
// one chat config key, model_context, ahead of the Faster replies keys
// (c03fdfc0ae); then the upgrade's installer rebound the per-machine core
// image, which drops the person's Keep (rebindMachineCoreProgram).
func (k *keptModelHost) as081(t *testing.T) {
	t.Helper()
	out := k.run.d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, _ map[string]applicationV3Registration) (registration.Change, error) {
		record, _ := s.programRecord(k.key)
		spec := record.Spec
		facet := cloneProviderFacet(spec.Providers[0])
		i := slices.Index(facet.Arguments, argKeyWrap)
		if i < 0 {
			t.Fatalf("no key wrap in %v", facet.Arguments)
		}
		facet.Arguments = slices.Delete(facet.Arguments, i, i+2)
		facet.ConfigKeys = []string{hostdeclaration.ContextKey}
		spec.Providers = []registration.ProviderFacet{facet}
		s.keepProgramShape(k.key, record, spec)
		source := s.programSources[k.key]
		s.rebindMachineCoreProgram(k.key, source, source.ImageSHA256)
		return registration.Change{Outcome: registration.OutcomeApplied, Revision: record.Revision}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("0.8.1 record: %+v", out)
	}
}

// Preview .4 still asked after 97c60c7731: the upgrade's machine-core rebind
// had dropped the Keep, the carry required one, and the 0.9.0 declaration
// adds --key-wrap and the Faster replies config keys. The admitted
// Presenter's 0.9.0 registration of that record stays under installer
// authority: enabled, no question and no Keep minted.
func TestPresenterReregistersTheUpgradedCoreModelHostWithNoQuestion(t *testing.T) {
	k, presenter := upgradedModelHost(t)
	_, kept := k.facet(t)
	k.as081(t)
	out := k.reregister(t, presenter, withEngine(t, kept, filepath.Join(t.TempDir(), "llama-server.exe")))
	if out.Outcome != registration.OutcomeApplied || out.Reason != "" {
		t.Fatalf("the Presenter's 0.9.0 registration: %+v", out)
	}
	row, facet := k.facet(t)
	if row.State != registration.StateEnabled || k.pending() || !slices.Contains(facet.Arguments, argKeyWrap) {
		t.Fatalf("the upgraded model host waits: %+v pending=%v", row, k.pending())
	}
	if !k.run.d.lock(t.Context()) {
		t.Fatal("registry lock")
	}
	source, approval := k.run.d.v3.programSources[k.key], k.run.d.v3.programApprovals[k.key]
	k.run.d.unlock()
	if !source.MachineCore || approval.KeptGeneration != "" {
		t.Fatalf("installer authority changed: machine core %v, Keep %q", source.MachineCore, approval.KeptGeneration)
	}
	// A runtime program the installation never wrote still waits.
	k2, presenter2 := upgradedModelHost(t)
	_, kept2 := k2.facet(t)
	k2.as081(t)
	kept2.Arguments = append(kept2.Arguments, argRuntimeProgram, filepath.Join(t.TempDir(), "other.exe"))
	if out := k2.reregister(t, presenter2, kept2); out.Reason != "approval:pending" {
		t.Fatalf("an added runtime program on the upgraded record: %+v", out)
	}
}

// The chat config key exemption is machineCoreModelContext's: a residency
// facet on a per-machine core record that adds a chat config key widens.
func TestStandingCarryExemptsChatKeysOnlyForTheCoreChatFacet(t *testing.T) {
	residency := registration.ProviderFacet{Name: "residency", Arguments: []string{"serve", argEndpoint, providerEndpointToken},
		Activation: registration.ActivationOnDemand}
	added := cloneProviderFacet(residency)
	added.ConfigKeys = []string{hostdeclaration.PromptCachePersistKey}
	source := applicationV3Source{Program: filepath.Join(t.TempDir(), "residencyd.exe"), MachineCore: true}
	if why := standingWidensNothing(residency, added, source); why != "config key "+hostdeclaration.PromptCachePersistKey {
		t.Fatalf("a residency facet's added chat config key: %q", why)
	}
}
