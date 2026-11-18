//go:build windows

package main

import (
	asksapi "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	"bytes"
	"context"
	"encoding/json"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	download "github.com/openabstractions/abstraction-download/go"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"

	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The boxed probe is this test binary started by 'openabstractions run'. The
// box passes it only the variables the run names with --env.
const (
	boxProbeMode     = "OA_BOX_PROBE_MODE"
	boxProbeEndpoint = "OA_BOX_PROBE_ENDPOINT"
	boxProbeOut      = "OA_BOX_PROBE_OUT"
	boxProbeOrigin   = "OA_BOX_PROBE_ORIGIN"
	boxProbeEpoch    = "OA_BOX_PROBE_EPOCH"
	boxProbeSelf     = "OA_BOX_PROBE_SELF"
	boxProbePeer     = "OA_BOX_PROBE_PEER"
	boxProbeLog      = "box-probe-log"
	boxProbeQuestion = "box-probe-question"
	boxProbeJob      = "box-probe-job"
)

func init() {
	if mode := os.Getenv(boxProbeMode); mode == "make" || mode == "look" {
		os.Exit(boxProbe(mode))
	}
}

// boxProbeResult is what one probe run saw, as the OA client APIs answered.
type boxProbeResult struct {
	Ask, Observe, AskID          string
	Submit, Work, Epoch, Listing string
	Listed                       []string
	// OwnLog and PeerLog are the memory read outcomes of the probe's own
	// box and of OA_BOX_PROBE_PEER; the Found fields say whether the read
	// held the probe's log record.
	OwnLog, PeerLog     string
	OwnFound, PeerFound bool
	Errors              []string
}

// boxProbe connects to the runtime as an ordinary OA client. "make" asks a
// question and submits a job under fixed keys, then reads both back; "look"
// reads the same keys and its own job list. It writes what it saw to the
// file OA_BOX_PROBE_OUT names.
func boxProbe(mode string) int {
	var r boxProbeResult
	fail := func(what string, err error) { r.Errors = append(r.Errors, what+": "+err.Error()) }
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	machine := client.New(os.Getenv(boxProbeEndpoint))
	if app, err := machine.ResolveAsksApplication(ctx, local); err != nil {
		fail("resolve asks", err)
	} else {
		if mode == "make" {
			q := asksapi.ApplicationQuestion{RequestKey: boxProbeQuestion, Key: "download.reach", Slots: map[string]string{"host": "example.com"}}
			if asked, err := app.AskContext(ctx, q); err != nil {
				fail("ask", err)
			} else {
				r.Ask = asked.Outcome.String()
				if asked.Answer != nil {
					r.AskID = asked.Answer.ID
				}
			}
		}
		if observed, err := app.ObserveContext(ctx, boxProbeQuestion, 0); err != nil {
			fail("observe question", err)
		} else {
			r.Observe = observed.Outcome.String()
			if observed.Answer != nil && r.AskID == "" {
				r.AskID = observed.Answer.ID
			}
		}
	}
	// Logging: "make" writes one record; every mode reads its own box's
	// memory and the peer's (LOG-B1).
	if mode == "make" {
		if log, err := machine.ResolveLoggingSink(ctx, local); err != nil {
			fail("resolve log", err)
		} else if err := log.WithContext(ctx).Write(logRecord(int64(logstore.LevelWarn), boxProbeLog, nil)); err != nil {
			fail("log", err)
		}
	}
	if reader, err := machine.ResolveLoggingReaderV2(ctx, local); err != nil {
		fail("resolve log reader", err)
	} else {
		read := func(program string) (string, bool) {
			target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: program}
			page, err := reader.WithContext(ctx).ReadMemory(target, "", 64, 65536, false, 0)
			if err != nil {
				fail("read log "+program, err)
				return "", false
			}
			return page.Outcome.String(), slices.ContainsFunc(page.Records, func(r logwire.Record) bool { return r.Msg == boxProbeLog })
		}
		if self := os.Getenv(boxProbeSelf); self != "" {
			r.OwnLog, r.OwnFound = read(self)
		}
		if peer := os.Getenv(boxProbePeer); peer != "" {
			r.PeerLog, r.PeerFound = read(peer)
		}
	}
	need := client.Requirements{Scope: client.ScopeLocal, Guarantees: slices.Clone(api.AdmissionGuarantees)}
	jobs, err := machine.ResolveJobAcceptance(ctx, need)
	if err != nil {
		fail("resolve jobs", err)
		return writeBoxProbe(r)
	}
	window, err := jobs.WithContext(ctx).GetHistoryWindow()
	if err != nil {
		fail("history window", err)
		return writeBoxProbe(r)
	}
	r.Epoch = window.HistoryEpoch
	if epoch := os.Getenv(boxProbeEpoch); epoch != "" {
		r.Epoch = epoch
	}
	id := api.RequestIdentity{HistoryEpoch: r.Epoch, Key: boxProbeJob}
	if mode == "make" {
		spec := request.Encode(&request.Request{Sources: []request.Source{{Scheme: "http", Locator: os.Getenv(boxProbeOrigin)}}})
		submitted, err := jobs.WithContext(ctx).Submit(api.Submission{Identity: id, Kind: download.Kind, Spec: spec, RequiredGuarantees: need.Guarantees})
		if err != nil {
			fail("submit", err)
		} else {
			r.Submit = submitted.Outcome.String()
		}
	}
	if operations, err := machine.ResolveJobOperations(ctx, local); err != nil {
		fail("resolve job operations", err)
	} else if observed, err := operations.WithContext(ctx).ObserveWork(id); err != nil {
		fail("observe work", err)
	} else {
		r.Work = observed.Outcome.String()
	}
	if inventory, err := machine.ResolveJobInventory(ctx, local); err != nil {
		fail("resolve job inventory", err)
	} else if page, err := inventory.WithContext(ctx).ListWork("", 64); err != nil {
		fail("list work", err)
	} else {
		r.Listing = page.Outcome.String()
		for _, s := range page.Snapshots {
			r.Listed = append(r.Listed, s.Receipt.Identity.Key)
		}
	}
	return writeBoxProbe(r)
}

func writeBoxProbe(r boxProbeResult) int {
	data, err := json.Marshal(r)
	if err != nil {
		return 3
	}
	if err := os.WriteFile(os.Getenv(boxProbeOut), data, 0o600); err != nil {
		return 4
	}
	return 0
}

// TestBoxedProgramsReachTheRuntimeAsTheirBoxes runs one program image in two
// boxes of one app against a real isolated runtime. The runtime admits each
// box to its pipes, decides each call on the box's app rule, and keeps each
// box's questions and jobs to that box: the second workspace's box and the
// image run outside a box see none of the first box's (identity ID-O1,
// RIGHTS-B1, KIT-B7).
func TestBoxedProgramsReachTheRuntimeAsTheirBoxes(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	const app = "box-probe"
	options, _ := isolatedRuntime(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("runtime startup: %v", err)
	case <-testWait(t):
		dumpGoroutines()
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-testWait(t):
			t.Error("runtime did not drain")
		}
	})
	// The download job's origin; the job's own fate does not matter here.
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		//unchecked: the fixture origin's write failing changes no assertion
		_, _ = w.Write([]byte("box probe fixture"))
	}))
	t.Cleanup(origin.Close)

	base := t.TempDir()
	bin, wsA, wsB, outside := filepath.Join(base, "bin"), filepath.Join(base, "ws-a"), filepath.Join(base, "ws-b"), filepath.Join(base, "outside")
	for _, dir := range []string{bin, wsA, wsB, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The runtime's own program folder is never given to a box.
	program := copyTestBinaryTo(t, bin, "box-probe")
	root := filepath.Join(options.stateDir, "boxes")
	boxA, err := box.Locate(root, app, wsA)
	if err != nil {
		t.Fatal(err)
	}
	boxB, err := box.Locate(root, app, wsB)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []box.Box{boxA, boxB} {
		t.Cleanup(func() {
			if err := sandbox.DeleteProfile(b.Profile); err != nil {
				t.Error(err)
			}
		})
	}
	if boxA.Subject == boxB.Subject {
		t.Fatalf("two workspaces share one box subject %s", boxA.Subject)
	}

	// A box receives no account default (RIGHTS-B1): the operator gives
	// every box of the app the two rules the probe's calls are decided on.
	call, stop := context.WithTimeout(ctx, runtimeWait)
	defer stop()
	machine := client.NewVerified(options.endpoint, runtimeExpectation(t))
	for _, rule := range [][2]string{{host.QuestionAskAction, host.QuestionAskResource}, {host.JobSubmitAction, host.JobResource}} {
		setBoxAppRule(t, call, machine, app, rule[0], rule[1])
	}

	probeEnv := map[string]string{boxProbeEndpoint: options.endpoint, boxProbeOrigin: origin.URL + "/probe.bin"}
	run := func(workspace, mode, epoch, self, peer string) boxProbeResult {
		t.Helper()
		out := filepath.Join(workspace, "probe.json")
		for name, value := range map[string]string{boxProbeMode: mode, boxProbeOut: out, boxProbeEpoch: epoch, boxProbeSelf: self, boxProbePeer: peer} {
			t.Setenv(name, value)
		}
		for name, value := range probeEnv {
			t.Setenv(name, value)
		}
		args := []string{app, workspace, "--program", program, "--state-dir", options.stateDir}
		for _, name := range []string{boxProbeMode, boxProbeEndpoint, boxProbeOut, boxProbeOrigin, boxProbeEpoch, boxProbeSelf, boxProbePeer} {
			args = append(args, "--env", name)
		}
		var stdout, diag bytes.Buffer
		if err := runCommand(args, &stdout, &diag); err != nil {
			t.Fatalf("run %s in %s: %v\n%s", mode, workspace, err, diag.String())
		}
		if strings.Contains(diag.String(), "may not answer") {
			t.Fatalf("the runtime did not admit the box in time:\n%s", diag.String())
		}
		return readBoxProbe(t, out)
	}

	// 1. Box A reaches the runtime's asks and jobs services as its box.
	made := run(wsA, "make", "", boxA.Subject, "")
	if len(made.Errors) != 0 || made.Ask != "pending" || made.Observe != "pending" || made.AskID == "" ||
		made.Submit != "accepted" || made.Work != "observed" || made.Listing != "page" || !slices.Contains(made.Listed, boxProbeJob) ||
		made.OwnLog != "page" || !made.OwnFound {
		t.Fatalf("box A did not reach its own question and job: %+v", made)
	}
	asksOperator, err := machine.ResolveAsksOperator(call, local)
	if err != nil {
		t.Fatal(err)
	}
	asker, err := asksOperator.ReadQuestionAskerContext(call, made.AskID)
	if err != nil {
		t.Fatal(err)
	}
	if asker.Program != boxA.Subject {
		t.Fatalf("the runtime recorded the question's asker as %q, want box A's subject %s", asker.Program, boxA.Subject)
	}
	if journal := jobStoreMentions(t, modelplace.JobStoreIn(options.stateDir)); !journal(boxA.Subject) || journal(program) {
		t.Fatalf("the job store does not record box A's subject %s as the submitter (or records the image %s)", boxA.Subject, program)
	}

	// 2. Box B, the same app and the same image in another workspace, sees
	// none of box A's question or job.
	other := run(wsB, "look", made.Epoch, boxB.Subject, boxA.Subject)
	if len(other.Errors) != 0 || other.Observe != "unknown" || other.Work != "unknown" || other.Listing != "page" || len(other.Listed) != 0 ||
		other.OwnFound || other.PeerFound || other.PeerLog == "page" {
		t.Fatalf("box B saw box A's records: %+v", other)
	}
	// Box A, started again, still owns both: ownership is its box, never
	// one process.
	again := run(wsA, "look", made.Epoch, boxA.Subject, "")
	if len(again.Errors) != 0 || again.Observe != "pending" || again.AskID != made.AskID || again.Work != "observed" || !slices.Contains(again.Listed, boxProbeJob) ||
		!again.OwnFound {
		t.Fatalf("box A lost its own records: %+v", again)
	}

	// 3. The same image outside every box sees none of box A's either.
	out := filepath.Join(outside, "probe.json")
	cmd := exec.Command(program)
	cmd.Env = append(os.Environ(), boxProbeMode+"=look", boxProbeEndpoint+"="+options.endpoint, boxProbeOut+"="+out, boxProbeEpoch+"="+made.Epoch, boxProbePeer+"="+boxA.Subject)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("unboxed probe: %v\n%s", err, output)
	}
	if unboxed := readBoxProbe(t, out); len(unboxed.Errors) != 0 || unboxed.Observe != "unknown" || unboxed.Work != "unknown" || len(unboxed.Listed) != 0 || unboxed.PeerFound {
		t.Fatalf("the image outside a box saw box A's records: %+v", unboxed)
	}
}

// setBoxAppRule permits action on resource to every box of app, box:<app>,
// through the runtime's rights operator, as the Panel sets a rule: a
// conflict reads the policy again and retries. The unsigned test binary
// holds permits, and its first proven check pins its image, an
// audited edit that advances the revision at any moment.
func setBoxAppRule(t *testing.T, ctx context.Context, machine *client.Machine, app, action, resource string) {
	t.Helper()
	operator, err := machine.ResolveRightsOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	rule := rightsclient.PolicyRule{Subject: rightsclient.Subject{Account: probeSelf().Account, Program: "box:" + app}, Action: action, Resource: resource, Permit: true}
	for attempt := 0; ; attempt++ {
		page, err := operator.ListPolicyContext(ctx, "", 1)
		if err != nil {
			t.Fatalf("policy revision: %v", err)
		}
		edit, err := operator.SetRuleContext(ctx, page.Revision, rule)
		if err == nil && edit.Outcome == rightsclient.PolicyEditOutcomeConflict && attempt < 3 {
			continue
		}
		if err != nil || edit.Outcome != rightsclient.PolicyEditOutcomeApplied {
			t.Fatalf("set %s on %s for box:%s: %+v %v", action, resource, app, edit, err)
		}
		return
	}
}
func readBoxProbe(t *testing.T, path string) boxProbeResult {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the probe wrote no result: %v", err)
	}
	var r boxProbeResult
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatalf("probe result %q: %v", data, err)
	}
	return r
}

// jobStoreMentions reads every file of the runtime's job store once and
// reports whether any holds the given text.
func jobStoreMentions(t *testing.T, store string) func(string) bool {
	t.Helper()
	var files [][]byte
	err := filepath.WalkDir(store, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// The runtime holds its lock files locked while it runs, and a
		// temporary file is a record write in flight, renamed when it ends.
		if d.Type().IsRegular() && filepath.Ext(path) != ".lock" && filepath.Ext(path) != ".tmp" {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files = append(files, data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return func(text string) bool {
		for _, data := range files {
			if bytes.Contains(data, []byte(text)) || bytes.Contains(data, []byte(strings.ReplaceAll(text, `\`, `\\`))) {
				return true
			}
		}
		return false
	}
}
