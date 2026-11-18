package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func bindPanelPage(ctx context.Context, address, pageName string) (*servicePanel, *http.Server, net.Listener, string, error) {
	run, err := newPanelRun(ctx, pageName)
	if err != nil {
		return nil, nil, nil, "", err
	}
	return run.bindPage(address, nil)
}

func TestPanelStartPagesAreClosedAndKeyed(t *testing.T) {
	tests := []struct {
		name, path, page string
	}{
		{"overview", "/start", "/"},
		{"questions", "/rights", "/rights"},
		{"credentials", "/credentials-page", "/credentials-page"},
		{"setup", "/setup", "/setup"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p, server, listener, rawURL, err := bindPanelPage(t.Context(), "127.0.0.1:0", test.name)
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			defer listener.Close()
			p.setupJournal = &setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}

			panelURL, err := url.Parse(rawURL)
			if err != nil {
				t.Fatal(err)
			}
			if panelURL.Path != test.path {
				t.Fatalf("initial path = %q, want %q", panelURL.Path, test.path)
			}
			key := panelURL.Query().Get("k")
			if key == "" || len(panelURL.Query()) != 1 {
				t.Fatalf("initial URL query = %v, want only this Panel run's key", panelURL.Query())
			}

			req := httptest.NewRequest(http.MethodGet, rawURL, nil)
			rec := httptest.NewRecorder()
			p.handler(key).ServeHTTP(rec, req)
			if test.path != test.page {
				// The landing address redirects, keeping the key.
				if rec.Code != http.StatusFound || rec.Header().Get("Location") != test.page+"?k="+url.QueryEscape(key) {
					t.Fatalf("landing: %d to %q, want %s", rec.Code, rec.Header().Get("Location"), test.page)
				}
				req = httptest.NewRequest(http.MethodGet, "http://"+panelURL.Host+rec.Header().Get("Location"), nil)
				rec = httptest.NewRecorder()
				p.handler(key).ServeHTTP(rec, req)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("initial page status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if test.name == "setup" {
				// Setup has no sidebar entry of its own; Apps holds it.
				wantNav := `<a class="oa-nav-item active" href="/?k=` + url.QueryEscape(key) + `"`
				if !strings.Contains(rec.Body.String(), wantNav) || p.windowTitle != "OpenAbstractions Panel" {
					t.Fatalf("setup launch shell/title missing: title=%q", p.windowTitle)
				}
			} else {
				wantNav := `<a class="oa-nav-item active" href="` + test.page + `?k=` + url.QueryEscape(key) + `"`
				if !strings.Contains(rec.Body.String(), wantNav) {
					t.Fatalf("initial page did not render the selected %s link as active", test.name)
				}
			}

			apiReq := httptest.NewRequest(http.MethodPost, "/credentials", strings.NewReader(`{"action":"list"}`))
			apiRec := httptest.NewRecorder()
			p.handler(key).ServeHTTP(apiRec, apiReq)
			if apiRec.Code != http.StatusForbidden {
				t.Fatalf("credential API without the Panel key status = %d, want 403", apiRec.Code)
			}
		})
	}
}

// landingCase serves /start against one setup journal and one registry
// answer and returns the response.
func landingCase(t *testing.T, journal setup.Journal, query string, header string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/start"+query, nil)
	req.Host = "127.0.0.1"
	if header != "" {
		req.Header.Set("X-Panel-Key", header)
	}
	got := httptest.NewRecorder()
	(&servicePanel{setupJournal: &journal}).handler("landing-test-key").ServeHTTP(got, req)
	return got
}

func emptyJournal(t *testing.T) setup.Journal {
	return setup.Journal{Path: filepath.Join(t.TempDir(), "setup", "plan.json")}
}

// The landing address needs the Panel key, through guard: ?k= or the
// X-Panel-Key header, and no other key.
func TestLandingNeedsThePanelKey(t *testing.T) {
	for _, c := range []struct{ query, header string }{{"", ""}, {"?k=wrong", ""}, {"", "wrong"}} {
		if got := landingCase(t, emptyJournal(t), c.query, c.header); got.Code != http.StatusForbidden {
			t.Errorf("landing with query %q header %q: %d", c.query, c.header, got.Code)
		}
	}
	if got := landingCase(t, emptyJournal(t), "", "landing-test-key"); got.Code != http.StatusFound || got.Header().Get("Location") != "/" {
		t.Errorf("landing with the header key: %d to %q", got.Code, got.Header().Get("Location"))
	}
}

// With no setup chosen the Panel opens on Apps, also on a fresh install
// (P-J1a); the query, and with it the key and the native shell, is kept.
func TestLandingWithNoSetupChosenIsApps(t *testing.T) {
	got := landingCase(t, emptyJournal(t), "?k=landing-test-key&shell=native", "")
	if got.Code != http.StatusFound || got.Header().Get("Location") != "/?k=landing-test-key&shell=native" {
		t.Fatalf("no setup chosen: %d to %q, want Apps", got.Code, got.Header().Get("Location"))
	}
}

// Get started while a component the person chose is unfinished, even with
// an application registered (SPEC §4).
func TestLandingWithUnfinishedSetupIsGetStarted(t *testing.T) {
	journal := emptyJournal(t)
	plan, err := setup.NewCatalog().Plan([]setup.AppID{setup.OpenCode})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.SavePlan(context.Background(), plan); err != nil {
		t.Fatal(err)
	}
	if got := landingCase(t, journal, "?k=landing-test-key", ""); got.Code != http.StatusFound || got.Header().Get("Location") != "/setup?k=landing-test-key" {
		t.Fatalf("chosen and unfinished: %d to %q, want Get started", got.Code, got.Header().Get("Location"))
	}
}

// Apps once the chosen setup is finished, even before the registry lists
// an app.
func TestLandingWithFinishedSetupIsApps(t *testing.T) {
	journal := emptyJournal(t)
	plan := setup.Plan{ID: "finished-plan", Preparable: true, Components: []setup.PlannedComponent{{Component: setup.Component{ID: "component"}}}}
	state := setup.State{Plan: plan, ApprovedPlanID: plan.ID, Effects: map[string]setup.Effect{"component": {Phase: setup.Installed}}, Configuration: map[string]bool{}}
	if !state.Ready() {
		t.Fatal("the fixture is not a finished setup")
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(journal.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal.Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := landingCase(t, journal, "?k=landing-test-key", ""); got.Code != http.StatusFound || got.Header().Get("Location") != "/?k=landing-test-key" {
		t.Fatalf("finished setup: %d to %q, want Apps", got.Code, got.Header().Get("Location"))
	}
}

func TestInvalidPanelStartPageDoesNotBind(t *testing.T) {
	_, _, listener, panelURL, err := bindPanelPage(t.Context(), "127.0.0.1:0", "../../credentials?k=attacker")
	if err == nil {
		t.Fatal("arbitrary page path was accepted")
	}
	if listener != nil || panelURL != "" {
		t.Fatalf("invalid page partially started Panel: listener=%v url=%q", listener, panelURL)
	}
	if _, err := parsePanelStartPage("unknown"); err == nil {
		t.Fatal("unknown page was accepted")
	}
}

// PANEL-P1: agent:<app> names a registered application, resolved through the
// directory the app page reads. An unknown name is refused before the Panel
// binds; a directory that cannot answer proves no absence and opens the page.
func TestAgentStartPageRefusesAnUnknownApplicationBeforeBinding(t *testing.T) {
	directory := &appPageDirectory{entries: []fwire.ApplicationEntry{{Scope: fwire.ScopeLocal, Descriptor: fwire.ApplicationDescriptor{Name: "opencode", Program: filepath.Join(t.TempDir(), "opencode.exe"), Title: "OpenCode"}}}}
	saved := newStartPanel
	newStartPanel = func(title string) *servicePanel {
		p := newTestPanel(t)
		p.windowTitle = title
		p.setupApps = directory
		return p
	}
	t.Cleanup(func() { newStartPanel = saved })

	_, _, listener, panelURL, err := bindPanelPage(t.Context(), "127.0.0.1:0", "agent:not-registered")
	if err == nil || !strings.Contains(err.Error(), "no registered application") {
		t.Fatalf("unknown application: %v", err)
	}
	if listener != nil || panelURL != "" {
		t.Fatalf("unknown application partially started Panel: listener=%v url=%q", listener, panelURL)
	}
	if _, err := newPanelRun(t.Context(), "connect-deepseek"); err == nil {
		t.Fatal("the retired connect-deepseek page was accepted")
	}

	_, server, listener, rawURL, err := bindPanelPage(t.Context(), "127.0.0.1:0", "agent:opencode")
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	listener.Close()
	if u, err := url.Parse(rawURL); err != nil || u.Path != "/app/opencode/agent" {
		t.Fatalf("registered application start URL %q: %v", rawURL, err)
	}

	directory.outcome = fwire.ApplicationOutcomeUnavailable
	run, err := newPanelRun(t.Context(), "agent:not-registered")
	if err != nil || run.start.path != "/app/not-registered/agent" {
		t.Fatalf("an unavailable directory refused the page: %v", err)
	}
}

type startupDirectory struct {
	appPageDirectory
	onObserve func(context.Context)
}

func (d *startupDirectory) Observe(ctx context.Context, cursor string, limit int64) (fwire.ApplicationPage, error) {
	d.onObserve(ctx)
	return d.appPageDirectory.Observe(ctx, cursor, limit)
}

func TestAgentStartPageUsesLaunchBudget(t *testing.T) {
	directory := &startupDirectory{appPageDirectory: appPageDirectory{outcome: fwire.ApplicationOutcomeUnavailable}}
	saved := newStartPanel
	newStartPanel = func(title string) *servicePanel {
		return &servicePanel{windowTitle: title, setupApps: directory}
	}
	t.Cleanup(func() { newStartPanel = saved })

	t.Run("caller deadline", func(t *testing.T) {
		// Observe a caller deadline beyond the IPC default without waiting for it.
		callerBudget := 2 * listen.DefaultFrameTimeout
		want := time.Now().Add(callerBudget)
		ctx, cancel := context.WithDeadline(t.Context(), want)
		defer cancel()
		directory.onObserve = func(lookup context.Context) {
			if got, ok := lookup.Deadline(); !ok || !got.Equal(want) {
				t.Fatalf("lookup deadline = %v, want %v", got, want)
			}
		}
		if _, err := newPanelRun(ctx, "agent:opencode"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("IPC default", func(t *testing.T) {
		started := time.Now()
		var first time.Time
		var reads int
		directory.onObserve = func(lookup context.Context) {
			reads++
			deadline, ok := lookup.Deadline()
			if !ok || deadline.Before(started.Add(listen.DefaultFrameTimeout)) ||
				deadline.After(time.Now().Add(listen.DefaultFrameTimeout)) {
				t.Fatalf("lookup deadline = %v, want the IPC default budget", deadline)
			}
			if first.IsZero() {
				first = deadline
			} else if !first.Equal(deadline) {
				t.Fatalf("directory reads use separate deadlines: %v and %v", first, deadline)
			}
		}
		if _, err := newPanelRun(context.Background(), "agent:opencode"); err != nil {
			t.Fatal(err)
		}
		if reads != 2 {
			t.Fatalf("directory reads = %d, want both applications owners", reads)
		}
	})

	t.Run("cancelled before bind", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		directory.onObserve = func(lookup context.Context) {
			cancel()
			if !errors.Is(lookup.Err(), context.Canceled) {
				t.Fatalf("lookup did not observe launch cancellation: %v", lookup.Err())
			}
		}
		_, server, listener, panelURL, err := bindPanelPage(ctx, "127.0.0.1:0", "agent:opencode")
		if listener != nil {
			t.Cleanup(func() { listener.Close() })
		}
		if !errors.Is(err, context.Canceled) || server != nil || listener != nil || panelURL != "" {
			t.Fatalf("cancelled launch returned server=%v listener=%v url=%q: %v", server, listener, panelURL, err)
		}
	})
}

func TestQuietPanelStartupDoesNotWriteKeyedURL(t *testing.T) {
	var out bytes.Buffer
	if err := writePanelURL(&out, "http://127.0.0.1:8734/credentials-page?k=private", true); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("quiet startup wrote %q", out.String())
	}
	if err := writePanelURL(&out, "http://127.0.0.1:8734/?k=private", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "?k=private") {
		t.Fatalf("default startup URL output = %q", out.String())
	}
}
