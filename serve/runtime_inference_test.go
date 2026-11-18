package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	fullwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
	router "github.com/openabstractions/abstraction-router/go"
	mcpfixture "github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/fixture"
)

func TestRemoteInferenceLogDisplayProjection(t *testing.T) {
	rec := inferenceLogRecord(inference.Record{Domain: "remote-key", Claim: "fixture\nclaim", Route: "remote"}, time.Unix(1, 0))
	if rec.Attrs["domain"] != "remote-key" || rec.Attrs["claim"] != "fixture claim" || rec.Attrs["route"] != "remote" {
		t.Fatalf("projection: %+v", rec.Attrs)
	}
}

func TestInferenceTimingLogKeepsClockFactsClaimsAndAbsence(t *testing.T) {
	queue, load, restore, prefill, decode, size, reused, evicted := int64(0), int64(11), int64(5), int64(14), int64(20), int64(4096), int64(40), int64(1)
	enginePrompt, engineDecode := 999.0, 777.0
	r := inference.Record{ChatVersion: 3, Timing: &inference.RequestTiming{QueueMS: &queue, LoadMS: &load, RestoreMS: &restore,
		PrefillMS: &prefill, DecodeMS: &decode, LoadBytes: &size, ReusedTokens: &reused, Load: "loaded", Restore: "hit",
		RestoreCause: "resident", CacheEvictions: &evicted,
		Engine: inference.EngineTiming{PromptMS: &enginePrompt, DecodeMS: &engineDecode}}}
	attrs := inferenceLogRecord(r, time.Unix(1, 0)).Attrs
	for key, want := range map[string]string{"oa.inference.queue_ms": "0", "oa.inference.load_ms": "11", "oa.inference.restore_ms": "5",
		"oa.inference.prefill_ms": "14", "oa.inference.decode_ms": "20", "oa.inference.load_bytes": "4096", "oa.inference.load": "loaded",
		"oa.inference.restore": "hit", "gen_ai.server.time_to_first_token": "0.014", "gen_ai.usage.cache_read.input_tokens": "40",
		"oa.engine.prompt_ms": "999", "oa.engine.decode_ms": "777"} {
		if attrs[key] != want {
			t.Fatalf("%s: %q want %q", key, attrs[key], want)
		}
	}
	if attrs["oa.inference.restore_cause"] != "resident" || attrs["oa.inference.cache_evictions"] != "1" {
		t.Fatal(attrs)
	}
	if _, present := attrs["oa.inference.load_source"]; present {
		t.Fatal("invented source")
	}
	for key := range inferenceLogRecord(inference.Record{}, time.Unix(1, 0)).Attrs {
		if strings.HasPrefix(key, "oa.inference.") || strings.HasPrefix(key, "oa.engine.") {
			t.Fatalf("invented timing %s", key)
		}
	}
}

func TestInferenceTimingLogSeparatesRelayClockAndDelegatedClaims(t *testing.T) {
	queue, relay, remoteQueue, remoteLoad := int64(12), int64(840), int64(4), int64(3100)
	r := inference.Record{ChatVersion: 3, WallMS: 900, Timing: &inference.RequestTiming{QueueMS: &queue, RelayMS: &relay},
		DelegatedTiming: &inference.DelegatedTiming{Timing: iwire.ChatTiming{QueueMs: &remoteQueue, LoadMs: &remoteLoad},
			ServedBy: &iwire.ServedBy{Place: iwire.ServedPlaceRemote, Server: "inner", Machine: "nas"}}}
	attrs := inferenceLogRecord(r, time.Unix(1, 0)).Attrs
	for key, want := range map[string]string{"oa.inference.queue_ms": "12", "oa.inference.relay_ms": "840", "oa.inference.end_to_end_ms": "900",
		"oa.remote.timing": "delegated", "oa.remote.queue_ms": "4", "oa.remote.load_ms": "3100", "oa.remote.machine": "nas", "oa.remote.server": "inner"} {
		if attrs[key] != want {
			t.Fatalf("%s: %q want %q", key, attrs[key], want)
		}
	}
	for _, key := range []string{"oa.inference.load_ms", "oa.inference.prefill_ms", "oa.inference.decode_ms", "oa.engine.prompt_ms"} {
		if _, present := attrs[key]; present {
			t.Fatalf("delegated claim became local fact: %s", key)
		}
	}
}

// serveComfyExecuted is ComfyUI's /ws for one run: it upgrades the request
// and, once the prompt is queued, sends the executed event (executing with
// node null) for that prompt as one unmasked text frame.
func serveComfyExecuted(w http.ResponseWriter, r *http.Request, queued <-chan string) {
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	conn, buffered, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")
	if buffered.Flush() != nil {
		return
	}
	select {
	case prompt := <-queued:
		message, _ := json.Marshal(map[string]any{"type": "executing", "data": map[string]any{"prompt_id": prompt, "node": nil}})
		conn.Write(append([]byte{0x81, byte(len(message))}, message...))
		// The client closes the stream once it has read the run's end.
		conn.Read(make([]byte, 1))
	case <-r.Context().Done():
	}
}

type failingInferenceDiagnosticSink struct {
	writes atomic.Int64
	called chan struct{}
}

func (s *failingInferenceDiagnosticSink) Write(logstore.Record) error {
	s.writes.Add(1)
	select {
	case s.called <- struct{}{}:
	default:
	}
	return errors.New("diagnostic sink refused inference record")
}

// hostedUpstream is a fake OpenAI-compatible provider that lists one model and
// streams "Hello!" to a request carrying the bearer secret, recording the
// Authorization header of every chat request.
type hostedUpstream struct {
	*httptest.Server
	mu               sync.Mutex
	chat             []string
	http11ClosePosts int
	// thought, when set, streams as reasoning_content before the answer,
	// as DeepSeek's wire does.
	thought string
}

type chat3CompositionSink struct{}

func (chat3CompositionSink) Write(logstore.Record) error { return nil }

// The older facade shape intentionally exposes no logical-owner binder.
type legacyChat3Composition struct{ runtime *runtimeInference }

func (l legacyChat3Composition) Serve(ctx context.Context) error  { return l.runtime.Serve(ctx) }
func (l legacyChat3Composition) Close() error                     { return l.runtime.Close() }
func (legacyChat3Composition) ChatV2Available() bool              { return true }
func (legacyChat3Composition) SelectionOperatorV2Available() bool { return true }

type chat3ComposedFixture struct {
	options   runtimeFlags
	rights    *runtimeRights
	asks      *runtimeAsks
	inference *runtimeInference
	facade    *facaderuntime.Host
}

func composeChat3Fixture(t *testing.T, legacy bool, productHome string) *chat3ComposedFixture {
	t.Helper()
	return composeChat3FixtureWithLog(t, legacy, productHome, nil, func(error) {})
}

func composeChat3FixtureWithLog(t *testing.T, legacy bool, productHome string, sink logstore.Sink, report func(error)) *chat3ComposedFixture {
	t.Helper()
	if !statusTransportProvesProgram(t) {
		t.Skip("native Program proof unavailable")
	}
	options, _ := isolatedRuntime(t)
	if productHome != "" {
		useGatewayProductRecord(t, productHome)
	}
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceHostsFile),
		fmt.Sprintf(`{"local":[],"declared":%t}`, productHome != ""))
	rights, err := composeRights(options)
	closeRightsAtCleanup(t, rights)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := composeCredentials(options, rights, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(credentials.close)
	questions, err := composeOpenAsks(t, options, rights, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	inferred, err := composeInference(t.Context(), options, credentials, sink, report)
	if err != nil {
		t.Fatal(err)
	}
	o := facaderuntime.Options{Endpoint: options.endpoint, LogEndpoint: options.logEndpoint, ConfigEndpoint: options.configEndpoint,
		JobEndpoint: options.jobEndpoint, JobRoot: filepath.Join(options.stateDir, "jobs"), JobOwner: rights.owner, Sink: chat3CompositionSink{}}
	o.ConfigStore, o.ConfigUserKey = isolatedConfigStore(options.stateDir)
	o.ConfigWithoutMachine = true
	routerEndpoint, err := runtimeRouterEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	resourceEndpoint, err := resourceTableEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	inferred.configure(&o, routerEndpoint, resourceEndpoint)
	questions.configure(&o)
	questions.useTierFacts(inferred.hosts(), inferred.managedHost(), nil)
	rights.configure(&o, acceptance.ResourceActions)
	if err := rights.install(o.RightsActions, installationRules(o, nil)); err != nil {
		t.Fatal(err)
	}
	if legacy {
		o.Inference = legacyChat3Composition{inferred}
	}
	facade, err := facaderuntime.Listen(o)
	if err != nil {
		inferred.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	hostBindingsReady, err := inferred.providers.adoptHostsBeforeReady(ctx, func(err error) { t.Error(err) })
	if err != nil || hostBindingsReady == nil {
		cancel()
		t.Fatalf("host binding startup: ready signal present=%t, adoption=%v, close=%v", hostBindingsReady != nil, err, facade.Close())
	}
	done := make(chan error, 1)
	go func() { done <- facade.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := facade.Close(); err != nil {
			t.Error(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-testWait(t):
			t.Error("composed facade did not stop")
		}
	})
	if hostBindingsReady != nil {
		eventuallyInTest(t, "checked first-use host binding publication", func() bool {
			select {
			case <-hostBindingsReady:
				return true
			default:
				return false
			}
		})
	}
	return &chat3ComposedFixture{options: options, rights: rights, asks: questions, inference: inferred, facade: facade}
}

func (f *chat3ComposedFixture) chat(t *testing.T, contract string, scope fwire.Scope) (*listen.FrameClient, fwire.ResolveResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resolved, err := resolution.NewUnverifiedClient(f.options.endpoint, time.Second).Resolve(ctx, fwire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{contract}, Scope: scope})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Status != fwire.ResolutionStatusResolved {
		return nil, resolved
	}
	binding, err := resolution.BindLocal(t.Context(), *resolved.Reference, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &binding, resolved
}

func TestChat3ActualRuntimeCompositionBindsBothEndpointsAndKeepsOlderFacadeUnready(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprint(legacy), func(t *testing.T) {
			f := composeChat3Fixture(t, legacy, "")
			binding, resolved := f.chat(t, "abstraction.inference/chat@3", fwire.ScopeLocal)
			// Production composition serves and binds chat@3 for local
			// applications; only an older facade without the binder withholds it.
			_, productionBinder := any(f.inference).(interface{ BindChatV3LogicalOwner(string) error })
			if !productionBinder || !f.inference.host.ApplicationChatV3 {
				t.Fatal("production composition does not enable application chat3")
			}
			if legacy {
				if _, legacyBinder := any(legacyChat3Composition{f.inference}).(interface{ BindChatV3LogicalOwner(string) error }); legacyBinder {
					t.Fatal("older facade shape gained a binder")
				}
				if binding != nil || resolved.Status == fwire.ResolutionStatusResolved {
					t.Fatal("unbound older facade advertised chat3", resolved)
				}
				if old, _ := f.chat(t, "abstraction.inference/chat@2", fwire.ScopeLocal); old == nil {
					t.Fatal("older chat2 disappeared")
				}
				return
			}
			if binding == nil || resolved.Reference.Endpoint != f.inference.endpoint {
				t.Fatal(resolved)
			}
			window, err := iwire.NewChatV3Client(binding.WithDefaults(5*time.Second, 1<<20)).GetHistoryWindow()
			if err != nil || window.Window == nil || window.Window.LogicalOwner != f.facade.JobLogicalOwner() || window.Window.LogicalOwner == "" {
				t.Fatal(window, err)
			}
			// The hosted endpoint serves chat@3 under the same logical owner.
			remote, hosted := f.chat(t, "abstraction.inference/chat@3", fwire.ScopeRemote)
			if remote == nil || hosted.Reference.Endpoint != f.inference.remoteEndpoint {
				t.Fatal("hosted chat3 not advertised on the hosted endpoint", hosted)
			}
			remoteWindow, err := iwire.NewChatV3Client(remote.WithDefaults(5*time.Second, 1<<20)).GetHistoryWindow()
			if err != nil || remoteWindow.Window == nil || remoteWindow.Window.LogicalOwner != window.Window.LogicalOwner {
				t.Fatal("hosted endpoint chat3 window", remoteWindow, err)
			}
		})
	}
}

func TestChat3NativeInputSizeStaysOnTheExistingPrivateRow(t *testing.T) {
	checkChat3NativeInputSizeRecord(t, true)
}

func TestChat3NativeInputSizeIsAbsentFromTheRawLog(t *testing.T) {
	checkChat3NativeInputSizeRecord(t, false)
}

func checkChat3NativeInputSizeRecord(t *testing.T, attributed bool) {
	t.Helper()
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("native chat and engine loopback Program proof required")
	}
	path := filepath.Join(t.TempDir(), "records.jsonl")
	var raw *logstore.FileSink
	if attributed {
		sink, _, err := runtimeLogSink(path)
		if err != nil {
			t.Fatal(err)
		}
		raw = sink.(*logstore.FileSink)
	} else {
		var err error
		raw, err = logstore.OpenFileSink(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	})
	_, writer, err := runtimeLogWriters(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, callerWriter := writer.(runtimeCallerLogWriter); callerWriter != attributed {
		t.Fatalf("fixture log writer attribution = %t, want %t", callerWriter, attributed)
	}
	engine := startGatewayEngine(t)
	reports := make(chan error, 1)
	report := func(err error) {
		select {
		case reports <- err:
		default:
		}
	}
	f := composeChat3FixtureWithLog(t, false, engine.home, writer, report)
	gatewayProductReady(t, f.options, engine)
	if current, known := f.rights.policy.CurrentHostBinding("lmstudio"); current == "" || !known {
		t.Fatal("native log fixture requires a checked host binding")
	}
	self := testProgram(t)
	program := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, f.options.endpoint, program, "lmstudio", true)
	binding, resolved := f.chat(t, "abstraction.inference/chat@3", fwire.ScopeLocal)
	if binding == nil {
		t.Fatal(resolved)
	}
	const frameTimeout = 10 * time.Second
	chat := iwire.NewChatV3Client(binding.WithDefaults(frameTimeout, 1<<20))
	window, err := chat.GetHistoryWindow()
	if err != nil || window.Window == nil {
		t.Fatal(window, err)
	}
	const systemText = "private system text"
	const userText = "hi"
	admission, err := chat.Start(iwire.RequestV3{
		Identity: acceptance.RequestIdentity{Key: "one-input-size", HistoryEpoch: window.Window.HistoryEpoch},
		Target:   iwire.ChatTarget{Model: "fixture-chat:1b"},
		Content: iwire.ChatContent{
			Messages: []iwire.ChatMessage{
				{Role: iwire.RoleSystem, Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: systemText}}},
				{Role: iwire.RoleUser, Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: userText}}},
			},
			Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeLocalOnly},
		},
	})
	var logScanned bool
	var logRows, operationRows int
	defer func() {
		if !t.Failed() {
			return
		}
		var firstReport error
		select {
		case firstReport = <-reports:
		default:
		}
		t.Logf("native log sample: scanned=%t, rows=%d, operation rows=%d, first report type=%T",
			logScanned, logRows, operationRows, firstReport)
	}()
	if err != nil || admission.Outcome != iwire.ChatStartOutcomeAccepted || admission.Request == "" {
		t.Fatal(admission, err)
	}
	outer, stop := runtimeTestContext(t, t.Context())
	defer stop()
	ctx, cancel := context.WithTimeout(outer, runtimeWait)
	defer cancel()
	deadline, _ := ctx.Deadline()
	// Leave the native frame exchange its own full timeout. Zero-wait reads
	// leave the server out of a long-poll when this fixture stops observing.
	lastFrame := deadline.Add(-frameTimeout)
	const observeInterval = 100 * time.Millisecond
	ticker := time.NewTicker(observeInterval)
	defer ticker.Stop()
	var terminal *iwire.ChatResult
	var lastPhase iwire.ChatProgressPhase
	for cursor := int64(0); ; {
		if ctx.Err() != nil || !time.Now().Before(lastFrame) {
			t.Fatalf("accepted native request did not reach terminal within the observation budget: cursor=%d phase=%s", cursor, lastPhase)
		}
		page, err := chat.Observe(admission.Request, cursor, 256, 65536, 0)
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("observe the accepted native request: %v, %v", page.Outcome, err)
		}
		for _, event := range page.Events {
			if event.Progress != nil {
				lastPhase = event.Progress.Phase
			}
			if event.End != nil {
				if terminal != nil {
					t.Fatal("one request returned multiple terminal events")
				}
				terminal = event.End
			}
		}
		if page.AtEnd {
			break
		}
		if page.Next == cursor {
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
		cursor = page.Next
	}
	if terminal == nil {
		t.Fatal("the native request ended without a terminal event")
	}
	if terminal.Outcome != iwire.ChatResultOutcomeCompleted {
		t.Fatalf("native terminal: %v (%s)", terminal.Outcome, terminal.Cause)
	}
	if posts := engine.chats(t); posts != 1 {
		t.Fatalf("sent %d fixture calls", posts)
	}
	eventually(t, runtimeWait, "native chat input-size record", func() bool {
		var rows []logstore.HistoryRow
		if attributed {
			history, err := raw.ScanApplicationHistory("")
			if err != nil {
				t.Fatal(err)
			}
			rows = history.Rows
		} else {
			page, err := raw.Read("", 64, 65536)
			if err != nil {
				t.Fatal(err)
			}
			for _, record := range page.Records {
				rows = append(rows, logstore.HistoryRow{Record: record})
			}
		}
		logScanned, logRows, operationRows = true, len(rows), 0
		for _, row := range rows {
			attrs := row.Record.Attrs
			if attrs["operation"] != admission.Request || row.Record.Msg != inference.ChatV3Contract {
				continue
			}
			operationRows++
			if attrs["outcome"] != "completed" {
				t.Fatalf("missing completed terminal row: %+v", row)
			}
			got, present := attrs["oa.inference.chat_input_size"]
			if attributed {
				const size = `{"system":{"bytes":19,"estimated_tokens":3},"system_part_count":1,"system_parts":[{"bytes":19,"estimated_tokens":3}],"tool_count":0,"tool_bytes":0,"largest_tool_bytes":[],"non_system_message_count":1,"non_system_messages":{"bytes":2,"estimated_tokens":0}}`
				if row.Emitter == nil || !logstore.SameCaller(row.Emitter.Subject, program) || got != size {
					t.Fatalf("missing private numeric size or caller: %+v", row)
				}
			} else if present {
				t.Fatalf("unattributed row carried numeric size: %q", got)
			}
			if attrs["gen_ai.usage.input_tokens"] != "6" || attrs["gen_ai.usage.output_tokens"] != "4" {
				t.Fatalf("observed usage was modified: %v", attrs)
			}
		}
		if operationRows > 1 {
			t.Fatalf("found %d rows for one operation", operationRows)
		}
		return operationRows == 1
	})
}

func TestChat3ActualCompositionFirstUseAllowsOneEffectAndRefusesBeforeEffect(t *testing.T) {
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable {
		t.Skip("native chat and engine loopback Program proof required")
	}
	for _, allow := range []bool{false, true} {
		t.Run(fmt.Sprint(allow), func(t *testing.T) {
			engine := startGatewayEngine(t)
			f := composeChat3Fixture(t, false, engine.home)
			gatewayProductReady(t, f.options, engine)
			if id, known := f.rights.policy.CurrentHostBinding("lmstudio"); id == "" || !known {
				t.Fatal("first use requires a checked published host binding")
			}
			binding, resolved := f.chat(t, "abstraction.inference/chat@3", fwire.ScopeLocal)
			if binding == nil {
				t.Fatal("composed chat unavailable", resolved)
			}
			chat := iwire.NewChatV3Client(binding.WithDefaults(10*time.Second, 1<<20))
			window, err := chat.GetHistoryWindow()
			if err != nil || window.Window == nil {
				t.Fatal(window, err)
			}
			request := iwire.RequestV3{Identity: acceptance.RequestIdentity{Key: "one-first-use", HistoryEpoch: window.Window.HistoryEpoch}, Target: iwire.ChatTarget{Model: "fixture-chat:1b"}, Content: iwire.ChatContent{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser, Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: "inert"}}}}, Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeLocalOnly}}}
			type response struct {
				out iwire.ChatAdmission
				err error
			}
			returned := make(chan response, 1)
			go func() { out, err := chat.Start(request); returned <- response{out, err} }()
			var id string
			caller := f.rights.self()
			deadline := time.Now().Add(5 * time.Second)
			for id == "" && time.Now().Before(deadline) {
				records, _, err := f.asks.book.ApplicationHistory()
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range records {
					if !r.Pending() || r.Permission == nil || len(r.Permission.Targets) == 0 {
						continue
					}
					target := r.Permission.Targets[0]
					if target.Action != inference.ActionComplete || target.Resource != inference.ResourceHost("lmstudio") {
						continue
					}
					if id != "" || len(r.Permission.Targets) != 1 || target.Account != caller.Account || !identity.SameSubjectProgram(target.Program, caller.Program) {
						t.Fatal("expected one first-use question for the actual native caller and selected host")
					}
					id = r.ID
				}
				if id == "" {
					time.Sleep(10 * time.Millisecond)
				}
			}
			if posts := engine.chats(t); id == "" || posts != 0 {
				select {
				case got := <-returned:
					t.Fatalf("first use returned before question: %+v %v", got.out, got.err)
				default:
				}
				t.Fatal("first use escaped or missing", id, posts)
			}
			option := "never"
			if allow {
				option = "allow"
			}
			if _, outcome, err := f.asks.book.AnswerApplication(id, option); err != nil || outcome != "answered" {
				t.Fatal(outcome, err)
			}
			if allow {
				snapshot, err := f.rights.policy.OperatorSnapshot()
				if err != nil {
					t.Fatal(err)
				}
				edit, err := f.asks.applyOperatorAllow(t.Context(), f.rights.self(), snapshot.Revision, id, func() error { return nil })
				if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
					t.Fatal(edit, err)
				}
			}
			select {
			case got := <-returned:
				if got.err != nil {
					t.Fatal(got.err)
				}
				if !allow {
					if posts := engine.chats(t); got.out.Outcome != iwire.ChatStartOutcomeNotPermitted || posts != 0 {
						t.Fatal(got.out, posts)
					}
					return
				}
				if got.out.Outcome != iwire.ChatStartOutcomeAccepted {
					t.Fatal(got.out)
				}
				cursor := int64(0)
				for {
					page, err := chat.Observe(got.out.Request, cursor, 256, 65536, 1000)
					if err != nil || page.Outcome != iwire.PageOutcomePage {
						t.Fatal(page, err)
					}
					cursor = page.Next
					if page.AtEnd {
						break
					}
				}
				if posts := engine.chats(t); posts != 1 {
					t.Fatal("upstream effects", posts)
				}
			case <-time.After(8 * time.Second):
				t.Fatal("native admission did not settle")
			}
		})
	}
}

type chat3ObservedScope struct {
	scope             string
	affinity, persist bool
	// free is whether the runtime asked for free capacity alone.
	free   bool
	use    iwire.ChatUse
	hasUse bool
}

func nextChat3Scope(t *testing.T, seen <-chan chat3ObservedScope) chat3ObservedScope {
	t.Helper()
	select {
	case value := <-seen:
		return value
	case <-time.After(10 * time.Second):
		t.Fatal("real leaf did not receive execution scope")
		return chat3ObservedScope{}
	}
}

func TestRuntimeInferencePrivateModelLeafFixture(t *testing.T) {
	module := privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go")
	if _, err := os.Stat(filepath.Join(module, "host", "testdata", "fakeengine", "main.go")); err != nil {
		t.Fatal(err)
	}
	reached := false
	t.Run("published-checkout", func(t *testing.T) {
		t.Chdir(t.TempDir())
		privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go")
		reached = true
	})
	if reached {
		t.Fatal("published checkout continued without the private model-leaf fixture")
	}
}

// chat3Leaf is the model leaf the OpenCode chat3 tests reach through the
// runtime: an inference provider over modelhost's fakeengine, served on a
// designated runtime leaf. It counts the executions the runtime asked of it.
type chat3Leaf struct {
	// normal and free count executions by the capacity the runtime asked.
	normal, free atomic.Int32
}

// modelLeaf starts modelhost's fakeengine source as a stand-in engine for
// tiny:1b and serves it as a native provider on the fixture's runtime. No
// model or GPU runs.
func (f *chat3ComposedFixture) modelLeaf(t *testing.T) (*chat3Leaf, chan chat3ObservedScope, string) {
	t.Helper()
	leaf, seen, name, _ := f.modelLeafBodies(t)
	return leaf, seen, name
}

func (f *chat3ComposedFixture) modelLeafBodies(t *testing.T) (*chat3Leaf, chan chat3ObservedScope, string, func() [][]byte) {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("the stand-in engine is built here as a Windows program")
	}
	engine := filepath.Join(t.TempDir(), "fakeengine.exe")
	build := exec.Command("go", "-C", privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go"), "build", "-buildvcs=false", "-o", engine, "./host/testdata/fakeengine")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("existing fakeengine build: %v %s", err, out)
	}
	weights := filepath.Join(t.TempDir(), "model.gguf")
	if err := os.WriteFile(weights, make([]byte, 2048), 0600); err != nil {
		t.Fatal(err)
	}
	sockets, err := os.MkdirTemp("", "oa-c3-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockets) })
	socket := filepath.Join(sockets, "e.sock")
	process := exec.Command(engine, "--model", weights, "--alias", "tiny:1b", "--host", socket)
	process.Stdout, process.Stderr = os.Stderr, os.Stderr
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		//unchecked: the stand-in engine is this test's own child
		_ = process.Process.Kill()
		//unchecked: the exit of a killed child
		_ = process.Wait()
	})
	var mu sync.Mutex
	var bodies [][]byte
	unix := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	// The stand-in engine signals nothing when it serves; its health is read
	// again at a thousandth of the test's remaining time.
	poll := time.Millisecond
	if deadline, ok := t.Deadline(); ok {
		poll = max(poll, time.Until(deadline)/1000)
	}
	for ready := false; !ready; {
		response, err := (&http.Client{Transport: unix}).Get("http://engine/health")
		if err == nil {
			ready = response.StatusCode == http.StatusOK
			response.Body.Close()
		}
		if !ready {
			select {
			case <-t.Context().Done():
				t.Fatal("the stand-in engine did not become ready")
			case <-time.After(poll):
			}
		}
	}
	recording := recordingRoundTripper(func(request *http.Request) (*http.Response, error) {
		var body []byte
		if request.Body != nil {
			var err error
			body, err = io.ReadAll(request.Body)
			if err != nil {
				return nil, err
			}
			request.Body.Close()
			request.Body = io.NopCloser(bytes.NewReader(body))
			request.ContentLength = int64(len(body))
			request.GetBody = func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(body)), nil
			}
		}
		if len(body) > 0 && bytes.Contains(body, []byte(`"messages"`)) {
			mu.Lock()
			bodies = append(bodies, append([]byte(nil), body...))
			mu.Unlock()
		}
		return unix.RoundTrip(request)
	})
	leaf := &chat3Leaf{}
	seen := make(chan chat3ObservedScope, 16)
	name := fmt.Sprintf("chat3-leaf-%d", time.Now().UnixNano())
	provider, err := inference.New(inference.Config{
		ChatLogicalOwner: name,
		FreeCapacity:     true,
		Router:           router.New(router.OpenAICompatible("modelhost-engine", "http://engine", "/v1", []string{"tiny:1b"})),
		HTTP:             &http.Client{Transport: recording},
		LocalHTTP: func(context.Context, *router.Host) (*http.Client, error) {
			return &http.Client{Transport: recording}, nil
		},
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "applied"
		},
		// The stand-in engine is loaded from the start: every admission
		// is ready, free capacity included.
		Admit: func(context.Context, *router.Host, string) (string, bool) { return "", true },
		WaitExecution: func(ctx context.Context, _ *router.Host, _ string) inference.ExecutionPreparation {
			scope, affinity, persist := inference.ExecutionCacheScope(ctx)
			use, hasUse := inference.ExecutionUse(ctx)
			free := inference.FreeCapacityAdmission(ctx)
			if free {
				leaf.free.Add(1)
			} else {
				leaf.normal.Add(1)
			}
			seen <- chat3ObservedScope{scope: scope, affinity: affinity, persist: persist, free: free, use: use, hasUse: hasUse}
			return inference.ExecutionPreparation{Ready: true}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	self = identity.NormalizeSubjectProgram(self)
	endpoint := mustProviderEndpoint(t, name)
	leafRelease, err := listen.UseTestRuntimeLeaf(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(leafRelease)
	served, err := inferenceservice.ListenDesignatedLeaf(provider, inference.ExecutionThisComputer, self)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- served.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		if err := provider.Close(); err != nil {
			t.Error(err)
		}
	})
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	file := providerFile{Declaration: providerDeclaration{Name: name, Program: self, Endpoint: name, Transport: transportNative, Contracts: []string{inference.Contract}, Models: []string{"tiny:1b"}, Activation: fullwire.ActivationOnDemand.String()}}
	supervisor := newProviderSupervisor(f.inference.providers, file)
	supervisor.set(fullwire.DeclarationReadinessReady, "")
	f.inference.providers.mu.Lock()
	f.inference.providers.supervisors[name] = supervisor
	f.inference.providers.mu.Unlock()
	native, err := router.NewNative(name, endpoint, listen.ServerExpectation{Principal: principal, Program: self}, file.Declaration.Models, []string{router.ProfileChat})
	if err != nil {
		t.Fatal(err)
	}
	native.BindingID = file.bindingID()
	f.inference.router.SetHosts(native)
	f.inference.router.Survey()
	return leaf, seen, name, func() [][]byte {
		mu.Lock()
		defer mu.Unlock()
		out := make([][]byte, len(bodies))
		for index, body := range bodies {
			out[index] = append([]byte(nil), body...)
		}
		return out
	}
}

func (f *chat3ComposedFixture) nodePolicy(t *testing.T, name, model string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	node = identity.NormalizeSubjectProgram(node)
	change := f.inference.operator.putSelectionScopeV2(t.Context(), inference.Subject{Account: f.rights.owner, Program: node}, "", iwire.SelectionPolicyV2{Name: name, Candidates: []iwire.SelectionCandidateV2{{Model: model, Placement: iwire.CandidatePlacementLocal}}})
	if change.Outcome != iwire.EditOutcomeApplied {
		t.Fatal(change)
	}
	return node
}

// requireIPCAddon skips a native composition test on a machine without the
// built IPC Node addon; scripts/build_node_addon.py builds it and names it in
// ABSTRACTION_IPC_NODE.
func requireIPCAddon(t *testing.T) {
	t.Helper()
	if os.Getenv("ABSTRACTION_IPC_NODE") == "" {
		t.Skip("native composition needs the built IPC Node addon (ABSTRACTION_IPC_NODE is unset)")
	}
}

func (f *chat3ComposedFixture) openCode(t *testing.T, mode, model string) {
	t.Helper()
	requireIPCAddon(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	provider := stageOpenCodeProvider(t)
	modules := os.Getenv("OA_AI_SDK_PROVIDER_MODULES")
	if modules == "" {
		// Without a module directory the provider's own installed dependencies serve, as the fixture's do.
		sources, err := findOpenCodeProviderSources("..")
		if err != nil {
			t.Fatal(err)
		}
		modules = filepath.Join(sources.provider, "node_modules")
	}
	mcpfixture.CopyTree(t, filepath.Join(modules, "jsonc-parser"), filepath.Join(filepath.Dir(provider), "node_modules", "jsonc-parser"))
	fixture, err := json.Marshal(map[string]any{"endpoint": f.options.endpoint, "server": map[string]any{"principalKind": 1, "principal": account.Uid, "program": identity.NormalizeSubjectProgram(self)}, "config": filepath.Join(t.TempDir(), "opencode.json"), "mode": mode, "model": model})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	command := exec.CommandContext(ctx, node, "--test", "--test-name-pattern", "^native runtime composition uses the actual OpenCode adapter$", filepath.Join(filepath.Dir(provider), "test", "chat3.test.mjs"))
	command.Env = append(os.Environ(), "OA_CHAT3_NATIVE_COMPOSITION="+string(fixture), "ABSTRACTION_RUNTIME_ENDPOINT="+f.options.endpoint)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("actual OpenCode adapter %s: %v\n%s", mode, err, out)
	} else {
		t.Log(string(out))
	}
}

func TestChat3OpenCodeAdapterSessionMapping(t *testing.T) {
	provider := stageOpenCodeProvider(t)
	for _, file := range []string{"chat3.test.mjs", "v2.test.mjs", "reply-place.test.mjs"} {
		command := exec.Command("node", "--test", filepath.Join(filepath.Dir(provider), "test", file))
		if out, err := command.CombinedOutput(); err != nil {
			t.Errorf("OpenCode adapter %s: %v\n%s", file, err, out)
		} else {
			t.Log(string(out))
		}
	}
}

func TestChat3OpenCodeRealLeafTitleAndSessionScopes(t *testing.T) {
	requireIPCAddon(t)
	f := composeChat3Fixture(t, false, "")
	leaf, seen, name := f.modelLeaf(t)
	node := f.nodePolicy(t, "title", "tiny:1b")
	setCompleteRule(t, f.options.endpoint, node, name, true)
	f.openCode(t, "title", "tiny:1b")
	title := nextChat3Scope(t, seen)
	if title.scope == "" || title.affinity || !title.hasUse || title.use != iwire.ChatUseTitle || !title.free || leaf.free.Load() != 1 || leaf.normal.Load() != 0 {
		t.Fatal("title asked for more than free capacity or carried conversation affinity", title, leaf.free.Load(), leaf.normal.Load())
	}
	f.openCode(t, "stream", "tiny:1b")
	turn := nextChat3Scope(t, seen)
	if turn.scope == "" || !turn.affinity || turn.scope == title.scope || turn.hasUse {
		t.Fatal("session label did not reach leaf", turn, title)
	}
	f.openCode(t, "lost-start", "tiny:1b")
	replayed := nextChat3Scope(t, seen)
	if replayed.scope != turn.scope || !replayed.affinity {
		t.Fatal("frozen replay changed session scope", replayed, turn)
	}
	self := testProgram(t)
	setCompleteRule(t, f.options.endpoint, identity.NormalizeSubjectProgram(self), name, true)
	binding, _ := f.chat(t, "abstraction.inference/chat@3", fwire.ScopeLocal)
	chat := iwire.NewChatV3Client(binding.WithDefaults(10*time.Second, 1<<20))
	window, err := chat.GetHistoryWindow()
	if err != nil || window.Window == nil {
		t.Fatal(window, err)
	}
	accepted, err := chat.Start(iwire.RequestV3{Identity: acceptance.RequestIdentity{Key: "same-label-other-program", HistoryEpoch: window.Window.HistoryEpoch}, Conversation: "shared-session", Target: iwire.ChatTarget{Model: "tiny:1b"}, Content: iwire.ChatContent{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser, Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: "inert"}}}}, Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeLocalOnly}}})
	if err != nil || accepted.Outcome != iwire.ChatStartOutcomeAccepted {
		t.Fatal(accepted, err)
	}
	other := nextChat3Scope(t, seen)
	if other.scope == turn.scope || !other.affinity {
		t.Fatal("two actual programs shared a conversation scope", other, turn)
	}
}

func TestChat3OpenCodeActualOlderFacadeFallsBackAndKeepsTitleDisabled(t *testing.T) {
	requireIPCAddon(t)
	f := composeChat3Fixture(t, true, "")
	leaf, seen, name := f.modelLeaf(t)
	node := f.nodePolicy(t, "local", "tiny:1b")
	f.nodePolicy(t, "title", "tiny:1b")
	setCompleteRule(t, f.options.endpoint, node, name, true)
	f.openCode(t, "legacy", "tiny:1b")
	_ = nextChat3Scope(t, seen)
	if leaf.normal.Load() != 1 {
		t.Fatal("chat2 fallback effects", leaf.normal.Load())
	}
	f.openCode(t, "unready-title", "tiny:1b")
	select {
	case unexpected := <-seen:
		t.Fatal("unready title executed", unexpected)
	default:
	}
	if leaf.normal.Load() != 1 || leaf.free.Load() != 0 {
		t.Fatal("unready title executed", leaf.normal.Load(), leaf.free.Load())
	}
}

// TestChat3OpenCodeRetriesAfter429503AndBrokenStream runs the real OpenCode
// adapter against the real runtime and a stand-in host that answers 429, then
// 503, then breaks its stream; the adapter marks each failure retryable and
// names the host and event.
func TestChat3OpenCodeRetriesAfter429503AndBrokenStream(t *testing.T) {
	requireIPCAddon(t)
	f := composeChat3Fixture(t, false, "")
	_, _, name := f.modelLeaf(t)
	node := f.nodePolicy(t, "local", "tiny:1b")
	setCompleteRule(t, f.options.endpoint, node, name, true)
	f.openCode(t, "retryable", "tiny:1b")
}

func TestChat3OpenCodeSameBeginningToHost(t *testing.T) {
	requireIPCAddon(t)
	f := composeChat3Fixture(t, false, "")
	_, _, name, bodies := f.modelLeafBodies(t)
	node := f.nodePolicy(t, "local", "tiny:1b")
	setCompleteRule(t, f.options.endpoint, node, name, true)
	f.openCode(t, "same-beginning", "tiny:1b")
	requests := bodies()
	if len(requests) != 12 {
		t.Fatalf("recorded %d host requests, want 12", len(requests))
	}
	last := string(requests[len(requests)-1])
	for _, want := range []string{`"tool_calls"`, `"reasoning_content"`, `"role":"tool"`} {
		if !strings.Contains(last, want) {
			t.Fatalf("last host request lacks %s: %.4000s", want, last)
		}
	}
	assertHostSameBeginning(t, requests)
}

type recordingRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip recordingRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func hostRequestParts(t *testing.T, body []byte) ([]byte, [][]byte) {
	t.Helper()
	at := bytes.Index(body, []byte(`"messages":`))
	if at < 0 {
		t.Fatalf("host request has no messages field: %.200s", body)
	}
	var parsed struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatalf("decode host request: %v; %.200s", err, body)
	}
	messages := make([][]byte, len(parsed.Messages))
	for index, message := range parsed.Messages {
		messages[index] = message
	}
	return body[:at], messages
}

func byteDifferenceSide(body []byte, at int) string {
	if at > len(body) {
		at = len(body)
	}
	end := at + 200
	if end > len(body) {
		end = len(body)
	}
	return fmt.Sprintf("%q", body[at:end])
}

func assertHostSameBeginning(t *testing.T, bodies [][]byte) {
	t.Helper()
	befores := make([][]byte, len(bodies))
	messages := make([][][]byte, len(bodies))
	for index, body := range bodies {
		befores[index], messages[index] = hostRequestParts(t, body)
	}
	var differences []string
	for index := 1; index < len(bodies); index++ {
		earlier, later := befores[0], befores[index]
		at := 0
		for at < len(earlier) && at < len(later) && earlier[at] == later[at] {
			at++
		}
		if at != len(earlier) {
			differences = append(differences, fmt.Sprintf("request 1 and request %d differ before messages at byte %d; request 1: %s; request %d: %s",
				index+1, at, byteDifferenceSide(earlier, at), index+1, byteDifferenceSide(later, at)))
		}
	}
	for index := 0; index < len(messages)-1; index++ {
		earlier := bytes.Join(messages[index], []byte{'\n'})
		later := bytes.Join(messages[index+1], []byte{'\n'})
		at := 0
		for at < len(earlier) && at < len(later) && earlier[at] == later[at] {
			at++
		}
		if at != len(earlier) {
			differences = append(differences, fmt.Sprintf("request %d is not the beginning of request %d; first difference at byte %d; request %d: %s; request %d: %s",
				index+1, index+2, at, index+1, byteDifferenceSide(earlier, at), index+2, byteDifferenceSide(later, at)))
		}
	}
	if len(differences) > 0 {
		t.Fatalf("host requests changed their beginning:\n%s", strings.Join(differences, "\n"))
	}
}

// OpenCode at scope remote negotiates chat@4 on the hosted endpoint, and a
// model that only a local server has finds no host there.
func TestChat3OpenCodeRemoteScopeNegotiatesChat4(t *testing.T) {
	requireIPCAddon(t)
	f := composeChat3Fixture(t, false, "")
	f.nodePolicy(t, "local", "fixture-chat:1b")
	f.openCode(t, "remote", "fixture-chat:1b")
}

func newHostedUpstream(t *testing.T) *hostedUpstream {
	t.Helper()
	return newThinkingHostedUpstream(t, "")
}

// newThinkingHostedUpstream is a hosted server whose answers carry thought.
func newThinkingHostedUpstream(t *testing.T, thought string) *hostedUpstream {
	t.Helper()
	u := &hostedUpstream{thought: thought}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorized := r.Header.Get("Authorization") == "Bearer "+testCredentialSecret
		if r.Method == http.MethodPost {
			// A host reads the whole request before it answers; a chat@3
			// body arrives as it is written.
			//unchecked: the fixture answers whatever arrived
			io.Copy(io.Discard, r.Body)
			u.mu.Lock()
			u.chat = append(u.chat, r.Header.Get("Authorization"))
			if r.ProtoMajor == 1 && r.ProtoMinor == 1 && r.Close {
				u.http11ClosePosts++
			}
			u.mu.Unlock()
		}
		if !authorized {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"data":[{"id":"anthropic/claude-sonnet-5"}]}`))
			return
		}
		if u.thought != "" {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":%q}}]}\n\n", u.thought)
		}
		for _, c := range []string{"Hel", "lo", "!"} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", c)
			w.(http.Flusher).Flush()
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *hostedUpstream) authorizations() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.chat...)
}

func TestRuntimeInferenceDiagnosticSinkFailureDoesNotDuplicateWork(t *testing.T) {
	upstream, chats := fakeOllama(t)
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": upstream.URL})
	t.Cleanup(func() { declarationEnv = saved })
	if err := os.MkdirAll(filepath.Join(options.stateDir, "inference"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := `{"declared":true}`
	if err := os.WriteFile(filepath.Join(options.stateDir, "inference", inferenceHostsFile), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	rightsState, err := composeRights(options)
	closeRightsAtCleanup(t, rightsState)
	if err != nil {
		t.Fatal(err)
	}
	program := rightsState.operators[0]
	if err := rightsState.policy.RegisterAction(inference.ActionComplete); err != nil {
		t.Fatal(err)
	}
	if err := rightsState.policy.Set(rwire.Subject{Account: rightsState.owner, Program: program}, inference.ActionComplete, inference.ResourceHost("ollama"), true); err != nil {
		t.Fatal(err)
	}
	var reports chan error = make(chan error, 8)
	report := func(err error) {
		select {
		case reports <- err:
		default:
		}
	}
	credentials, err := composeCredentials(options, rightsState, report)
	if runtime.GOOS == "darwin" && errors.Is(err, identity.ErrNotProven) {
		if chats.Load() != 0 {
			t.Fatal("unproven runtime reached the upstream host")
		}
		assertListenersReleased(t, options)
		t.Skip("inference diagnostic path requires Program proof; Unix startup refusal is checked separately")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.close()
	sink := &failingInferenceDiagnosticSink{called: make(chan struct{}, 1)}
	runtime, err := composeInference(t.Context(), options, credentials, sink, report)
	if err != nil {
		t.Fatal(err)
	}
	if runtime == nil {
		t.Fatal("composeInference returned nil")
	}
	defer runtime.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := runtime.providers.adoptHostsBeforeReady(ctx, report); err != nil {
		t.Fatal(err)
	}
	subject := inference.Subject{Account: rightsState.owner, Program: program}
	admission := runtime.provider.Start(ctx, subject, iwire.Request{Model: "fixture-chat:1b", Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}, Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hello"}}}}})
	if admission.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("admission = %+v", admission)
	}
	var end *iwire.Reply
	cursor := int64(0)
	for {
		page := runtime.provider.Observe(ctx, subject, admission.Operation, cursor, 256, 65536, 500)
		if page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("observe = %+v", page)
		}
		for _, delta := range page.Deltas {
			if delta.End != nil {
				end = delta.End
			}
		}
		if page.AtEnd {
			break
		}
		cursor = page.Next
	}
	if end == nil || end.Outcome != iwire.ReplyOutcomeCompleted {
		t.Fatalf("end = %+v", end)
	}
	if got := chats.Load(); got != 1 {
		t.Fatalf("upstream chats = %d, want one accepted operation", got)
	}
	select {
	case <-sink.called:
	case <-testWait(t):
		t.Fatal("diagnostic sink was not called")
	}
	if sink.writes.Load() != 1 {
		t.Fatalf("diagnostic writes = %d, want one", sink.writes.Load())
	}
	// No resource service runs here, so the call's keep-awake reports too. A
	// Linux session without a message bus reports its credential store.
	for reported := false; !reported; {
		select {
		case reportErr := <-reports:
			reported = strings.Contains(reportErr.Error(), "diagnostic sink refused")
			if !reported && !strings.HasPrefix(reportErr.Error(), "inference: wake for ") &&
				!strings.HasPrefix(reportErr.Error(), "credentials: the secret-service store is unavailable at start: ") {
				t.Fatalf("reported error = %v", reportErr)
			}
		case <-ctx.Done():
			t.Fatal("diagnostic sink failure was not reported")
		}
	}
}

// setCompleteRule grants or denies abstraction.inference/complete on host:<name>
// to program through the runtime's rights operator.
func setCompleteRule(t *testing.T, endpoint, program, host string, permit bool) {
	t.Helper()
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	operator, err := fixtureMachine(t, endpoint).ResolveRightsOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	rule := rights.PolicyRule{Subject: rights.Subject{Account: account.Uid, Program: program}, Action: inference.ActionComplete, Resource: inference.ResourceHost(host), Permit: permit}
	// The runtime may still write its own rules while it starts; a conflict
	// rereads the revision and applies the edit to it.
	for {
		page, err := operator.ListPolicyContext(ctx, "", 1)
		if err != nil || page.Outcome.String() != "page" {
			t.Fatalf("list policy: %+v %v", page, err)
		}
		edit, err := operator.SetRuleContext(ctx, page.Revision, rule)
		if err == nil && edit.Outcome.String() == "conflict" && ctx.Err() == nil {
			continue
		}
		if err != nil || edit.Outcome.String() != "applied" {
			t.Fatalf("set rule: %+v %v", edit, err)
		}
		return
	}
}

// The credential journey starts with a settled hosted registration. Listener
// initialization is not a barrier for the separate legacy-adoption owner.
func seedHostedCredentialRegistration(t *testing.T, options runtimeFlags) {
	t.Helper()
	if err := migrateProviderState(options.stateDir, func(err error) { t.Error(err) }); err != nil {
		t.Fatal(err)
	}
	config, err := loadInferenceHosts(filepath.Join(options.stateDir, "inference", inferenceHostsFile))
	if err != nil {
		t.Fatal(err)
	}
	options.privateState = true
	p, err := openFixtureRuntimeProviders(t, options, options.stateDir, config, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	directory := registration1459Directory(t, options.stateDir)
	p.registrationDirectory = func() *applicationDirectory { return directory }
	before, err := routerHosts(p)
	if err != nil || len(before) != 1 || before[0].Name != "openrouter" {
		t.Fatal("initial hosted declaration", before, err)
	}
	if why, ok := p.registrationAdmit(t.Context(), before[0], ""); !ok {
		t.Fatal("initial hosted binding refused", why)
	}
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := routerHosts(p)
	if err != nil || len(after) != 1 || after[0].BindingID == before[0].BindingID {
		t.Fatal("adoption did not replace the legacy binding", after, err)
	}
	if why, ok := p.registrationAdmit(t.Context(), before[0], ""); ok || why != "registration:changed" {
		t.Fatal("legacy binding survived canonical publication", why, ok)
	}
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if why, ok := p.registrationAdmit(t.Context(), after[0], ""); !ok {
		t.Fatal("unchanged canonical binding refused after replay", why)
	}
}

// startHostedRuntime starts the runtime through its real start with one
// hosted server, openrouter at base, whose credential this test program
// holds. The credentials tool's output goes to transcript.
func startHostedRuntime(t *testing.T, base string, transcript *strings.Builder) (runtimeFlags, string) {
	t.Helper()
	return startHostedRuntimeWithBudget(t, base, transcript, 100000)
}

// startHostedRuntimeWithBudget is startHostedRuntime whose openrouter key has
// a daily budget of tokensPerDay.
func startHostedRuntimeWithBudget(t *testing.T, base string, transcript *strings.Builder, tokensPerDay int64) (runtimeFlags, string) {
	t.Helper()
	options, _ := isolatedRuntime(t)
	// Give the fresh private state to the Rights owner before publishing the
	// test registration, which creates evidence of prior provider use. A
	// first start saves its policy before it publishes anything; a marker
	// without that policy reads as missing permission state.
	fixtureRights, err := composeRightsBeforeLoad(t.Context(), options)
	closeRightsAtCleanup(t, fixtureRights)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixtureRights.configure(&facaderuntime.Options{OnError: func(err error) { t.Error(err) }}, nil); err != nil {
		t.Fatal(err)
	}
	fixtureRights.close()
	if fixtureRights.automaticReceipts.adoptionPending.Load() {
		t.Fatal("fresh private state did not complete Rights adoption")
	}
	config := fmt.Sprintf(`{"local":[],"hosted":[{"name":"openrouter","base":%q,"wire":"openai-compatible","credential":"openrouter"}],"ceilings":{"openrouter":{"tokens_per_day":%d}}}`, base, tokensPerDay)
	for _, file := range []struct{ path, body string }{
		{filepath.Join(options.stateDir, "credentials", credentialsBackendFile), "file-0600\n"},
		{filepath.Join(options.stateDir, "inference", inferenceHostsFile), config},
	} {
		writeStateFile(t, file.path, file.body)
	}
	seedHostedCredentialRegistration(t, options)
	if runtime.GOOS == "windows" {
		// Fresh Windows state selects its private DPAPI files. A legacy directory,
		// a saved backend choice or a pending migration can open Credential Manager.
		for _, name := range []string{"credentials", "credentials-windows-backend", "credentials-windows-migrated"} {
			if _, err := os.Lstat(filepath.Join(options.stateDir, name)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Windows credentials fixture must start without %s: %v", name, err)
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		dumpGoroutines()
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	})
	exe := testProgram(t)
	exe = filepath.Clean(exe)
	out, diag, err := runCredentialsWithRuntimeProof(t, testCredentialSecret+"\n", "add", "openrouter", "--target", "127.0.0.1",
		"--for", inference.Contract, "--for", "abstraction.router/router@1", "--from-stdin", "--use-by", exe, "--endpoint", options.endpoint, "--timeout", "30s")
	transcript.WriteString(out + diag)
	requireUserScopeAdd(t, err, transcript.String())
	if runtime.GOOS == "windows" || runtime.GOOS == "linux" {
		if count := heldItemFiles(t, options); count != 1 {
			t.Fatalf("private credential item files: got %d, want 1", count)
		}
	}
	return options, exe
}

// The runtime publishes chat@1. A hosted host lists its models with the
// registered credential; a program with a complete Block is not permitted
// and nothing reaches the upstream; with the rule the reply streams, the
// upstream sees the credential once, and the secret is in no reply, record,
// log or state file. Revocation refuses another call before provider I/O.
func TestRuntimeInferenceAppliesAHostedCredential(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	upstream := newHostedUpstream(t)
	var transcript strings.Builder
	options, exe := startHostedRuntime(t, upstream.URL+"/api/v1", &transcript)

	call, stop := runtimeTestContext(t, context.Background())
	defer stop()
	resolver := resolution.NewUnverifiedClient(options.endpoint, 2*time.Second)
	result, err := resolver.Resolve(call, fwire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{inference.Contract}, Guarantees: []string{inference.GuaranteeHosted}, Scope: fwire.ScopeRemote})
	if err != nil || result.Status != fwire.ResolutionStatusResolved {
		t.Fatalf("resolve chat@1: %+v %v", result, err)
	}
	bound, err := resolution.BindLocal(call, *result.Reference, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	chat := iwire.NewChatClient(bound.WithDefaults(35*time.Second, 1<<20))
	request := iwire.Request{Model: "anthropic/claude-sonnet-5", Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeHostedAllowed}, Credential: "openrouter",
		Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hi"}}}}}

	setCompleteRule(t, options.endpoint, exe, "openrouter", false)
	refused, err := chat.Start(request)
	if err != nil || refused.Outcome != iwire.StartOutcomeNotPermitted || refused.Reason != "rights:denied" {
		t.Fatalf("start with a complete Block: %+v %v", refused, err)
	}
	if got := upstream.authorizations(); len(got) != 0 {
		t.Fatalf("a refused start reached the upstream: %q", got)
	}

	setCompleteRule(t, options.endpoint, exe, "openrouter", true)
	local, err := resolver.Resolve(call, fwire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{inference.Contract}, Guarantees: []string{inference.GuaranteeLocalOnly}, Scope: fwire.ScopeLocal})
	if err != nil || local.Status != fwire.ResolutionStatusResolved || local.Reference == nil || local.Reference.Endpoint == result.Reference.Endpoint {
		t.Fatalf("resolve local chat@1: %+v %v", local, err)
	}
	localTransport, err := resolution.BindLocal(call, *local.Reference, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	localAdmission, err := iwire.NewChatClient(localTransport.WithDefaults(35*time.Second, 1<<20)).Start(request)
	if err != nil || localAdmission.Outcome != iwire.StartOutcomeNoHost {
		t.Fatalf("hosted request through local binding: %+v %v", localAdmission, err)
	}
	if got := upstream.authorizations(); len(got) != 0 {
		t.Fatalf("local binding reached hosted upstream: %q", got)
	}
	remoteLocalRequest := request
	remoteLocalRequest.Guarantees = []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}
	remoteLocalRequest.Credential = ""
	remoteLocal, err := chat.Start(remoteLocalRequest)
	if err != nil || remoteLocal.Outcome != iwire.StartOutcomeNoHost {
		t.Fatalf("local-only request through remote binding: %+v %v", remoteLocal, err)
	}
	if got := upstream.authorizations(); len(got) != 0 {
		t.Fatalf("remote binding widened local-only request: %q", got)
	}
	admission, err := chat.Start(request)
	if err != nil || admission.Outcome != iwire.StartOutcomeAccepted || admission.Host != "openrouter" {
		t.Fatalf("start with a complete rule: %+v %v", admission, err)
	}
	var text strings.Builder
	var pages []iwire.DeltaPage
	cursor := int64(0)
	for i := 0; i < 100; i++ {
		page, err := chat.Observe(admission.Operation, cursor, 256, 65536, 2000)
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("observe: %+v %v", page, err)
		}
		pages = append(pages, page)
		for _, d := range page.Deltas {
			if d.Kind == iwire.DeltaKindPart {
				text.WriteString(d.Part.Text)
			}
		}
		cursor = page.Next
		if page.AtEnd {
			break
		}
	}
	end := pages[len(pages)-1].Deltas[len(pages[len(pages)-1].Deltas)-1].End
	if text.String() != "Hello!" || end == nil || end.Outcome != iwire.ReplyOutcomeCompleted || end.Usage.Input != 5 {
		t.Fatalf("reply %q %+v", text.String(), end)
	}
	if got := upstream.authorizations(); len(got) != 1 || got[0] != "Bearer "+testCredentialSecret {
		t.Fatalf("upstream chat Authorization %q", got)
	}
	upstream.mu.Lock()
	http11ClosePosts := upstream.http11ClosePosts
	upstream.mu.Unlock()
	if http11ClosePosts != 1 {
		t.Fatalf("Serve's hosted chat used HTTP/1.1 with connection close for %d requests, want one", http11ClosePosts)
	}
	revokedOut, revokedDiag, err := runCredentials(t, "", "revoke", "openrouter", "--endpoint", options.endpoint, "--timeout", "30s")
	transcript.WriteString(revokedOut + revokedDiag)
	if err != nil {
		t.Fatalf("revoke test credential: %v\n%s%s", err, revokedOut, revokedDiag)
	}
	postRevoke, err := chat.Start(request)
	if err != nil || postRevoke.Outcome == iwire.StartOutcomeAccepted ||
		(postRevoke.Reason != "credential:revoked:openrouter" && postRevoke.Reason != "router:not-here") {
		t.Fatalf("revoked credential admission: %+v %v", postRevoke, err)
	}
	if got := upstream.authorizations(); len(got) != 1 {
		t.Fatalf("revoked credential caused a provider request: %q", got)
	}
	replies, _ := json.Marshal([]any{refused, admission, pages, postRevoke})
	if bytes.Contains(replies, []byte(testCredentialSecret)) || strings.Contains(transcript.String(), testCredentialSecret) {
		t.Fatal("a reply or command output carries the secret")
	}
	deadline := testWaitDeadline(t)
	var log []byte
	for time.Now().Before(deadline) {
		log, _ = readStoredLog(options.out)
		if bytes.Contains(log, []byte(`"outcome":"completed"`)) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !bytes.Contains(log, []byte("abstraction.inference/chat@1")) || !bytes.Contains(log, []byte(`"outcome":"not_permitted"`)) || !bytes.Contains(log, []byte(`"outcome":"completed"`)) {
		t.Fatalf("runtime log lacks the inference records:\n%s", log)
	}
	if bytes.Contains(log, []byte(testCredentialSecret)) {
		t.Fatal("the runtime log carries the secret")
	}
	err = filepath.WalkDir(options.stateDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || strings.Contains(path, string(filepath.Separator)+"items"+string(filepath.Separator)) {
			return err
		}
		data, err := os.ReadFile(path)
		if err == nil && bytes.Contains(data, []byte(testCredentialSecret)) {
			t.Errorf("%s carries the secret", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An OpenCode chat on a hosted model runs on chat@3 through the runtime's
// real start: the facade resolves chat@3 at scope remote to the hosted
// endpoint, the hosted server answers the request, and its thought comes
// back as reasoning with an OpenAI-compatible seal. Before, the facade
// offered chat@3 on the ordinary endpoint only, and OpenCode fell back to
// chat@1 for every hosted model.
func TestHostedChatV3ReachesTheHostAndItsThoughtComesBack(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	upstream := newThinkingHostedUpstream(t, "Weighing it.")
	var transcript strings.Builder
	options, exe := startHostedRuntime(t, upstream.URL+"/api/v1", &transcript)
	setCompleteRule(t, options.endpoint, exe, "openrouter", true)
	call, stop := runtimeTestContext(t, context.Background())
	defer stop()
	const contract = "abstraction.inference/chat@3"
	resolved, err := resolution.NewUnverifiedClient(options.endpoint, 2*time.Second).Resolve(call,
		fwire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{contract}, Scope: fwire.ScopeRemote})
	if err != nil || resolved.Status != fwire.ResolutionStatusResolved || resolved.Reference.Contract != contract {
		t.Fatalf("resolve chat@3 at scope remote: %+v %v", resolved, err)
	}
	bound, err := resolution.BindLocal(call, *resolved.Reference, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	chat := iwire.NewChatV3Client(bound.WithDefaults(35*time.Second, 1<<20))
	window, err := chat.GetHistoryWindow()
	if err != nil || window.Window == nil {
		t.Fatalf("history window: %+v %v", window, err)
	}
	accepted, err := chat.Start(iwire.RequestV3{Identity: acceptance.RequestIdentity{Key: "hosted-thought", HistoryEpoch: window.Window.HistoryEpoch},
		Conversation: "hosted-session", Target: iwire.ChatTarget{Model: "anthropic/claude-sonnet-5"},
		Content: iwire.ChatContent{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser, Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: "hi"}}}},
			Guarantees: []iwire.ChatGuarantee{iwire.ChatGuaranteeHostedAllowed}, Credential: "openrouter"}})
	if err != nil || accepted.Outcome != iwire.ChatStartOutcomeAccepted || accepted.Server != "openrouter" {
		t.Fatalf("hosted chat@3 Start: %+v %v", accepted, err)
	}
	var thought, text strings.Builder
	var seals []iwire.ReasoningSeal
	var end *iwire.ChatResult
	for cursor, atEnd := int64(0), false; !atEnd; {
		page, err := chat.Observe(accepted.Request, cursor, 256, 65536, 2000)
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("observe: %+v %v", page, err)
		}
		for _, event := range page.Events {
			if part := event.Part; part != nil {
				switch {
				case part.Seal != nil:
					seals = append(seals, *part.Seal)
				case part.Kind == iwire.ChatPartKindReasoning:
					thought.WriteString(part.Text)
				case part.Kind == iwire.ChatPartKindText:
					text.WriteString(part.Text)
				}
			}
			if event.End != nil {
				end = event.End
			}
		}
		cursor, atEnd = page.Next, page.AtEnd || end != nil
	}
	if end == nil || end.Outcome != iwire.ChatResultOutcomeCompleted || text.String() != "Hello!" || thought.String() != "Weighing it." {
		t.Fatalf("hosted chat@3 answered %q thinking %q, end %+v", text.String(), thought.String(), end)
	}
	if len(seals) != 1 || seals[0].Origin != router.WireOpenAICompatible || string(seals[0].Bytes) != "Weighing it." {
		t.Fatalf("the thought came back sealed as %+v", seals)
	}
	if got := upstream.authorizations(); len(got) != 1 || got[0] != "Bearer "+testCredentialSecret {
		t.Fatalf("the hosted server received %q", got)
	}
}
