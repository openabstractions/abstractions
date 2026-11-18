package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
)

// runtimeFixtureApp is a fixture application attached to the gateway of an
// in-process runtime on a test home: a kept applications@3 declaration, an
// owned host on a pipe that answers app_describe, and the instance its
// announcement through the runtime's own applications@3 endpoint made.
type runtimeFixtureApp struct {
	options     runtimeFlags
	g           *applicationV3Gateway
	manifest    *registrationwire.Manifest
	description *appmodel.Description
	instance    string
	// held receives each call of a command named "note.hold", which the
	// fixture never answers; host is the application host's end of the
	// session, and session the runtime's.
	held    chan string
	host    net.Conn
	session *ownedApplicationSession
}

// newRuntimeFixtureApp starts the shipped runtime composition (gatedRuntime)
// and attaches the fixture through the runtime's own directory, rights
// policy and gateway. The declaration's source is synthetic provenance, so
// the held-image recheck alone is replaced.
func newRuntimeFixtureApp(t *testing.T, declared []appmodel.DeclaredCommand, served []appmodel.CommandSpec) *runtimeFixtureApp {
	t.Helper()
	composed := make(chan *applicationsHost, 1)
	var state string
	previous := runtimeApplicationsComposed
	runtimeApplicationsComposed = func(stateDir string, h *applicationsHost) {
		if stateDir == state {
			composed <- h
		}
	}
	t.Cleanup(func() { runtimeApplicationsComposed = previous })
	options := gatedRuntimeWith(t, func(o *runtimeFlags) { state = o.stateDir })
	var h *applicationsHost
	select {
	case h = <-composed:
	default:
		t.Fatal("the runtime composed no applications@3 gateway")
	}
	g, d := h.v3, h.directory
	ctx := t.Context()

	peer, _ := applicationV3NativePeer(t)
	subject, err := enforce.SubjectFromPeer(peer)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range append(append([]string(nil), appmodel.CommandActions...), ActionApplicationRead, ActionApplicationAnnounce) {
		if err := g.policy.policy.Set(subject, action, "app:fixture", true); err != nil {
			t.Fatal(err)
		}
	}
	f := &runtimeFixtureApp{options: options, g: g, held: make(chan string, 4)}
	f.manifest = &registrationwire.Manifest{Version: "applications@3", Name: "fixture", Title: "Fixture", Host: registrationwire.HostRecipe{ReadinessDeadlineMs: 1000},
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1", Commands: declared}}
	f.description = &appmodel.Description{Version: "appmodel@1", Kinds: []appmodel.Kind{{Name: "note", Schema: `{}`, Fields: []appmodel.KindField{}}}, Commands: served, Extensions: []string{},
		Bounds: appmodel.ContextBounds{SnapshotBytes: 4096, ChangeBytes: 1024, RetainedRevisions: 16, PendingProposals: 1, CallsInFlight: 1}}
	display, file := registration1459File(t, "fixture", subject.Program, f.manifest.Title)
	file.Raw = registrationwire.EncodeManifest(f.manifest)
	file.Digest = applicationV3Hash(file.Raw)
	file.Accepted, file.Verified = registrationTime(d.now()), registrationTime(d.now())
	if out := d.publishApplicationV3(ctx, display, file, "operator", ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	revision := d.v3.entries["fixture"].Revision
	load := g.load
	g.load = func(ctx context.Context, peer *identity.Peer, name string) (*applicationV3Kept, error) {
		k, err := load(ctx, peer, name)
		if err == nil {
			k.recheck = func(context.Context) error { return nil }
		}
		return k, err
	}

	s, server := applicationV3PendingSession(t, peer)
	s.binding.runtimeEpoch, s.binding.manifestRevision = g.epoch, revision
	reader := ownedFixtureInitialize(t, s, server, "2025-11-25")
	f.host, f.session = server, s
	g.mu.Lock()
	g.owned["fixture"] = s
	g.mu.Unlock()
	go func() {
		for {
			request := ownedFixtureRequest(t, reader)
			if request == nil {
				return
			}
			var params struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(request["params"], &params) != nil {
				return
			}
			var raw []byte
			if params.Name == "note.hold" {
				f.held <- string(request["id"])
				continue
			}
			switch params.Name {
			case "app_describe":
				raw, _ = appmodel.ToJSON(&appmodel.DescriptionResult{Outcome: appmodel.ReadingOutcomePage, Description: f.description})
			default:
				raw, _ = appmodel.ToJSON(&appmodel.ContextPage{Outcome: appmodel.ReadingOutcomePage, Contexts: []appmodel.ContextEntry{}})
			}
			ownedFixtureReply(server, request["id"], map[string]any{"structuredContent": json.RawMessage(`{}`), "content": []map[string]string{{"type": "text", "text": string(raw)}}})
		}
	}()

	// The host announces through the runtime's resolved applications@3.
	gateway := f.client(t)
	change, err := gateway.Announce(receiptKey(1, time.Now()), legacy.ApplicationPresence{Application: "fixture", LeaseMs: 30000, Interfaces: []legacy.ApplicationInterface{}, Contexts: []legacy.ApplicationContext{{Name: "view", Revision: "r1"}}})
	if err != nil || change.Outcome != legacy.ApplicationOutcomeApplied || s.bindingValue().instance != change.Instance {
		t.Fatalf("announce through the runtime: %+v %v", change, err)
	}
	f.instance = change.Instance
	return f
}

// client is an applications@3 client of the runtime, resolved as the CLI
// resolves it.
func (f *runtimeFixtureApp) client(t *testing.T) *applications.ApplicationsClient {
	t.Helper()
	gateway, err := applicationsV3Client(t.Context(), client.NewVerified(f.options.endpoint, runtimeExpectation(t)))
	if err != nil {
		t.Fatal(err)
	}
	return gateway
}

// runtimeRecords reads the runtime's own records of the undeclared command
// message through the application log reader, as app check reads them.
func (f *runtimeFixtureApp) runtimeRecords(t *testing.T) []logwire.Record {
	t.Helper()
	records, err := appCheckRecords(t.Context(), client.NewVerified(f.options.endpoint, runtimeExpectation(t)))
	if err != nil {
		t.Fatal(err)
	}
	kept := []logwire.Record{}
	for _, r := range records {
		if r.Msg == undeclaredCommandMessage {
			kept = append(kept, r)
		}
	}
	return kept
}

// Architect ruling 2026-11-24 item 33 on the shipped runtime: the fixture
// serves note.read, declared, and note.secret, which its manifest lacks.
// The runtime's Commands leaves note.secret out and writes one WARN record,
// app check lists it under "not declared" from the runtime's records, and a
// second Commands writes no second record.
func TestTheRuntimeRecordsAServedUndeclaredCommandOnceAndAppCheckListsIt(t *testing.T) {
	f := newRuntimeFixtureApp(t,
		[]appmodel.DeclaredCommand{{Name: "note.read", Class: appmodel.CommandClassRead}, {Name: "note.write", Class: appmodel.CommandClassEdit}},
		[]appmodel.CommandSpec{
			{Name: "note.read", Class: appmodel.CommandClassRead, Title: "Read", InputSchema: `{}`, OutputSchema: `{}`, Targets: []string{}},
			{Name: "note.secret", Class: appmodel.CommandClassRead, Title: "Secret", InputSchema: `{}`, OutputSchema: `{}`, Targets: []string{}},
		})
	if records := f.runtimeRecords(t); len(records) != 0 {
		t.Fatalf("records before any Commands: %+v", records)
	}

	gateway := f.client(t)
	listed, err := gateway.Commands(appmodel.CommandsQuery{Application: "fixture", Instance: f.instance})
	if err != nil || listed.Outcome != applications.OutcomePage || listed.Answer == nil || listed.Answer.Outcome != appmodel.ReadingOutcomePage ||
		len(listed.Answer.Commands) != 1 || listed.Answer.Commands[0].Name != "note.read" {
		t.Fatalf("Commands lists the declared, served command alone: %+v %v", listed, err)
	}
	records := f.runtimeRecords(t)
	if len(records) != 1 || records[0].Level != logwire.LevelWarn || records[0].Attrs["command"] != "note.secret" || records[0].Attrs["application"] != "fixture" {
		t.Fatalf("one WARN record names the command and the application: %+v", records)
	}
	program := testProgram(t)
	t.Logf("runtime record: %s %s %v", records[0].Time, records[0].Msg, records[0].Attrs)

	manifest := filepath.Join(t.TempDir(), "application-manifest.json")
	if err := os.WriteFile(manifest, registrationwire.EncodeManifest(f.manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diagnostics strings.Builder
	err = appCommand([]string{"check", manifest, "--endpoint", f.options.endpoint, "--runtime-program", program, "--timeout", "30s"}, &out, &diagnostics)
	assertExit(t, err, oasetup.ExitRefusedCall, "app check of a mismatched application")
	want := "not served: note.write (edit)\nnot declared: note.secret (record at " + records[0].Time + ")\n"
	if out.String() != want {
		t.Fatalf("app check report:\n%s\nwant:\n%s\ndiagnostics: %s", out.String(), want, diagnostics.String())
	}
	t.Logf("app check:\n%s", out.String())

	// app check's own Commands and this one write no second record.
	if _, err := gateway.Commands(appmodel.CommandsQuery{Application: "fixture", Instance: f.instance}); err != nil {
		t.Fatal(err)
	}
	if records := f.runtimeRecords(t); len(records) != 1 {
		t.Fatalf("a second Commands wrote another record: %+v", records)
	}

	// Without a verified runtime program the records are not read, and the
	// report carries the rest.
	out.Reset()
	err = appCommand([]string{"check", manifest, "--endpoint", f.options.endpoint, "--timeout", "30s"}, &out, &diagnostics)
	assertExit(t, err, oasetup.ExitRefusedCall, "app check without the runtime's program")
	if !strings.HasPrefix(out.String(), "not served: note.write (edit)\nrecords: not read: ") || strings.Contains(out.String(), "not declared") {
		t.Fatalf("app check without the records:\n%s", out.String())
	}
	t.Logf("app check without --runtime-program:\n%s", out.String())
}
