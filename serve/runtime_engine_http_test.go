package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestRuntimeEngineSurveyCancellationLeavesRegistryRepairPending(t *testing.T) {
	for _, mode := range []string{"application selection", "product proof"} {
		t.Run(mode, func(t *testing.T) {
			lifetime, cancel := context.WithCancel(t.Context())
			defer cancel()
			p, d, _ := registry3LegacyFixture(t)
			const base = "http://127.0.0.1:1"
			host := router.Ollama(base)
			var application *applicationLocalHost
			if mode == "application selection" {
				file := newHostFile(wire.HostEntry{Name: host.Name, Kind: "ollama", Base: base}, "fixture")
				application = &applicationLocalHost{owner: keptEngineApplication{name: host.Name}, directory: d,
					file: file, connection: make(chan struct{}), retired: make(chan struct{})}
				d.localEngineHosts.replace(application)
			}
			orphan := filepath.Join(d.v3.dir, strings.Repeat("a", 48)+".json.lock")
			reads := 0
			p.registrationDirectory = func() *applicationDirectory {
				reads++
				// RoundTrip first checks the application store. Its next
				// Registry read selects a live app or verifies the product.
				if reads == 2 {
					if err := os.WriteFile(orphan, nil, 0600); err != nil {
						t.Error(err)
					}
					cancel()
				}
				return d
			}
			scope := &startupHostSurveyScope{lifetime: lifetime}
			p.startupEngineSurvey.Store(scope)
			routes := router.NewWithHTTPClient(runtimeEngineHTTPClient(p, fixtureClientTimeout), host)
			p.hostBindings = &runtimeHostBindings{router: routes}
			original := context.WithValue(t.Context(), startupHostSurveyKey{}, scope)
			if err := routes.SurveyContext(ownedHostSurveyContext(original, routes)); !errors.Is(err, context.Canceled) {
				t.Fatalf("scoped survey cancellation = %v", err)
			}
			if reads != 2 || lifetime.Err() != context.Canceled {
				t.Fatalf("the shared survey missed the Registry observation: reads %d, %v", reads, lifetime.Err())
			}
			if raw, err := os.ReadFile(orphan); err != nil || len(raw) != 0 {
				t.Fatalf("the canceled survey repaired the Registry: %v", err)
			}
			if application != nil {
				d.localEngineHosts.withdraw(application)
			}
			p.registrationDirectory = func() *applicationDirectory { return d }
			if err := routes.SurveyContext(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("an ordinary survey did not perform its Registry repair: %v", err)
			}
			if p.startupEngineSurvey.Load() != scope || scope.finished.Load() {
				t.Fatal("an independent survey retired the original canceled scope without a checked publication")
			}
		})
	}
}

type fixtureEngineSurveyRoundTrip func(*http.Request) (*http.Response, error)

func (f fixtureEngineSurveyRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRuntimeEngineSurveyKeepsOverlappingLifetimesSeparate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type callerValueKey struct{}
		lifetime, cancelOwner := context.WithCancel(context.WithValue(t.Context(), callerValueKey{}, "owner"))
		defer cancelOwner()
		scope := &startupHostSurveyScope{lifetime: lifetime}
		scopedReads, independentReads := make(chan struct{}, 3), make(chan struct{}, 3)
		scopedTransport := make(chan error, 3)
		unblockOwner := make(chan struct{})
		releaseOwner := sync.OnceFunc(func() { close(unblockOwner) })
		defer releaseOwner()
		unblockIndependent := make(chan struct{})
		releaseIndependent := sync.OnceFunc(func() { close(unblockIndependent) })
		defer releaseIndependent()

		upstream := fixtureEngineSurveyRoundTrip(func(req *http.Request) (*http.Response, error) {
			ctx := req.Context()
			if ctx.Value(callerValueKey{}) != nil {
				t.Error("Router passed a caller value to a source")
			}
			body := `{"models":[]}`
			if req.URL.Path == "/api/tags" {
				if startupHostSurveyFrom(ctx) == scope {
					scopedReads <- struct{}{}
					<-ctx.Done()
					scopedTransport <- ctx.Err()
					<-unblockOwner
					return nil, ctx.Err()
				}
				independentReads <- struct{}{}
				select {
				case <-unblockIndependent:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				body = `{"models":[{"name":"independent-model"}]}`
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})
		p := &runtimeProviders{}
		p.startupEngineSurvey.Store(scope)
		client := &http.Client{Transport: &runtimeEngineTransport{providers: p, survey: true, upstream: upstream}}
		routes := router.NewWithHTTPClient(client, router.Ollama("http://fixture.invalid"))
		p.hostBindings = &runtimeHostBindings{router: routes}
		events := make(chan bool, 4)
		routes.OnSourceRead = func(complete bool) { events <- complete }

		survey := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)
			go func() { done <- routes.SurveyContext(ctx) }()
			return done
		}
		takeRead := func(reads <-chan struct{}, label string) {
			t.Helper()
			select {
			case <-reads:
			default:
				t.Fatalf("%s source read did not start", label)
			}
		}
		owner := ownedHostSurveyContext(context.WithValue(lifetime, startupHostSurveyKey{}, scope), routes)
		first := survey(owner)
		synctest.Wait()
		takeRead(scopedReads, "checked owner")

		independent := survey(context.WithValue(t.Context(), callerValueKey{}, "independent"))
		synctest.Wait()
		takeRead(independentReads, "independent")

		// A later caller with the same exact scope still joins the first
		// flight while the independent read is in progress.
		joined := ownedHostSurveyContext(context.WithValue(t.Context(), startupHostSurveyKey{}, scope), routes)
		next := survey(joined)
		synctest.Wait()
		if len(scopedReads) != 0 || len(independentReads) != 0 || len(next) != 0 {
			t.Fatal("the compatible caller did not join the original live read")
		}

		cancelOwner()
		synctest.Wait()
		for _, result := range []<-chan error{first, next, scopedTransport} {
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("checked owner cancellation = %v", err)
				}
			default:
				t.Fatal("checked owner cancellation did not reach a caller or the source")
			}
		}
		if len(independent) != 0 || len(events) != 0 {
			t.Fatal("canceling the owner ended or published the independent survey")
		}

		releaseIndependent()
		if err := <-independent; err != nil {
			t.Fatal(err)
		}
		// The older source can settle after independent publication. Its
		// canceled response must not displace the newer checked result.
		releaseOwner()
		synctest.Wait()
		select {
		case complete := <-events:
			if !complete || len(events) != 0 {
				t.Fatal("the independent read did not emit exactly one complete observation")
			}
		default:
			t.Fatal("the independent read did not emit an observation")
		}
		families, _ := routes.Models(false)
		for _, family := range families {
			for _, alias := range family.Names {
				if alias.Name == "independent-model" {
					return
				}
			}
		}
		t.Fatalf("independent model was not published: %+v", families)
	})
}

func TestCanonicalProductObservationRequiresCompleteCurrentProducerMatch(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("native product observation requires loopback Program proof")
	}
	engine := startGatewayEngine(t)
	useGatewayProductRecord(t, engine.home)
	p, err := openProviders(t.TempDir(), true, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	observations := p.productDeclarations()
	if len(observations) != 1 || observations[0].ProductPresence != "verified" || !identity.SameSubjectProgram(observations[0].ProductProgram, engine.program) {
		t.Fatalf("actual native product observation: %+v", observations)
	}
	for _, mode := range []string{"matching", "owner", "descriptor", "base", "accepted time", "operator", "producer generation", "expired", "unverified", "missing program"} {
		t.Run(mode, func(t *testing.T) {
			observed := observations[0]
			raw, err := json.Marshal(observed)
			if err != nil {
				t.Fatal(err)
			}
			var canonical providerFile
			if err := json.Unmarshal(raw, &canonical); err != nil {
				t.Fatal(err)
			}
			canonical.Source, canonical.Generation = declarationSourceProduct, "receiver-epoch"
			at := time.Now()
			switch mode {
			case "owner":
				canonical.DeclaredBy = "other-product"
			case "descriptor":
				canonical.Declaration.Resources = append(canonical.Declaration.Resources, "profile:other")
			case "base":
				canonical.Declaration.Host.Base += "/other"
			case "accepted time":
				canonical.DeclaredAt++
			case "operator":
				canonical.Source = declarationSourceOperator
			case "producer generation":
				observed.Generation = "other-producer-generation"
			case "expired":
				at = at.Add(-productDeclarationAge - time.Second)
			case "unverified":
				observed.ProductPresence = "unverified"
			case "missing program":
				observed.ProductProgram = ""
			}
			p.productsMu.Lock()
			p.product, p.productHas, p.productAt = []providerFile{observed}, true, at
			p.productsMu.Unlock()
			got := p.withCurrentProductObservations([]providerFile{canonical})[0]
			if got.Generation != canonical.Generation || (got.ProductProgram != "") != (mode == "matching") ||
				mode == "matching" && (got.ProductPresence != "verified" || !identity.SameSubjectProgram(got.ProductProgram, engine.program)) {
				t.Fatalf("product proof crossed descriptor/owner boundary: %+v", got)
			}
		})
	}
}

func TestRuntimeEngineHTTPRetainsCurrentProductObservationAcrossCanonicalRead(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("native product observation requires loopback Program proof")
	}
	engine := startGatewayEngine(t)
	useGatewayProductRecord(t, engine.home)
	p, err := openProviders(t.TempDir(), true, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	check := func() {
		t.Helper()
		program, err := p.expectedEngineProgram(t.Context(), engine.base+"/api/v0/models")
		if err != nil || !identity.SameSubjectProgram(program, engine.program) {
			t.Fatalf("current observed engine image: %q %v", program, err)
		}
		hosts := p.hostRouterHosts()
		if len(hosts) != 1 {
			t.Fatalf("current product hosts: %v", hosts)
		}
		client, err := p.localInferenceHTTP(t.Context(), hosts[0])
		if err != nil {
			t.Fatalf("current local client: %v", err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, engine.base+"/api/v0/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("verified local listing: %v", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("verified local listing: %s", response.Status)
		}
		stale := *hosts[0]
		stale.BindingID = "previous-fixture-registration"
		if client, err := p.localInferenceHTTP(t.Context(), &stale); err == nil || client != nil {
			t.Fatalf("stale registration received a local client: %p %v", client, err)
		}
	}
	check()
	d := registration1459Directory(t, t.TempDir())
	p.registrationDirectory = func() *applicationDirectory { return d }
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestRuntimeEngineHTTPRequiresExistingVerifiedProgramFacts(t *testing.T) {
	file := newHostFile(wire.HostEntry{Name: "lmstudio", Kind: "lmstudio", Base: "http://127.0.0.1:12345"}, "fixture")
	file.Source, file.ProductPresence, file.ProductProgram = declarationSourceProduct, "verified", "/fixture/engine"
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"), products: func(context.Context) []providerFile { return []providerFile{file} }}
	if program, err := p.expectedEngineProgram(t.Context(), "http://127.0.0.1:12345/v1/models"); err != nil || program != file.ProductProgram {
		t.Fatal(program, err)
	}
	for _, change := range []func(){func() { file.ProductProgram = "" }, func() { file.ProductPresence = "unverified" }, func() { file.Source = declarationSourceOperator }} {
		file.Source, file.ProductPresence, file.ProductProgram = declarationSourceProduct, "verified", "/fixture/engine"
		change()
		p.forgetProducts()
		if program, err := p.expectedEngineProgram(t.Context(), "http://127.0.0.1:12345/v1/models"); err == nil || program != "" {
			t.Fatal("endpoint became authority", program, err)
		}
	}
}

func TestRuntimeLocalChatAndImageRequireVerifiedEngine(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Skip("native engine loopback Program proof required")
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const hostName, model, prompt = "fixture-local", "fixture-model", "inert request"
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, expectedProgram string
		verified              bool
	}{
		{name: "missing program"},
		{name: "different program", expectedProgram: filepath.Join(t.TempDir(), "other-fixture")},
		{name: "verified program", expectedProgram: program, verified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chatPosts, imagePosts atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost {
					t.Errorf("unexpected engine method %s", req.Method)
					http.NotFound(w, req)
					return
				}
				body, err := io.ReadAll(req.Body)
				if err != nil || !bytes.Contains(body, []byte(prompt)) {
					t.Error("engine did not receive the fixture request body")
				}
				switch req.URL.Path {
				case "/v1/chat/completions":
					chatPosts.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fixture answer\"}}]}\n\n"+
						"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				case "/v1/images/generations":
					imagePosts.Add(1)
					fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(imageBytes.Bytes()))
				default:
					t.Errorf("unexpected engine path %s", req.URL.Path)
					http.NotFound(w, req)
				}
			}))
			t.Cleanup(server.Close)
			file := newHostFile(wire.HostEntry{Name: hostName, Kind: "lmstudio", Base: server.URL,
				Profiles: []string{router.ProfileChat, router.ProfileImage}}, "fixture")
			file.Source, file.ProductPresence, file.ProductProgram = declarationSourceProduct, "verified", tc.expectedProgram
			providers := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
				products: func(context.Context) []providerFile { return []providerFile{file} }, report: func(err error) { t.Error(err) }}
			// The fixture has a static model list. The runtime still resolves the
			// exact registration and proves the real listener for both POSTs.
			host := router.OpenAICompatible(hostName, server.URL, "/v1", []string{model})
			host.BindingID = file.bindingID()
			host.Profiles = file.hostEntry().Profiles
			p, err := inference.New(inference.Config{
				Router:    router.NewWithHTTPClient(runtimeEngineHTTPClient(providers, fixtureClientTimeout), host),
				LocalHTTP: providers.localInferenceHTTP, ValidateHostBinding: providers.currentHostBinding,
				Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
				Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
					t.Error("local engine request reached credential application")
					return nil, "unavailable"
				},
				PrepareContentWrite: func(context.Context, inference.Subject, string, string, int64) (inference.ContentCommitter, inference.ContentOutcome) {
					return func(_ context.Context, _ string, data []byte) inference.ContentOutcome {
						if !bytes.Equal(data, imageBytes.Bytes()) {
							t.Error("image result differs from the fixture PNG")
							return inference.ContentUnavailable
						}
						return inference.ContentResolved
					}, inference.ContentResolved
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			if !providers.currentHostBinding(ctx, host.BindingID, file.Declaration.Host.Kind, host.Base) {
				t.Fatal("fixture declaration was not selected")
			}
			if tc.expectedProgram != "" && !tc.verified {
				if _, err := providers.localInferenceHTTP(ctx, host); !errors.Is(err, enginehttp.ErrEnginePeer) {
					t.Fatalf("expected native program refusal: %v", err)
				}
			}
			caller := inference.Subject{Account: "fixture-account", Program: program}
			chat := p.Start(ctx, caller, wire.Request{Model: model, Messages: []wire.Message{{Role: wire.RoleUser,
				Parts: []wire.Part{{Kind: wire.PartKindText, Text: prompt}}}}})
			picture := p.StartImage(ctx, caller, wire.ImageRequest{Model: model, Mode: wire.ImageModeGenerate, Prompt: prompt, Size: "1024x1024", Count: 1})
			if !tc.verified {
				for _, got := range []wire.Admission{chat, picture} {
					if got.Outcome != wire.StartOutcomeNoHost || got.Reason != "engine:unverified:"+hostName || got.Operation != "" {
						t.Fatalf("unverified engine admission: %+v", got)
					}
				}
				if chatPosts.Load() != 0 || imagePosts.Load() != 0 {
					t.Fatal("an unverified engine received a request body")
				}
				return
			}
			for _, check := range []struct {
				admission wire.Admission
				observe   func(context.Context, inference.Subject, string, int64, int64, int64, int64) wire.DeltaPage
			}{
				{chat, p.Observe},
				{picture, p.ObserveImage},
			} {
				if check.admission.Outcome != wire.StartOutcomeAccepted || check.admission.Host != hostName {
					t.Fatalf("verified engine admission: %+v", check.admission)
				}
				for cursor := int64(0); ; {
					page := check.observe(ctx, caller, check.admission.Operation, cursor, 256, 65536, 30000)
					if page.Outcome != wire.PageOutcomePage || ctx.Err() != nil {
						t.Fatalf("verified engine result: %+v, %v", page, ctx.Err())
					}
					if page.AtEnd {
						if len(page.Deltas) == 0 {
							t.Fatal("verified engine ended without a result")
						}
						end := page.Deltas[len(page.Deltas)-1]
						if (end.End == nil || end.End.Outcome != wire.ReplyOutcomeCompleted) && (end.ImageEnd == nil || end.ImageEnd.Outcome != wire.ReplyOutcomeCompleted) {
							t.Fatalf("verified engine did not complete: chat=%+v image=%+v", end.End, end.ImageEnd)
						}
						break
					}
					cursor = page.Next
				}
			}
			if chatPosts.Load() != 1 || imagePosts.Load() != 1 {
				t.Fatalf("verified engine received %d chat and %d image requests", chatPosts.Load(), imagePosts.Load())
			}
		})
	}
}
