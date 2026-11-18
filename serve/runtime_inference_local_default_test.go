package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	contentdigest "github.com/openabstractions/abstraction-storage/go/digest"
)

func localAudioFixtureHTTP(server *httptest.Server) func(context.Context, *router.Host) (*http.Client, error) {
	return func(_ context.Context, host *router.Host) (*http.Client, error) {
		if host == nil || host.Hosted || host.Base != server.URL {
			return nil, errors.New("unexpected origin for local audio fixture")
		}
		switch {
		case host.Name == "whispercpp" && host.Chat == "/inference":
			return server.Client(), nil
		case host.Name == "piper" && host.Chat == "/synthesize":
			return server.Client(), nil
		default:
			return nil, errors.New("unexpected route for local audio fixture")
		}
	}
}

func TestGenericSelectionUsesOnlyPermittedLocalOffers(t *testing.T) {
	ctx := t.Context()
	audio := append([]byte("RIFF\x24\x00\x00\x00WAVEfmt "), make([]byte, 64)...)
	sum := sha256.Sum256(audio)
	digest := contentdigest.Hex(sum[:])
	var localSends atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/inference" {
			http.NotFound(w, r)
			return
		}
		localSends.Add(1)
		if _, err := io.WriteString(w, `{"language":"en","duration":1,"text":"hello"}`); err != nil {
			t.Error(err)
		}
	}))
	defer local.Close()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			if _, err := io.WriteString(w, `{"data":[{"id":"hosted-whisper"}]}`); err != nil {
				t.Error(err)
			}
			return
		}
		t.Error("sent inference to a hosted server")
		http.NotFound(w, r)
	}))
	defer cloud.Close()
	hosted := router.NewHosted("cloud", cloud.URL+"/v1", router.WireOpenAICompatible, "cloudcred")
	whisper := router.WhisperCPP(local.URL)
	whisper.BindingID = "fixture-whisper"
	rt := router.New(whisper, hosted)
	rt.UseCredentials(func(context.Context, string, string, string) (map[string]string, error) { return nil, nil })
	rt.Survey()

	rights, _, _ := inputAsks(t)
	rights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		t.Error("local offer selection asked for permission")
		return ""
	}
	app := inference.Subject{Account: rights.owner, Program: setupTestApp}
	bound := rwire.Subject{Account: app.Account, Program: app.Program}
	o := &inferenceOperator{dir: t.TempDir(), router: rt, credentials: &runtimeCredentials{runtimeRights: rights}}
	const name = "oa-transcription-default"
	if result := o.ReadEffective(ctx, app, name); result.Outcome != iwire.SelectionReadOutcomeUnknown {
		t.Fatalf("ungranted local offer: %+v", result)
	}
	if err := rights.policy.Set(bound, inference.ActionComplete, inference.ResourceHost("whispercpp"), true); err != nil {
		t.Fatal(err)
	}
	if read := o.ReadEffective(ctx, app, name); read.Outcome != iwire.SelectionReadOutcomeFound || read.Revision != "" || read.Policy == nil ||
		read.Policy.Name != name || len(read.Policy.Candidates) != 1 || read.Policy.Candidates[0].Provider != "whispercpp" {
		t.Fatalf("effective local offer: %+v", read)
	}
	config := inference.Config{
		Router: rt, ResolveSelectionV2: o.ResolveSelectionV2, Decide: o.credentials.decideInference,
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			t.Error("local transcription tried to apply a credential")
			return nil, "unavailable"
		},
		DeclaredChooser: func(_ context.Context, subject inference.Subject, policy, profile string) (bool, error) {
			return subject == app && policy == name && profile == router.ProfileTranscription, nil
		},
		ResolveContent: func(_ context.Context, subject inference.Subject, want string, _ int64) ([]byte, inference.ContentOutcome) {
			if subject != app || want != digest {
				return nil, inference.ContentUnknown
			}
			return audio, inference.ContentResolved
		},
	}
	request := iwire.TranscriptionRequest{AudioDigest: digest, MediaType: "audio/wav", Timestamps: iwire.TimestampModeNone}
	unverified, err := inference.New(config)
	if err != nil {
		t.Fatal(err)
	}
	refused := unverified.StartTranscriptionByPolicy(ctx, app, name, request)
	if err := unverified.Close(); err != nil {
		t.Fatal(err)
	}
	if refused.Outcome != iwire.StartOutcomeNoHost || refused.Reason != "engine:unverified:whispercpp" || localSends.Load() != 0 {
		t.Fatalf("unverified local offer sent %d requests: %+v", localSends.Load(), refused)
	}

	config.LocalHTTP = func(_ context.Context, host *router.Host) (*http.Client, error) {
		if host == nil || host.Hosted || host.Name != whisper.Name || host.Wire != whisper.Wire ||
			host.Base != local.URL || host.BindingID != whisper.BindingID {
			return nil, identity.ErrNotProven
		}
		return local.Client(), nil
	}
	p, err := inference.New(config)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	admission := p.StartTranscriptionByPolicy(ctx, app, name, request)
	if admission.Outcome != iwire.StartOutcomeAccepted || admission.Host != "whispercpp" || admission.Model != "whisper" {
		t.Fatalf("start with virgin state: %+v", admission)
	}
	var end *iwire.TranscriptionReply
	var cursor int64
	for range 20 {
		page := p.ObserveTranscription(ctx, app, admission.Operation, cursor, 16, 65536, 500)
		for _, delta := range page.Deltas {
			cursor = delta.Sequence + 1
			if delta.TranscriptionEnd != nil {
				end = delta.TranscriptionEnd
			}
		}
		if page.AtEnd || end != nil {
			break
		}
	}
	if end == nil || end.Outcome != iwire.ReplyOutcomeCompleted {
		t.Fatalf("transcription: %+v", end)
	}

	profile := iwire.SelectionPolicyV2{Name: router.ProfileTranscription, Candidates: []iwire.SelectionCandidateV2{
		{Model: "whisper", Provider: "absent", Placement: iwire.CandidatePlacementLocal},
	}}
	change := o.putSelectionScopeV2(ctx, inference.Subject{Account: app.Account}, "", profile)
	if change.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("profile default: %+v", change)
	}
	if read := o.ReadEffective(ctx, app, name); read.Revision != change.Revision || read.Policy == nil ||
		read.Policy.Candidates[0].Provider != "absent" {
		t.Fatalf("effective profile default: %+v", read)
	}
	if result := p.StartTranscriptionByPolicy(ctx, app, name, request); result.Outcome != iwire.StartOutcomeNoHost ||
		result.Reason != "selection:provider_stale" {
		t.Fatalf("unavailable pin fell through to an offer: %+v", result)
	}
	if err := os.WriteFile(o.selectionPath(), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if result := p.StartTranscriptionByPolicy(ctx, app, name, request); result.Outcome != iwire.StartOutcomeUnavailable ||
		result.Reason != "selection:unavailable" {
		t.Fatalf("corrupt policy store fell through to an offer: %+v", result)
	}

	if err := rights.policy.Set(bound, inference.ActionComplete, inference.ResourceHost("cloud"), true); err != nil {
		t.Fatal(err)
	}
	o.dir, o.router = t.TempDir(), router.New(hosted)
	o.router.UseCredentials(func(context.Context, string, string, string) (map[string]string, error) { return nil, nil })
	o.router.Survey()
	if read := o.ReadEffective(ctx, app, name); read.Outcome != iwire.SelectionReadOutcomeUnknown {
		t.Fatalf("hosted offer was selected: %+v", read)
	}
	if sent := localSends.Load(); sent != 1 {
		t.Fatalf("local requests: got %d, want the one admitted transcription", sent)
	}
}

func TestGenericAudioPoliciesForAnUnregisteredProgram(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("native transport cannot prove the caller program")
	}
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	var localWork, hostedRequests atomic.Int32
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /inference":
			localWork.Add(1)
			if _, err := io.WriteString(w, `{"language":"en","duration":1,"text":"hello"}`); err != nil {
				t.Error(err)
			}
		case "POST /synthesize":
			localWork.Add(1)
			w.Header().Set("Content-Type", "audio/wav")
			if _, err := w.Write(gwWAV('s')); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer local.Close()
	hosted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hostedRequests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer hosted.Close()
	whisper, piper := router.WhisperCPP(local.URL), router.Piper(local.URL)
	whisper.BindingID, piper.BindingID = "fixture-whisper", "fixture-piper"
	rt := router.New(whisper, piper, router.NewHosted("cloud", hosted.URL, router.WireOpenAICompatible, "fixture-credential"))
	rt.Survey()
	rights, _, _ := inputAsks(t)
	rights.firstUse = func(context.Context, rwire.Subject, func() asks.Publisher, string, string) string {
		t.Error("generic audio selection asked for permission")
		return ""
	}
	server := runtimeExpectation(t)
	app := inference.Subject{Account: rights.owner, Program: identity.CanonicalProgramPath(server.Program)}
	bound := rwire.Subject{Account: app.Account, Program: app.Program}
	// This fixture has no app registrations for the real calling executable.
	registrations := &applicationDirectory{owner: app.Account}
	isolated, _ := isolatedRuntime(t)
	state := t.TempDir()
	c, err := composeContent(isolated, state, rights)
	if err != nil {
		t.Fatal(err)
	}
	grantInput(t, rights, app, inference.InputAudio, contentWriteAction, contentReadAction)
	for _, action := range []string{contentWriteAction, contentReadAction} {
		if err := rights.policy.Set(bound, action, speechOutputResource, true); err != nil {
			t.Fatal(err)
		}
	}
	audio := gwWAV('t')
	digest := digestOf(audio)
	if outcome := c.write(ctx, app, digest, audio); outcome != inference.ContentResolved {
		t.Fatalf("store fixture audio: %v", outcome)
	}
	o := &inferenceOperator{dir: state, router: rt, credentials: &runtimeCredentials{runtimeRights: rights}}
	p, err := inference.New(inference.Config{
		Router: rt, DeclaredChooser: registrations.declaredChooser, LocalHTTP: localAudioFixtureHTTP(local),
		ResolveSelectionV2: func(call context.Context, caller inference.Subject, name string) (iwire.SelectionPolicyV2, bool, error) {
			program, err := identity.SubjectProgram(inference.PeerFromContext(call), listen.Program.Path)
			if err != nil || caller.Account != app.Account || !identity.SameSubjectProgram(caller.Program, app.Program) ||
				!identity.SameSubjectProgram(program, app.Program) {
				t.Errorf("selection %s received caller %+v and proof for %q: %v", name, caller, program, err)
			}
			return o.ResolveSelectionV2(call, caller, name)
		},
		Decide: o.credentials.decideInference, ResolveContent: c.read, PrepareContentWrite: c.prepareWrite,
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			t.Error("an audio policy used a hosted credential")
			return nil, "unavailable"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	host, err := inferenceservice.Listen(isolated.endpoint, p)
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(serveCtx) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	transport := (listen.FrameClient{Endpoint: isolated.endpoint, Server: &server}).
		WithDefaults(listen.DefaultFrameTimeout, inferenceservice.MaxFrameBytes).WithContext(ctx)
	transcription, synthesis := iwire.NewTranscriptionClient(transport), iwire.NewSpeechClient(transport)

	dictation := iwire.TranscriptionRequest{AudioDigest: digest, MediaType: "audio/wav", Timestamps: iwire.TimestampModeNone,
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}}
	speech := iwire.SpeechRequest{Text: "hello", Format: iwire.SpeechFormatWav}
	account := inference.Subject{Account: app.Account}
	const listenPolicy, speakPolicy = "oa-transcription-default", "oa-speech-default"
	var transcriptionRevision string
	for _, test := range []struct {
		profile, name, other, host, model string
		start                             func(string) (iwire.Admission, error)
		observe                           func(string, int64, int64, int64, int64) (iwire.DeltaPage, error)
	}{
		{router.ProfileTranscription, listenPolicy, speakPolicy, whisper.Name, "whisper", func(name string) (iwire.Admission, error) {
			return transcription.StartByPolicy(name, dictation)
		}, transcription.Observe},
		{router.ProfileSpeech, speakPolicy, listenPolicy, piper.Name, "piper", func(name string) (iwire.Admission, error) {
			return synthesis.StartByPolicy(name, speech)
		}, synthesis.Observe},
	} {
		assertLocal := func() {
			t.Helper()
			a, err := test.start(test.name)
			if err != nil || a.Outcome != iwire.StartOutcomeAccepted || a.Host != test.host || a.Model != test.model || a.Operation == "" {
				t.Fatalf("%s admission: %+v, %v", test.name, a, err)
			}
			for cursor, tries := int64(0), 0; tries < 20; tries++ {
				page, err := test.observe(a.Operation, cursor, 16, 65536, 500)
				if err != nil || page.Outcome != iwire.PageOutcomePage {
					t.Fatalf("%s result: %+v, %v", test.name, page, err)
				}
				for _, delta := range page.Deltas {
					if delta.TranscriptionEnd != nil && delta.TranscriptionEnd.Outcome == iwire.ReplyOutcomeCompleted ||
						delta.SpeechEnd != nil && delta.SpeechEnd.Outcome == iwire.ReplyOutcomeCompleted {
						return
					}
				}
				if page.AtEnd {
					t.Fatalf("%s result: %+v", test.name, page)
				}
				cursor = page.Next
			}
			t.Fatalf("%s never completed", test.name)
		}
		for _, name := range []string{"custom-audio", test.other} {
			if d, err := test.start(name); err != nil || d.Outcome != iwire.StartOutcomeInvalid || d.Reason != "selection:undeclared" || d.Operation != "" {
				t.Fatalf("%s custom selection %s: %+v, %v", test.profile, name, d, err)
			}
		}
		if d, err := test.start(test.name); err != nil || d.Outcome != iwire.StartOutcomeNoHost || d.Reason != "selection:unknown" || d.Operation != "" {
			t.Fatalf("%s unpermitted local offer: %+v, %v", test.name, d, err)
		}
		if err := rights.policy.Set(bound, inference.ActionComplete, inference.ResourceHost(test.host), true); err != nil {
			t.Fatal(err)
		}
		assertLocal()
		policy := iwire.SelectionPolicyV2{Name: test.profile, Candidates: []iwire.SelectionCandidateV2{{
			Model: test.model, Provider: test.host, Placement: iwire.CandidatePlacementLocal,
		}}}
		result := o.putSelectionScopeV2(ctx, account, "", policy)
		if result.Outcome != iwire.EditOutcomeApplied {
			t.Fatalf("save %s account default: %+v", test.profile, result)
		}
		if test.profile == router.ProfileTranscription {
			transcriptionRevision = result.Revision
		}
		assertLocal()
		if err := rights.policy.Set(bound, inference.ActionComplete, inference.ResourceHost(test.host), false); err != nil {
			t.Fatal(err)
		}
		if d, err := test.start(test.name); err != nil || d.Outcome != iwire.StartOutcomeNotPermitted || d.Reason != "rights:denied" || d.Operation != "" {
			t.Fatalf("%s explicit complete Block: %+v, %v", test.name, d, err)
		}
	}
	beforeHosted := hostedRequests.Load()
	hostedDefault := iwire.SelectionPolicyV2{Name: router.ProfileTranscription, Candidates: []iwire.SelectionCandidateV2{{
		Model: "cloud-audio", Provider: "cloud", Placement: iwire.CandidatePlacementHosted, Credential: "fixture-credential",
	}}}
	if result := o.putSelectionScopeV2(ctx, account, transcriptionRevision, hostedDefault); result.Outcome != iwire.EditOutcomeApplied {
		t.Fatalf("save hosted account default: %+v", result)
	}
	if d, err := transcription.StartByPolicy(listenPolicy, dictation); err != nil || d.Outcome != iwire.StartOutcomeNoHost || d.Reason != "selection:placement" || d.Operation != "" {
		t.Fatalf("local-only dictation with a hosted account default: %+v, %v", d, err)
	}
	if localWork.Load() != 4 || hostedRequests.Load() != beforeHosted {
		t.Fatalf("local audio requests %d, hosted requests %d (started at %d)", localWork.Load(), hostedRequests.Load(), beforeHosted)
	}
}
