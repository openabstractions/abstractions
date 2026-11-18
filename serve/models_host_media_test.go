package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// declarationsNamed reads the registry's declarations of the model host and
// of the name 0.9.0 wrote for the Diffusers provider.
func declarationsNamed(t *testing.T, w *waiting, registry *wire.RegistryClient) (host, torch *wire.Declaration) {
	t.Helper()
	call, done := w.call()
	list, err := registry.WithContext(call).Declarations()
	done()
	if err != nil {
		t.Fatal(err)
	}
	return existingDeclaration(list, modelHostName), existingDeclaration(list, pytorchName)
}

// A configuration that cannot run is a flag mistake before anything is
// declared. The options of the PyTorch engine name the program that took them.
func TestModelsHostRefusesAnIncompleteMediaEngine(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"--image-model", "flux2-klein-4b"}, "moved to OpenAbstractions for Diffusers Image: run `pytorchd declare --help`"},
		{[]string{"--image-model", "flux2-klein-4b", "--torch-python", filepath.Join(os.TempDir(), "python.exe"),
			"--video-model", "fastwan2.2-ti2v-5b", "--video-engine", filepath.Join(os.TempDir(), "sd-server.exe")}, "moved to OpenAbstractions for Diffusers Image: run `pytorchd declare --help`"},
		{[]string{"--video-kind", "torch", "--video-model", "hummingbird-xt-i2v"}, "moved to OpenAbstractions for Diffusers Image: run `pytorchd declare --help`"},
		{[]string{"--video-model", "fastwan2.2-ti2v-5b"}, "--video-engine names the sd-server"},
		{[]string{"--video-kind", "cuda"}, "--video-kind is sdcpp"},
		{[]string{"--image-model", "flux2-klein-4b", "--pytorch-program", "pytorchd"}, "moved to OpenAbstractions for Diffusers Image: run `pytorchd declare --help`"},
	} {
		var output, diagnostics bytes.Buffer
		err := modelsHostCommandOn("windows", "models host", append(c.args, "--program", filepath.Join(t.TempDir(), "modelhostd"),
			"--endpoint", options.endpoint, "--timeout", "30s"), &output, &diagnostics)
		if err == nil || !strings.Contains(diagnostics.String()+err.Error(), c.says) {
			t.Fatalf("%v: %v, diagnostics %q; wanted %q", c.args, err, diagnostics.String(), c.says)
		}
	}
}

// An invalid atomic replacement leaves the prior declaration and revision.
func TestModelsHostRefusedReplacementKeepsTheDeclaration(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	w := newWaiting(30 * time.Second)
	defer w.stop()
	call, done := w.call()
	registry, err := fixtureMachine(t, options.endpoint).ResolveRegistry(call, client.Requirements{})
	done()
	if err != nil {
		t.Fatal(err)
	}
	listed := func() wire.DeclarationList {
		t.Helper()
		call, done := w.call()
		list, err := registry.WithContext(call).Declarations()
		done()
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	program := recordingModelHost(t, t.TempDir())
	handMade := wire.Declaration{Name: modelHostName, Program: identity.CanonicalProgramPath(program),
		Arguments: []string{"serve", "--endpoint", providerEndpointToken, "--video-model", "fastwan2.2-ti2v-5b", "--video-engine", program},
		Endpoint:  "modelhost-video", Transport: wire.DeclarationTransportNative, Contracts: []string{inference.VideoContract},
		Resources: []string{"profile:video"}, Models: []string{"video:fastwan2.2-ti2v-5b"}, Activation: wire.ActivationAttach}
	call, done = w.call()
	change, err := registry.WithContext(call).Declare(listed().Revision, handMade)
	done()
	if err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("hand-made declaration %+v %v", change, err)
	}
	list := listed()
	existing := existingHostDeclaration(list)
	// The registry refuses a declaration of the program asking for it
	// (program:self): this test executable.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	settings := hostSettings{program: self, endpoint: "modelhost-video", resource: "leases",
		media: hostMedia{videoModel: "fastwan2.2-ti2v-5b", videoEngine: program}}
	err = declareHost(w, pinnedModelHostEditor(t, w, options), list, settings, nil, "models host", &bytes.Buffer{}, false, "serving")
	if err == nil || !strings.Contains(err.Error(), "program:self") {
		t.Fatalf("a refused replacement: %v", err)
	}
	current := listed()
	after := existingHostDeclaration(current)
	if after == nil || after.Program != existing.Program || !slices.Equal(after.Arguments, existing.Arguments) || after.Endpoint != existing.Endpoint {
		t.Fatalf("the withdrawn declaration was not restored: %+v", after)
	}
	if current.Revision != list.Revision {
		t.Fatal("refused replacement changed revision")
	}
}

// The card is one value: --card N writes --resource card:N on each serve
// line and the card:N resource, and a hand-made --resource card:N reads back
// as that card.
func TestModelsHostCardIsOneValue(t *testing.T) {
	settings := hostSettings{program: filepath.Join(t.TempDir(), "modelhostd"), resource: "leases", card: "1",
		media: hostMedia{videoModel: "fastwan2.2-ti2v-5b", videoEngine: `C:\sd\sd-server.exe`}}
	d := modelHostDeclaration(settings, nil, nil)
	if i := slices.Index(d.Arguments, argHold); i < 0 || d.Arguments[i+1] != "card:1" || !slices.Contains(d.Resources, "card:1") || slices.Contains(d.Resources, "card:0") {
		t.Fatalf("--card 1 declared %v with resources %v", d.Arguments, d.Resources)
	}
	for _, args := range [][]string{
		{"serve", "--resource", "card:1"}, {"serve", "--resource=card:1"}, {"serve", "-resource", "card:1"}, {"serve", "-resource=card:1"},
	} {
		read, _ := readHostDeclaration(wire.DeclarationList{Declarations: []wire.DeclarationState{
			{Declaration: wire.Declaration{Name: modelHostName, Arguments: args, Resources: []string{"card:0"}}}}})
		if read.card != "1" || slices.Contains(read.passthrough, "card:1") {
			t.Fatalf("%v read back card %q, passthrough %v", args, read.card, read.passthrough)
		}
	}
}

// The one serve-line reader takes every Go flag spelling of the flags this
// command writes, the last winning, stops where Go's flag package stops, at
// "--", and passes the rest through as written.
func TestTheServeLineReaderTakesEveryFlagSpelling(t *testing.T) {
	settings, models := readServeArguments([]string{"serve", "-engine", "a", "--engine=b", "-model=x=hf/x", "--model", "y=hf/y",
		"--embeddings=false", "-video-ready=30m", "--video-memory-limit", "4096", "--verbose", "--video-engine-arg", "--temporal-tiling",
		"--", "--engine", "c", "--model", "z=hf/z"})
	if settings.engine != "b" || len(models) != 2 || settings.embed || !slices.Equal(settings.media.engineArgs, []string{"--temporal-tiling"}) {
		t.Fatalf("read %+v %v", settings, models)
	}
	if want := []string{"-video-ready=30m", "--video-memory-limit", "4096", "--verbose", "--", "--engine", "c", "--model", "z=hf/z"}; !slices.Equal(settings.passthrough, want) {
		t.Fatalf("passthrough %v, want %v", settings.passthrough, want)
	}
	if on, _ := readServeArguments([]string{"serve", "-embeddings"}); !on.embed {
		t.Fatal("-embeddings read off")
	}
}

func TestEngineLife1676ServeReadersKeepStoppedArguments(t *testing.T) {
	for _, stop := range []string{"--", "stray"} {
		t.Run(stop, func(t *testing.T) {
			settings, models := readServeArguments([]string{"serve", "--engine", "kept", stop, "--engine", "wrong", "--model", "bad=store/object"})
			if settings.engine != "kept" || len(models) != 0 || !slices.Equal(settings.passthrough, []string{stop, "--engine", "wrong", "--model", "bad=store/object"}) {
				t.Fatalf("modelhost read beyond stop: %+v %v", settings, models)
			}
		})
	}
}

func TestEngineLife1676RetainedProfilesKeepOnlyTheirModels(t *testing.T) {
	d := wire.Declaration{Name: modelHostName, Program: filepath.Join(t.TempDir(), "modelhostd.exe"),
		Arguments: []string{"serve"}, Contracts: []string{inference.Contract, inference.ImageContract, inference.SpeechContract},
		Resources: []string{"card:2", "profile:chat", "profile:image", "profile:speech", "store:kept"},
		Models:    []string{"chat:removed", "image:removed", "speech:kept", "shared", "urn:literal"}, Activation: wire.ActivationAttach, Transport: wire.DeclarationTransportNative}
	kept, card := readDeclared(&d, hostContracts)
	settings := hostSettings{program: d.Program, endpoint: "fixture", card: card, declared: kept}
	next := modelHostDeclaration(settings, []hostedModel{{Name: "new", Store: "store", Object: "object"}}, nil)
	if !slices.Contains(next.Models, "speech:kept") || slices.Contains(next.Models, "chat:removed") || slices.Contains(next.Models, "image:removed") ||
		!slices.Contains(next.Resources, "profile:speech") || !slices.Contains(next.Resources, "store:kept") || !slices.Contains(next.Contracts, inference.SpeechContract) {
		t.Fatalf("retained profile/model lost or removed model resurrected: %+v", next)
	}
	if !slices.Contains(next.Models, "chat:new") || slices.Contains(next.Models, "new") {
		t.Fatal("managed chat model was broadened into the retained speech profile", next.Models)
	}
	_, byProfile := router.DeclaredModels(next.Models, declarationOf(next).mediatedInferenceProfiles())
	if !slices.Equal(byProfile["speech"], []string{"kept", "shared", "urn:literal"}) || !slices.Equal(byProfile["chat"], []string{"new"}) {
		t.Fatalf("retained model semantics changed: %+v", byProfile)
	}
	read, models := readHostDeclaration(wire.DeclarationList{Declarations: []wire.DeclarationState{{Declaration: next}}})
	if repeated := modelHostDeclaration(read, models, nil); !sameHostDeclaration(&next, repeated) {
		t.Fatalf("retained declaration round-trip changed: %+v", repeated)
	}
	d.Models = nil
	settings.declared, _ = readDeclared(&d, hostContracts)
	next = modelHostDeclaration(settings, []hostedModel{{Name: "new", Store: "store", Object: "object"}}, nil)
	_, byProfile = router.DeclaredModels(next.Models, declarationOf(next).mediatedInferenceProfiles())
	if len(byProfile["speech"]) != 0 || !slices.Equal(byProfile["chat"], []string{"new"}) {
		t.Fatalf("empty retained profile gained a managed model: %+v", byProfile)
	}
}

func TestEngineLife1676RegistryRetryRunsOneFreshRead(t *testing.T) {
	ordinary := errors.New("ordinary refusal")
	for _, tc := range []struct {
		name    string
		results []error
		want    error
		calls   int
	}{
		{"success", []error{nil}, nil, 1},
		{"refusal", []error{ordinary}, ordinary, 1},
		{"retry", []error{&hostConflict{ordinary}, nil}, nil, 2},
		{"second-conflict", []error{&hostConflict{ordinary}, &hostConflict{ordinary}}, ordinary, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := retryHostConflict(func() error {
				if calls >= len(tc.results) {
					t.Fatal("extra registry retry")
				}
				value := tc.results[calls]
				calls++
				return value
			})
			if calls != tc.calls || !errors.Is(err, tc.want) {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
		})
	}
}

type engineLife1676Edits struct {
	declared  []wire.Declaration
	withdrawn []string
}

func (e *engineLife1676Edits) DeclarePinned(_ context.Context, _ string, pinned wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	e.declared = append(e.declared, pinned.Declaration)
	return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: "next"}, nil
}

func (e *engineLife1676Edits) ReplacePinned(ctx context.Context, expected string, d wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	return e.DeclarePinned(ctx, expected, d)
}

func (e *engineLife1676Edits) Withdraw(_ context.Context, _, name string) (wire.DeclarationChange, error) {
	e.withdrawn = append(e.withdrawn, name)
	return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeApplied, Revision: "next"}, nil
}

func TestEngineLife1676LastManagedModelKeepsOtherServices(t *testing.T) {
	for _, retainSpeech := range []bool{false, true} {
		t.Run(fmt.Sprintf("retain-speech=%t", retainSpeech), func(t *testing.T) {
			removed := hostedModel{Name: "removed", Store: "fixture-store", Object: "last"}
			host := wire.Declaration{Name: modelHostName, Program: filepath.Join(t.TempDir(), "provider.exe"), Endpoint: "fixture",
				Arguments: []string{"serve", argModel, removed.argument()}, Contracts: []string{inference.Contract},
				Resources: []string{"profile:chat", "card:2"}, Models: []string{"chat:removed"},
				Activation: wire.ActivationAttach, Transport: wire.DeclarationTransportNative, Role: wire.DeclarationRoleProvider}
			if retainSpeech {
				host.Contracts = append(host.Contracts, inference.SpeechContract)
				host.Resources = append(host.Resources, "profile:speech")
				host.Models = append(host.Models, "speech:kept")
			}
			torch := wire.Declaration{Name: pytorchName, Program: filepath.Join(t.TempDir(), "provider.exe"), Endpoint: "torch",
				Arguments: []string{"serve"}, Contracts: []string{inference.SpeechContract},
				Resources: []string{"profile:speech", "card:3"}, Models: []string{"speech:torch-kept"},
				Activation: wire.ActivationAttach, Transport: wire.DeclarationTransportNative, Role: wire.DeclarationRoleProvider}
			torch.Arguments = append(torch.Arguments, "--python", filepath.Join(t.TempDir(), "python.exe"), "--source", t.TempDir())
			list := wire.DeclarationList{Declarations: []wire.DeclarationState{{Declaration: host}, {Declaration: torch}}}
			settings, models := readHostDeclaration(list)
			if len(models) != 1 || models[0].argument() != removed.argument() {
				t.Fatalf("fixture must start with exactly the managed object being unhosted: %+v", models)
			}
			edits := &engineLife1676Edits{}
			w := newWaiting(time.Second)
			defer w.stop()
			if err := declareHost(w, edits, list, settings, models[:0], "models unhost", &bytes.Buffer{}, false, "removed"); err != nil {
				t.Fatal(err)
			}
			if !retainSpeech {
				if len(edits.declared) != 0 || !slices.Equal(edits.withdrawn, []string{modelHostName}) {
					t.Fatalf("only the empty ModelHost should be withdrawn: %+v", edits)
				}
				return
			}
			if len(edits.withdrawn) != 0 || len(edits.declared) != 1 {
				t.Fatalf("only the retained ModelHost should be replaced: %+v", edits)
			}
			updated := edits.declared[0]
			if updated.Name != modelHostName || !slices.Equal(updated.Contracts, []string{inference.SpeechContract}) ||
				!slices.Equal(updated.Models, []string{"speech:kept"}) || slices.Contains(updated.Arguments, argModel) {
				t.Fatalf("ModelHost should retain only its speech service: %+v", updated)
			}
		})
	}
}

func TestEngineLife1676UnrepresentableRetentionRefusesBeforeEdits(t *testing.T) {
	d := wire.Declaration{Name: modelHostName, Program: filepath.Join(t.TempDir(), "provider.exe"), Endpoint: "fixture",
		Arguments: []string{"serve"}, Contracts: []string{inference.SpeechContract, inference.TranscriptionContract},
		Resources:  []string{"profile:speech", "profile:transcription"},
		Activation: wire.ActivationAttach, Transport: wire.DeclarationTransportNative, Role: wire.DeclarationRoleProvider}
	for i := 0; i < 33; i++ {
		d.Models = append(d.Models, fmt.Sprintf("shared-%d", i))
	}
	list := wire.DeclarationList{Declarations: []wire.DeclarationState{{Declaration: d}}}
	settings, models := readHostDeclaration(list)
	edits := &engineLife1676Edits{}
	err := declareHost(nil, edits, list, settings, models, "models host", &bytes.Buffer{}, false, "")
	if err == nil || !strings.Contains(err.Error(), "models") || len(edits.declared) != 0 || len(edits.withdrawn) != 0 {
		t.Fatalf("unrepresentable plan edited registry: %v %+v", err, edits)
	}
}

func TestEngineLife1676HoldLastFlagWins(t *testing.T) {
	for _, tc := range []struct {
		values []string
		valid  bool
		card   string
	}{
		{[]string{"gpu:1", "card:2"}, true, "2"},
		{[]string{"card:2", "gpu:1"}, false, ""},
		{[]string{"card:0"}, true, "0"},
	} {
		args := []string{"serve"}
		for _, value := range tc.values {
			args = append(args, "--resource", value)
		}
		host, _ := readServeArguments(args)
		if (host.invalidHold == "") != tc.valid || host.card != tc.card {
			t.Fatalf("%v host=%+v", tc.values, host)
		}
	}
}

func TestEngineLife1676UnknownHoldRefusesBeforeRegistry(t *testing.T) {
	for _, value := range []string{"gpu:1", "", "card:", "card:-1", "card:01"} {
		for _, name := range []string{modelHostName} {
			list := wire.DeclarationList{Declarations: []wire.DeclarationState{{Declaration: wire.Declaration{Name: name, Arguments: []string{"serve", "--resource", value}, Resources: []string{"card:0"}}}}}
			settings, _ := readHostDeclaration(list)
			// No registry object exists: the declared-resource admission must
			// refuse before it can attempt an edit or choose default card:0.
			err := declareHost(nil, nil, wire.DeclarationList{}, settings, nil, "models host", &bytes.Buffer{}, false, "")
			if err == nil || !strings.Contains(err.Error(), "--resource") {
				t.Fatalf("%s %q silently defaulted: %v", name, value, err)
			}
		}
	}
}

// A registry that changed between the read and the first write answers
// conflict before anything was withdrawn; declareHost says so as a
// hostConflict, which the command answers by reading again once. A
// refused restore names the withdrawn declaration's serve line.
func TestModelsHostConflictBeforeAnyWriteIsRetryable(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	w := newWaiting(30 * time.Second)
	defer w.stop()
	call, done := w.call()
	registry, err := fixtureMachine(t, options.endpoint).ResolveRegistry(call, client.Requirements{})
	done()
	if err != nil {
		t.Fatal(err)
	}
	call, done = w.call()
	stale, err := registry.WithContext(call).Declarations()
	done()
	if err != nil {
		t.Fatal(err)
	}
	program := recordingModelHost(t, t.TempDir())
	other := wire.Declaration{Name: "other-provider", Program: identity.CanonicalProgramPath(program), Arguments: []string{"serve"},
		Endpoint: "other-provider", Transport: wire.DeclarationTransportNative, Contracts: []string{inference.ImageContract},
		Resources: []string{"profile:image"}, Models: []string{"image:other"}, Activation: wire.ActivationAttach, Role: wire.DeclarationRoleProvider}
	call, done = w.call()
	change, err := registry.WithContext(call).Declare(stale.Revision, other)
	done()
	if err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("another declaration %+v %v", change, err)
	}
	settings := hostSettings{program: program, endpoint: "modelhost", resource: "leases", engine: program}
	err = declareHost(w, pinnedModelHostEditor(t, w, options), stale, settings, []hostedModel{{Name: "m", Store: "hf", Object: "m"}}, "models host", &bytes.Buffer{}, false, "serving")
	var conflict *hostConflict
	if !errors.As(err, &conflict) {
		t.Fatalf("a write at a stale revision: %v", err)
	}

}

type modelHostRegistryOwnerFixture struct {
	registry *runtimeRegistry
	caller   inference.Subject
}

func (r modelHostRegistryOwnerFixture) Declare(ctx context.Context, expected string, d wire.Declaration) (wire.DeclarationChange, error) {
	return r.registry.Declare(ctx, r.caller, expected, d), nil
}
func (r modelHostRegistryOwnerFixture) DeclarePinned(ctx context.Context, expected string, d wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	return r.registry.DeclarePinned(ctx, r.caller, expected, d), nil
}
func (r modelHostRegistryOwnerFixture) ReplacePinned(ctx context.Context, expected string, d wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	return r.registry.ReplacePinned(ctx, r.caller, expected, d), nil
}

func pinnedModelHostEditor(t *testing.T, w *waiting, options runtimeFlags) modelHostRegistryEditor {
	t.Helper()
	call, done := w.call()
	defer done()
	r, err := fixtureMachine(t, options.endpoint).ResolveRegistryV2(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	return registryV2Editor{r}
}

func (r modelHostRegistryOwnerFixture) Withdraw(ctx context.Context, expected, name string) (wire.DeclarationChange, error) {
	return r.registry.Withdraw(ctx, r.caller, expected, name), nil
}

func TestEngineLife1676WithdrawConflictKeepsThePriorDeclaration(t *testing.T) {
	registry, caller := registryObserverFixture(t)
	editor := modelHostRegistryOwnerFixture{registry, caller}
	ctx := context.Background()
	w := newWaiting(30 * time.Second)
	defer w.stop()
	initial := registry.Declarations(ctx, caller)
	prior := wire.Declaration{Name: modelHostName, Program: identity.CanonicalProgramPath(filepath.Join(t.TempDir(), "modelhostd.exe")), Arguments: []string{"serve"},
		Endpoint: "fixture-modelhost", Transport: wire.DeclarationTransportNative, Contracts: []string{inference.Contract},
		Resources: []string{"profile:chat"}, Models: []string{"tiny"}, Activation: wire.ActivationAttach, Role: wire.DeclarationRoleProvider}
	added, err := editor.Declare(ctx, initial.Revision, prior)
	if err != nil || added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("prior declaration: %+v %v", added, err)
	}
	stale := registry.Declarations(ctx, caller)
	other := prior
	other.Name = "other-provider"
	other.Endpoint = "fixture-other"
	other.Program = identity.CanonicalProgramPath(filepath.Join(t.TempDir(), "other.exe"))
	changed, err := editor.Declare(ctx, stale.Revision, other)
	if err != nil || changed.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("competing declaration: %+v %v", changed, err)
	}
	next := prior
	next.Arguments = []string{"serve", "--model", "changed=store/object"}
	_, _, err = (declarationStep{name: modelHostName, who: "model host", existing: &prior, next: &next}).apply(w, editor, stale.Revision, "models host", true)
	var conflict *hostConflict
	if !errors.As(err, &conflict) {
		t.Fatalf("withdraw at stale revision: %v", err)
	}
	current := registry.Declarations(ctx, caller)
	if current.Revision != changed.Revision || !sameHostDeclaration(existingDeclaration(current, modelHostName), prior) {
		t.Fatalf("conflict changed prior declaration: %+v", current)
	}
}
