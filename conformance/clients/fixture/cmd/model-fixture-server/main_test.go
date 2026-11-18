package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/conformance/clients/fixture/internal/personfolders"
)

// TestMain runs the tests with the person's per-user folders inside a
// temporary folder (personfolders.Main).
func TestMain(m *testing.M) {
	os.Exit(personfolders.Main(m))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestReadinessRequiresTheRequestedEndpoint(t *testing.T) {
	const expected = "127.0.0.1:11435"
	for _, test := range []struct {
		engine, line string
		ready        bool
	}{
		{"ollama", `level=INFO msg="Listening on 127.0.0.1:11435 (version 0.0.0)"`, true},
		{"ollama", `level=INFO msg="Listening on 127.0.0.1:114350 (version 0.0.0)"`, false},
		{"llama", "main: listening on http://127.0.0.1:11435", true},
		{"llama", "main: listening on http://127.0.0.1:114350", false},
		{"llama", "main: starting HTTP server on 127.0.0.1:11435", false},
	} {
		if got := readinessLine(test.line, test.engine, expected); got != test.ready {
			t.Errorf("%q readiness = %t, want %t", test.line, got, test.ready)
		}
	}
}

func TestOllamaEnvironmentUsesOnlyPrivateLocationsAndLocalMode(t *testing.T) {
	env := ollamaEnvironment([]string{
		"Path=tools", "ollama_host=http://old.invalid", "OLLAMA_MODELS=personal", "OLLAMA_NO_CLOUD=0",
		"HOME=person", "UserProfile=person", "LocalAppData=person", "https_proxy=http://proxy.invalid", "NO_PROXY=old.invalid",
	}, "127.0.0.1:11435", "fixture-models", "fixture-home")
	settings := map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		name = strings.ToUpper(name)
		if _, ok := settings[name]; ok {
			t.Fatalf("duplicate environment setting %s", name)
		}
		settings[name] = value
	}
	for name, want := range map[string]string{
		"PATH": "tools", "OLLAMA_HOST": "127.0.0.1:11435", "OLLAMA_MODELS": "fixture-models", "OLLAMA_NO_CLOUD": "1",
		"HOME": "fixture-home", "USERPROFILE": "fixture-home", "LOCALAPPDATA": "fixture-home", "NO_PROXY": "127.0.0.1",
	} {
		if got := settings[name]; got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if _, found := settings["HTTPS_PROXY"]; found {
		t.Fatal("ambient HTTPS proxy reached the fixture server")
	}
}

func TestRequestJSONUsesCallerContextAndBoundsResponse(t *testing.T) {
	const target = "http://127.0.0.1:11435/api/generate"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Context() != ctx || request.Method != http.MethodPost || request.URL.String() != target {
			t.Fatalf("unexpected fixture request: %s %s", request.Method, request.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(strings.Repeat("a", 2<<20+1)))}, nil
	})}
	if _, err := requestJSON(ctx, client, target, map[string]any{"prompt": "demo"}); err == nil || !strings.Contains(err.Error(), "response exceeded") {
		t.Fatalf("oversized HTTP body: %v", err)
	}
	cancel()
	client.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return nil, request.Context().Err()
	})
	if _, err := requestJSON(ctx, client, target, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled HTTP body: %v", err)
	}
}

func TestEngineErrorIsEvidenceOnlyWithAnExplicitErrorBody(t *testing.T) {
	const target = "http://127.0.0.1:11435/completion"
	for _, test := range []struct {
		body string
		ok   bool
	}{
		{`{"error":"corrupt file"}`, true},
		{`{"content":"unexpected success"}`, false},
		{`null`, false},
	} {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader(test.body))}, nil
		})}
		_, err := requestJSON(t.Context(), client, target, map[string]any{"prompt": "demo"})
		if (err == nil) != test.ok {
			t.Errorf("body %s: %v", test.body, err)
		}
	}
}
