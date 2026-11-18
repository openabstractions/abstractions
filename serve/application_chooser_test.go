package main

import (
	"context"
	"crypto/sha256"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	contentdigest "github.com/openabstractions/abstraction-storage/go/digest"
)

// chooserDirectory is a directory where the fixture app's confirmed
// applications@3 declaration names the oa-transcription and oa-speech
// choosers, as OpenCode's manifest does after ruling 3.
func chooserDirectory() *applicationDirectory {
	d := setupDirectory(setupGrants())
	d.unconfirmed = map[string]selfMark{}
	m := registration.Manifest{Version: "applications@3", Name: "opencode", Title: "OpenCode",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}, Host: registration.HostRecipe{ReadinessDeadlineMs: 100},
		Choosers: &registration.Choosers{Entries: []registration.Chooser{{Name: "oa-transcription", Modality: "transcription"}, {Name: "oa-speech", Modality: "speech"}}}}
	raw := registration.EncodeManifest(&m)
	d.v3 = &applicationV3Registrations{entries: map[string]applicationV3Registration{"opencode": {State: "enabled"}},
		files: map[string]applicationV3ManifestFile{"opencode": {Raw: raw, Digest: applicationV3Hash(raw),
			Source: applicationV3Source{Program: setupTestApp, FileKey: "fixture-held-key", Code: identity.Code{Trusted: true}, Proof: identity.ProofBound}}}}
	return d
}

// A chooser counts for the program whose kept declaration names it with that
// modality, and for no other program, modality, name or unkept declaration.
func TestDeclaredChooserReadsTheKeptDeclaration(t *testing.T) {
	ctx := context.Background()
	app := inference.Subject{Account: setupTestAccount, Program: setupTestApp}
	for _, c := range []struct {
		subject        inference.Subject
		name, modality string
		want           bool
	}{
		{app, "oa-transcription", "transcription", true},
		{app, "oa-speech", "speech", true},
		{app, "oa-transcription", "speech", false},
		{app, "oa-chat", "transcription", false},
		{inference.Subject{Account: setupTestAccount, Program: setupTestOther}, "oa-transcription", "transcription", false},
		{inference.Subject{Account: "another-account", Program: setupTestApp}, "oa-transcription", "transcription", false},
	} {
		got, err := chooserDirectory().declaredChooser(ctx, c.subject, c.name, c.modality)
		if err != nil || got != c.want {
			t.Fatalf("%+v %s %s: %v %v, want %v", c.subject, c.name, c.modality, got, err, c.want)
		}
	}
	for _, state := range []string{"pending", "disabled"} {
		d := chooserDirectory()
		e := d.v3.entries["opencode"]
		e.State = state
		d.v3.entries["opencode"] = e
		if got, err := d.declaredChooser(ctx, app, "oa-transcription", "transcription"); err != nil || got {
			t.Fatalf("a %s registration: %v %v", state, got, err)
		}
	}
	var none *runtimeProviders
	if _, err := none.declaredChooser(ctx, app, "oa-transcription", "transcription"); err == nil {
		t.Fatal("a runtime without registrations answered a chooser")
	}
}

// chooserManifestDecoder admits a registration's manifest bytes with the
// public codec; the fixture supplies no signed program.
func chooserManifestDecoder(raw []byte, program string, _ *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
	m, err := registration.DecodeManifest(raw)
	if err != nil {
		return wire.ApplicationDescriptor{}, "", err
	}
	return wire.ApplicationDescriptor{Name: m.Name, Program: program, Title: m.Title}, applicationV3Hash(raw), nil
}

func chooserStateDirectory(t *testing.T, state string) *applicationDirectory {
	t.Helper()
	d, err := openTestApplications(state, setupTestAccount, func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := d.attachApplicationV3(context.Background(), chooserManifestDecoder); err != nil {
		t.Fatal(err)
	}
	d.operator = func(p string) bool { return p == "operator" }
	return d
}

// A registration written to the runtime's registration folder answers
// through runtimeProviders.declaredChooser after the directory reopens from
// disk. A pending-ownership or removing self mark on the app declares no
// chooser.
func TestDeclaredChooserReadsAWrittenRegistration(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	program := registration1459Program("chooser-app.exe")
	m := registration.Manifest{Version: "applications@3", Name: "chooser-app", Title: "Chooser App",
		Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}, Host: registration.HostRecipe{ReadinessDeadlineMs: 100},
		Choosers: &registration.Choosers{Entries: []registration.Chooser{{Name: "oa-transcription", Modality: "transcription"}}}}
	raw := registration.EncodeManifest(&m)
	file := applicationV3ManifestFile{Raw: raw, Digest: applicationV3Hash(raw), Source: applicationV3Source{Program: program,
		FileKey: applicationV3Hash([]byte(program)), Code: identity.Code{Trusted: true, Subject: "synthetic test provenance"}, Proof: identity.ProofBound}}
	writer := chooserStateDirectory(t, state)
	if out := writer.publishApplicationV3(ctx, wire.ApplicationDescriptor{Name: m.Name, Program: program, Title: m.Title}, file, "operator", ""); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("publish: %+v", out)
	}
	d := chooserStateDirectory(t, state)
	if d.v3.entries["chooser-app"].State != "enabled" {
		t.Fatalf("reopened registration %+v", d.v3.entries["chooser-app"])
	}
	p := &runtimeProviders{registrationDirectory: func() *applicationDirectory { return d }}
	app := inference.Subject{Account: setupTestAccount, Program: program}
	if got, err := p.declaredChooser(ctx, app, "oa-transcription", "transcription"); err != nil || !got {
		t.Fatalf("the written chooser: %v %v", got, err)
	}
	if got, err := p.declaredChooser(ctx, app, "oa-speech", "speech"); err != nil || got {
		t.Fatalf("an undeclared chooser: %v %v", got, err)
	}
	for name, mark := range map[string]selfMark{
		"pending ownership": {Program: program},
		"removing":          {Program: program, Removing: true, Question: "fixture-remove", RemovalRevision: strings.Repeat("e", 64)},
	} {
		d.mu.Lock()
		err := d.setMarkLocked(ctx, "chooser-app", mark)
		d.mu.Unlock()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := p.declaredChooser(ctx, app, "oa-transcription", "transcription"); err != nil || got {
			t.Fatalf("%s: the marked app declared %v %v", name, got, err)
		}
		d.mu.Lock()
		err = d.clearMarkLocked(ctx, "chooser-app")
		d.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
}

// The fixture app's oa-transcription chooser transcribes through
// transcription@1 StartByPolicy on the model the person chose for it: the
// declaration comes from the registry, the policy from the runtime's
// selection store, and the call runs inference's Start admission against a
// fixture server (architect ruling 2026-11-28, adopters-declared-only,
// ruling 3). A policy the app does not declare refuses before any request.
func TestStartByPolicyTranscribesOnTheChosenModel(t *testing.T) {
	ctx := context.Background()
	audio := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 64)...)
	sum := sha256.Sum256(audio)
	audioDigest := contentdigest.Hex(sum[:])
	var mu sync.Mutex
	var bodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models"):
			_, _ = io.WriteString(w, `{"data":[{"id":"whisper-large"},{"id":"chosen-whisper"}]}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/audio/transcriptions"):
			body, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(body))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"language":"en","duration":2,"segments":[{"start":0,"end":2,"text":"hello"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	routes := router.New(router.NewHosted("cloud", upstream.URL+"/v1", router.WireOpenAICompatible, "cloudcred"))
	routes.UseCredentials(func(context.Context, string, string, string) (map[string]string, error) { return nil, nil })
	routes.Survey()

	app := inference.Subject{Account: setupTestAccount, Program: setupTestApp}
	o := &inferenceOperator{dir: t.TempDir(), credentials: &runtimeCredentials{runtimeRights: &runtimeRights{owner: setupTestAccount}}}
	chosen := iwire.SelectionPolicyV2{Name: "oa-transcription", Candidates: []iwire.SelectionCandidateV2{{Model: "chosen-whisper", Placement: iwire.CandidatePlacementHosted, Credential: "cloudcred"}}}
	if change := o.putSelectionScopeV2(ctx, app, "", chosen); change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("the person's choice: %+v", change)
	}
	d := chooserDirectory()
	p, err := inference.New(inference.Config{Router: routes, ResolveSelectionV2: o.ResolveSelectionV2, DeclaredChooser: d.declaredChooser,
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return map[string]string{"Authorization": "Bearer fixture"}, "applied"
		},
		ResolveContent: func(_ context.Context, subject inference.Subject, digest string, limit int64) ([]byte, inference.ContentOutcome) {
			if subject != app || digest != audioDigest {
				return nil, inference.ContentUnknown
			}
			return append([]byte(nil), audio...), inference.ContentResolved
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	request := iwire.TranscriptionRequest{AudioDigest: audioDigest, MediaType: "audio/wav", Timestamps: iwire.TimestampModeSegment, Guarantees: []iwire.RequestGuarantee{}}
	if a := p.StartTranscriptionByPolicy(ctx, app, "oa-speech", request); a.Outcome != iwire.StartOutcomeInvalid || a.Reason != "selection:undeclared" {
		t.Fatalf("a speech chooser named for transcription: %+v", a)
	}
	if a := p.StartTranscriptionByPolicy(ctx, inference.Subject{Account: setupTestAccount, Program: setupTestOther}, "oa-transcription", request); a.Outcome != iwire.StartOutcomeInvalid || a.Reason != "selection:undeclared" {
		t.Fatalf("another program's call: %+v", a)
	}
	a := p.StartTranscriptionByPolicy(ctx, app, "oa-transcription", request)
	if a.Outcome != iwire.StartOutcomeAccepted || a.Host != "cloud" || a.Model != "chosen-whisper" {
		t.Fatalf("admission %+v", a)
	}
	// The local provider returns a terminal delta after the request. Preserve
	// the existing integration budget for starting and reading the producer.
	const transcriptionFixtureBudget = 5 * time.Second
	deadline := time.Now().Add(transcriptionFixtureBudget)
	var end *iwire.TranscriptionReply
	for cursor := int64(0); end == nil && time.Now().Before(deadline); {
		page := p.ObserveTranscription(ctx, app, a.Operation, cursor, 16, 65536, 500)
		for _, delta := range page.Deltas {
			cursor = delta.Sequence + 1
			if delta.TranscriptionEnd != nil {
				end = delta.TranscriptionEnd
			}
		}
	}
	if end == nil || end.Outcome != iwire.ReplyOutcomeCompleted || end.Host != "cloud" || end.Model != "chosen-whisper" {
		t.Fatalf("end %+v", end)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 || !strings.Contains(bodies[0], "chosen-whisper") {
		t.Fatalf("upstream requests %q", bodies)
	}
}
