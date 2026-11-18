package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity"
)

const desktopTestHost = "localhost:8123"

func readDesktopPanelStart(t *testing.T, body string) *desktopPanelStart {
	t.Helper()
	_, suffix, ok := strings.Cut(body, `<script type="application/json" id="desktop-panel-start">`)
	raw, _, closed := strings.Cut(suffix, "</script>")
	var cfg *desktopPanelStart
	if !ok || !closed || json.Unmarshal([]byte(raw), &cfg) != nil {
		t.Fatal("missing or invalid static browser bootstrap")
	}
	return cfg
}

func desktopPanelNavigation(r *http.Request) {
	r.Header.Set("Sec-Fetch-Site", "none")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
}

func TestDesktopPanelTicketAndSession(t *testing.T) {
	local := identity.User{Kind: "posix", UID: 1234}
	user, peerErr := local, error(nil)
	run := &panelRun{panel: new(servicePanel), start: panelStartPage{path: "/rights"}}
	access := newDesktopPanelAccess(desktopTestHost, run, local.UID, func(*http.Request) (identity.User, error) {
		return user, peerErr
	})
	handler := access.handler(run.panel.handler(desktopPanelRouteKey))
	url := access.openingURL()
	parsed, err := neturl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	if ticket, err := hex.DecodeString(parsed.Query().Get("t")); err != nil || len(ticket) != 32 {
		t.Fatal("opening URL must hold a 256-bit capability")
	}
	secure := func(method, target string) *http.Request {
		request := httptest.NewRequest(method, target, nil)
		desktopPanelNavigation(request)
		return request
	}
	respond := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, failure := range []struct {
		name   string
		mutate func(*http.Request)
	}{
		{"host", func(r *http.Request) { r.Host = "localhost:8124" }},
		{"origin", func(r *http.Request) { r.Header.Set("Origin", "http://localhost:8124") }},
		{"duplicate origin", func(r *http.Request) {
			r.Header.Add("Origin", "http://"+desktopTestHost)
			r.Header.Add("Origin", "http://localhost:8124")
		}},
		{"site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") }},
		{"missing fetch metadata", func(r *http.Request) { r.Header.Del("Sec-Fetch-Site") }},
		{"duplicate fetch metadata", func(r *http.Request) { r.Header.Add("Sec-Fetch-Site", "same-site") }},
		{"prefetch", func(r *http.Request) { r.Header.Set("Sec-Purpose", "prefetch") }},
		{"subresource", func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", "image") }},
		{"duplicate destination", func(r *http.Request) { r.Header.Add("Sec-Fetch-Dest", "image") }},
		{"path", func(r *http.Request) { r.URL.Path = "/setup" }},
		{"method", func(r *http.Request) { r.Method = http.MethodHead }},
		{"token", func(r *http.Request) { r.URL.RawQuery = "t=wrong" }},
		{"duplicate token", func(r *http.Request) { r.URL.RawQuery += "&t=wrong" }},
		{"extra parameter", func(r *http.Request) { r.URL.RawQuery += "&next=/setup" }},
		{"other account", func(*http.Request) { user.UID++ }},
		{"unknown account", func(*http.Request) { peerErr = errors.New("unbound peer") }},
		{"boxed account", func(*http.Request) { user.Container = identity.Container{Kind: "box"} }},
	} {
		t.Run(failure.name, func(t *testing.T) {
			request := secure(http.MethodGet, url)
			failure.mutate(request)
			got := respond(request)
			user, peerErr = local, nil
			if got.Code != http.StatusForbidden || len(got.Result().Cookies()) != 0 || access.opened() {
				t.Fatal("refused requests must leave the opening token unspent")
			}
		})
	}
	landing := respond(secure(http.MethodGet, url))
	result := landing.Result()
	start := readDesktopPanelStart(t, landing.Body.String())
	if landing.Code != http.StatusOK || result.Header.Get("Cache-Control") != "no-store" ||
		result.Header.Get("Referrer-Policy") != "no-referrer" || start == nil || start.Landing != "http://"+desktopTestHost+"/rights?k=panel" ||
		strings.Contains(landing.Body.String(), parsed.Query().Get("t")) || len(result.Cookies()) != 0 || result.Header.Get("Location") != "" {
		t.Fatal("redemption must deliver an inert origin-bound bootstrap and a clean landing URL")
	}
	if decoded, err := hex.DecodeString(start.Session); err != nil || len(decoded) != 32 || strings.Contains(start.Landing, start.Session) {
		t.Fatal("the session credential belongs only to the bootstrap body")
	}
	if got := respond(secure(http.MethodGet, url)); got.Code != http.StatusForbidden {
		t.Fatal("redeemed URL still works")
	}
	request := secure(http.MethodGet, start.Landing)
	request.AddCookie(&http.Cookie{Name: "old-session", Value: start.Session})
	if got := respond(request); got.Code != http.StatusOK || strings.Contains(got.Body.String(), start.Session) ||
		strings.Contains(got.Body.String(), "Questions waiting") || readDesktopPanelStart(t, got.Body.String()) != nil {
		t.Fatal("an ordinary navigation must get only the inert shell")
	}
	request.Header.Set("Sec-Fetch-Dest", "empty")
	request.Header.Set("Sec-Fetch-Mode", "same-origin")
	if got := respond(request); got.Code != http.StatusForbidden {
		t.Fatal("a cookie authorized an API fetch without its session header")
	}
	request.URL.Path = "/static/panel.css"
	if got := respond(request); got.Code != http.StatusOK || !strings.HasPrefix(got.Header().Get("Content-Type"), "text/css") {
		t.Fatal("the browser could not fetch a compiled stylesheet")
	}
	request.URL.Path = "/static/../rights"
	if got := respond(request); got.Code != http.StatusNotFound {
		t.Fatal("the compiled stylesheet route escaped into runtime data")
	}
	request.URL.Path = "/rights"
	request.Header.Set("Authorization", "Bearer "+start.Session)
	request.Header.Add("Authorization", "Bearer other")
	if got := respond(request); got.Code != http.StatusForbidden {
		t.Fatal("an ambiguous session header reached the Panel")
	}
	request.Header.Set("Authorization", "Bearer "+start.Session)
	user.UID++
	if got := respond(request); got.Code != http.StatusForbidden {
		t.Fatal("browser session survived the change in account")
	}
	user = local
	request.Header.Set("Sec-Fetch-Site", "same-site")
	if got := respond(request); got.Code != http.StatusForbidden {
		t.Fatal("browser session permitted a different loopback origin")
	}
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	if got := respond(request); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "verifies the account for an answer") {
		t.Fatal("the bound browser did not reach the normal Questions page and its account details")
	}
	// An action requires the session and the headers sent by its own page.
	post := secure(http.MethodPost, "http://"+desktopTestHost+"/action?k=panel")
	post.Header.Set("Authorization", "Bearer "+start.Session)
	if got := respond(post); got.Code != http.StatusForbidden {
		t.Fatal("browser form reached a Panel action without its origin and header")
	}
	post.Header.Set("Origin", "http://"+desktopTestHost)
	post.Header.Set("X-Panel-Key", desktopPanelRouteKey)
	if got := respond(post); got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), "invalid action") {
		t.Fatal("the authenticated request did not reach the native Panel action's input check")
	}
}

func TestDesktopPanelTicketExpiresAndHasOneWinner(t *testing.T) {
	local := identity.User{Kind: "posix", UID: 1234}
	run := &panelRun{start: panelStartPage{path: "/start"}}
	access := newDesktopPanelAccess(desktopTestHost, run, local.UID, func(*http.Request) (identity.User, error) {
		return local, nil
	})
	ticket := access.openingURL()
	handler := access.handler(http.NotFoundHandler())
	redeem := func() int {
		request := httptest.NewRequest(http.MethodGet, ticket, nil)
		desktopPanelNavigation(request)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	access.clock = func() time.Time { return access.expires }
	if redeem() != http.StatusForbidden || access.opened() {
		t.Fatal("capability still opened at its exact deadline")
	}
	access.clock = func() time.Time { return access.expires.Add(-desktopPanelTicketLifetime) }
	const attempts = 8
	outcomes := make(chan int, attempts)
	var start sync.WaitGroup
	start.Add(1)
	for range attempts {
		go func() {
			start.Wait()
			outcomes <- redeem()
		}()
	}
	start.Done()
	winners := 0
	for range attempts {
		switch got := <-outcomes; got {
		case http.StatusOK:
			winners++
		case http.StatusForbidden:
		default:
			t.Fatalf("redemption status = %d", got)
		}
	}
	if winners != 1 {
		t.Fatalf("redemption winners = %d, want 1", winners)
	}
}

func TestDesktopPanelKeepsExplicitDeveloperAndRuntimeModes(t *testing.T) {
	if !useDesktopPanel(true, nil, 0) || !useDesktopPanel(true, []string{"page"}, 0) {
		t.Fatal("the installed launch and a question link must use desktop admission")
	}
	for _, flag := range []string{"native", "runtime-endpoint", "addr", "setup-transport"} {
		if useDesktopPanel(true, []string{"page", flag}, 0) {
			t.Fatalf("the explicit %s mode entered the desktop path", flag)
		}
	}
	if useDesktopPanel(false, nil, 0) || useDesktopPanel(true, nil, 1) {
		t.Fatal("a no-open command or a positional argument entered the desktop path")
	}
}

func TestDesktopPanelBrowserBootstrapScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the desktop browser bootstrap fixture")
	}
	if out, err := exec.CommandContext(t.Context(), node, "--test", "panel_desktop_page_test.js").CombinedOutput(); err != nil {
		t.Fatalf("desktop browser bootstrap: %v\n%s", err, out)
	}
}
