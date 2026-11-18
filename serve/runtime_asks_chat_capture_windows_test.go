//go:build windows

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

type capturedChatRightsRecovery <-chan struct{}

func (capturedChatRightsRecovery) Error() string { return "rights:unavailable" }

func (r capturedChatRightsRecovery) AwaitRightsChange(ctx context.Context, _ bool, changed <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-r:
	case <-changed:
	}
	return ctx.Err() == nil
}

type permissionFixtureSession struct {
	ctx     context.Context
	session *listen.FrameSession
}

func (c permissionFixtureSession) ExchangeFrame(frame []byte) ([]byte, error) {
	return c.session.ExchangeFrameContext(c.ctx, frame)
}

func TestNativeChatPermissionUsesTheNewerObserveCapture(t *testing.T) {
	if err := identity.CanEver(listen.Program); err != nil {
		t.Skip(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	policy, err := rights.LoadDecisionPolicy(filepath.Join(t.TempDir(), "rights.json"), firstUseActions)
	if err != nil {
		t.Fatal(err)
	}
	a, book := firstUseBook(t)
	r := &runtimeRights{policy: policy, owner: a.rights.owner, firstUse: a.admitFirstUse}
	a.rights = r
	fixtureHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("the fixture reached an engine: %s %s", req.Method, req.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(fixtureHTTP.Close)
	const model = "capture-fixture-model"
	const bindingID = "capture-fixture-registration"
	fixtureProcess, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	host := router.OpenAICompatible("capture-fixture", fixtureHTTP.URL, "/v1", []string{model})
	host.BindingID = bindingID
	a.servers = func() []*router.Host { return []*router.Host{host} }
	ready := make(chan struct{})
	firstRead, firstCommit := make(chan chatPermissionProof, 1), make(chan struct{})
	nextRead, nextCommit := make(chan struct{}, 1), make(chan struct{})
	var calls atomic.Int32
	r.firstUseHost = func(call context.Context, s rwire.Subject, publisher func() asks.Publisher, resource string, extension *asks.ExtensionDisplay) string {
		switch calls.Add(1) {
		case 1:
			proof, ok := call.(chatPermissionProof)
			if !ok || proof.ChatPermissionProofGuard() == nil {
				t.Error("accepted operation had no caller capture")
				return ""
			}
			firstRead <- proof
			select {
			case <-firstCommit:
			case <-ctx.Done():
				return ""
			}
		case 2:
			nextRead <- struct{}{}
			select {
			case <-nextCommit:
			case <-ctx.Done():
				return ""
			}
		}
		return a.admitSelectedHostFirstUse(call, s, publisher, resource, extension)
	}
	routes := router.New(host)
	routes.Survey()
	p, err := inference.New(inference.Config{
		Router: routes, ChatLogicalOwner: "fixture-native-capture",
		LocalHTTP: func(call context.Context, selected *router.Host) (*http.Client, error) {
			if selected == nil || selected.BindingID != bindingID || selected.Base != fixtureHTTP.URL {
				return nil, identity.ErrNotProven
			}
			peer, err := enginehttp.InspectListener(call, selected.Base)
			if err != nil {
				return nil, err
			}
			process, err := peer.Process.AtLeast(identity.ProofBound)
			if err != nil || process.Recycled || process.PID != fixtureProcess.PID || !process.StartTime.Equal(fixtureProcess.StartTime) {
				return nil, identity.ErrNotProven
			}
			return enginehttp.NewClient(selected.Base, fixtureProcess)
		},
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			t.Error("the fixture read a credential")
			return nil, "unavailable"
		},
		Decide: func(call context.Context, subject inference.Subject, action, resource string) (string, error) {
			select {
			case <-ready:
				return r.decideInference(call, subject, action, resource)
			default:
				return "unavailable", capturedChatRightsRecovery(ready)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	options, _ := isolatedRuntime(t)
	server, err := inferenceservice.ListenForPlacement(options.endpoint, p, inference.ExecutionLocal)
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
	transport := listen.FrameClient{Endpoint: options.endpoint}.WithDefaults(0, inferenceservice.MaxFrameBytes)
	client := iwire.NewChatV3Client(transport.WithContext(ctx))
	history, err := client.GetHistoryWindow()
	if err != nil || history.Window == nil {
		t.Fatalf("history: %+v %v", history, err)
	}
	start, err := client.Start(iwire.RequestV3{
		Identity: acceptance.RequestIdentity{Key: "capture-guard", HistoryEpoch: history.Window.HistoryEpoch},
		Target:   iwire.ChatTarget{Model: model},
		Content: iwire.ChatContent{Messages: []iwire.ChatMessage{{Role: iwire.RoleUser, Parts: []iwire.ChatInputPart{
			{Kind: iwire.PartKindText, Text: "fixture"},
		}}}},
	})
	if err != nil || start.Outcome != iwire.ChatStartOutcomeAccepted || start.Request == "" {
		t.Fatalf("start: %+v %v", start, err)
	}
	close(ready)
	var old chatPermissionProof
	select {
	case old = <-firstRead:
	case <-ctx.Done():
		t.Fatal("first Rights read did not reach the permission edit")
	}
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transport.Server = &listen.ServerExpectation{Principal: principal, Program: identity.CanonicalProgramPath(program)}
	session, err := transport.OpenSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	current := iwire.NewChatV3Client(permissionFixtureSession{ctx, session})
	page, err := current.Observe(start.Request, 0, 256, 65536, 0)
	if err != nil || page.Outcome != iwire.PageOutcomePage || page.AtEnd || old.ChatPermissionProofGuard()() {
		t.Fatalf("the authenticated Observe did not replace the first capture: %+v %v", page, err)
	}
	close(firstCommit)
	select {
	case <-nextRead:
	case <-ctx.Done():
		t.Fatal("the current capture did not restart the permission read")
	}
	if records, _, err := book.ApplicationHistory(); err != nil || len(records) != 0 {
		t.Fatalf("a stale capture published a question: %+v %v", records, err)
	}
	close(nextCommit)
	for cursor := page.Next; ctx.Err() == nil; {
		page, err = current.Observe(start.Request, cursor, 256, 65536, runtimeTestBudgetMillis(t, time.Second))
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("observe: %+v %v", page, err)
		}
		for _, event := range page.Events {
			if event.End == nil {
				continue
			}
			end := event.End
			records, _, err := book.ApplicationHistory()
			if end.Outcome != iwire.ChatResultOutcomeFailed || end.Cause != "rights:not_granted" || end.Refusal == nil ||
				err != nil || len(records) != 1 || records[0].ID != end.Refusal.Question || !records[0].Pending() || calls.Load() != 2 {
				t.Fatalf("the current capture did not settle with its one question: %+v %+v %v", end, records, err)
			}
			return
		}
		cursor = page.Next
	}
	t.Fatal("the current caller did not settle the accepted operation")
}
