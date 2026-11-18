package agentconn

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	job "github.com/openabstractions/abstraction-job/go"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/fixture"
)

// R35 owner machine, 2026-11-12: oa_video_generate {prompt, model: ltx-2.5}
// answered working with a handle, and every call with that handle answered
// "handle goes alone": the SDK filled the schema default preset quick into
// the continuation. A call without model answered "Name a video model":
// the agent connection's backend did not forward the video model read.
// Through the shipped server and the agent connection's backend, on a
// runtime whose router serves LTX-2.5 for video and with no video policy
// saved: a call without model starts LTX-2.5; the handle continues alone,
// with wait_ms and with the default preset; a prompt beside it is refused.
func TestVideoHandleContinuesAndTheOneServedVideoModelIsTheDefault(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("native Program proof retains its existing Darwin ceiling")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	declared, err := router.NewNative("modelhost", "unused", listen.ServerExpectation{},
		[]string{"video:ltx-2.5", "chat:qwen3.6-35b-a3b"}, []string{router.ProfileChat, router.ProfileVideo})
	if err != nil {
		t.Fatal(err)
	}
	cfg := fixture.NewConfig("video-handle")
	cfg.JobRoot = filepath.Join(t.TempDir(), "jobs")
	cfg.Allowed = []string{exe}
	cfg.Upstream = "http://127.0.0.1:1"
	cfg.RouteJobs = true
	cfg.Hosts = []*router.Host{declared}
	run := fixture.Start(t, cfg)
	t.Cleanup(func() { run.Stop(t) })
	oa, err := gateway.NewOA(facade.New(cfg.RuntimeEndpoint), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &messagesBackend{Backend: oa, application: "oa-claude-integration", instance: "video", contextName: "video-context", status: new(messagesInboxStatus)}
	server, err := newGatewayServer(t.Context(), backend, false)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "claude-code", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })

	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(listed.Tools, func(tool *mcp.Tool) bool { return tool.Name == gateway.ToolVideoGenerate })
	if index < 0 {
		t.Fatal("oa_video_generate is not listed while LTX-2.5 is the one video model served")
	}
	schema, _ := json.Marshal(listed.Tools[index].InputSchema)
	if strings.Contains(string(schema), `"default"`) {
		t.Fatalf("the video schema carries a default a client fills in: %s", schema)
	}

	video := func(args map[string]any) gateway.VideoOutput {
		t.Helper()
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: gateway.ToolVideoGenerate, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		var out gateway.VideoOutput
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	started := video(map[string]any{"prompt": "rain on a tin roof", "wait_ms": 500})
	if started.Handle == "" || started.Outcome == "invalid" || started.Outcome == "not_set_up" {
		t.Fatalf("a video without model did not start LTX-2.5: %+v", started)
	}
	for _, args := range []map[string]any{
		{"handle": started.Handle},
		{"handle": started.Handle, "wait_ms": 500},
		{"handle": started.Handle, "preset": "quick", "wait_ms": 500},
	} {
		if out := video(args); out.Outcome == "invalid" {
			t.Fatalf("%v: %+v", args, out)
		}
	}
	refused := video(map[string]any{"handle": started.Handle, "prompt": "snow on a field"})
	if refused.Outcome != "invalid" || refused.Field != "prompt" || !strings.Contains(refused.Message, "leave out handle") {
		t.Fatalf("a new prompt beside the handle: %+v", refused)
	}
}

// The picture and video tools read their backend's optional methods by type
// assertion; each reaches the runtime backend through the agent connection.
func TestMessagesBackendForwardsThePictureAndVideoReads(t *testing.T) {
	have := reflect.TypeFor[*messagesBackend]()
	for _, name := range []string{"GenerateImage", "ServesPictures", "VideoModel", "FollowStatus", "JobsFollowWork", "ModelsConnect"} {
		if _, ok := reflect.TypeFor[*gateway.OA]().MethodByName(name); !ok {
			t.Fatalf("the runtime backend has no %s", name)
		}
		if _, ok := have.MethodByName(name); !ok {
			t.Errorf("messagesBackend does not forward %s", name)
		}
	}
}

// An OpenCode helper follows the real job record through its Messages backend.
func TestOpenCodeVideoHandleWaitsForNativeJobProgressAndEnd(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("native Program proof retains its existing Darwin ceiling")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := fixture.NewConfig("opencode-video-wait")
	cfg.JobRoot = filepath.Join(t.TempDir(), "jobs")
	cfg.Allowed = []string{exe}
	var executorEnabled atomic.Bool
	cfg.ExecutorEnabled = &executorEnabled
	run := fixture.Start(t, cfg)
	t.Cleanup(func() { run.Stop(t) })
	machine := facade.New(cfg.RuntimeEndpoint)
	oa, err := gateway.NewOA(machine, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	started, err := oa.Submit(ctx, gateway.JobSubmitInput{
		RequestKey: "opencode-video-wait", Profile: "video", Hosting: "local", Model: "fixture-video",
		Prompt: "rain on a tin roof", Size: "auto", Count: 1, DurationMS: 1000,
	})
	if err != nil || started.Outcome != "accepted" || started.Handle == "" {
		t.Fatalf("submit: %+v, %v", started, err)
	}
	store, err := job.NewFileStore(cfg.JobRoot)
	if err != nil {
		t.Fatal(err)
	}
	held, err := store.Claim(started.OperationID, "fixture-video-worker", testBound(t))
	if err != nil {
		t.Fatal(err)
	}
	finish := func() error {
		_, err := store.Update(held.ID, held.Lease.Epoch, func(record *job.Record) error {
			record.State = job.StateFailed
			record.Error = "fixture render ended"
			return nil
		})
		return err
	}
	t.Cleanup(func() {
		if err := finish(); err != nil && !errors.Is(err, job.ErrTerminal) {
			t.Error(err)
		}
	})
	step := func(done int64) {
		t.Helper()
		if _, err := store.Update(held.ID, held.Lease.Epoch, func(record *job.Record) error {
			record.Progress.Done, record.Progress.Total = done, 8
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	step(2)

	bound, err := newMessagesBackendWithStatus(oa, machine, "oa-opencode-integration", "fixture", "opencode-video", new(messagesInboxStatus))
	if err != nil {
		t.Fatal(err)
	}
	server, err := newGatewayServer(t.Context(), bound, false)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	served := make(chan error, 1)
	go func() {
		served <- hostChatServe(startedChatHost{"ses_fixture_video"})(ctx, server, bound.(*messagesBackend), agentServe{transport: st})
	}()
	progress := make(chan *mcp.ProgressNotificationParams, 16)
	client := mcp.NewClient(&mcp.Implementation{Name: "opencode", Version: "1"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			select {
			case progress <- req.Params:
			case <-ctx.Done():
			}
		},
	})
	var session *mcp.ClientSession
	t.Cleanup(func() {
		cancel()
		closed := make(chan error, 1)
		go func() {
			if session != nil {
				_ = session.Close()
			}
			closed <- <-served
		}()
		select {
		case err := <-closed:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("OpenCode fixture server stopped: %v", err)
			}
		case <-time.After(testBound(t)):
			t.Error("OpenCode fixture server did not stop")
		}
	})
	session, err = client.Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}

	type pollResult struct {
		out gateway.VideoOutput
		err error
	}
	poll := func(callCtx context.Context, waitMS int64, token string) pollResult {
		params := &mcp.CallToolParams{Name: gateway.ToolVideoGenerate, Arguments: map[string]any{"handle": started.Handle, "wait_ms": waitMS}}
		if token != "" {
			params.SetProgressToken(token)
		}
		result, err := session.CallTool(callCtx, params)
		if err != nil {
			return pollResult{err: err}
		}
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return pollResult{err: err}
		}
		var out gateway.VideoOutput
		err = json.Unmarshal(raw, &out)
		return pollResult{out: out, err: err}
	}
	before := time.Now()
	quiet := poll(ctx, 300, "")
	if elapsed := time.Since(before); quiet.err != nil || quiet.out.Outcome != "working" || quiet.out.Handle != started.Handle ||
		quiet.out.Phase != "generating: step 2 of 8" || elapsed < 250*time.Millisecond {
		t.Fatalf("quiet poll after %s: %+v, %v", elapsed, quiet.out, quiet.err)
	}

	longPoll := func(callCtx context.Context, token string) <-chan pollResult {
		done := make(chan pollResult, 1)
		go func() { done <- poll(callCtx, 50000, token) }()
		return done
	}
	awaitProgress := func(done <-chan pollResult, token string, want float64) {
		t.Helper()
		for {
			select {
			case notice := <-progress:
				if notice.ProgressToken == token {
					if notice.Progress != want || notice.Total != 8 {
						t.Fatalf("progress for %s: %+v, want step %v of 8", token, notice, want)
					}
					return
				}
			case result := <-done:
				t.Fatalf("video returned before progress for %s: %+v, %v", token, result.out, result.err)
			case <-ctx.Done():
				t.Fatalf("video progress for %s: %v", token, ctx.Err())
			}
		}
	}
	awaitResult := func(done <-chan pollResult) pollResult {
		t.Helper()
		select {
		case result := <-done:
			return result
		case <-ctx.Done():
			t.Fatalf("video poll did not end: %v", ctx.Err())
			return pollResult{}
		}
	}
	callCtx, stopCall := context.WithCancel(ctx)
	defer stopCall()
	first := longPoll(callCtx, "first")
	awaitProgress(first, "first", 2)
	step(3)
	awaitProgress(first, "first", 3)
	stopCall()
	if got := awaitResult(first); !errors.Is(got.err, context.Canceled) {
		t.Fatalf("cancelled poll: %+v, %v", got.out, got.err)
	}

	resumed := longPoll(ctx, "resumed")
	awaitProgress(resumed, "resumed", 3)
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if got := awaitResult(resumed); got.err != nil || got.out.Outcome != "failed" || got.out.Handle != started.Handle {
		t.Fatalf("terminal poll: %+v, %v", got.out, got.err)
	}
	records, err := store.List()
	if err != nil || len(records) != 1 || records[0].ID != started.OperationID || records[0].Intent != nil {
		t.Fatalf("following altered the accepted job: %d records, %v", len(records), err)
	}
}
