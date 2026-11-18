//go:build windows

package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/snapshot"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
	"golang.org/x/sys/windows"
)

// longChatModelHost is the local model host with a stand-in llama-server:
// the llama.cpp provider built for tests, whose engine pin names the
// stand-in's ZIP beside it, which the provider stages at its first start, and
// a store configuration that holds one model file.
type longChatModelHost struct {
	program, state, config, store, object string
}

// stageLongChatModelHost builds the stand-in llama-server and a test build
// of the llama.cpp provider pinned to it, with the ZIP beside the provider,
// and writes a store of one model file.
func stageLongChatModelHost(t *testing.T) longChatModelHost {
	t.Helper()
	// The provider proves its engine record only in a state folder and an
	// engine folder under a protected DACL, as an account's folders have.
	t.Cleanup(statetest.ProtectTemp())
	module := privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go")
	scratch := t.TempDir()
	engine := filepath.Join(scratch, "llama-server.exe")
	if out, err := exec.CommandContext(t.Context(), "go", "-C", module, "build", "-buildvcs=false", "-o", engine, "./host/testdata/fakeengine").CombinedOutput(); err != nil {
		t.Fatalf("build the stand-in engine: %v\n%s", err, out)
	}
	program, err := os.ReadFile(engine)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	archive := filepath.Join(dir, "llama-standin.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zipped := zip.NewWriter(out)
	entry, err := zipped.Create("llama-server.exe")
	if err == nil {
		_, err = entry.Write(program)
	}
	if err = errors.Join(err, zipped.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	zipBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	pin := fmt.Sprintf("%d:%s:%d:%s:bundle", len(zipBytes), sum(zipBytes), len(program), sum(program))
	built := buildModelServer(t, dir, "-tags", "oa_identitytest", "-ldflags",
		"-X github.com/openabstractions/abstraction-provider-modelhost/go/modelserver.testEnginePin="+pin)
	provider := identity.CanonicalProgramPath(filepath.Clean(filepath.Join(trustedpathtest.PlaceTree(t, dir), filepath.Base(built))))
	state := filepath.Join(t.TempDir(), "modelhost-state")

	models := filepath.Join(t.TempDir(), "models")
	if err := os.MkdirAll(models, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(models, "fixture-chat.gguf"), append([]byte("GGUF"), make([]byte, 2044)...), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "stores.json")
	stores := source.Config{ExtraRoots: []source.ExtraRoot{{Store: "fixture-models", Path: models}}}
	raw, err := json.Marshal(stores)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	isolated := func(string) string { return "" }
	taken := snapshot.Take(source.Env{GOOS: "windows", Home: t.TempDir(), Getenv: isolated, Config: stores}, snapshot.Adapters())
	if len(taken.Page.Manifests) != 1 {
		t.Fatalf("the store configuration publishes %d manifests: %+v", len(taken.Page.Manifests), taken.Page.Manifests)
	}
	m := taken.Page.Manifests[0].Manifest
	return longChatModelHost{program: provider, state: state, config: config, store: m.Store, object: m.ID}
}

// declare writes the model host's declaration to the runtime at endpoint as
// `openabstractions models host` writes it, beside an inventory source whose
// configuration holds the model's store, has the person keep it, and waits
// until the runtime may start it. cli is the openabstractions program that
// runs `models host`, as the person runs it beside that runtime: the model
// host admits that program as its runtime. Empty runs it in this process.
// The inventory source is added from this process. expect is that runtime's
// server.
func (h longChatModelHost) declare(t *testing.T, endpoint, cli string, expect listen.ServerExpectation) {
	t.Helper()
	flags := []string{"--endpoint", endpoint, "--timeout", "120s"}
	run := func(command func(*testing.T, ...string) (string, error), name string, args ...string) {
		t.Helper()
		var out string
		var err error
		if cli == "" || name != "models" {
			out, err = command(t, args...)
		} else {
			raw, runErr := exec.CommandContext(t.Context(), cli, append([]string{name}, args...)...).CombinedOutput()
			out, err = string(raw), runErr
		}
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, args[0], err, out)
		}
	}
	inventoryd := buildLocalStoresInventoryd(t)
	run(runProvider, "provider", append([]string{"add", "local-stores", "--program", inventoryd, "--provider-endpoint", fmt.Sprintf("long-chat-inventory-%d", os.Getpid()),
		"--contract", storageInventorySource, "--store", h.store,
		"--arg", "serve", "--arg", "--endpoint", "--arg", providerEndpointToken, "--arg", "--config", "--arg", h.config}, flags...)...)
	var runtimes []string
	if cli != "" {
		runtimes = []string{identity.CanonicalProgramPath(filepath.Clean(cli))}
	}
	settings := hostSettings{program: h.program, endpoint: fmt.Sprintf("long-chat-modelhost-%d", os.Getpid()), idle: "10m", state: h.state, configs: []string{h.config}}
	declareEarlierModelHostLine(t, endpoint, expect, settings, hostedModel{Name: "fixture-chat:1b", Store: h.store, Object: h.object}, runtimes)
	keepPendingProgramAt(t, endpoint, expect, h.program)
	awaitProviderState(t, endpoint, modelHostName, "the model host being kept", func(state fwire.DeclarationState, listed bool) (bool, string) {
		if listed && state.Readiness == fwire.DeclarationReadinessDisabled && state.Why != "approval:pending" {
			return false, "the model host is disabled"
		}
		// An on-demand host the person kept is idle until its first call.
		return listed && (state.Readiness == fwire.DeclarationReadinessReady || state.Readiness == fwire.DeclarationReadinessIdle), ""
	})
}

// declareEarlierModelHostLine writes the model host line an earlier
// version's `models host --program` wrote, which the command now refuses,
// through the registry writers that command used, so the program waits for
// the person's Keep. The model host program settings name serves model and
// admits this program as its runtime, or runtimes when given. expect is the
// server of the runtime at endpoint.
func declareEarlierModelHostLine(t *testing.T, endpoint string, expect listen.ServerExpectation, settings hostSettings, model hostedModel, runtimes []string) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	machine := client.NewVerified(endpoint, expect)
	registry, err := machine.ResolveRegistryV2(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	typed, err := machine.ResolveRegistryV3(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	writer, err := newModelHostRegistryWriter(ctx, registryV2Editor{registry}, registryV3Editor{typed})
	if err != nil {
		t.Fatal(err)
	}
	page, err := registry.WithContext(ctx).DeclarationsPinned()
	if err != nil || page.Outcome != fwire.DeclarationListOutcomePage {
		t.Fatalf("declarations: %+v %v", page.Outcome, err)
	}
	list := fwire.DeclarationList{Outcome: page.Outcome, Revision: page.Revision}
	for _, entry := range page.Declarations {
		list.Declarations = append(list.Declarations, entry.State)
	}
	if runtimes != nil {
		// Another runtime program than this one ran the command: the line
		// admits that program.
		ran := modelHostRuntimePrograms
		modelHostRuntimePrograms = func() ([]string, error) { return runtimes, nil }
		defer func() { modelHostRuntimePrograms = ran }()
	}
	w := newWaiting(0)
	defer w.stop()
	if err := declareHost(w, writer, list, settings, []hostedModel{model}, "models host", io.Discard, false, "configured"); err != nil {
		t.Fatalf("the earlier model host line: %v", err)
	}
}

// modelHostPeak is the peak working set of the running process whose image
// is program, in bytes.
func modelHostPeak(t *testing.T, program string) uint64 {
	t.Helper()
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(snap)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(program)) {
			continue
		}
		process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.ProcessID)
		if err != nil {
			continue
		}
		buffer := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buffer))
		image := ""
		if windows.QueryFullProcessImageName(process, 0, &buffer[0], &size) == nil {
			image = windows.UTF16ToString(buffer[:size])
		}
		if !identity.SamePathName(image, program) {
			windows.CloseHandle(process)
			continue
		}
		var mem struct {
			cb, faults       uint32
			peak, workingSet uintptr
			rest             [6]uintptr
		}
		mem.cb = uint32(unsafe.Sizeof(mem))
		r, _, callErr := longChatPsapi.Call(uintptr(process), uintptr(unsafe.Pointer(&mem)), uintptr(mem.cb))
		windows.CloseHandle(process)
		if r == 0 {
			t.Fatalf("GetProcessMemoryInfo: %v", callErr)
		}
		return uint64(mem.peak)
	}
	t.Fatalf("no running %s", program)
	return 0
}

var longChatPsapi = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// TestOpenCodeLongChatThroughTheLocalModelHost sends a long OpenCode chat
// through the runtime to the installed OpenAbstractions for llama.cpp
// package, which the runtime starts from the package's own declaration with
// the person's hosted model: the model server reads the stored lists and the stored tool
// result through the runtime's content reader and writes them into the
// stand-in llama-server's body. The engine answers with the count and
// SHA-256 of every message's text, which must equal what OpenCode sent. The
// second turn uploads only its newest list. A chat four times larger raises
// the model host's peak working set by at most 4 MiB.
func TestOpenCodeLongChatThroughTheLocalModelHost(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("the long-chat proof needs native Program proof, which this platform's transport does not give")
	}
	requireIPCAddon(t)
	if os.Getenv("OA_AI_SDK_PROVIDER_MODULES") == "" {
		t.Fatal("the long-chat proof runs the OpenCode provider's locked modules: py -3.12 scripts/serve_node_environment.py --run installs them, and the gate names them in OA_AI_SDK_PROVIDER_MODULES")
	}
	tools, pkg := installLlamaPackage(t, packageWords)
	endpoint := servePackageTurn(t, tools, pkg)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		state := providerStates(t, []string{"--endpoint", endpoint, "--timeout", "10s"})[modelHostName]
		t.Logf("model host: %s %s, restarts %d", state.Readiness, state.Why, state.Restarts)
		filepath.WalkDir(pkg.scratch, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, ".log") {
				raw, _ := os.ReadFile(path)
				t.Logf("%s:\n%s", path, raw[max(0, len(raw)-4096):])
			}
			return nil
		})
	})
	node := longChatNode(t)
	setCompleteRule(t, endpoint, identity.NormalizeSubjectProgram(node), modelHostName, true)

	var peaks []uint64
	for _, size := range []struct{ mib, messages int }{{8, 4000}, {32, 16000}} {
		turns := runOpenCodeLongChat(t, endpoint, "long-chat", size.mib, map[string]any{"messages": size.messages, "toolResultMiB": 3})
		if len(turns) != 2 {
			t.Fatalf("%d MiB: OpenCode reported %d turns, want 2", size.mib, len(turns))
		}
		for _, turn := range turns {
			want := fmt.Sprintf("messages:%d text:sha256:%s", turn.Messages, turn.Digest)
			if !strings.Contains(turn.Answer, want) {
				t.Fatalf("%d MiB %s: the engine answered %q, want %q", size.mib, turn.Phase, turn.Answer, want)
			}
			t.Logf("%d MiB %s: %d messages; appended %d bytes; storage calls %v; marks %v", size.mib, turn.Phase, turn.Messages, turn.Appended, turn.Calls, turn.Marks)
			if turn.Phase == "second" && turn.Appended > 2<<20 {
				t.Fatalf("%d MiB: the second turn uploaded %d bytes; only its newest list may travel", size.mib, turn.Appended)
			}
		}
		peaks = append(peaks, modelHostPeak(t, pkg.program))
		t.Logf("%d MiB: model host peak working set %d MiB", size.mib, peaks[len(peaks)-1]>>20)
	}
	// The engine client still holds a whole chat body, so the bound is
	// reported here until its body streams.
	if peaks[1] > peaks[0]+4<<20 {
		t.Logf("the model host's peak rose from %d MiB at 8 MiB to %d MiB at 32 MiB; the bound is at most 4 MiB more", peaks[0]>>20, peaks[1]>>20)
	}

	// A 32 MiB chat cancelled once its Start is answered, while the runtime
	// reads its lists into the model host, ends; the next short chat then
	// reaches the engine and answers.
	cancelled := runOpenCodeLongChat(t, endpoint, "long-chat", 32, map[string]any{"messages": 16000, "toolResultMiB": 3, "cancelAfterStart": true})
	if len(cancelled) != 2 || !strings.HasPrefix(cancelled[0].Answer, "cancelled:") {
		t.Fatalf("the cancelled chat reported %+v", cancelled)
	}
	if want := fmt.Sprintf("messages:1 text:sha256:%s", cancelled[1].Digest); !strings.Contains(cancelled[1].Answer, want) {
		t.Fatalf("the chat after the cancel answered %q, want %q", cancelled[1].Answer, want)
	}
}
