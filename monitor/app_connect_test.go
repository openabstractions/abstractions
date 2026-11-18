package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

type appConnectOldOperator struct {
	applications.ApplicationsOperator
}

func (appConnectOldOperator) Connect(applications.ChangeRequest) (applications.ConnectResult, error) {
	return applications.ConnectResult{}, applications.DispatchError("unknown_method")
}

type appConnectReading struct {
	applications.Applications
	row registration.Registration
}

func (a appConnectReading) Observe(applications.Query) (applications.Page, error) {
	return applications.Page{Outcome: applications.OutcomePage, Registrations: []registration.Registration{a.row}}, nil
}

func TestAppConnectOlderRuntimePreservesRequests(t *testing.T) {
	_, p := appPagePanel(t, true)
	program := filepath.Join(t.TempDir(), "notes.exe")
	const name, revision = "app-notes", "revision-fixture"
	manifest := registration.Manifest{Version: "applications@3", Name: name, Title: "Notes",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
		Host:   registration.HostRecipe{ReadinessDeadlineMs: 1000},
		Requests: []registration.RequestedPermission{{
			Action: "abstraction.asks/question.ask", Resource: `"account"`, Purpose: "Ask before changing a note.",
		}},
	}
	row := nativeRegistrationFixture(manifest, program, revision, "sha256:"+strings.Repeat("a", 64), nil)
	transport := boxOwnApplicationFixtureTransport{
		directory: &applications.ApplicationsDispatcher{Handler: appConnectReading{row: row}},
		operator:  &applications.ApplicationsOperatorDispatcher{Handler: appConnectOldOperator{}},
	}
	previous := appPageNative
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) {
		return &nativeApplications{application: name, transport: func(context.Context) applications.ApplicationsTransport {
			return transport
		}}, nil
	}
	t.Cleanup(func() { appPageNative = previous })
	path := "/app/" + name
	doc := appPageGet(t, p, path+"?k="+appPageKey).Body.String()
	if !strings.Contains(doc, ">Ask before changing a note<") || !strings.Contains(doc, `id="app-connect"`) ||
		!strings.Contains(doc, "appConnectButton.hidden=true") {
		t.Fatal("the app page must retain the requests and hide Connect when unsupported")
	}
	d := fwire.ApplicationDescriptor{Name: name, Program: program, Title: manifest.Title}
	raw, err := json.Marshal(appActionBody{Confirm: true, Shown: applicationDigest(&d), Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	rec := appPagePost(t, p, path+"/connect", string(raw))
	var response appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || response.Outcome != "unsupported" ||
		response.Message != "Restart OpenAbstractions to finish the update, then connect." {
		t.Fatalf("older runtime: %d %s", rec.Code, rec.Body)
	}
}

type appConnectUnavailableOperator struct {
	applications.ApplicationsOperator
}

func (appConnectUnavailableOperator) Connect(applications.ChangeRequest) (applications.ConnectResult, error) {
	return applications.ConnectResult{Outcome: applications.ConnectOutcomeUnavailable, Reason: "declared_host"}, nil
}

// A failed Connect logs its cause and writes one Activity line naming the
// app by the title in its record.
func TestAppConnectFailureLogsItsCause(t *testing.T) {
	_, p := appPagePanel(t, true)
	p.appActivity = applicationActivityLog{path: filepath.Join(t.TempDir(), "application-activity.json")}
	program := filepath.Join(t.TempDir(), "notes.exe")
	const name, revision = "app-notes", "revision-fixture"
	manifest := registration.Manifest{Version: "applications@3", Name: name, Title: "Notes",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
		Host:   registration.HostRecipe{ReadinessDeadlineMs: 1000},
	}
	row := nativeRegistrationFixture(manifest, program, revision, "sha256:"+strings.Repeat("a", 64), nil)
	transport := boxOwnApplicationFixtureTransport{
		directory: &applications.ApplicationsDispatcher{Handler: appConnectReading{row: row}},
		operator:  &applications.ApplicationsOperatorDispatcher{Handler: appConnectUnavailableOperator{}},
	}
	previous := appPageNative
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) {
		return &nativeApplications{application: name, transport: func(context.Context) applications.ApplicationsTransport {
			return transport
		}}, nil
	}
	t.Cleanup(func() { appPageNative = previous })
	var records bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&records, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	d := fwire.ApplicationDescriptor{Name: name, Program: program, Title: manifest.Title}
	raw, err := json.Marshal(appActionBody{Confirm: true, Shown: applicationDigest(&d), Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	rec := appPagePost(t, p, "/app/"+name+"/connect", string(raw))
	if !strings.Contains(rec.Body.String(), "OpenAbstractions could not connect this app.") {
		t.Fatalf("reply: %d %s", rec.Code, rec.Body)
	}
	line := records.String()
	for _, want := range []string{"could not connect", "app=app-notes", "cause=unavailable", "reason=declared_host"} {
		if !strings.Contains(line, want) {
			t.Fatalf("log lacks %q: %s", want, line)
		}
	}
	lines := p.appActivity.lines()
	if len(lines) != 1 || lines[0].App != "Notes" || lines[0].What != "Connect stopped. OpenAbstractions couldn't connect Notes." || lines[0].Outcome != "Couldn't connect" {
		t.Fatalf("Activity lines after the failed Connect: %+v", lines)
	}
}

// Connect is served disabled until the page's script sets its handler, a
// changed entry logs what changed.
func TestAppConnectAlwaysAnswers(t *testing.T) {
	_, p := appPagePanel(t, true)
	program := filepath.Join(t.TempDir(), "notes.exe")
	const name, revision = "app-notes", "revision-fixture"
	manifest := registration.Manifest{Version: "applications@3", Name: name, Title: "Notes",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
		Host:   registration.HostRecipe{ReadinessDeadlineMs: 1000},
		Requests: []registration.RequestedPermission{{
			Action: "abstraction.asks/question.ask", Resource: `"account"`, Purpose: "Ask before changing a note.",
		}},
	}
	row := nativeRegistrationFixture(manifest, program, revision, "sha256:"+strings.Repeat("a", 64), nil)
	transport := boxOwnApplicationFixtureTransport{
		directory: &applications.ApplicationsDispatcher{Handler: appConnectReading{row: row}},
		operator:  &applications.ApplicationsOperatorDispatcher{Handler: appConnectUnavailableOperator{}},
	}
	previous := appPageNative
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) {
		return &nativeApplications{application: name, transport: func(context.Context) applications.ApplicationsTransport {
			return transport
		}}, nil
	}
	t.Cleanup(func() { appPageNative = previous })
	var records bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&records, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	if doc := appPageGet(t, p, "/app/"+name+"?k="+appPageKey).Body.String(); !strings.Contains(doc, `id="app-connect" class="oa-primary" disabled data-revision="`+revision+`"`) {
		t.Fatal("Connect takes presses before its script runs")
	}
	press := func(revision string) appActionReply {
		d := fwire.ApplicationDescriptor{Name: name, Program: program, Title: manifest.Title}
		raw, err := json.Marshal(appActionBody{Confirm: true, Shown: applicationDigest(&d), Revision: revision})
		if err != nil {
			t.Fatal(err)
		}
		rec := appPagePost(t, p, "/app/"+name+"/connect", string(raw))
		var reply appActionReply
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return reply
	}
	if reply := press("older-revision"); reply.Outcome != "conflict" || reply.Message == "" {
		t.Fatalf("changed entry: %+v", reply)
	}
	if line := records.String(); !strings.Contains(line, "cause=conflict") || !strings.Contains(line, `reason="revision changed"`) {
		t.Fatalf("the log does not name the change: %s", line)
	}
}
