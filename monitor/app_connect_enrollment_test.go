package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type appConnectAppliedOperator struct {
	applications.ApplicationsOperator
}

func (appConnectAppliedOperator) Connect(applications.ChangeRequest) (applications.ConnectResult, error) {
	return applications.ConnectResult{Outcome: applications.ConnectOutcomeApplied}, nil
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// The app-page Connect of the Claude integration runs the connection page's
// enroll step for Claude after it applies. A failed step writes a log line
// and shows on the app's page; a later success clears it.
func TestAppConnectOfAnAgentIntegrationRunsTheEnrollStep(t *testing.T) {
	_, p := appPagePanel(t, true)
	name := "oa-claude-integration"
	if party, _ := appConnectAgent(name); party != setup.AgentClaude {
		t.Fatalf("agent %q", party)
	}
	program := filepath.Join(t.TempDir(), name+".exe")
	const revision = "revision-fixture"
	manifest := registration.Manifest{Version: "applications@3", Name: name, Title: "Claude integration",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
		Host:   registration.HostRecipe{ReadinessDeadlineMs: 1000},
	}
	row := nativeRegistrationFixture(manifest, program, revision, "sha256:"+strings.Repeat("a", 64), nil)
	transport := boxOwnApplicationFixtureTransport{
		directory: &applications.ApplicationsDispatcher{Handler: appConnectReading{row: row}},
		operator:  &applications.ApplicationsOperatorDispatcher{Handler: appConnectAppliedOperator{}},
	}
	previous := appPageNative
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) {
		return &nativeApplications{application: name, transport: func(context.Context) applications.ApplicationsTransport {
			return transport
		}}, nil
	}
	t.Cleanup(func() { appPageNative = previous })
	var records lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&records, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	ran := make(chan setup.AgentParty, 2)
	fail := errors.New("helper: no installed image")
	step := previousEnrollStep(t)
	_ = step
	results := []error{fail, nil}
	appConnectEnrollStep = func(_ *servicePanel, _ context.Context, party setup.AgentParty) (string, error) {
		err := results[0]
		results = results[1:]
		defer func() { ran <- party }()
		if err != nil {
			return "", err
		}
		return "enrolled", nil
	}
	t.Cleanup(func() { appConnectEnrollFailures.Delete(name) })
	d := fwire.ApplicationDescriptor{Name: name, Program: program, Title: manifest.Title}
	raw, err := json.Marshal(appActionBody{Confirm: true, Shown: applicationDigest(&d), Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	connect := func() {
		t.Helper()
		rec := appPagePost(t, p, "/app/"+name+"/connect", string(raw))
		if !strings.Contains(rec.Body.String(), "is connected.") {
			t.Fatalf("reply: %d %s", rec.Code, rec.Body)
		}
		select {
		case party := <-ran:
			if party != setup.AgentClaude {
				t.Fatalf("enroll step for %s", party)
			}
		case <-t.Context().Done():
			t.Fatal("the enroll step did not run")
		}
	}
	connect()
	waitFor := func(done func() bool) {
		for !done() {
			if t.Context().Err() != nil {
				t.Fatal("timed out")
			}
		}
	}
	waitFor(func() bool { _, ok := appConnectEnrollFailures.Load(name); return ok })
	if !strings.Contains(records.String(), "stage=failed") || !strings.Contains(records.String(), "no installed image") {
		t.Fatalf("log %s", records.String())
	}
	if notice := appConnectEnrollmentNotice(name); !strings.Contains(notice, "Messaging is not set up") || !strings.Contains(notice, "no installed image") {
		t.Fatalf("notice %q", notice)
	}
	connect()
	waitFor(func() bool { _, ok := appConnectEnrollFailures.Load(name); return !ok })
	if appConnectEnrollmentNotice(name) != "" {
		t.Fatal("the notice stayed after a successful enrollment")
	}
}

func previousEnrollStep(t *testing.T) func(*servicePanel, context.Context, setup.AgentParty) (string, error) {
	previous := appConnectEnrollStep
	t.Cleanup(func() { appConnectEnrollStep = previous })
	return previous
}

// Every agent integration's app page shows Connect, whatever its manifest
// requests, and Connect runs the one enroll step for that agent.
func TestEveryAgentAppPageConnectsThroughTheEnrollStep(t *testing.T) {
	_, p := appPagePanel(t, true)
	ran := make(chan setup.AgentParty, 1)
	previousStep := appConnectEnrollStep
	appConnectEnrollStep = func(_ *servicePanel, _ context.Context, party setup.AgentParty) (string, error) {
		ran <- party
		return "enrolled", nil
	}
	t.Cleanup(func() { appConnectEnrollStep = previousStep })
	presentHost(t)
	previous := appPageNative
	t.Cleanup(func() { appPageNative = previous })
	for _, c := range []struct {
		manifest string
		party    setup.AgentParty
	}{
		{privateInput(t, "..", "adopters", "claude", "cmd", "oa-claude-integration", "application-manifest.json"), setup.AgentClaude},
		{privateInput(t, "..", "adopters", "codex", "cmd", "oa-codex-integration", "application-manifest.json"), setup.AgentCodex},
		{privateInput(t, "..", "adopters", "opencode", "installer", "application-manifest.json"), setup.AgentOpenCode},
	} {
		// The name and title the installer registers.
		raw, err := os.ReadFile(c.manifest)
		if err != nil {
			t.Fatal(err)
		}
		var installed struct{ Name, Title string }
		if err := json.Unmarshal(raw, &installed); err != nil || installed.Name == "" {
			t.Fatalf("%s: %v", c.manifest, err)
		}
		c := struct {
			name, title string
			party       setup.AgentParty
		}{installed.Name, installed.Title, c.party}
		program := filepath.Join(t.TempDir(), c.name+".exe")
		const revision = "revision-fixture"
		manifest := registration.Manifest{Version: "applications@3", Name: c.name, Title: c.title,
			Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
			Host:   registration.HostRecipe{ReadinessDeadlineMs: 1000},
		}
		row := nativeRegistrationFixture(manifest, program, revision, "sha256:"+strings.Repeat("a", 64), nil)
		transport := boxOwnApplicationFixtureTransport{
			directory: &applications.ApplicationsDispatcher{Handler: appConnectReading{row: row}},
			operator:  &applications.ApplicationsOperatorDispatcher{Handler: appConnectAppliedOperator{}},
		}
		name := c.name
		appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) {
			return &nativeApplications{application: name, transport: func(context.Context) applications.ApplicationsTransport {
				return transport
			}}, nil
		}
		doc := appPageGet(t, p, "/app/"+c.name+"?k="+appPageKey).Body.String()
		if !strings.Contains(doc, `id="app-connect"`) {
			t.Fatalf("%s: the app page has no Connect", c.name)
		}
		d := fwire.ApplicationDescriptor{Name: c.name, Program: program, Title: c.title}
		_ = d
		if !strings.Contains(doc, `data-revision=""`) {
			t.Fatalf("%s: the agent's Connect carries requests it does not have", c.name)
		}
		body, err := json.Marshal(appActionBody{Confirm: true})
		if err != nil {
			t.Fatal(err)
		}
		if rec := appPagePost(t, p, "/app/"+c.name+"/connect", string(body)); !strings.Contains(rec.Body.String(), "Answer the question") {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		select {
		case party := <-ran:
			if party != c.party {
				t.Fatalf("%s: enroll step for %s", c.name, party)
			}
		case <-t.Context().Done():
			t.Fatalf("%s: the enroll step did not run", c.name)
		}
	}
}

// An agent app the applications@3 read misses still shows its Connect on
// the applications@2 page, and Connect runs its enrollment.
func TestAgentAppPageOnTheDirectoryPathOffersConnect(t *testing.T) {
	apps, p := appPagePanel(t, true)
	ran := make(chan setup.AgentParty, 1)
	previousStep := appConnectEnrollStep
	appConnectEnrollStep = func(_ *servicePanel, _ context.Context, party setup.AgentParty) (string, error) {
		ran <- party
		return "enrolled", nil
	}
	t.Cleanup(func() { appConnectEnrollStep = previousStep })
	presentHost(t)
	previous := appPageNative
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) {
		return nil, errors.New("applications@3 unavailable")
	}
	t.Cleanup(func() { appPageNative = previous })
	d := fwire.ApplicationDescriptor{Name: "opencode", Program: filepath.Join(t.TempDir(), "OpenCode.exe"), Title: "OpenCode with OA", StartGuidance: "Open it from the Start menu."}
	apps.entries = append(apps.entries, fwire.ApplicationEntry{Descriptor: d, Scope: fwire.ScopeLocal})
	doc := appPageGet(t, p, "/app/opencode?k="+appPageKey).Body.String()
	if !strings.Contains(doc, `id="app-connect"`) {
		t.Fatal("the directory page of OpenCode has no Connect")
	}
	body, _ := json.Marshal(appActionBody{Confirm: true})
	if rec := appPagePost(t, p, "/app/opencode/connect", string(body)); !strings.Contains(rec.Body.String(), "Answer the question") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	select {
	case party := <-ran:
		if party != setup.AgentOpenCode {
			t.Fatalf("enroll step for %s", party)
		}
	case <-t.Context().Done():
		t.Fatal("the enroll step did not run")
	}
}

// presentHost has every agent's host program count as installed.
func presentHost(t *testing.T) {
	previous := agentHostMissing
	agentHostMissing = func(context.Context, setup.AgentParty) bool { return false }
	t.Cleanup(func() { agentHostMissing = previous })
}

// Without OpenCode installed for the account, OpenCode's Connect answers
// as Codex's does when its host is missing, and enrolls nothing.
func TestOpenCodeConnectWithoutOpenCodeAsksToInstallItFirst(t *testing.T) {
	_, p := appPagePanel(t, true)
	previousStep := appConnectEnrollStep
	appConnectEnrollStep = func(_ *servicePanel, _ context.Context, party setup.AgentParty) (string, error) {
		t.Errorf("enrollment ran for %s", party)
		return "", nil
	}
	t.Cleanup(func() { appConnectEnrollStep = previousStep })
	previous := agentHostMissing
	agentHostMissing = func(_ context.Context, party setup.AgentParty) bool { return party == setup.AgentOpenCode }
	t.Cleanup(func() { agentHostMissing = previous })
	body, err := json.Marshal(appActionBody{Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	rec := appPagePost(t, p, "/app/oa-opencode-integration/connect", string(body))
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
		t.Fatal(rec.Body.String(), err)
	}
	if reply.Outcome != "unavailable" || reply.Message != "Install OpenCode first, then connect." {
		t.Fatalf("%+v", reply)
	}
	appConnectEnrollments.Wait()
}
