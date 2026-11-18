package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	mcpfixture "github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/fixture"
)

// longChatHost is a stand-in local engine that hashes the message text of
// every chat request it receives and notes when its first body byte arrived.
// It runs in the separately launched fixture engine process, which owns the
// listener the runtime verifies; /fixture/received hands the records over.
type longChatHost struct {
	*httptest.Server
	mu       sync.Mutex
	received []longChatReceived
}

type longChatReceived struct {
	FirstByte int64 `json:"firstByte"`
	// BodyEnd is when the last body byte arrived, Parsed when the stand-in
	// finished reading the messages, Answered when its first answer byte
	// left. Parsing is the stand-in's own work and says nothing of an engine.
	BodyEnd  int64  `json:"bodyEnd"`
	Parsed   int64  `json:"parsed"`
	Answered int64  `json:"answered"`
	Bytes    int    `json:"bytes"`
	Messages int    `json:"messages"`
	Hash     string `json:"hash"`
	// Images is the sha256 of each image part's bytes, in order.
	Images []string `json:"images,omitempty"`
	// Tools is the sha256 of the tools' descriptions, joined.
	Tools string `json:"tools,omitempty"`
}

func newLongChatHost(t *testing.T) *longChatHost {
	t.Helper()
	h := &longChatHost{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v0/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"data":[{"id":"fixture-chat:1b","type":"llm","state":"not-loaded"}]}`))
	})
	mux.HandleFunc("/fixture/received", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(h.take())
	})
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"models":[{"name":"fixture-chat:1b"}]}`))
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"models":[]}`)) })
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"data":[{"id":"fixture-chat:1b"}]}`))
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		reader := bufio.NewReaderSize(r.Body, 64<<10)
		var got longChatReceived
		if _, err := reader.Peek(1); err == nil {
			got.FirstByte = time.Now().UnixMilli()
		}
		body, _ := io.ReadAll(reader)
		got.BodyEnd = time.Now().UnixMilli()
		got.Bytes = len(body)
		var request struct {
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Description string `json:"description"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(body, &request); err == nil {
			texts := make([]string, 0, len(request.Messages))
			for _, message := range request.Messages {
				var text string
				if json.Unmarshal(message.Content, &text) != nil {
					var parts []struct {
						Text     string `json:"text"`
						ImageURL struct {
							URL string `json:"url"`
						} `json:"image_url"`
					}
					json.Unmarshal(message.Content, &parts)
					for _, part := range parts {
						text += part.Text
						if _, data, ok := strings.Cut(part.ImageURL.URL, ";base64,"); ok {
							raw, _ := base64.StdEncoding.DecodeString(data)
							sum := sha256.Sum256(raw)
							got.Images = append(got.Images, hex.EncodeToString(sum[:]))
						}
					}
				}
				texts = append(texts, text)
			}
			sum := sha256.Sum256([]byte(strings.Join(texts, "\x00")))
			got.Hash, got.Messages = hex.EncodeToString(sum[:]), len(texts)
			if len(request.Tools) > 0 {
				tools := sha256.New()
				for _, tool := range request.Tools {
					tools.Write([]byte(tool.Function.Description))
				}
				got.Tools = hex.EncodeToString(tools.Sum(nil))
			}
		}
		got.Parsed = time.Now().UnixMilli()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		got.Answered = time.Now().UnixMilli()
		h.mu.Lock()
		h.received = append(h.received, got)
		h.mu.Unlock()
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":6,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n")
	})
	h.Server = httptest.NewServer(mux)
	t.Cleanup(h.Close)
	return h
}

func (h *longChatHost) take() []longChatReceived {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.received
	h.received = nil
	return out
}

// takeLongChatReceived reads and clears what the engine process received.
func takeLongChatReceived(t *testing.T, base string) []longChatReceived {
	t.Helper()
	response, err := http.Get(base + "/fixture/received")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var out []longChatReceived
	if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// heapPeak samples this process's heap in use while run runs and returns the
// peak above the heap at the start.
func heapPeak(run func()) uint64 {
	var stats runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&stats)
	base, peak := stats.HeapInuse, stats.HeapInuse
	done := make(chan struct{})
	sampled := make(chan uint64)
	go func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		high := peak
		// runtime/metrics reads the heap without stopping the world, so the
		// sampling does not slow the turn it measures.
		sample := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/heap/unused:bytes"}}
		for {
			metrics.Read(sample)
			if inuse := sample[0].Value.Uint64() + sample[1].Value.Uint64(); inuse > high {
				high = inuse
			}
			select {
			case <-done:
				sampled <- high
				return
			case <-ticker.C:
			}
		}
	}()
	run()
	close(done)
	if high := <-sampled; high > base {
		return high - base
	}
	return 0
}

type longChatTurn struct {
	Mode         string `json:"mode"`
	Phase        string `json:"phase"`
	MiB          int    `json:"mib"`
	StartedAt    int64  `json:"startedAt"`
	CPUMs        int64  `json:"cpuMs"`
	RSSBeforeMiB int64  `json:"rssBeforeMiB"`
	PeakRSSMiB   int64  `json:"peakRssMiB"`
	Appended     int64  `json:"appended"`
	Hash         string `json:"hash"`
	// Digest is the SHA-256 of every message's text joined with nothing
	// between, as the stand-in llama-server answers it; Answer is the text
	// the turn received.
	Digest   string            `json:"digest"`
	Answer   string            `json:"answer"`
	Messages int               `json:"messages"`
	Calls    map[string]string `json:"calls"`
	Marks    map[string]int64  `json:"marks"`
}

// runOpenCodeLongChat runs the OpenCode provider's own modules under Node
// against the runtime at endpoint and returns the turns it reports.
func runOpenCodeLongChat(t *testing.T, endpoint, mode string, mib int, extra ...map[string]any) []longChatTurn {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	provider := stageOpenCodeProvider(t)
	modules := os.Getenv("OA_AI_SDK_PROVIDER_MODULES")
	if modules == "" {
		sources, err := findOpenCodeProviderSources("..")
		if err != nil {
			t.Fatal(err)
		}
		modules = filepath.Join(sources.provider, "node_modules")
	}
	mcpfixture.CopyTree(t, filepath.Join(modules, "jsonc-parser"), filepath.Join(filepath.Dir(provider), "node_modules", "jsonc-parser"))
	fixture, err := json.Marshal(map[string]any{"endpoint": endpoint, "server": map[string]any{"principalKind": 1, "principal": account.Uid,
		"program": identity.NormalizeSubjectProgram(self)}, "config": filepath.Join(t.TempDir(), "opencode.json"), "mode": mode,
		"model": "fixture-chat:1b", "mib": mib})
	if err == nil && len(extra) > 0 {
		var merged map[string]any
		if err = json.Unmarshal(fixture, &merged); err == nil {
			maps.Copy(merged, extra[0])
			fixture, err = json.Marshal(merged)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	command := longChatCommand(t, func(name string, args ...string) *exec.Cmd { return exec.CommandContext(ctx, name, args...) },
		filepath.Join(filepath.Dir(provider), "test", "chat3.test.mjs"), "^native runtime composition uses the actual OpenCode adapter$")
	command.Env = append(command.Env, "OA_CHAT3_NATIVE_COMPOSITION="+string(fixture), "ABSTRACTION_RUNTIME_ENDPOINT="+endpoint)
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("OpenCode provider %s: %v\n%s", mode, err, out)
	}
	var turns []longChatTurn
	for _, line := range strings.Split(string(out), "\n") {
		at := strings.Index(line, "OA_LONG_CHAT ")
		if at < 0 {
			continue
		}
		var turn longChatTurn
		if err := json.Unmarshal([]byte(strings.TrimSpace(line[at+len("OA_LONG_CHAT "):])), &turn); err != nil {
			t.Fatal(err)
		}
		turns = append(turns, turn)
	}
	if len(turns) == 0 {
		t.Fatalf("OpenCode provider %s reported no turn:\n%s", mode, out)
	}
	return turns
}

// TestOpenCodeLongChatThroughStoredText sends one long OpenCode chat through
// the runtime's real start, its text store and its stored-list reading to a
// stand-in host, twice, and reports what each turn cost.
func TestOpenCodeLongChatThroughStoredText(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("the long-chat proof needs native Program proof, which this platform's transport does not give")
	}
	requireIPCAddon(t)
	if runtime.GOOS == "windows" && os.Getenv("OA_AI_SDK_PROVIDER_MODULES") == "" {
		t.Fatal("the long-chat proof runs the OpenCode provider's locked modules: py -3.12 scripts/serve_node_environment.py --run installs them, and the gate names them in OA_AI_SDK_PROVIDER_MODULES")
	}
	mib := 24
	if value := os.Getenv("OA_LONG_CHAT_MIB"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 2 {
			t.Fatalf("OA_LONG_CHAT_MIB %q", value)
		}
		mib = parsed
	}
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("the long-chat proof needs loopback Program proof for the verified local engine")
	}
	// The stand-in engine is a separately launched process the runtime
	// verifies as a local product, as it verifies an installed engine.
	engine := startGatewayEngineWith(t, "OA_GATEWAY_ENGINE_LONG_CHAT=1")
	options := startGatewayFixture(t, engine.home)
	gatewayProductReady(t, options, engine)
	node := longChatNode(t)
	setCompleteRule(t, options.endpoint, identity.NormalizeSubjectProgram(node), "lmstudio", true)

	// OA_LONG_CHAT_PROFILE names a folder that receives the runtime's block,
	// mutex and CPU profiles over the stored path's turns.
	profiles := os.Getenv("OA_LONG_CHAT_PROFILE")
	const mode = "long-chat"
	var turns []longChatTurn
	stop := profileRuntime(t, profiles, mode)
	runtimePeak := heapPeak(func() { turns = runOpenCodeLongChat(t, options.endpoint, mode, mib) })
	stop()
	received := takeLongChatReceived(t, engine.base)
	if len(turns) != 2 || len(received) != len(turns) {
		t.Fatalf("%s: host received %d requests for %d turns, want two", mode, len(received), len(turns))
	}
	for index, turn := range turns {
		got := received[index]
		if got.Hash != turn.Hash || got.Messages != turn.Messages {
			t.Fatalf("%s %s: host received %d messages hashing %s, OpenCode sent %d hashing %s", mode, turn.Phase, got.Messages, got.Hash, turn.Messages, turn.Hash)
		}
		since := func(at int64) int64 { return time.UnixMilli(at).Sub(time.UnixMilli(turn.StartedAt)).Milliseconds() }
		t.Logf("%s %s: %d MiB, %d messages; provider CPU %d ms, provider peak RSS %d MiB (%d before); runtime heap peak %d MiB above start; host first byte after %d ms, body end %d ms, stand-in parsed %d ms, first answer byte %d ms; host body %d bytes; appended %d bytes; storage calls %v; plugin marks ms %v",
			mode, turn.Phase, turn.MiB, turn.Messages, turn.CPUMs, turn.PeakRSSMiB, turn.RSSBeforeMiB, runtimePeak>>20, since(got.FirstByte), since(got.BodyEnd), since(got.Parsed), since(got.Answered), got.Bytes, turn.Appended, turn.Calls, turn.Marks)
		if turn.Phase == "second" && turn.Appended > 2<<20 {
			t.Fatalf("the second turn uploaded %d bytes; only its newest list may travel", turn.Appended)
		}
	}
}

// profileRuntime records this process's CPU, block and mutex profiles into
// dir until the returned stop runs; with no dir it records nothing.
func profileRuntime(t *testing.T, dir, mode string) func() {
	if dir == "" {
		return func() {}
	}
	runtime.SetBlockProfileRate(1)
	runtime.SetMutexProfileFraction(1)
	cpu, err := os.Create(filepath.Join(dir, mode+"-cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(cpu); err != nil {
		t.Fatal(err)
	}
	return func() {
		pprof.StopCPUProfile()
		cpu.Close()
		for _, name := range []string{"block", "mutex"} {
			f, err := os.Create(filepath.Join(dir, mode+"-"+name+".pprof"))
			if err != nil {
				t.Fatal(err)
			}
			pprof.Lookup(name).WriteTo(f, 0)
			f.Close()
		}
		runtime.SetBlockProfileRate(0)
		runtime.SetMutexProfileFraction(0)
	}
}
