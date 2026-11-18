//go:build windows

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	"golang.org/x/sys/windows"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/snapshot"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// A recipe the runtime writes into the record of a running llama.cpp
// package provider, as a held offer's recipe is written once its download
// ends, serves its model in a chat with no restart of the runtime. A
// successor provider process serves the new record; the old process
// finishes the chat that was open during the write whole, and then ends,
// leaving the successor alone.
func TestARecipeWrittenIntoARunningPackageAnswers(t *testing.T) {
	tools, pkg := installLlamaPackage(t, packageWords)
	endpoint := servePackageTurn(t, tools, pkg)
	before := providerProcesses(t, filepath.Base(pkg.program))
	if len(before) != 1 {
		t.Fatalf("provider processes before the recipe: %v, want one", before)
	}
	old := before[0]
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, old)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(process)

	// A chat on the served model is open while the recipe is written: the
	// stand-in engine sends the answer's first word and holds the rest until
	// this test lets it finish. The recipe is written once that first word
	// reached the caller,
	// so the answer has begun on the old process.
	chat, err := client.New(endpoint).ResolveInferenceChat(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	open := make(chan inferenceclient.Reply, 1)
	finish := filepath.Join(t.TempDir(), "finish")
	begun := make(chan struct{})
	go func() {
		first := true
		request := inferenceclient.Request{Model: pkg.model, Options: &inferenceclient.Options{MaxOutput: 16},
			Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Say hi. FAKE_CHAT_HOLD_UNTIL:" + finish + "; FAKE_CHAT_BEGIN_FIRST"}}}}}
		text, reply, err := chat1Turn(t.Context(), chat, func(inferenceclient.Part) {
			if first {
				first = false
				close(begun)
			}
		}, request)
		if err != nil {
			t.Errorf("the open chat: %v", err)
		}
		reply.Message = inferenceclient.Message{Role: inferenceclient.RoleAssistant, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: text}}}
		open <- reply
	}()
	select {
	case <-begun:
	case reply := <-open:
		t.Fatalf("the open chat ended before its answer began: %s %s %q", reply.Outcome, reply.Reason, replyText(reply))
	}

	const held = "fixture-held:2b"
	object := landHeldFile(t, pkg, "fixture-held.gguf")
	editPackageRecord(t, endpoint, pkg, func(facet *registration.ProviderFacet) {
		facet.Models = append(slices.Clone(facet.Models), registration.ScopedModel{Modality: "chat", Model: held})
		facet.Recipes = append(slices.Clone(facet.Recipes), heldRecipe(facet, held, pkg.store, object))
	})
	select {
	case reply := <-open:
		t.Fatalf("the open chat ended before the recipe was written: %s %s %q", reply.Outcome, reply.Reason, replyText(reply))
	default:
	}

	packageAnswers(t, endpoint, held)
	during := providerProcesses(t, filepath.Base(pkg.program))
	t.Logf("provider processes before the recipe %v, while the open chat runs %v", before, during)
	if !slices.Contains(during, old) || len(during) != 2 {
		t.Fatalf("while the open chat runs: %v, want the old process %d and one successor", during, old)
	}
	successor := during[0]
	if successor == old {
		successor = during[1]
	}
	// The successor answered while the open chat still ran on the old
	// process.
	select {
	case reply := <-open:
		t.Fatalf("the open chat ended before the successor answered: %s %s %q", reply.Outcome, reply.Reason, replyText(reply))
	default:
	}
	if err := os.WriteFile(finish, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	select {
	case reply := <-open:
		if reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) != "hosted by "+pkg.model {
			t.Errorf("the chat open during the write read %s %s, text %q", reply.Outcome, reply.Reason, replyText(reply))
		}
	case <-t.Context().Done():
		t.Fatal("the open chat did not end")
	}

	// The old process ends once its chat is done.
	wait := uint32(windows.INFINITE)
	if deadline, ok := t.Deadline(); ok {
		wait = uint32(max(time.Until(deadline).Milliseconds(), 0))
	}
	if event, err := windows.WaitForSingleObject(process, wait); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("the old provider process %d did not end: event %d, %v", old, event, err)
	}
	if after := providerProcesses(t, filepath.Base(pkg.program)); !slices.Equal(after, []uint32{successor}) {
		t.Errorf("provider processes after the open chat: %v, want only the successor %d", after, successor)
	}
	var logs, diagnostics strings.Builder
	//unchecked: the log lines only explain the result
	_ = logsCommand([]string{"--endpoint", endpoint, "--timeout", "20s"}, &logs, &diagnostics)
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(strings.ToLower(line), "modelhost") {
			t.Log(line)
		}
	}
}

// providerProcesses are the process ids of this test's child processes
// whose image is named image.
func providerProcesses(t *testing.T, image string) []uint32 {
	t.Helper()
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snapshot)
	var out []uint32
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ParentProcessID == uint32(os.Getpid()) && strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), image) {
			out = append(out, entry.ProcessID)
		}
	}
	slices.Sort(out)
	return out
}

// landHeldFile writes a downloaded model file named name into the store the
// package's provider reads and returns its object.
func landHeldFile(t *testing.T, pkg llamaPackage, name string) string {
	t.Helper()
	models := filepath.Join(pkg.scratch, "models")
	if err := os.WriteFile(filepath.Join(models, name), append([]byte("GGUF"), []byte(name)...), 0o600); err != nil {
		t.Fatal(err)
	}
	isolated := func(string) string { return "" }
	stores := source.Config{ExtraRoots: []source.ExtraRoot{{Store: "fixture-models", Path: models}}}
	taken := snapshot.Take(source.Env{GOOS: "windows", Home: pkg.scratch, Getenv: isolated, Config: stores}, snapshot.Adapters())
	for _, m := range taken.Page.Manifests {
		for _, e := range m.Manifest.Entries {
			if e.Locator == name {
				return m.Manifest.ID
			}
		}
	}
	t.Fatalf("the store publishes no manifest of %s: %+v", name, taken.Page.Manifests)
	return ""
}

// heldRecipe is a held offer's recipe of model with one weights file.
func heldRecipe(facet *registration.ProviderFacet, model, store, object string) registration.ModelRecipe {
	return registration.ModelRecipe{Model: model, Engine: facet.Engines[0].ID, Modalities: []string{"chat"},
		Objects: []registration.RecipeObject{{Role: "weights", Store: store, Object: object}}}
}

// editPackageRecord writes edit of the package's provider facet into its
// record through the typed registry, as the reconcile pass writes it.
func editPackageRecord(t *testing.T, endpoint string, pkg llamaPackage, edit func(*registration.ProviderFacet)) {
	t.Helper()
	call := t.Context()
	registry, err := client.New(endpoint).ResolveRegistryV3(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	records, err := readAllRegistrations(call, registryV3Editor{registry})
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(records, func(r registration.Registration) bool {
		return identity.SamePathName(r.Spec.Program, pkg.program) && len(r.Spec.Providers) == 1
	})
	if at < 0 {
		t.Fatalf("no registration of %s", pkg.program)
	}
	spec := records[at].Spec
	if len(spec.Providers[0].Engines) == 0 {
		t.Fatalf("the package's facet names no engine: %+v", spec.Providers[0])
	}
	edit(&spec.Providers[0])
	if change, err := (registryV3Editor{registry}).Replace(call, records[at].Revision, spec); err != nil || change.Outcome != registration.OutcomeApplied {
		t.Fatalf("writing the record: %+v %v", change, err)
	}
}

// A model the record already names gets its recipe once its download ends:
// the recipe alone changes. The running provider serves it at the next
// chat, and two recipes written in one pass start one successor.
func TestARecipeAloneReachesTheRunningPackage(t *testing.T) {
	tools, pkg := installLlamaPackage(t, packageWords)
	endpoint := servePackageTurn(t, tools, pkg)
	const first, second = "fixture-held:2b", "fixture-held:3b"
	editPackageRecord(t, endpoint, pkg, func(facet *registration.ProviderFacet) {
		facet.Models = append(slices.Clone(facet.Models), registration.ScopedModel{Modality: "chat", Model: first}, registration.ScopedModel{Modality: "chat", Model: second})
	})
	packageAnswers(t, endpoint, pkg.model)
	before := providerProcesses(t, filepath.Base(pkg.program))

	one, two := landHeldFile(t, pkg, "fixture-held.gguf"), landHeldFile(t, pkg, "fixture-held-3b.gguf")
	editPackageRecord(t, endpoint, pkg, func(facet *registration.ProviderFacet) {
		facet.Recipes = append(slices.Clone(facet.Recipes), heldRecipe(facet, first, pkg.store, one), heldRecipe(facet, second, pkg.store, two))
	})
	packageAnswers(t, endpoint, first)
	packageAnswers(t, endpoint, second)
	after := providerProcesses(t, filepath.Base(pkg.program))
	if len(after) != 1 || slices.Equal(before, after) {
		t.Errorf("provider processes before the recipes %v, after %v: want one successor", before, after)
	}
}
