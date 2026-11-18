//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferencejob "github.com/openabstractions/abstraction-inference/go/abstraction/inference/job"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// jobSubmitterEnv turns the test binary, copied to a folder of its own, into
// an unsigned app that submits one job to the runtime at the endpoint and
// prints the acceptance, or observes a job by key and epoch.
const jobSubmitterEnv = "OA_TEST_JOB_SUBMITTER"

type submitterOut struct {
	Outcome, Reason, Epoch, State, Failure string
	Done                                   int64
}

func jobSubmitterMain(spec string) int {
	endpoint, rest, _ := strings.Cut(spec, "|")
	mode, rest, _ := strings.Cut(rest, "|")
	// The parent test starts this process with its own context and ends it
	// at the test's deadline.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	machine := client.New(endpoint)
	var out submitterOut
	switch mode {
	case "observe":
		key, epoch, _ := strings.Cut(rest, "|")
		jobs, err := machine.ResolveService(ctx, client.JobOperationsContract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			fmt.Println(err)
			return 2
		}
		got, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ObserveWork(api.RequestIdentity{Key: key, HistoryEpoch: epoch})
		if err != nil {
			fmt.Println(err)
			return 2
		}
		out.Outcome = got.Outcome.String()
		if got.Snapshot != nil {
			out.State, out.Done = got.Snapshot.State.String(), got.Snapshot.Progress.Done
			if got.Snapshot.Failure != nil {
				out.Failure = got.Snapshot.Failure.Message
			}
		}
	default:
		key, source, _ := strings.Cut(rest, "|")
		if mode == "download" {
			var b strings.Builder
			if err := downloadCommand([]string{source, "--endpoint", endpoint, "--key", key, "--out", os.Getenv("OA_TEST_JOB_SINK"), "--no-wait", "--json"}, &b, io.Discard); err != nil {
				fmt.Println(err)
				return 2
			}
			var d decoded
			_ = json.Unmarshal([]byte(b.String()), &d)
			out.Outcome, out.Epoch = "accepted", d.Receipt.Identity.HistoryEpoch
			raw, _ := json.Marshal(out)
			fmt.Println(string(raw))
			return 0
		}
		jobs, err := machine.ResolveService(ctx, client.JobAcceptanceContract, client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			fmt.Println(err)
			return 2
		}
		window, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).GetHistoryWindow()
		if err != nil {
			fmt.Println(err)
			return 2
		}
		s := api.Submission{Identity: api.RequestIdentity{Key: key, HistoryEpoch: window.HistoryEpoch}}
		switch mode {
		default:
			request := inferencejob.Request{Profile: inferencejob.ProfileImageBatch, Image: inferencejob.ImageRequest{Model: source,
				Mode: inferencejob.ModeGenerate, Prompt: "an apple", Size: "256x256", Count: 1,
				Guarantees: []inferencejob.RequestGuarantee{inferencejob.RequestGuaranteeLocalOnly}}}
			if mode == "video" {
				request.Profile, request.DurationMs = inferencejob.ProfileVideo, 1000
			}
			s.Kind, s.Spec = inference.InferenceJobKind, inferencejob.Encode(&inferencejob.Document{Request: &request})
			s.RequiredGuarantees = []string{inference.RecoverableUpstreamGuarantee}
		}
		got, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).Submit(s)
		if err != nil {
			fmt.Println(err)
			return 2
		}
		out.Outcome, out.Reason, out.Epoch = got.Outcome.String(), got.Reason, window.HistoryEpoch
	}
	raw, _ := json.Marshal(out)
	fmt.Println(string(raw))
	return 0
}

// TestUnsignedAppsJobsRun: an unsigned app in a folder of its own, a copy of
// the test binary, submits a video, a picture and a download job through the
// real start, with the person's rules, and ends. Each job is claimed without
// the app: the video reaches the engine, the picture completes, and the
// download runs through a restart and past the job service's recheck.
func TestUnsignedAppsJobsRun(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	stop := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000000")
		pace := time.NewTicker(50 * time.Millisecond)
		defer pace.Stop()
		for i := 0; ; i++ {
			if _, err := w.Write(make([]byte, 64)); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-stop:
				return
			case <-pace.C:
			}
		}
	}))
	t.Cleanup(func() { close(stop); origin.Close() })
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	const set = "fastwan2.2-ti2v-5b"
	pkg := stageSdPackage(t, tools, set)
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, pkg.program) }
	imageIsOurs(t, true)
	options, _ := isolatedRuntime(t)
	start := func() (context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		ready := make(chan struct{})
		done := make(chan error, 1)
		go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
		select {
		case <-ready:
		case err := <-done:
			cancel()
			t.Fatalf("runtime startup: %v", err)
		}
		return cancel, done
	}
	cancel, done := start()
	t.Cleanup(func() { cancel(); _ = awaitStopped(t, done, "runtime") })

	self := testProgram(t)
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(t.TempDir(), "video-app.exe")
	if err := os.WriteFile(app, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, rule := range [][2]string{{host.JobSubmitAction, host.JobKindResource(inference.InferenceJobKind)},
		{host.JobSubmitAction, host.JobKindResource("download")}, {host.JobSubmitAction, host.JobResource},
		{contentWriteAction, "output:video"}, {contentWriteAction, "output:image"}, {contentReadAction, "output:video"}, {contentReadAction, "output:image"},
		{inference.ActionComplete, inference.ResourceHost("modelhost-video")}, {inference.ActionComplete, inference.ResourceHost("modelhost-media")}} {
		setApplicationCommandRule(t, options, app, rule[0], rule[1])
	}
	sink := t.TempDir()
	awaitProviderState(t, options.endpoint, "modelhost-video", "the video server", func(state fwire.DeclarationState, listed bool) (bool, string) {
		return listed && (state.Readiness == fwire.DeclarationReadinessReady || state.Readiness == fwire.DeclarationReadinessIdle), state.Why
	})
	models := map[string]string{"video": set, "image": pkg.model, "download": origin.URL + "/model.bin"}
	run := func(args ...string) submitterOut {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), app, "-test.run=^$")
		cmd.Env = append(os.Environ(), "OA_TEST_JOB_SINK="+sink, jobSubmitterEnv+"="+strings.Join(append([]string{options.endpoint}, args...), "|"))
		cmd.Stderr = io.Discard
		b, err := cmd.Output()
		var out submitterOut
		if err != nil || json.Unmarshal(b, &out) != nil {
			t.Fatalf("submitter %v: %v %s", args, err, b)
		}
		return out
	}
	epochs := map[string]string{}
	for _, kind := range []string{"video", "image", "download"} {
		got := run(kind, kind+"-job", models[kind])
		if got.Outcome != "accepted" {
			t.Fatalf("the %s job: %s %s", kind, got.Outcome, got.Reason)
		}
		epochs[kind] = got.Epoch
	}
	observe := func(kind string) submitterOut { return run("observe", kind+"-job", epochs[kind]) }
	// The app has ended; each job is claimed without it. The video job
	// reaches the stand-in engine and ends with the engine's own answer.
	eventuallyInTest(t, "the video job reaches the engine", func() bool {
		got := observe("video")
		if got.State == "failed" && strings.Contains(got.Failure, "rights:") {
			t.Fatalf("the video job was refused: %s", got.Failure)
		}
		return got.State == "failed" && strings.HasPrefix(got.Failure, "native:")
	})
	eventuallyInTest(t, "the picture job completes", func() bool {
		got := observe("image")
		if got.State == "failed" {
			t.Fatalf("the picture job failed: %s", got.Failure)
		}
		return got.State == "complete"
	})
	running := func(when string) {
		t.Helper()
		before := observe("download").Done
		eventuallyInTest(t, "the download moves "+when, func() bool {
			got := observe("download")
			if got.State != "running" && got.State != "pending" {
				t.Fatalf("the download %s: %s %s", when, got.State, got.Failure)
			}
			return got.State == "running" && got.Done > before
		})
	}
	running("after its claim")

	// A restart claims the download again, without its app.
	cancel()
	_ = awaitStopped(t, done, "runtime")
	cancel, done = start()
	running("after a restart")

	// The job service decides each running job again on its own interval;
	// the download goes on past it.
	since := time.Now()
	eventuallyInTest(t, "the download past the job service's recheck", func() bool {
		got := observe("download")
		if got.State != "running" {
			t.Fatalf("the download after the recheck: %s %s", got.State, got.Failure)
		}
		return time.Since(since) > jobStandingInterval
	})
	running("after the recheck")
}

// jobStandingInterval is the job service's interval between the decisions it
// makes again for running jobs (acceptanceprovider standingInterval) plus a
// margin.
const jobStandingInterval = 31 * time.Second
