//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	router "github.com/openabstractions/abstraction-router/go"
)

// The leaf is served by this test process. Drive only the fixture supervisor's
// readings; no real engine is installed or started.
type activationFixtureChild struct{ occurrence identity.Process }

func (c activationFixtureChild) PID() int             { return c.occurrence.PID }
func (c activationFixtureChild) StartTime() time.Time { return c.occurrence.StartTime }
func (activationFixtureChild) Stop() error            { return nil }
func (activationFixtureChild) Wait() (int, error)     { return 0, nil }

type activationChatLeaf struct{ historyReads, starts atomic.Int32 }

func (l *activationChatLeaf) GetHistoryWindow() (iwire.ChatHistoryRead, error) {
	l.historyReads.Add(1)
	return iwire.ChatHistoryRead{Outcome: iwire.ChatHistoryOutcomeAvailable, Window: &acceptance.HistoryWindow{HistoryEpoch: "activation-leaf"}}, nil
}

func (l *activationChatLeaf) Start(request iwire.RequestV3) (iwire.ChatAdmission, error) {
	l.starts.Add(1)
	return iwire.ChatAdmission{Outcome: iwire.ChatStartOutcomeAccepted, Request: "activation-leaf-request",
		Server: "fixture-leaf", Model: request.Target.Model, RetentionMs: 10000, IdleMs: 10000, RetainedDeltas: 32}, nil
}

func (*activationChatLeaf) Observe(string, int64, int64, int64, int64) (iwire.ChatPage, error) {
	finish := iwire.FinishReasonStop
	result := iwire.ChatResult{Outcome: iwire.ChatResultOutcomeCompleted, FinishReason: &finish}
	return iwire.ChatPage{Outcome: iwire.PageOutcomePage, Next: 1, AtEnd: true,
		Events: []iwire.ChatEvent{{Sequence: 0, Kind: iwire.ChatEventKindEnd, End: &result}}}, nil
}

func (*activationChatLeaf) Cancel(string) (iwire.ChatCancellation, error) {
	return iwire.ChatCancellation{Outcome: iwire.CancelOutcomeCancelled}, nil
}

func listenActivationChatLeaf(t *testing.T, ctx context.Context, endpoint string) *activationChatLeaf {
	t.Helper()
	leaf := &activationChatLeaf{}
	listener, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				call, err := listen.ReceiveFramed(ctx, conn, listen.Program, inferenceservice.MaxFrameBytes)
				if call != nil {
					defer call.Close()
				}
				if err != nil {
					// A readiness probe the test's end cancelled is no failure.
					if ctx.Err() == nil {
						t.Error(err)
					}
					return
				}
				dispatch := iwire.ChatV3Dispatcher{Handler: leaf}
				reply, err := dispatch.ExchangeFrame(call.Frame)
				if err == nil {
					err = call.Reply(reply)
				}
				// A caller that has what it needs may leave before its
				// reply; the test judges what the callers received.
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); <-done })
	return leaf
}

func keptNativeChatActivationFixture(t *testing.T, program, model string) (*runtimeProviders, *providerSupervisor, *router.Host) {
	t.Helper()
	r, run, caller, _ := registry3UnsignedPersonFixture(t)
	prepareSavedProviderFixture(t, r, run)
	p := r.providers
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	p.principal = principal
	spec := registry3Candidate(t, "chat-activation-fixture").Spec
	spec.Program = program
	facet := &spec.Providers[0]
	facet.Services = []string{inference.Contract, inference.ChatV3Contract}
	facet.Models = []registration.ScopedModel{{Modality: "chat", Model: model}}
	if out := r.registerProgram(run.ctx, caller, "", true, spec, fileid.Self); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	key := rows[0].Key
	question := programKeepQuestion(t, run, key)
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, found := programRegistrationNow(run.d, key)
		return found && row.State == registration.StateEnabled
	})
	waitUnfollowed(t, run.k, question.ID)
	s := p.lookup(facet.Name)
	hosts := p.nativeInferenceHosts()
	if s == nil || len(hosts) != 1 || hosts[0].BindingID != s.file.bindingID() || s.ready() || activated(s) {
		t.Fatalf("expected the committed idle test provider, got supervisor %t, %d hosts", s != nil, len(hosts))
	}
	return p, s, hosts[0]
}

func TestNativeChat3AcceptsBeforeProviderReady(t *testing.T) {
	if err := identity.CanEver(listen.Program); err != nil {
		t.Skipf("native listener program proof unavailable: %v", err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	process, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ready", "cancel", "rights_refusal", "not_ready", "changed_launch"} {
		t.Run(mode, func(t *testing.T) {
			const model = "owner/fixture-model"
			p, supervisor, host := keptNativeChatActivationFixture(t, program, model)
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			leaf := listenActivationChatLeaf(t, ctx, supervisor.endpoint)
			var readyStandingReads atomic.Int32
			generationRotated := make(chan struct{})
			provider, err := inference.New(inference.Config{
				Router: router.New(host), Admit: p.registrationAdmit, ChatLogicalOwner: "native-activation-fixture",
				Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
					t.Error("native local chat read a credential")
					return nil, "unavailable"
				},
				Decide: func(call context.Context, _ inference.Subject, action, _ string) (string, error) {
					p.offerChatActivation(call, action)
					if mode == "rights_refusal" && supervisor.ready() {
						return "denied", nil
					}
					return "permitted", nil
				},
				Standing: func(ctx context.Context, _ inference.Subject, _, _ string) (string, error) {
					// The second standing read follows the prepared transport proof.
					// Keep the listener and process proof unchanged across this rotation.
					_, acceptedWorker := ctx.(interface{ ObserveRightsRecovery() })
					if mode == "changed_launch" && acceptedWorker && supervisor.ready() && readyStandingReads.Add(1) == 2 {
						supervisor.set(fwire.DeclarationReadinessRestarting, "exited")
						supervisor.set(fwire.DeclarationReadinessReady, "")
						close(generationRotated)
					}
					return "", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = provider.Close() })
			options, _ := isolatedRuntime(t)
			server, err := inferenceservice.ListenForPlacement(options.endpoint, provider, inference.ExecutionLocal)
			if err != nil {
				t.Fatal(err)
			}
			server.ApplicationChatV3 = true
			done := make(chan error, 1)
			go func() { done <- server.Serve(ctx) }()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			})
			transport := listen.FrameClient{Endpoint: options.endpoint}.WithDefaults(5*time.Second, inferenceservice.MaxFrameBytes)
			client := iwire.NewChatV3Client(transport.WithContext(ctx))
			window, err := client.GetHistoryWindow()
			if err != nil || window.Window == nil {
				t.Fatalf("read caller's Chat@3 history: %+v, %v", window, err)
			}
			request := iwire.RequestV3{
				Identity: acceptance.RequestIdentity{Key: "deferred-activation", HistoryEpoch: window.Window.HistoryEpoch},
				Target:   iwire.ChatTarget{Model: model},
				Content: iwire.ChatContent{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser,
					Parts: []iwire.ChatInputPart{{Kind: iwire.PartKindText, Text: "fixture"}}}}},
			}
			frameCtx, cancelFrame := context.WithCancel(ctx)
			admission, err := iwire.NewChatV3Client(transport.WithContext(frameCtx)).Start(request)
			cancelFrame()
			if err != nil || admission.Outcome != iwire.ChatStartOutcomeAccepted || admission.Request == "" {
				t.Fatalf("Start did not accept the still-idle leaf: %+v, %v", admission, err)
			}
			page, err := client.Observe(admission.Request, 0, 32, 8000, runtimeTestBudgetMillis(t, time.Second))
			for tries := 1; tries < 8 && err == nil && len(page.Events) == 0 && !page.AtEnd; tries++ {
				page, err = client.Observe(admission.Request, 0, 32, 8000, runtimeTestBudgetMillis(t, time.Second))
			}
			if err != nil || len(page.Events) != 1 || page.Events[0].Progress == nil || page.Events[0].Progress.Phase != iwire.ChatProgressPhaseActivating || leaf.historyReads.Load() != 0 || leaf.starts.Load() != 0 {
				t.Fatalf("wanted activating and no downstream traffic, got %+v, %v, history %d, starts %d", page, err, leaf.historyReads.Load(), leaf.starts.Load())
			}
			select {
			case <-supervisor.wanted:
			case <-ctx.Done():
				t.Fatal("accepted operation did not request the selected activation")
			}
			replay, err := client.Start(request)
			if err != nil || replay.Outcome != iwire.ChatStartOutcomeAccepted || replay.Request != admission.Request {
				t.Fatalf("same request did not retain the accepted handle: %+v, %v", replay, err)
			}
			want, starts := iwire.ChatResultOutcomeCompleted, int32(1)
			switch mode {
			case "cancel":
				if c, err := client.Cancel(admission.Request); err != nil || c.Outcome != iwire.CancelOutcomeCancelled {
					t.Fatalf("cancel: %+v, %v", c, err)
				}
				want, starts = iwire.ChatResultOutcomeCancelled, 0
			case "rights_refusal", "not_ready", "changed_launch":
				want, starts = iwire.ChatResultOutcomeFailed, 0
			}
			if mode == "not_ready" {
				supervisor.set(fwire.DeclarationReadinessNotReady, "fixture")
			} else {
				supervisor.mu.Lock()
				supervisor.child = activationFixtureChild{occurrence: process}
				supervisor.mu.Unlock()
				supervisor.set(fwire.DeclarationReadinessReady, "")
			}
			if mode == "changed_launch" {
				// A one-shot Observe can renew caller evidence and restart
				// standing. Wait for the marked second read before sending it.
				select {
				case <-generationRotated:
				case <-ctx.Done():
					t.Fatal("the second marked standing read did not rotate the launch")
				}
			}
			var end *iwire.ChatResult
			for cursor, tries := page.Next, 0; tries < 8 && end == nil; tries++ {
				page, err = client.Observe(admission.Request, cursor, 32, 8000, runtimeTestBudgetMillis(t, time.Second))
				if err != nil || page.Outcome != iwire.PageOutcomePage {
					t.Fatalf("observe accepted operation: %+v, %v", page, err)
				}
				for _, event := range page.Events {
					if event.End != nil {
						end = event.End
					}
				}
				cursor = page.Next
			}
			if end == nil || end.Outcome != want || leaf.historyReads.Load() != starts || leaf.starts.Load() != starts {
				t.Fatalf("wanted terminal %s and %d native calls of each kind; got %+v, history %d, starts %d", want, starts, end, leaf.historyReads.Load(), leaf.starts.Load())
			}
			if mode == "rights_refusal" && (end.Cause != "rights:denied" || end.Refusal == nil) {
				t.Fatalf("fresh Rights denial lost its typed refusal: %+v", end)
			}
			if mode == "changed_launch" && (readyStandingReads.Load() < 2 || end.Cause != "invalid") {
				t.Fatalf("final generation refusal: standing reads %d, terminal %+v", readyStandingReads.Load(), end)
			}
		})
	}
}
