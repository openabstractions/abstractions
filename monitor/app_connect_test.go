package main

import (
	"context"
	"encoding/json"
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
	if !strings.Contains(doc, "Ask before changing a note.") || !strings.Contains(doc, `id="app-connect"`) ||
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
