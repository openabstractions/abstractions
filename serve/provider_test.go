package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/crashoutput"
	fwire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// providerFixtureArg makes this test binary a fixture provider:
// <binary> -oa-provider-fixture <chat|chat-delayed|inventory> <endpoint name> <pid directory>.
const providerFixtureArg = "-oa-provider-fixture"
const mediatedAppFixtureArg = "-oa-mediated-app-fixture"
const mediatedOperationFixtureArg = "-oa-mediated-operation-fixture"
const mediatedImageFixtureArg = "-oa-mediated-image-fixture"

// fixtureGuarantee is a guarantee only the fixture provider advertises, so a
// resolution requiring it passes over the runtime's own chat@1.
const fixtureGuarantee = "openabstractions-test/fixture-provider@1"

func init() {
	if (len(os.Args) == 5 || len(os.Args) == 6) && os.Args[1] == providerFixtureArg {
		broker := ""
		if len(os.Args) == 6 {
			broker = os.Args[5]
		}
		os.Exit(runProviderFixture(os.Args[2], os.Args[3], os.Args[4], broker))
	}
	if (len(os.Args) == 5 || len(os.Args) == 6) && os.Args[1] == mediatedAppFixtureArg {
		claim := ""
		if len(os.Args) == 6 {
			claim = os.Args[5]
		}
		os.Exit(runMediatedAppFixture(os.Args[2], os.Args[3], os.Args[4], claim))
	}
	if len(os.Args) == 5 && os.Args[1] == mediatedOperationFixtureArg {
		os.Exit(runMediatedOperationFixture(os.Args[2], os.Args[3], os.Args[4]))
	}
	if len(os.Args) == 6 && os.Args[1] == mediatedImageFixtureArg {
		os.Exit(runMediatedImageFixture(os.Args[2], os.Args[3], os.Args[4], os.Args[5]))
	}
}

// fixtureDeadlineVariable carries the launching test binary's deadline, in
// Unix milliseconds, to every fixture provider the binary starts itself or
// through a runtime. A fixture provider serves until its supervisor stops it
// and ends by itself at that deadline, so none outlives the run.
const fixtureDeadlineVariable = "OA_TEST_FIXTURE_DEADLINE_MS"

// setFixtureDeadline records the binary's deadline for its fixture
// providers: now plus -test.timeout, or plus ten minutes, go test's default,
// when the run sets none, as testWaitDeadline reads it. TestMain calls it
// before m.Run.
func setFixtureDeadline() {
	flag.Parse()
	timeout := 10 * time.Minute
	if f := flag.Lookup("test.timeout"); f != nil {
		if d, ok := f.Value.(flag.Getter).Get().(time.Duration); ok && d > 0 {
			timeout = d
		}
	}
	if err := os.Setenv(fixtureDeadlineVariable, strconv.FormatInt(time.Now().Add(timeout).UnixMilli(), 10)); err != nil {
		fmt.Fprintln(os.Stderr, "fixture providers serve until stopped:", err)
	}
}

// fixtureClientTimeout bounds one call a fixture application makes,
// including any admission wait for the provider's launch outcome.
const fixtureClientTimeout = 60 * time.Second

// fixtureExit names why a fixture process failed on its error output, which
// the test reports with the exit status, and returns code.
func fixtureExit(code int, format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "fixture exit %d: "+format+"\n", append([]any{code}, args...)...)
	return code
}

func fixtureImageReadiness(page iwire.DeltaPage, err error) (bool, error) {
	if err != nil || page.Outcome != iwire.PageOutcomePage {
		return false, fmt.Errorf("image readiness Observe: outcome %v, ended %v, %v", page.Outcome, page.AtEnd, err)
	}
	for _, delta := range page.Deltas {
		if delta.Kind == iwire.DeltaKindImageProgress {
			return true, nil
		}
	}
	if page.AtEnd {
		return false, fmt.Errorf("image readiness Observe ended without readiness progress")
	}
	return false, nil
}

func TestFixtureImageReadinessRetainedProgress(t *testing.T) {
	progress := iwire.Delta{Kind: iwire.DeltaKindImageProgress, ImageProgress: &iwire.ImageProgress{Message: "ready"}}
	terminal := iwire.Delta{Kind: iwire.DeltaKindEnd, ImageEnd: &iwire.ImageReply{Outcome: iwire.ReplyOutcomeCancelled, Reason: "idle"}}
	for _, test := range []struct {
		name           string
		page           iwire.DeltaPage
		err            error
		ready, refused bool
	}{
		{"retained progress and idle terminal", iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{progress, terminal}, AtEnd: true}, nil, true, false},
		{"ended without progress", iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{terminal}, AtEnd: true}, nil, false, true},
		{"live progress", iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{progress}}, nil, true, false},
		{"live empty", iwire.DeltaPage{Outcome: iwire.PageOutcomePage}, nil, false, false},
		{"wrong outcome", iwire.DeltaPage{Outcome: iwire.PageOutcomeUnknown, Deltas: []iwire.Delta{progress}}, nil, false, true},
		{"transport error", iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{progress}}, errors.New("read failed"), false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ready, err := fixtureImageReadiness(test.page, test.err)
			if ready != test.ready || (err != nil) != test.refused {
				t.Fatalf("readiness = %v, %v; want ready=%v refused=%v", ready, err, test.ready, test.refused)
			}
		})
	}
}

// The copied application executable calls the public mediated image@1 leaf.
// Separate copies have distinct kernel-bound program identities.
func runMediatedImageFixture(endpoint, mode, operation, resultPath string) int {
	client := iwire.NewImageClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), Timeout: fixtureClientTimeout, MaxFrame: 1 << 20})
	result := struct {
		Start     string `json:"start"`
		Cancel    string `json:"cancel"`
		End       string `json:"end"`
		Reason    string `json:"reason"`
		Operation string `json:"operation"`
		// ElapsedMs is how long Start took from this process's call to the
		// answer, which excludes this process's own launch.
		ElapsedMs int64 `json:"elapsed_ms"`
	}{}
	switch mode {
	case "start", "start-observed":
		request := iwire.ImageRequest{Model: "fixture-model", Mode: iwire.ImageModeGenerate, Prompt: "one light", Size: "auto", Count: 1,
			Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}}
		began := time.Now()
		admission, err := client.Start(request)
		if err != nil {
			return fixtureExit(10, "image Start: %v", err)
		}
		result.ElapsedMs = time.Since(began).Milliseconds()
		result.Start, result.Operation, result.Reason = admission.Outcome.String(), admission.Operation, admission.Reason
		if mode == "start-observed" && admission.Outcome == iwire.StartOutcomeAccepted {
			// A relayed progress delta proves the runtime knows the native
			// admission before this app leaves the operation unobserved.
			cursor, ready := int64(0), false
			deadline := time.Now().Add(fixtureClientTimeout)
			for !ready && time.Now().Before(deadline) {
				page, err := client.Observe(admission.Operation, cursor, 256, 65536, 250)
				ready, err = fixtureImageReadiness(page, err)
				if err != nil {
					return fixtureExit(16, "%v", err)
				}
				cursor = page.Next
			}
			if !ready {
				return fixtureExit(17, "image provider did not relay readiness progress")
			}
		}
	case "cancel":
		answer, err := client.Cancel(operation)
		if err != nil {
			return fixtureExit(11, "image Cancel %s: %v", operation, err)
		}
		result.Cancel = answer.Outcome.String()
		if answer.ReplyOutcome != nil {
			result.End = answer.ReplyOutcome.String()
		}
		if answer.Outcome == iwire.CancelOutcomeEnded {
			// A reply read to its end keeps only its end: a read from 0
			// answers a gap whose Next is the end.
			page, err := client.Observe(operation, 0, 256, 65536, 0)
			if err == nil && page.Outcome == iwire.PageOutcomeGap {
				page, err = client.Observe(operation, page.Next, 256, 65536, 0)
			}
			if err != nil {
				result.Reason = fmt.Sprintf("terminal diagnostic: %v", err)
			} else {
				for _, delta := range page.Deltas {
					if delta.ImageEnd != nil {
						result.End, result.Reason = delta.ImageEnd.Outcome.String(), delta.ImageEnd.Reason
					}
				}
			}
		}
	case "terminal":
		cursor := int64(0)
		deadline := time.Now().Add(fixtureClientTimeout)
		for time.Now().Before(deadline) {
			page, err := client.Observe(operation, cursor, 256, 65536, 250)
			if err != nil || page.Outcome != iwire.PageOutcomePage {
				return fixtureExit(12, "image Observe %s at %d: outcome %v, %v", operation, cursor, page.Outcome, err)
			}
			for _, delta := range page.Deltas {
				if delta.ImageEnd != nil {
					result.End, result.Reason = delta.ImageEnd.Outcome.String(), delta.ImageEnd.Reason
				}
			}
			if page.AtEnd {
				break
			}
			cursor = page.Next
		}
		if result.End == "" {
			return fixtureExit(13, "image Observe %s: no end within %v", operation, fixtureClientTimeout)
		}
	default:
		return fixtureExit(14, "image fixture: unknown mode %q", mode)
	}
	raw, _ := json.Marshal(result)
	if err := os.WriteFile(resultPath, raw, 0600); err != nil {
		return fixtureExit(15, "image fixture result: %v", err)
	}
	return 0
}

func runMediatedOperationFixture(endpoint, operation, resultPath string) int {
	client := iwire.NewChatClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), Timeout: fixtureClientTimeout, MaxFrame: 1 << 20})
	page, observeErr := client.Observe(operation, 0, 256, 65536, 0)
	if observeErr == nil && page.Outcome == iwire.PageOutcomeGap {
		// A reply read to its end keeps only its end.
		page, observeErr = client.Observe(operation, page.Next, 256, 65536, 0)
	}
	cancelled, cancelErr := client.Cancel(operation)
	result := struct {
		Observe iwire.PageOutcome   `json:"observe"`
		Cancel  iwire.CancelOutcome `json:"cancel"`
		Error   bool                `json:"error"`
	}{Observe: page.Outcome, Cancel: cancelled.Outcome, Error: observeErr != nil || cancelErr != nil}
	raw, _ := json.Marshal(result)
	if err := os.WriteFile(resultPath, raw, 0o600); err != nil {
		return fixtureExit(13, "operation fixture result: %v", err)
	}
	return 0
}

// runProviderFixture serves one contract on the endpoint until killed, at
// most until the launching test binary's deadline (fixtureDeadlineVariable):
// chat serves chat@1 through its generated dispatcher, and old answers every
// call unknown_service, as a provider built before endpoint@1. It records its
// pid in dir; a relaunch waits a second before listening, which keeps a
// restart observable.
func runProviderFixture(kind, endpoint, dir, brokerProgram string) int {
	entries, _ := os.ReadDir(dir)
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o600); err != nil {
		return fixtureExit(3, "provider fixture pid file: %v", err)
	}
	if kind == "image-exit-before-ready" {
		return 42
	}
	if kind == "crash-goroutine" {
		// Record the launch as the supervisor made it, then crash with the
		// output captured as a provider captures it.
		seen, _ := json.Marshal(map[string]any{"args": os.Args, "env": os.Environ()})
		if err := os.WriteFile(filepath.Join(dir, "launch.json"), seen, 0o600); err != nil {
			return fixtureExit(3, "provider fixture launch.json: %v", err)
		}
		if err := crashoutput.CrashOutputFromEnvironment(); err != nil {
			return fixtureExit(3, "provider fixture crash output: %v", err)
		}
		crashOnGoroutine()
	}
	if kind == "env-inventory" {
		// Record the runtime's services as the environment names them, and
		// whether the lease service answers there; then serve as a source.
		resource := os.Getenv(resourceEndpointVar)
		answered := false
		if conn, err := listen.Dial(resource); err == nil && resource != "" {
			answered = true
			conn.Close()
		}
		seen, _ := json.Marshal(map[string]any{"resource": resource, "answered": answered,
			"runtime": os.Getenv(runtimeEndpointVar)})
		if err := os.WriteFile(filepath.Join(dir, "env.json"), seen, 0o600); err != nil {
			return fixtureExit(3, "provider fixture env.json: %v", err)
		}
		kind = "inventory"
	}
	if kind == "stderr-exit" {
		// A provider that cannot start says why on its error output.
		fmt.Fprintln(os.Stderr, "fixture provider: progress line")
		fmt.Fprintln(os.Stderr, "fixture provider: the lease endpoint does not answer")
		return 43
	}
	if kind == "stderr-secret" {
		// A last line carrying a bearer credential and then a terminal colour
		// sequence.
		fmt.Fprintln(os.Stderr, "fixture provider: upstream refused Authorization: Bearer fixtureSECRET.123-abc \x1b[31mfailed\x1b[0m")
		return 44
	}
	if len(entries) > 0 {
		time.Sleep(time.Second)
	}
	if kind == "inventory-held-late" {
		// A source that becomes ready only once its test writes dir/ready.
		for {
			if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		kind = "inventory-held"
	}
	address := endpoint
	if providerEndpoint.MatchString(endpoint) {
		return fixtureExit(4, "provider fixture requires an explicit address: %s", endpoint)
	}
	l, err := listen.Listen(address)
	if err != nil {
		return fixtureExit(4, "provider fixture listen %s: %v", endpoint, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "endpoint"), []byte(address), 0600); err != nil {
		return fixtureExit(4, "provider fixture endpoint record: %v", err)
	}
	if ms, err := strconv.ParseInt(os.Getenv(fixtureDeadlineVariable), 10, 64); err == nil {
		time.AfterFunc(time.Until(time.UnixMilli(ms)), func() { os.Exit(fixtureExit(5, "provider fixture: the launching test run reached its deadline")) })
	}
	callBudget := 5 * time.Second
	if kind == "inventory-blocked" {
		callBudget = fixtureClientTimeout
	}
	for {
		conn, err := l.Accept()
		if err != nil {
			return fixtureExit(6, "provider fixture accept: %v", err)
		}
		go func() {
			defer conn.Close()
			ctx, cancel := context.WithTimeout(context.Background(), callBudget)
			defer cancel()
			call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
			if call != nil {
				defer call.Close()
			}
			if err != nil {
				return
			}
			peer, err := call.Peer()
			if err != nil {
				return
			}
			caller, err := identity.SubjectProgram(peer, listen.Program.Path)
			if err != nil || brokerProgram != "" && !oasetup.SamePrograms(caller, brokerProgram) {
				return
			}
			if kind == "old" {
				service, _ := iwire.ServiceName(call.Frame)
				call.Reply([]byte(`{"version":1,"service":` + strconv.Quote(service) + `,"method":"Describe","ok":false,"payload":{"code":"unknown_service","message":""}}`))
				return
			}
			var reply []byte
			switch kind {
			case "chat", "chat-delayed", "chat-panic":
				reply, err = (&iwire.ChatDispatcher{Handler: fixtureChat{calls: filepath.Join(dir, "calls"), delayed: kind == "chat-delayed", panics: kind == "chat-panic"}}).ExchangeFrame(call.Frame)
			case "image-blocked", "image-idle", "image-crash-start":
				reply, err = (&iwire.ImageDispatcher{Handler: fixtureImage{calls: filepath.Join(dir, "calls"), crash: kind == "image-crash-start", progress: kind == "image-idle"}}).ExchangeFrame(call.Frame)
			case "inventory":
				reply, err = (&content.InventorySourceDispatcher{Handler: fixtureInventory{}}).ExchangeFrame(call.Frame)
			case "inventory-object":
				reply, err = (&content.InventorySourceDispatcher{Handler: fixtureInventory{object: true}}).ExchangeFrame(call.Frame)
			case "inventory-blocked":
				reply, err = (&content.InventorySourceDispatcher{Handler: blockedFixtureInventory{dir: dir}}).ExchangeFrame(call.Frame)
			case "inventory-gguf":
				reply, err = (&content.InventorySourceDispatcher{Handler: fixtureGGUFInventory{}}).ExchangeFrame(call.Frame)
			case "inventory-held":
				reply, err = (&content.InventorySourceDispatcher{Handler: fixtureHeldInventory{dir: dir}}).ExchangeFrame(call.Frame)
			default:
				return
			}
			if err == nil {
				call.Reply(reply)
			}
		}()
	}
}

// runMediatedAppFixture proves that a separately named application can call
// the OA endpoint while the declared provider refuses that application path.
func runMediatedAppFixture(oaEndpoint, providerEndpoint, resultPath, claim string) int {
	req := iwire.Request{Model: "fixture-model", Extensions: map[string]string{inference.ClaimExtension: claim},
		Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hello"}}}}}
	_, directErr := iwire.NewChatClient(listen.FrameClient{Endpoint: providerEndpoint, Server: fixtureServer(providerEndpoint), Timeout: 2 * time.Second, MaxFrame: 1 << 20}).Start(req)
	client := iwire.NewChatClient(listen.FrameClient{Endpoint: oaEndpoint, Server: fixtureServer(oaEndpoint), Timeout: fixtureClientTimeout, MaxFrame: 1 << 20})
	admission, err := client.Start(req)
	if err != nil {
		return fixtureExit(10, "chat Start: %v", err)
	}
	result := struct {
		DirectRefused bool                `json:"direct_refused"`
		StartOutcome  iwire.StartOutcome  `json:"start_outcome"`
		Outcome       *iwire.ReplyOutcome `json:"outcome,omitempty"`
		Operation     string              `json:"operation"`
		Reason        string              `json:"reason"`
	}{DirectRefused: directErr != nil, StartOutcome: admission.Outcome, Operation: admission.Operation, Reason: admission.Reason}
	if admission.Outcome == iwire.StartOutcomeAccepted {
		cursor := int64(0)
		deadline := time.Now().Add(10 * time.Second)
		var end *iwire.Reply
		terminal := false
		for time.Now().Before(deadline) {
			page, err := client.Observe(admission.Operation, cursor, 256, 65536, 1000)
			if err != nil || page.Outcome != iwire.PageOutcomePage {
				return fixtureExit(11, "chat Observe %s at %d: outcome %v, %v", admission.Operation, cursor, page.Outcome, err)
			}
			for _, delta := range page.Deltas {
				if delta.End != nil {
					end = delta.End
				}
			}
			cursor = page.Next
			if page.AtEnd {
				terminal = true
				break
			}
		}
		if end == nil || !terminal {
			return fixtureExit(11, "chat Observe %s: no end within 10 s", admission.Operation)
		}
		outcome := end.Outcome
		result.Outcome = &outcome
	}
	raw, _ := json.Marshal(result)
	if err := os.WriteFile(resultPath, raw, 0o600); err != nil {
		return fixtureExit(12, "chat fixture result: %v", err)
	}
	return 0
}

type fixtureChat struct {
	calls   string
	delayed bool
	// panics makes Start panic, as a provider handler with a bug does.
	panics bool
}

// fixtureEngineBindings is the file in a fixture provider's pid directory
// whose router.Engine list its chat@1 description states as engine
// bindings, read at each Describe.
const fixtureEngineBindings = "engine-bindings.json"

// DescribeMetadata states the engine bindings the fixture's directory holds,
// as a provider's EngineBindings hook does.
func (f fixtureChat) DescribeMetadata() ([]string, map[string]string) {
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(f.calls), fixtureEngineBindings))
	if err != nil {
		return nil, nil
	}
	var engines []router.Engine
	if json.Unmarshal(raw, &engines) != nil {
		return nil, nil
	}
	return nil, router.EngineBindingCapabilities(engines)
}

type fixtureImage struct {
	calls    string
	crash    bool
	progress bool
}

func (fixtureImage) GetTiming(string) (iwire.TimingRead, error) {
	return iwire.TimingRead{}, &iwire.ServiceError{Code: iwire.ServiceErrorCodeUnknownMethod}
}

func (f fixtureImage) Start(iwire.ImageRequest) (iwire.Admission, error) {
	file, err := os.OpenFile(f.calls, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return iwire.Admission{}, err
	}
	_, err = file.WriteString("image-start\n")
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return iwire.Admission{}, err
	}
	if f.crash {
		os.Exit(42)
	}
	return iwire.Admission{Outcome: iwire.StartOutcomeAccepted, Operation: "downstream-image", Host: "leaf", Model: "fixture-model", RetentionMs: 60000, IdleMs: 10000, RetainedDeltas: 16}, nil
}
func (f fixtureImage) Observe(operation string, cursor, _, _, _ int64) (iwire.DeltaPage, error) {
	if operation != "downstream-image" {
		return iwire.DeltaPage{Outcome: iwire.PageOutcomeUnknown}, nil
	}
	if f.progress && cursor == 0 {
		return iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{{Kind: iwire.DeltaKindImageProgress, ImageProgress: &iwire.ImageProgress{Message: "ready"}}}, Next: 1}, nil
	}
	return iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{}, Next: cursor, AtEnd: false}, nil
}
func (f fixtureImage) Cancel(operation string) (iwire.Cancellation, error) {
	if operation != "downstream-image" {
		return iwire.Cancellation{Outcome: iwire.CancelOutcomeUnknown}, nil
	}
	file, err := os.OpenFile(f.calls, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return iwire.Cancellation{}, err
	}
	_, err = file.WriteString("image-cancel\n")
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return iwire.Cancellation{}, err
	}
	return iwire.Cancellation{Outcome: iwire.CancelOutcomeCancelled}, nil
}

type fixtureInventory struct{ object bool }

const (
	attachedSnapshotGate    = "snapshot-gate"
	attachedSnapshotEntered = "snapshot-entered"
	attachedSnapshotRelease = "snapshot-release"
)

type blockedFixtureInventory struct {
	fixtureInventory
	dir string
}

func (f blockedFixtureInventory) Snapshot(cursor string, limit int64) (content.SourcePage, error) {
	_, err := os.Stat(filepath.Join(f.dir, attachedSnapshotGate))
	if errors.Is(err, os.ErrNotExist) {
		return (fixtureInventory{object: true}).Snapshot(cursor, limit)
	}
	if err != nil {
		return content.SourcePage{}, err
	}
	if err := os.WriteFile(filepath.Join(f.dir, attachedSnapshotEntered), nil, 0o600); err != nil {
		return content.SourcePage{}, err
	}
	deadline := time.Now().Add(fixtureClientTimeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(f.dir, attachedSnapshotRelease)); err == nil {
			return (fixtureInventory{object: true}).Snapshot(cursor, limit)
		} else if !errors.Is(err, os.ErrNotExist) {
			return content.SourcePage{}, err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return content.SourcePage{}, errors.New("attached fixture Snapshot not released")
}

func (fixtureInventory) Describe() (content.SourceDescription, error) {
	stores := []content.Store{
		{Name: "ollama", Program: "ollama", Rule: "fixture", Errors: []content.StoreError{}, Placement: content.PlacementLocal},
		{Name: "huggingface", Program: "huggingface", Rule: "fixture", Errors: []content.StoreError{}, Placement: content.PlacementLocal},
	}
	return content.SourceDescription{Outcome: content.SourceDescriptionOutcomeDescribed, Name: "fixture", Stores: stores,
		Schemes: []string{}, Capabilities: []string{}}, nil
}

func unavailableSourcePage() content.SourcePage {
	return content.SourcePage{Outcome: content.SourcePageOutcomeUnavailable, Stores: []content.Store{}, Manifests: []content.ManifestHolders{},
		Objects: []content.ObjectHolders{}, Dangling: []content.Dangling{}, Changes: []content.SourceChange{}}
}

// fixtureObject is the one model an object-holding fixture source lists, in
// its ollama store.
const fixtureObject = "fixture-tiny"

func (f fixtureInventory) Snapshot(string, int64) (content.SourcePage, error) {
	if !f.object {
		return unavailableSourcePage(), nil
	}
	description, _ := f.Describe()
	// A name-addressed manifest whose entry carries no digest: the inventory
	// has no per-object read to decide for it.
	manifest := content.Manifest{ID: strings.Repeat("cd", 32), Addressing: content.AddressingName, Kind: "model", Store: "ollama",
		Entries: []content.Entry{{Role: "weights", Size: 4096, MediaType: "application/octet-stream", Evidence: content.EvidenceNone,
			Locator: fixtureObject, Annotations: map[string]string{}}},
		Names: []content.Name{{Scheme: "ollama", Name: fixtureObject}}, Descriptor: map[string]string{}}
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Stores: description.Stores,
		Manifests: []content.ManifestHolders{{Manifest: manifest, Holds: []content.Hold{}}}, Objects: []content.ObjectHolders{},
		Dangling: []content.Dangling{}, Changes: []content.SourceChange{}, Complete: true, Cursor: "1"}, nil
}
func (fixtureInventory) Observe(string, int64, int64) (content.SourcePage, error) {
	return unavailableSourcePage(), nil
}
func (fixtureInventory) Verify(string) (content.SourcePage, error) {
	return unavailableSourcePage(), nil
}
func (fixtureInventory) Remove(string) (content.RemoveResult, error) {
	return content.RemoveResult{Outcome: content.RemoveOutcomeUnsupported, Holders: []content.Holder{}}, nil
}

func (f fixtureChat) Start(iwire.Request) (iwire.Admission, error) {
	if f.panics {
		panic("fixture chat start broke")
	}
	file, _ := os.OpenFile(f.calls, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if file != nil {
		_, _ = file.WriteString("start\n")
		_ = file.Close()
	}
	return iwire.Admission{Outcome: iwire.StartOutcomeAccepted, Operation: "downstream-fixture", Host: "leaf", Model: "fixture-model", RetentionMs: 60000, IdleMs: 10000, RetainedDeltas: 16}, nil
}
func (f fixtureChat) Observe(operation string, cursor, _, _, _ int64) (iwire.DeltaPage, error) {
	if operation != "downstream-fixture" {
		return iwire.DeltaPage{Outcome: iwire.PageOutcomeUnknown, Deltas: []iwire.Delta{}, Next: cursor}, nil
	}
	if f.delayed {
		time.Sleep(2500 * time.Millisecond)
	}
	part := iwire.Part{Kind: iwire.PartKindText, Text: "mediated"}
	end := iwire.Reply{Outcome: iwire.ReplyOutcomeCompleted, StopReason: iwire.StopReasonEnd, Message: iwire.Message{Role: iwire.RoleAssistant, Parts: []iwire.Part{part}}, Host: "leaf", Model: "fixture-model"}
	return iwire.DeltaPage{Outcome: iwire.PageOutcomePage, Deltas: []iwire.Delta{{Sequence: 0, Kind: iwire.DeltaKindPart, Index: 0, Part: &part}, {Sequence: 1, Kind: iwire.DeltaKindEnd, End: &end}}, Next: 2, AtEnd: true}, nil
}
func (fixtureChat) Cancel(string) (iwire.Cancellation, error) {
	return iwire.Cancellation{Outcome: iwire.CancelOutcomeInvalid}, nil
}

// copyTestBinary copies this test binary to a program path of its own, so the
// command line (this process) never declares its own program.
func copyTestBinary(t *testing.T, name string) string {
	t.Helper()
	self := testProgram(t)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	target := filepath.Join(t.TempDir(), name)
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return identity.CanonicalProgramPath(filepath.Clean(trustedpathtest.PlaceFile(t, target)))
}

func runProvider(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out, diagnostics strings.Builder
	err := providerCommand(withRuntimeProgram(t, args), &out, &diagnostics)
	return out.String() + diagnostics.String(), err
}

func providerStates(t *testing.T, endpoint []string) map[string]fwire.DeclarationState {
	t.Helper()
	out, err := runProvider(t, append([]string{"list", "--json"}, endpoint...)...)
	if err != nil {
		t.Fatalf("provider list: %v\n%s", err, out)
	}
	var list fwire.DeclarationList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("provider list json: %v\n%s", err, out)
	}
	states := map[string]fwire.DeclarationState{}
	for _, p := range list.Declarations {
		states[p.Declaration.Name] = p
	}
	return states
}

// awaitProviderState waits on registry@1 Observe until reached accepts the
// named declaration's state; listed is false while the registry lists no
// such declaration. Each change of the registry's readings wakes the wait.
// reached returns a failure for a state from which the expected one cannot
// come, and the test fails at once with that state. A wait whose state stops
// changing fails at the test's wait deadline with the last state read and
// the goroutines.
func awaitProviderState(t *testing.T, endpoint, name, what string, reached func(state fwire.DeclarationState, listed bool) (bool, string)) fwire.DeclarationState {
	t.Helper()
	call, cancel := testWaitContext(t, context.Background())
	defer cancel()
	registry, err := fixtureMachine(t, endpoint).ResolveRegistry(call, client.Requirements{})
	if err != nil {
		t.Fatalf("%s: registry: %v", what, err)
	}
	cursor := ""
	var last fwire.DeclarationState
	for {
		observed, err := registry.WithContext(call).Observe(cursor, maxObserveWait)
		if call.Err() != nil {
			dumpGoroutines()
			t.Fatalf("%s did not happen by the test's deadline; last reading %+v", what, last)
		}
		if err != nil || observed.Outcome != fwire.DeclarationListOutcomePage {
			t.Fatalf("%s: registry Observe: %v %v", what, observed.Outcome, err)
		}
		cursor = observed.Cursor
		i := slices.IndexFunc(observed.Declarations, func(state fwire.DeclarationState) bool { return state.Declaration.Name == name })
		last = fwire.DeclarationState{}
		if i >= 0 {
			last = observed.Declarations[i]
		}
		done, failure := reached(last, i >= 0)
		if failure != "" {
			t.Fatalf("%s: %s; reading %+v", what, failure, last)
		}
		if done {
			return last
		}
	}
}

func eventually(t *testing.T, within time.Duration, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func pids(t *testing.T, dir string) []int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, e := range entries {
		if pid, err := strconv.Atoi(e.Name()); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func answers(t *testing.T, endpoint string) bool {
	t.Helper()
	return answersAt(mustProviderEndpoint(t, endpoint))
}

func answersAt(endpoint string) bool {
	c, err := listen.Dial(endpoint)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Pin the owned fixture while it is alive, before the runtime withdraws it.
// Windows Wait uses an independent process handle; Unix observes exit without
// racing the supervisor's wait/reap of its own child.
func fixtureExitProof(t *testing.T, pid int) func() {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatalf("pin fixture process %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = process.Release() })
	return func() {
		t.Helper()
		if runtime.GOOS != "windows" {
			eventually(t, 10*time.Second, "owned fixture PID exiting", func() bool {
				err := process.Signal(syscall.Signal(0))
				return errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone)
			})
			return
		}
		done := make(chan error, 1)
		go func() {
			state, err := process.Wait()
			if err == nil && (state == nil || !state.Exited()) {
				err = errors.New("fixture process has no exit state")
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("fixture PID %d exit: %v", pid, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("fixture PID %d did not exit within 10s of Withdraw", pid)
		}
	}
}

func newFixturePID(t *testing.T, dir string, previous []int) int {
	t.Helper()
	var added []int
	for _, pid := range pids(t, dir) {
		known := false
		for _, old := range previous {
			known = known || pid == old
		}
		if !known {
			added = append(added, pid)
		}
	}
	if len(added) != 1 {
		t.Fatalf("new fixture PIDs %v after %v", added, previous)
	}
	return added[0]
}

// This uses the existing isolated runtime and copied provider/app test binary
// to exercise image@1 through the public mediated endpoint. The child never
// loads an engine or writes an image.
func TestOnDemandImageDeniedCancelledAndLostStart(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	for _, scenario := range []struct{ name, kind string }{
		{"cancel", "image-blocked"},
		{"idle-before-cancel", "image-blocked"},
		{"lost-start", "image-crash-start"},
		{"before-ready", "image-exit-before-ready"},
		{"withdraw-active", "image-blocked"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			program := copyTestBinary(t, "oa-fixture-image-provider")
			app := copyTestBinary(t, "oa-fixture-image-app")
			stranger := copyTestBinary(t, "oa-fixture-image-stranger")
			pidDir := t.TempDir()
			name := fmt.Sprintf("image-%d", time.Now().UnixNano()%1_000_000_000)
			options, _ := isolatedRuntime(t)
			if err := os.MkdirAll(filepath.Join(options.stateDir, "inference"), 0700); err != nil {
				t.Fatal(err)
			}
			// The ownership/cancellation sequence launches two bounded client
			// processes. Keep its operation active throughout those calls; the
			// independent production idle timer is exercised separately below.
			idle := 2 * fixtureClientTimeout
			fixtureKind, startMode := scenario.kind, "start"
			if scenario.name == "idle-before-cancel" || scenario.name == "withdraw-active" {
				fixtureKind, startMode = "image-idle", "start-observed"
			}
			// The app's readiness Observe returns its page before the end,
			// so the operation waits the resume idle (INF-Q3); this scenario
			// shortens both; zero leaves the provider's default.
			resumeIdle := time.Duration(0)
			if scenario.name == "idle-before-cancel" {
				idle, resumeIdle = 100*time.Millisecond, 100*time.Millisecond
			}
			// Ended operations stay readable for the rest of the test: each
			// later client is a fresh process, and a loaded machine starts one
			// slower than any fixed retention.
			retention := 10 * time.Minute // bounded fallback for go test -timeout=0
			if deadline, ok := t.Deadline(); ok {
				retention = time.Until(deadline) + time.Millisecond
			}
			config := fmt.Sprintf(`{"retention_ms":%d,"idle_ms":%d,"resume_idle_ms":%d}`, retention.Milliseconds(), idle.Milliseconds(), resumeIdle.Milliseconds())
			if err := os.WriteFile(filepath.Join(options.stateDir, "inference", inferenceHostsFile), []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			startInferenceRuntime(t, options)
			cliEndpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
			self := testProgram(t)
			self = identity.CanonicalProgramPath(filepath.Clean(self))
			add := []string{"add", name, "--program", program, "--provider-endpoint", name, "--contract", inference.ImageContract,
				"--profiles", "image", "--guarantee", fixtureGuarantee, "--model", "fixture-model", "--arg", providerFixtureArg, "--arg", fixtureKind,
				"--arg", "{endpoint}", "--arg", pidDir, "--arg", self}
			if out, err := runProvider(t, append(add, cliEndpoint...)...); err != nil {
				t.Fatalf("add image fixture: %v\n%s", err, out)
			}
			ctx, cancel := runtimeTestContext(t, context.Background())
			defer cancel()
			resolved, err := resolution.NewUnverifiedClient(options.endpoint, 5*time.Second).Resolve(ctx, fwire.ResolveRequest{
				Capability: "abstraction.inference", Contracts: []string{inference.ImageContract}, Guarantees: []string{fixtureGuarantee}, Scope: fwire.ScopeLocal})
			if err != nil || resolved.Status != fwire.ResolutionStatusResolved || resolved.Reference == nil || resolved.Reference.Provider != name {
				t.Fatalf("mediated image resolution: %+v reference=%+v, %v", resolved, resolved.Reference, err)
			}
			if len(pids(t, pidDir)) != 0 {
				t.Fatal("resolution launched image provider")
			}
			type imageResult struct {
				Start     string `json:"start"`
				Cancel    string `json:"cancel"`
				End       string `json:"end"`
				Reason    string `json:"reason"`
				Operation string `json:"operation"`
				ElapsedMs int64  `json:"elapsed_ms"`
			}
			runApp := func(executable, mode, operation string) imageResult {
				path := filepath.Join(t.TempDir(), "result.json")
				if output, err := exec.Command(executable, mediatedImageFixtureArg, resolved.Reference.Endpoint, mode, operation, path).CombinedOutput(); err != nil {
					t.Fatalf("%s image fixture: %v: %s", mode, err, output)
				}
				var result imageResult
				raw, err := os.ReadFile(path)
				if err != nil || json.Unmarshal(raw, &result) != nil {
					t.Fatalf("image fixture result %q: %v", raw, err)
				}
				return result
			}
			setCompleteRule(t, options.endpoint, app, name, false)
			denied := runApp(app, "start", "")
			if denied.Start != iwire.StartOutcomeNotPermitted.String() || denied.Operation != "" || len(pids(t, pidDir)) != 0 {
				t.Fatalf("denied valid image request launched provider: %+v pids=%v", denied, pids(t, pidDir))
			}
			setCompleteRule(t, options.endpoint, app, name, true)
			gwGrant(t, options, app, contentWriteAction, "output:image")
			gwGrant(t, options, app, contentReadAction, "output:image")
			if scenario.kind == "image-exit-before-ready" {
				// The provider exits with status 42 before it listens, every
				// time it is launched, so it is never ready. After three
				// launches in a row end that way the supervisor stops
				// relaunching it (providerStartFailure; R34 live test D1:
				// Lemonade without Setup crash-looped while a picture waited
				// without end). The first Start observes its own launch exit.
				// Its deadline can still end first on a slow machine.
				failed := runApp(app, "start", "")
				if failed.Start != iwire.StartOutcomeUnavailable.String() || failed.Operation != "" ||
					failed.Reason != "provider:closed" && failed.Reason != "activating:"+name {
					t.Fatalf("provider exit before readiness: %+v", failed)
				}
				eventuallyInTest(t, "the supervisor stopping after failed starts", func() bool {
					state := providerStates(t, cliEndpoint)[name]
					return state.Readiness == fwire.DeclarationReadinessNotReady && strings.HasPrefix(state.Why, "start_failed:exited:exit status 42")
				})
				launched := len(pids(t, pidDir))
				if launched != 3 {
					t.Fatalf("the supervisor launched %d times before stopping, want 3", launched)
				}
				// Stopped means stopped: no relaunch while nothing asks for it.
				// A negative wait: nothing may happen within these 2 seconds.
				time.Sleep(2 * time.Second)
				if again := len(pids(t, pidDir)); again != launched {
					t.Fatalf("a stopped provider was relaunched: %d launches after %d", again, launched)
				}
				// The next Start is refused at once with the stopped
				// provider's word, routed by the router itself.
				next := runApp(app, "start", "")
				if next.Start != iwire.StartOutcomeNoHost.String() || next.Reason != "start_failed:"+name || next.Operation != "" {
					t.Fatalf("Start onto a stopped provider: %+v", next)
				}
				if again := len(pids(t, pidDir)); again != launched {
					t.Fatalf("a refused Start relaunched the stopped provider: %d launches", again)
				}
				// The router lists the provider's model as not servable.
				call, cancel := runtimeTestContext(t, context.Background())
				defer cancel()
				routes, err := fixtureMachine(t, options.endpoint).ResolveRouter(call, client.Requirements{Scope: client.ScopeLocal})
				if err != nil {
					t.Fatal(err)
				}
				snapshot, err := routes.WithContext(call).Models(true)
				if err != nil {
					t.Fatal(err)
				}
				listed := 0
				for _, family := range snapshot.Models {
					for _, alias := range family.Names {
						if alias.Host == name {
							listed++
							if alias.Servable {
								t.Fatalf("a stopped provider's model is listed servable: %+v", alias)
							}
						}
					}
				}
				if listed != 1 {
					t.Fatalf("the stopped provider's model is listed %d times: %+v", listed, snapshot.Models)
				}
				hosts, err := routes.WithContext(call).Hosts(true)
				if err != nil {
					t.Fatal(err)
				}
				for _, host := range hosts.Hosts {
					// The caller's projection may name its own standing
					// instead of the host's reason; servable stays false.
					if host.Host == name && host.Servable {
						t.Fatalf("stopped provider host %+v", host)
					}
				}
				if calls, _ := os.ReadFile(filepath.Join(pidDir, "calls")); len(calls) != 0 {
					t.Fatalf("failed startup dispatched image Start: %q", calls)
				}
				return
			}
			admitted := startPastActivation(t, func() imageResult { return runApp(app, startMode, "") }, func(r imageResult) bool {
				return r.Start == iwire.StartOutcomeUnavailable.String() && r.Reason == "activating:"+name
			})
			if admitted.Start != iwire.StartOutcomeAccepted.String() || admitted.Operation == "" || len(pids(t, pidDir)) == 0 {
				t.Fatalf("authorized image not admitted: %+v pids=%v", admitted, pids(t, pidDir))
			}
			callsPath := filepath.Join(pidDir, "calls")
			if scenario.name == "withdraw-active" {
				exited := fixtureExitProof(t, newFixturePID(t, pidDir, nil))
				if out, err := runProvider(t, append([]string{"remove", name}, cliEndpoint...)...); err != nil {
					t.Fatalf("withdraw active fixture: %v\n%s", err, out)
				}
				// The open picture keeps its provider until it ends; new work is
				// refused at once.
				if _, listed := providerStates(t, cliEndpoint)[name]; listed {
					t.Fatal("withdrawn active fixture remains listed")
				}
				if !answersAt(resolved.Reference.Endpoint) {
					t.Fatal("withdrawal closed the active operation's mediation route")
				}
				if next := runApp(app, "start", ""); next.Start != iwire.StartOutcomeNoHost.String() || next.Operation != "" {
					t.Fatalf("new Start after withdrawal: %+v", next)
				}
				if outsider := runApp(stranger, "cancel", admitted.Operation); outsider.Cancel != iwire.CancelOutcomeUnknown.String() {
					t.Fatalf("stranger cancellation after withdrawal: %+v", outsider)
				}
				if owner := runApp(app, "cancel", admitted.Operation); owner.Cancel != iwire.CancelOutcomeCancelled.String() {
					t.Fatalf("owner cancellation after withdrawal: %+v", owner)
				}
				if end := runApp(app, "terminal", admitted.Operation); end.End != iwire.ReplyOutcomeCancelled.String() {
					t.Fatalf("withdrawn operation after its cancellation: %+v", end)
				}
				exited()
				return
			}
			if scenario.kind == "image-blocked" {
				if scenario.name == "idle-before-cancel" {
					// Wait without Observe until the watchdog has cancelled the
					// upstream. Starting an observer earlier would reset idle.
					eventuallyInTest(t, "unobserved image idle cancellation", func() bool {
						calls, _ := os.ReadFile(callsPath)
						return strings.Count(string(calls), "image-cancel\n") == 1
					})
					// Read the terminal before cancelling: its idle reason proves
					// that an already-ended operation must answer Ended.
					if end := runApp(app, "terminal", admitted.Operation); end.End != iwire.ReplyOutcomeCancelled.String() || end.Reason != "idle" {
						t.Fatalf("idle terminal before cancellation: %+v", end)
					}
					if owner := runApp(app, "cancel", admitted.Operation); owner.Cancel != iwire.CancelOutcomeEnded.String() || owner.End != iwire.ReplyOutcomeCancelled.String() || owner.Reason != "idle" {
						t.Fatalf("cancellation after idle terminal: %+v", owner)
					}
					if calls, _ := os.ReadFile(callsPath); strings.Count(string(calls), "image-start\n") != 1 || strings.Count(string(calls), "image-cancel\n") != 1 {
						t.Fatalf("idle cancellation did not reach one owned operation: %q", calls)
					}
					return
				}
				if outsider := runApp(stranger, "cancel", admitted.Operation); outsider.Cancel != iwire.CancelOutcomeUnknown.String() {
					t.Fatalf("foreign program cancelled owned image: %+v", outsider)
				}
				if owner := runApp(app, "cancel", admitted.Operation); owner.Cancel != iwire.CancelOutcomeCancelled.String() {
					t.Fatalf("public image cancellation: %+v", owner)
				}
				if end := runApp(app, "terminal", admitted.Operation); end.End != iwire.ReplyOutcomeCancelled.String() {
					t.Fatalf("cancel terminal: %+v", end)
				}
				if calls, _ := os.ReadFile(callsPath); strings.Count(string(calls), "image-start\n") != 1 || strings.Count(string(calls), "image-cancel\n") != 1 {
					t.Fatalf("cancel did not reach one owned operation: %q", calls)
				}
			} else {
				end := runApp(app, "terminal", admitted.Operation)
				if end.End != iwire.ReplyOutcomeUnavailable.String() || end.Reason != "native:start_unknown" {
					t.Fatalf("lost Start lacked typed unavailable outcome: %+v", end)
				}
				if calls, _ := os.ReadFile(callsPath); strings.Count(string(calls), "image-start\n") != 1 {
					t.Fatalf("ambiguous image Start replayed: %q", calls)
				}
			}
		})
	}
}

// An on-demand provider stays idle through resolution and a denied Start;
// its first admitted call launches it. A crash restarts the child while the
// OA mediator stays resolvable; removal ends the child, and a program cannot
// declare itself.
func TestOnDemandProviderStartsRestartsAndStops(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	program := copyTestBinary(t, "oa-fixture-provider")
	pidDir := t.TempDir()
	name := fmt.Sprintf("fixture-%d", time.Now().UnixNano()%1_000_000_000)
	options, _ := isolatedRuntime(t)
	if err := os.MkdirAll(filepath.Join(options.stateDir, "inference"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The ended operation keeps the withdrawn generation reachable throughout
	// this native-process journey. Expiry is exercised with a controlled clock
	// in TestProviderMediationClosesAfterLastRetainedOperationExpires.
	retention := 10 * time.Minute // bounded fallback for go test -timeout=0
	if deadline, ok := t.Deadline(); ok {
		retention = time.Until(deadline) + time.Millisecond
	}
	config := fmt.Sprintf(`{"retention_ms":%d}`, retention.Milliseconds())
	if err := os.WriteFile(filepath.Join(options.stateDir, "inference", inferenceHostsFile), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	startInferenceRuntime(t, options)
	// Each command call takes its bound from the test's remaining wait.
	endpoint := func() []string { return []string{"--endpoint", options.endpoint, "--timeout", testWaitFlag(t)} }

	self := testProgram(t)
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	out, err := runProvider(t, append([]string{"add", "self", "--program", self, "--provider-endpoint", name + "-self", "--contract", inference.Contract}, endpoint()...)...)
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitRefusedCall || !strings.Contains(err.Error(), "program:self") {
		t.Fatalf("a program declaring itself: %v\n%s", err, out)
	}

	addArgs := []string{"add", name, "--program", program, "--provider-endpoint", name, "--contract", inference.Contract,
		"--guarantee", fixtureGuarantee, "--model", "fixture-model", "--arg", providerFixtureArg, "--arg", "chat-delayed", "--arg", "{endpoint}", "--arg", pidDir, "--arg", self}
	out, err = runProvider(t, append(addArgs, endpoint()...)...)
	if err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	if state := providerStates(t, endpoint())[name]; state.Readiness != fwire.DeclarationReadinessIdle || state.DeclaredBy == "" || len(pids(t, pidDir)) != 0 {
		t.Fatalf("before any resolution: %+v, launched %v", state, pids(t, pidDir))
	}
	resolve := func() fwire.ResolveResult {
		call, cancel := runtimeTestContext(t, context.Background())
		defer cancel()
		result, err := resolution.NewUnverifiedClient(options.endpoint, 5*time.Second).Resolve(call, fwire.ResolveRequest{Capability: "abstraction.inference",
			Contracts: []string{inference.Contract}, Guarantees: []string{fixtureGuarantee}, Scope: fwire.ScopeLocal})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	resolved := resolve()
	if resolved.Status != fwire.ResolutionStatusResolved {
		t.Fatalf("mediator resolution %+v", resolved)
	}
	if ref := resolved.Reference; ref.Provider != name || ref.Endpoint == options.endpoint+"-inference" || ref.Endpoint == mustProviderEndpoint(t, name) || ref.Contract != inference.Contract {
		t.Fatalf("resolved %+v", ref)
	}
	mediatedEndpoint := resolved.Reference.Endpoint
	if launched := pids(t, pidDir); len(launched) != 0 || providerStates(t, endpoint())[name].Readiness != fwire.DeclarationReadinessIdle {
		t.Fatalf("resolution started downstream provider: %v, state %+v", launched, providerStates(t, endpoint())[name])
	}
	appProgram := copyTestBinary(t, "oa-mediated-app")
	type mediatedResult struct {
		DirectRefused bool                `json:"direct_refused"`
		StartOutcome  iwire.StartOutcome  `json:"start_outcome"`
		Outcome       *iwire.ReplyOutcome `json:"outcome,omitempty"`
		Operation     string              `json:"operation"`
		Reason        string              `json:"reason"`
	}
	runApp := func(label, endpoint string) mediatedResult {
		resultPath := filepath.Join(t.TempDir(), label+".json")
		if output, err := exec.Command(appProgram, mediatedAppFixtureArg, endpoint, mustProviderEndpoint(t, name), resultPath, self).CombinedOutput(); err != nil {
			t.Fatalf("%s application: %v: %s", label, err, output)
		}
		var result mediatedResult
		raw, err := os.ReadFile(resultPath)
		if err != nil || json.Unmarshal(raw, &result) != nil {
			t.Fatalf("%s result %q: %v", label, raw, err)
		}
		return result
	}
	type operationResult struct {
		Observe iwire.PageOutcome   `json:"observe"`
		Cancel  iwire.CancelOutcome `json:"cancel"`
		Error   bool                `json:"error"`
	}
	runOperation := func(program, label, operation string) operationResult {
		resultPath := filepath.Join(t.TempDir(), label+".json")
		if output, err := exec.Command(program, mediatedOperationFixtureArg, mediatedEndpoint, operation, resultPath).CombinedOutput(); err != nil {
			t.Fatalf("%s operation application: %v: %s", label, err, output)
		}
		var result operationResult
		raw, err := os.ReadFile(resultPath)
		if err != nil || json.Unmarshal(raw, &result) != nil {
			t.Fatalf("%s operation result %q: %v", label, raw, err)
		}
		return result
	}
	setCompleteRule(t, options.endpoint, appProgram, name, false)
	denied := runApp("denied", mediatedEndpoint)
	if !denied.DirectRefused || denied.StartOutcome != iwire.StartOutcomeNotPermitted {
		t.Fatalf("denied result %+v", denied)
	}
	if calls, _ := os.ReadFile(filepath.Join(pidDir, "calls")); len(calls) != 0 {
		t.Fatalf("denied caller reached provider: %q", calls)
	}
	if launched := pids(t, pidDir); len(launched) != 0 {
		t.Fatalf("denied Start launched downstream provider: %v", launched)
	}
	setCompleteRule(t, options.endpoint, appProgram, name, true)
	activating := func(r mediatedResult) bool {
		return r.StartOutcome == iwire.StartOutcomeUnavailable && r.Reason == "activating:"+name
	}
	mediated := startPastActivation(t, func() mediatedResult { return runApp("mediated", mediatedEndpoint) }, activating)
	if !mediated.DirectRefused || mediated.StartOutcome != iwire.StartOutcomeAccepted || mediated.Outcome == nil || *mediated.Outcome != iwire.ReplyOutcomeCompleted || mediated.Operation == "" || mediated.Operation == "downstream-fixture" {
		t.Fatalf("mediated result %+v", mediated)
	}
	if calls, _ := os.ReadFile(filepath.Join(pidDir, "calls")); strings.Count(string(calls), "start\n") != 1 {
		t.Fatalf("permitted caller reached provider %q", calls)
	}
	launched := pids(t, pidDir)
	if len(launched) != 1 || providerStates(t, endpoint())[name].Readiness != fwire.DeclarationReadinessReady {
		t.Fatalf("admission did not launch provider: %v, state %+v", launched, providerStates(t, endpoint())[name])
	}

	child, err := os.FindProcess(launched[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Kill(); err != nil {
		t.Fatal(err)
	}
	// A restart counted is a crash noticed, also when the relaunched child
	// reads ready again before the wait's first reading.
	awaitProviderState(t, options.endpoint, name, "the crash being noticed", func(s fwire.DeclarationState, listed bool) (bool, string) {
		if !listed {
			return false, "the declaration left the registry"
		}
		return s.Readiness != fwire.DeclarationReadinessReady || s.Restarts > 0, ""
	})
	// The OA mediator stays resolvable while the downstream provider restarts.
	if result := resolve(); result.Status != fwire.ResolutionStatusResolved || result.Reference.Endpoint != mediatedEndpoint {
		t.Fatalf("mediator after downstream crash %+v", result)
	}
	// Restarts and launches only grow, and a supervisor that ended on an
	// unconfirmed exit or stopped after failed starts launches nothing more
	// on its own: each of those fails the wait when it is read.
	awaitProviderState(t, options.endpoint, name, "the provider restarting", func(s fwire.DeclarationState, listed bool) (bool, string) {
		launched := pids(t, pidDir)
		switch {
		case !listed:
			return false, "the declaration left the registry"
		case s.Restarts > 1 || len(launched) > 2:
			return false, fmt.Sprintf("the provider restarted more than once; launched %v", launched)
		case strings.HasPrefix(s.Why, "exit-unconfirmed:"), strings.HasPrefix(s.Why, "stop-unconfirmed:"):
			return false, "supervision ended on an unconfirmed exit"
		case strings.HasPrefix(s.Why, startFailedPrefix):
			return false, "the supervisor stopped relaunching"
		}
		return s.Readiness == fwire.DeclarationReadinessReady && s.Restarts == 1 && len(launched) == 2, ""
	})
	eventuallyInTest(t, "the restarted provider returning to the catalogue", func() bool {
		resolved = resolve()
		return resolved.Status == fwire.ResolutionStatusResolved
	})
	if resolved.Reference.Endpoint != mediatedEndpoint {
		t.Fatalf("ordinary restart changed mediated endpoint from %q to %q", mediatedEndpoint, resolved.Reference.Endpoint)
	}

	childEndpoint, err := os.ReadFile(filepath.Join(pidDir, "endpoint"))
	if err != nil || !answersAt(string(childEndpoint)) {
		t.Fatalf("restarted provider endpoint was not live: %q %v", childEndpoint, err)
	}
	exited := fixtureExitProof(t, newFixturePID(t, pidDir, launched))
	out, err = runProvider(t, append([]string{"remove", name}, endpoint()...)...)
	if err != nil {
		t.Fatalf("provider remove: %v\n%s", err, out)
	}
	if _, listed := providerStates(t, endpoint())[name]; listed {
		t.Fatal("a removed provider is still listed")
	}
	exited()
	eventuallyInTest(t, "the removed provider's child ending", func() bool { return !answersAt(string(childEndpoint)) })
	if !answersAt(mediatedEndpoint) {
		t.Fatal("withdrawal stranded the accepted OA operation")
	}
	ownerResult := runOperation(appProgram, "owner-retained", mediated.Operation)
	if ownerResult.Error || ownerResult.Observe != iwire.PageOutcomePage || ownerResult.Cancel != iwire.CancelOutcomeEnded {
		t.Fatalf("owner retained operation %+v", ownerResult)
	}
	strangerProgram := copyTestBinary(t, "oa-mediated-stranger")
	strangerResult := runOperation(strangerProgram, "stranger", mediated.Operation)
	if strangerResult.Error || strangerResult.Observe != iwire.PageOutcomeUnknown || strangerResult.Cancel != iwire.CancelOutcomeUnknown {
		t.Fatalf("stranger operation access %+v", strangerResult)
	}
	if next := runApp("withdrawn", mediatedEndpoint); next.StartOutcome != iwire.StartOutcomeNoHost || next.Operation != "" {
		t.Fatalf("new Start after withdrawal: %+v", next)
	}

	// A redeclaration has a fresh binding generation and endpoint. Work sent to
	// the stale endpoint is refused before the replacement provider is started.
	out, err = runProvider(t, append(addArgs, endpoint()...)...)
	if err != nil {
		t.Fatalf("provider re-add: %v\n%s", err, out)
	}
	stale := runApp("stale", mediatedEndpoint)
	if stale.StartOutcome != iwire.StartOutcomeNoHost || stale.Operation != "" {
		t.Fatalf("stale mediated endpoint reached replacement binding: %+v", stale)
	}
	if calls, _ := os.ReadFile(filepath.Join(pidDir, "calls")); strings.Count(string(calls), "start\n") != 1 {
		t.Fatalf("stale endpoint reached replacement provider: %q", calls)
	}
	resolved = resolve()
	if resolved.Status != fwire.ResolutionStatusResolved {
		t.Fatalf("replacement mediator resolution %+v", resolved)
	}
	if resolved.Reference.Endpoint == mediatedEndpoint {
		t.Fatalf("replacement reused stale endpoint %q", mediatedEndpoint)
	}
	if len(pids(t, pidDir)) != 2 {
		t.Fatalf("replacement resolution launched downstream provider: %v", pids(t, pidDir))
	}
	previousPIDs := pids(t, pidDir)
	replaced := startPastActivation(t, func() mediatedResult { return runApp("replacement", resolved.Reference.Endpoint) }, activating)
	if replaced.StartOutcome != iwire.StartOutcomeAccepted || replaced.Outcome == nil || *replaced.Outcome != iwire.ReplyOutcomeCompleted {
		t.Fatalf("replacement result %+v", replaced)
	}
	if calls, _ := os.ReadFile(filepath.Join(pidDir, "calls")); strings.Count(string(calls), "start\n") != 2 {
		t.Fatalf("replacement calls %q", calls)
	}
	replacementExited := fixtureExitProof(t, newFixturePID(t, pidDir, previousPIDs))
	out, err = runProvider(t, append([]string{"remove", name}, endpoint()...)...)
	if err != nil {
		t.Fatalf("replacement remove: %v\n%s", err, out)
	}
	replacementExited()
	if result := resolve(); result.Status != fwire.ResolutionStatusUnmetRequirements {
		t.Fatalf("resolution after replacement removal %+v", result)
	}
}

// A running provider whose process is another program than the declaration's
// is refused and never offered.
func TestAProviderRunningAnotherProgramIsRefused(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	self := testProgram(t)
	declared := copyTestBinary(t, "oa-declared-provider")
	pidDir := t.TempDir()
	name := fmt.Sprintf("impostor-%d", time.Now().UnixNano()%1_000_000_000)
	impostor := exec.Command(self, providerFixtureArg, "chat", mustProviderEndpoint(t, name), pidDir, self)
	if err := impostor.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { impostor.Process.Kill(); impostor.Wait() })
	eventually(t, 10*time.Second, "the impostor listening", func() bool { return answers(t, name) })

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	out, err := runProvider(t, append([]string{"add", name, "--program", declared, "--provider-endpoint", name, "--contract", inference.Contract,
		"--guarantee", fixtureGuarantee, "--model", "fixture-model", "--activate", "attach"}, endpoint...)...)
	if err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	var state fwire.DeclarationState
	eventually(t, 10*time.Second, "the attached provider being probed", func() bool {
		state = providerStates(t, endpoint)[name]
		return state.Readiness == fwire.DeclarationReadinessRefused
	})
	if !strings.HasPrefix(state.Why, "program:") {
		t.Fatalf("refusal %+v", state)
	}
	call, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := resolution.NewUnverifiedClient(options.endpoint, 5*time.Second).Resolve(call, fwire.ResolveRequest{Capability: "abstraction.inference",
		Contracts: []string{inference.Contract}, Guarantees: []string{fixtureGuarantee}, Scope: fwire.ScopeLocal})
	if err != nil || result.Status != fwire.ResolutionStatusNotReady || result.Reference != nil {
		t.Fatalf("resolution of a refused provider %+v %v", result, err)
	}
}

// Declarations are validated field by field.
func TestProviderDeclarationValidation(t *testing.T) {
	for _, name := range []string{"model", "owner/model", "registry.example/owner/model:tag", "模型/聊天"} {
		if !validProviderModel(name) {
			t.Fatalf("common model name %q refused", name)
		}
	}
	program := filepath.Join(t.TempDir(), "provider")
	good := providerDeclaration{Name: "local-llm", Program: program, Arguments: []string{"serve", "{endpoint}"}, Endpoint: "local-llm.v1",
		Transport: transportNative, Contracts: []string{inference.Contract}, Activation: "on_demand"}
	for _, c := range []struct {
		edit  func(*providerDeclaration)
		field string
	}{
		{func(*providerDeclaration) {}, ""},
		{func(d *providerDeclaration) { d.Name = "Local" }, "name"},
		{func(d *providerDeclaration) { d.Program = "provider" }, "program"},
		{func(d *providerDeclaration) { d.Arguments = []string{""} }, "arguments"},
		{func(d *providerDeclaration) { d.Endpoint = `\\.\pipe\x` }, "endpoint"},
		{func(d *providerDeclaration) { d.Transport = "http" }, "transport"},
		{func(d *providerDeclaration) { d.Contracts = []string{"abstraction.job/acceptance"} }, "contracts"},
		{func(d *providerDeclaration) { d.Contracts = nil }, "contracts"},
		{func(d *providerDeclaration) { d.Guarantees = []string{"g", "g"} }, "guarantees"},
		{func(d *providerDeclaration) { d.Models = []string{"owner/model", "owner/model"} }, "models"},
		{func(d *providerDeclaration) { d.Models = []string{"owner/\nmodel"} }, "models"},
		{func(d *providerDeclaration) { d.Models = []string{strings.Repeat("m", 257)} }, "models"},
		{func(d *providerDeclaration) { d.Resources = []string{"profile:vision"} }, "resources"},
		{func(d *providerDeclaration) { d.Resources = []string{"account:x"} }, "resources"},
		{func(d *providerDeclaration) { d.Remote = &inferenceRemoteTrust{ServerName: "lab"} }, "remote"},
		{func(d *providerDeclaration) {
			d.Transport, d.Program, d.Arguments, d.Endpoint, d.Activation = transportRemote, "", nil, "tls://lab.test:9443", "remote"
		}, "remote"},
		{func(d *providerDeclaration) {
			d.Transport, d.Program, d.Arguments, d.Endpoint, d.Activation = transportRemote, "", nil, "lab", "remote"
		}, "endpoint"},
		{func(d *providerDeclaration) { d.Activation = "always" }, "activation"},
	} {
		d := good
		c.edit(&d)
		if got := validProviderDeclaration(d); got != c.field {
			t.Fatalf("%+v: invalid %q, want %q", d, got, c.field)
		}
	}
}

func TestProviderDeclarationTransportBoundary(t *testing.T) {
	for _, tc := range []struct {
		word string
		want fwire.DeclarationTransport
	}{
		{transportNative, fwire.DeclarationTransportNative},
		{transportRemote, fwire.DeclarationTransportRemote},
	} {
		got := (providerDeclaration{Transport: tc.word}).wire().Transport
		if got != tc.want {
			t.Fatalf("wire transport for %q = %v, want %v", tc.word, got, tc.want)
		}
		if roundtrip := declarationOf(fwire.Declaration{Transport: got}).Transport; roundtrip != tc.word {
			t.Fatalf("stored transport for %q = %q", tc.word, roundtrip)
		}
	}
}

// A provider built before endpoint@1 answers Describe unknown_service: it reads
// unreachable with why describe:unknown_service and is never offered.
func TestAnOldProviderWithoutDescribeReadsUnreachable(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	program := copyTestBinary(t, "oa-old-provider")
	self := testProgram(t)
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	name := fmt.Sprintf("old-%d", time.Now().UnixNano()%1_000_000_000)
	old := exec.Command(program, providerFixtureArg, "old", mustProviderEndpoint(t, name), t.TempDir(), self)
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { old.Process.Kill(); old.Wait() })
	eventually(t, 10*time.Second, "the old provider listening", func() bool { return answers(t, name) })

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	out, err := runProvider(t, append([]string{"add", name, "--program", program, "--provider-endpoint", name, "--contract", inference.Contract,
		"--guarantee", fixtureGuarantee, "--model", "fixture-model", "--activate", "attach"}, endpoint...)...)
	if err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	var state fwire.DeclarationState
	eventually(t, 10*time.Second, "the old provider being probed", func() bool {
		state = providerStates(t, endpoint)[name]
		return state.Why != "not probed yet"
	})
	if state.Readiness != fwire.DeclarationReadinessUnreachable || state.Why != "describe:unknown_service" || len(state.Described) != 0 {
		t.Fatalf("old provider %+v", state)
	}
	call, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := resolution.NewUnverifiedClient(options.endpoint, 5*time.Second).Resolve(call, fwire.ResolveRequest{Capability: "abstraction.inference",
		Contracts: []string{inference.Contract}, Guarantees: []string{fixtureGuarantee}, Scope: fwire.ScopeLocal})
	if err != nil || result.Status != fwire.ResolutionStatusNotReady {
		t.Fatalf("resolution of an old provider %+v %v", result, err)
	}
}

// A caller without abstraction.facade/provider.manage reads forbidden from
// every registry call, and the declarations stay as they were.
func TestACallerWithoutProviderManageIsForbidden(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	if _, err := runProvider(t, append([]string{"list"}, endpoint...)...); err != nil {
		t.Fatalf("provider list by installation: %v", err)
	}
	self := testProgram(t)
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	call, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rightsOperator, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := rightsOperator.ListPolicyContext(call, "", 1)
	if err != nil || page.Outcome != rights.PolicyPageOutcomePage {
		t.Fatalf("list policy: %+v %v", page, err)
	}
	deny := rights.PolicyRule{Subject: rights.Subject{Account: account.Uid, Program: filepath.Clean(self)}, Action: ActionProviderManage, Resource: "account", Permit: false}
	if edit, err := rightsOperator.SetRuleContext(call, page.Revision, deny); err != nil || edit.Outcome != rights.PolicyEditOutcomeApplied {
		t.Fatalf("deny provider.manage: %+v %v", edit, err)
	}
	registry, err := fixtureMachine(t, options.endpoint).ResolveRegistry(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	if list, err := registry.WithContext(call).Declarations(); err != nil || list.Outcome != fwire.DeclarationListOutcomeForbidden || list.Revision != "" || len(list.Declarations) != 0 {
		t.Fatalf("Declarations without provider.manage: %+v %v", list, err)
	}
	declaration := fwire.Declaration{Name: "denied", Program: filepath.Join(t.TempDir(), "provider"), Arguments: []string{}, Endpoint: "denied",
		Transport: fwire.DeclarationTransportNative, Contracts: []string{inference.Contract}, Activation: fwire.ActivationAttach}
	if change, err := registry.WithContext(call).Declare("", declaration); err != nil || change.Outcome != fwire.DeclarationEditOutcomeForbidden {
		t.Fatalf("Declare without provider.manage: %+v %v", change, err)
	}
	if change, err := registry.WithContext(call).Withdraw("", "denied"); err != nil || change.Outcome != fwire.DeclarationEditOutcomeForbidden {
		t.Fatalf("Withdraw without provider.manage: %+v %v", change, err)
	}
	if observed, err := registry.WithContext(call).Observe("", 0); err != nil || observed.Outcome != fwire.DeclarationListOutcomeForbidden {
		t.Fatalf("Observe without provider.manage: %+v %v", observed, err)
	}
	_, err = runProvider(t, append([]string{"list"}, endpoint...)...)
	var exit *oasetup.ExitError
	if !errors.As(err, &exit) || exit.Code != oasetup.ExitRefusedCall || !strings.Contains(err.Error(), "forbidden") {
		t.Fatalf("provider list without provider.manage: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(options.stateDir, providersDir)); err != nil || len(entries) != 0 {
		t.Fatalf("declarations after refused calls: %v %v", entries, err)
	}
}

func (fixtureInventory) Recheck(string, string) (content.SourcePage, error) {
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Stores: []content.Store{}, Manifests: []content.ManifestHolders{},
		Objects: []content.ObjectHolders{}, Dangling: []content.Dangling{}, Changes: []content.SourceChange{}, Complete: true}, nil
}
