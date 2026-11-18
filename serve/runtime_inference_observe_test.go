package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-inference/adapters/go/gateway"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestInferenceRouterObserverUsesItsLaunchStopSignal(t *testing.T) {
	for _, test := range []struct {
		name    string
		stopped bool
	}{
		{name: "stopped before launch", stopped: true},
		{name: "declared change then stop"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
			defer cancel()
			surveyed := make(chan struct{}, 1)
			routes := router.New(router.Ollama("http://127.0.0.1:11434"))
			routes.SetSelf(func(string) bool {
				select {
				case surveyed <- struct{}{}:
				default:
				}
				return true
			})
			owner := &runtimeInference{router: routes, operator: &inferenceOperator{router: routes}}
			stop, done := make(chan struct{}), make(chan struct{})
			if test.stopped {
				close(stop)
			}
			defer func() {
				select {
				case <-stop:
				default:
					close(stop)
				}
			}()
			go owner.runRouterObserver(stop, done, routes.Renewed())
			if !test.stopped {
				firstRead := make(chan struct{})
				go func() {
					select {
					case <-ctx.Done():
					case <-firstRead:
						routes.SetHosts(routes.Hosts()...)
					}
				}()
				read := false
				outcome, err := owner.operator.operatorGate().Wait(ctx, watch.MaxWait, watch.Probe{
					Read: func() (bool, error) {
						if read {
							return true, nil
						}
						read = true
						close(firstRead)
						return false, nil
					},
					Recheck: ctx.Err,
				})
				if err != nil || outcome != watch.Answered {
					t.Fatalf("declared change did not cross the observer: %v, %v", outcome, err)
				}
				close(stop)
			}
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("renewal observer did not leave")
			}
			select {
			case <-surveyed:
				t.Fatal("the passive observer surveyed")
			default:
			}
		})
	}
}

// observeFixture is the runtime's inference operator served on operator@1
// over framed IPC, with the runtime's rights policy, an in-memory credentials
// holder, the audit journal and the gateway and standard-port settings. This
// test program is the bound caller.
type observeFixture struct {
	o       *inferenceOperator
	op      *inferenceclient.Operator
	rights  *runtimeRights
	journal *inference.Journal
	caller  rwire.Subject
	// admin is another operator program, which changes state in process.
	admin inference.Subject
}

func newObserveFixture(t *testing.T) *observeFixture {
	t.Helper()
	if err := identity.CanEver(listen.Program); err != nil || runtime.GOOS == "darwin" {
		t.Skip("Program proof unavailable")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := testRights(t, t.TempDir())
	if err := r.install(iwire.ResourceActions, nil); err != nil {
		t.Fatal(err)
	}
	holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}}, Namespace: "observe-operator"})
	if err != nil {
		t.Fatal(err)
	}
	c := &runtimeCredentials{runtimeRights: r, holder: holder, host: &credservice.Host{}}
	dir := t.TempDir()
	ceilings, err := inference.OpenCeilings(filepath.Join(dir, "ceilings.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := inference.OpenJournal(filepath.Join(dir, inferenceJournalFile), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	report := func(err error) { t.Log(err) }
	models := router.New()
	o, err := newInferenceOperator(dir, c, models, ceilings, journal, report)
	if err != nil {
		t.Fatal(err)
	}
	noWindow := func(string) (*gateway.Window, error) { return nil, errors.New("this fixture opens no window") }
	o.gateway = &gatewayControl{path: filepath.Join(dir, inferenceGatewayFile), report: report, open: noWindow}
	o.standardPort = &standardPortControl{path: filepath.Join(dir, inferenceStandardPortFile), report: report, open: noWindow}
	stop := make(chan struct{})
	followed := make(chan struct{})
	go func() { defer close(followed); o.followRouter(stop, models.Renewed()) }()
	provider, err := inference.New(inference.Config{Router: models,
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "not_granted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "unknown"
		}})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := testPipe("oa-observe-operator", "inference")
	h, err := inferenceservice.Listen(endpoint, provider)
	if err != nil {
		t.Fatal(err)
	}
	h.Operator = o
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done; provider.Close(); close(stop); <-followed })
	return &observeFixture{o: o, op: inferenceclient.NewOperatorWithTransport(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint)}), rights: r, journal: journal,
		caller: rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(filepath.Clean(exe))},
		admin:  inference.Subject{Account: r.owner, Program: r.operators[1]}}
}

// rule writes a permit or deny of action on account for subject.
func (f *observeFixture) rule(t *testing.T, subject rwire.Subject, action string, permit bool) {
	t.Helper()
	if err := f.rights.policy.Set(subject, action, credentials.ResourceAccount, permit); err != nil {
		t.Fatal(err)
	}
}

// observe answers one ObserveOperator call.
func (f *observeFixture) observe(t *testing.T, after string, waitMS int64) iwire.OperatorObservation {
	t.Helper()
	call, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	got, err := f.op.ObserveOperator(call, after, waitMS)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// waiting starts one long-poll from after and returns once the operator holds
// it; its answer arrives on the channel.
func (f *observeFixture) waiting(t *testing.T, after string) <-chan iwire.OperatorObservation {
	t.Helper()
	answer := make(chan iwire.OperatorObservation, 1)
	held := f.o.operatorGate().Waiting()
	go func() {
		call, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		got, err := f.op.ObserveOperator(call, after, 30000)
		if err != nil {
			t.Errorf("long-poll: %v", err)
		}
		answer <- got
	}()
	eventually(t, 10*time.Second, "the long-poll waiting", func() bool { return f.o.operatorGate().Waiting() > held })
	return answer
}

func answered(t *testing.T, answer <-chan iwire.OperatorObservation, what string) iwire.OperatorObservation {
	t.Helper()
	select {
	case got := <-answer:
		return got
	case <-time.After(10 * time.Second):
		t.Fatalf("%s woke no waiting call", what)
	}
	return iwire.OperatorObservation{}
}

// An empty after answers at once; a cursor of another instance or caller
// reads gap; a wait with no change answers unchanged; each change of a key, a
// gateway setting, a standard-port setting and a request record answers
// exactly one waiting long-poll (INF-P6).
func TestObserveOperatorAnswersOneLongPollPerChange(t *testing.T) {
	f := newObserveFixture(t)
	for _, action := range []string{inference.ActionHostManage, inference.ActionKeyIssue, inference.ActionAuditRead} {
		f.rule(t, f.caller, action, true)
	}
	started := time.Now()
	first := f.observe(t, "", 30000)
	if first.Outcome != iwire.OperatorObservationOutcomeChanged || first.Next == "" || time.Since(started) > 5*time.Second {
		t.Fatalf("empty after: %+v after %v", first, time.Since(started))
	}
	parts := strings.SplitN(first.Next, ":", 3)
	if len(parts) != 3 {
		t.Fatalf("cursor %q", first.Next)
	}
	for name, foreign := range map[string]string{
		"another instance": strings.Repeat("0", len(parts[0])) + ":" + parts[1] + ":" + parts[2],
		"another caller":   parts[0] + ":" + strings.Repeat("0", len(parts[1])) + ":" + parts[2],
	} {
		if got := f.observe(t, foreign, 30000); got.Outcome != iwire.OperatorObservationOutcomeGap || got.Next != foreign {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if got := f.observe(t, "not-a-cursor", 0); got.Outcome != iwire.OperatorObservationOutcomeInvalid || got.Next != "" {
		t.Fatalf("malformed cursor: %+v", got)
	}
	if got := f.observe(t, first.Next, 300); got.Outcome != iwire.OperatorObservationOutcomeUnchanged || got.Next != first.Next {
		t.Fatalf("no change: %+v", got)
	}

	call := t.Context()
	cursor := first.Next
	for _, change := range []struct {
		name string
		make func()
	}{
		{"a key issue", func() {
			if issued, err := f.op.IssueKey(call, filepath.Join(t.TempDir(), "fixture-app.exe"), ""); err != nil || issued.Outcome != iwire.EditOutcomeApplied {
				t.Errorf("issue: %+v %v", issued, err)
			}
		}},
		{"a gateway setting", func() {
			state, err := f.op.Gateway(call)
			if err != nil {
				t.Error(err)
				return
			}
			if change, err := f.op.SetGateway(call, state.Revision, false, "127.0.0.1:8794"); err != nil || change.Outcome != iwire.EditOutcomeApplied {
				t.Errorf("set gateway: %+v %v", change, err)
			}
		}},
		{"a standard-port setting", func() {
			state, err := f.op.Ollama(call)
			if err != nil {
				t.Error(err)
				return
			}
			if change, err := f.op.SetOllama(call, state.Revision, false, []string{"chrome-extension://" + strings.Repeat("a", 32)}); err != nil || change.Outcome != iwire.EditOutcomeApplied {
				t.Errorf("set ollama: %+v %v", change, err)
			}
		}},
		{"a request record", func() {
			if err := f.journal.Append(inference.Record{Outcome: "completed", Host: "local", Model: "fixture:1b"}); err != nil {
				t.Error(err)
			}
		}},
	} {
		answer := f.waiting(t, cursor)
		change.make()
		got := answered(t, answer, change.name)
		if got.Outcome != iwire.OperatorObservationOutcomeChanged || got.Next == cursor || got.Next == "" {
			t.Fatalf("%s: %+v", change.name, got)
		}
		// The change answered its one long-poll: the next reads unchanged.
		if again := f.observe(t, got.Next, 300); again.Outcome != iwire.OperatorObservationOutcomeUnchanged || again.Next != got.Next {
			t.Fatalf("after %s: %+v", change.name, again)
		}
		cursor = got.Next
	}
}

// A caller holding only audit.read is woken by a request record and not by a
// key change, a rule withdrawn while it waits answers forbidden, and a caller
// holding none of the rules is forbidden (INF-P1, INF-P6).
func TestObserveOperatorCountsOnlyTheReadsTheCallerHolds(t *testing.T) {
	f := newObserveFixture(t)
	f.rule(t, f.caller, inference.ActionAuditRead, true)
	f.rule(t, rwire.Subject{Account: f.admin.Account, Program: f.admin.Program}, inference.ActionKeyIssue, true)
	f.rule(t, rwire.Subject{Account: f.admin.Account, Program: f.admin.Program}, inference.ActionHostManage, true)
	first := f.observe(t, "", 0)
	if first.Outcome != iwire.OperatorObservationOutcomeChanged {
		t.Fatalf("audit.read alone: %+v", first)
	}
	answer := f.waiting(t, first.Next)
	if issued := f.o.IssueKey(t.Context(), f.admin, filepath.Join(t.TempDir(), "fixture-app.exe"), ""); issued.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("issue: %+v", issued)
	}
	state := f.o.Gateway(t.Context(), f.admin)
	if change := f.o.SetGateway(t.Context(), f.admin, state.Revision, false, "127.0.0.1:8794"); change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("set gateway: %+v", change)
	}
	select {
	case got := <-answer:
		t.Fatalf("a key and gateway change woke an audit.read caller: %+v", got)
	case <-time.After(time.Second):
	}
	if err := f.journal.Append(inference.Record{Outcome: "completed", Host: "local", Model: "fixture:1b"}); err != nil {
		t.Fatal(err)
	}
	got := answered(t, answer, "a request record")
	if got.Outcome != iwire.OperatorObservationOutcomeChanged || got.Next == first.Next {
		t.Fatalf("request record: %+v", got)
	}

	answer = f.waiting(t, got.Next)
	f.rule(t, f.caller, inference.ActionAuditRead, false)
	if withdrawn := answered(t, answer, "a withdrawn rule"); withdrawn.Outcome != iwire.OperatorObservationOutcomeForbidden || withdrawn.Next != "" {
		t.Fatalf("withdrawn while waiting: %+v", withdrawn)
	}
	if none := f.observe(t, "", 0); none.Outcome != iwire.OperatorObservationOutcomeForbidden || none.Next != "" {
		t.Fatalf("no rule: %+v", none)
	}
}
