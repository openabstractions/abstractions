//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
	"github.com/openabstractions/abstractions/monitor/win"
)

func TestNativeSettingsInstanceExcludesInstallerDialogs(t *testing.T) {
	available, open, explicit := resourceWindowAvailable, resourceWindowOpen, panelExplicit
	defer func() { resourceWindowAvailable, resourceWindowOpen, panelExplicit = available, open, explicit }()
	resourceWindowAvailable = func() bool { return true }
	panelExplicit = nil
	for _, test := range []struct{ page, instance string }{
		{"overview", "installed"}, {"setup", "installed"},
		// An installer's request opens no window; a page named for it is
		// the Panel on Apps.
		{"register-application", "installed"}, {"remove-application", "installed"},
	} {
		t.Run(test.page, func(t *testing.T) {
			resourceWindowOpen = func(_ string, _, _, _, _ int, _ string, resources *win.Resources, _ func(string), _ func() string) bool {
				if resources.SettingsInstance != test.instance {
					t.Errorf("instance = %q, want %q", resources.SettingsInstance, test.instance)
				}
				return true
			}
			run, err := newPanelRun(t.Context(), test.page)
			if err != nil {
				t.Fatal(err)
			}
			if err := runResourceWindow(run, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Without the WebView2 runtime the native Panel refuses with a message and
// opens neither a listener nor a browser (owner decision, 2026-10-07).
func TestNativePanelWithoutWebView2BindsNothing(t *testing.T) {
	listened := false
	previousListen, previousAvailable := panelListen, resourceWindowAvailable
	panelListen = func(network, address string) (net.Listener, error) {
		listened = true
		return previousListen(network, address)
	}
	resourceWindowAvailable = func() bool { return false }
	defer func() { panelListen, resourceWindowAvailable = previousListen, previousAvailable }()

	err := runServicePanel("127.0.0.1:0", true, true, "overview", true, applicationStart{})
	if !errors.Is(err, errNoWebView2) {
		t.Fatalf("err = %v, want the WebView2 message", err)
	}
	if listened {
		t.Fatal("the native Panel bound a listener")
	}
}

func TestNativePanelClosedStdoutStillOpensWindow(t *testing.T) {
	previousStdout, available, open := os.Stdout, resourceWindowAvailable, resourceWindowOpen
	defer func() { os.Stdout, resourceWindowAvailable, resourceWindowOpen = previousStdout, available, open }()
	closed, err := os.CreateTemp(t.TempDir(), "closed-stdout")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = closed
	resourceWindowAvailable = func() bool { return true }
	for _, windowOpened := range []bool{true, false} {
		called := false
		resourceWindowOpen = func(title string, width, height, minWidth, minHeight int, start string, resources *win.Resources, external func(string), accent func() string) bool {
			called = true
			if !strings.Contains(start, "/setup") || resources == nil {
				t.Errorf("wrong native setup launch: %q", start)
			}
			return windowOpened
		}
		err := runServicePanel("127.0.0.1:0", false, true, "setup", false, applicationStart{})
		if !called {
			t.Fatal("closed stdout prevented native window creation")
		}
		if windowOpened && err != nil {
			t.Fatalf("native GUI failed for stdout: %v", err)
		}
		if !windowOpened && (err == nil || err.Error() != "The Panel window could not open.") {
			t.Fatalf("window failure was lost: %v", err)
		}
	}
}

func TestNativePanelWorkingStdoutKeepsAnnouncement(t *testing.T) {
	previousStdout, available, open := os.Stdout, resourceWindowAvailable, resourceWindowOpen
	defer func() { os.Stdout, resourceWindowAvailable, resourceWindowOpen = previousStdout, available, open }()
	output, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	os.Stdout = output
	resourceWindowAvailable = func() bool { return true }
	resourceWindowOpen = func(string, int, int, int, int, string, *win.Resources, func(string), func() string) bool {
		return true
	}
	if err := runServicePanel("127.0.0.1:0", false, true, "setup", false, applicationStart{}); err != nil {
		t.Fatal(err)
	}
	if err := output.Sync(); err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(output.Name())
	if err != nil || string(text) != "service control panel: window\n" {
		t.Fatalf("announcement %q: %v", text, err)
	}
}

func TestDeveloperPanelClosedStdoutKeepsWriteFailure(t *testing.T) {
	previousStdout, listen := os.Stdout, panelListen
	defer func() { os.Stdout, panelListen = previousStdout, listen }()
	closed, err := os.CreateTemp(t.TempDir(), "closed-stdout")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = closed
	var bound net.Listener
	panelListen = func(network, address string) (net.Listener, error) {
		var err error
		bound, err = listen(network, address)
		return bound, err
	}
	defer func() {
		if bound != nil {
			bound.Close()
		}
	}()
	if err := runServicePanel("127.0.0.1:0", false, false, "setup", false, applicationStart{}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("developer HTTP swallowed stdout failure: %v", err)
	}
}

// The HTTP mode is the explicit developer mode and still listens on loopback.
func TestBrowserPanelStillListensOnLoopback(t *testing.T) {
	p, server, listener, url, err := bindPanelPage(t.Context(), "127.0.0.1:0", "overview")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	defer listener.Close()
	if p == nil || url == "" || !loopback(listener.Addr().(*net.TCPAddr).IP.String()) {
		t.Fatalf("listener %v url %q", listener.Addr(), url)
	}
}

// A standalone permission review is a Panel page: its Allow button is the one
// confirmation, and the Panel draws no native question for it.
func TestStandalonePersonalReviewOpensThePanelPage(t *testing.T) {
	available, open, context := resourceWindowAvailable, resourceWindowOpen, startPermissionReview
	defer func() {
		resourceWindowAvailable, resourceWindowOpen, startPermissionReview = available, open, context
	}()
	_, _, _, startPermissionReview = reviewFixture(t)
	resourceWindowAvailable = func() bool { return true }
	opened := ""
	resourceWindowOpen = func(_ string, _, _, _, _ int, start string, resources *win.Resources, _ func(string), _ func() string) bool {
		if resources == nil {
			t.Error("the review window has no resources")
		}
		opened = start
		return true
	}
	if err := runServicePanel("127.0.0.1:0", true, true, "permission-review", true, applicationStart{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(opened, "/permission-review") {
		t.Fatalf("the review opened %q, want the Panel's permission review page", opened)
	}
}

// The native resource host serves a replace document for the /start alias.
// Only the exact keyed page reached from that redirect can announce a paint.
func TestNativeScreenshotReadinessUsesTheRealLandingRedirect(t *testing.T) {
	available, open := resourceWindowAvailable, resourceWindowOpen
	t.Cleanup(func() { resourceWindowAvailable, resourceWindowOpen = available, open })
	t.Setenv("OA_PANEL_SCREENSHOT_READY", "1")
	resourceWindowAvailable = func() bool { return true }
	for _, terminal := range []string{"/", "/setup"} {
		t.Run(terminal, func(t *testing.T) {
			run, err := newPanelRun(t.Context(), "overview")
			if err != nil {
				t.Fatal(err)
			}
			journal := emptyJournal(t)
			if terminal == "/setup" {
				plan, err := setup.NewCatalog().Plan([]setup.AppID{setup.OpenCode})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := journal.SavePlan(t.Context(), plan); err != nil {
					t.Fatal(err)
				}
			}
			run.panel.setupJournal = &journal
			resourceWindowOpen = func(_ string, _, _, _, _ int, start string, resources *win.Resources, _ func(string), _ func() string) bool {
				get := func(address string) win.ResourceResponse {
					return resources.Serve(t.Context(), win.ResourceRequest{Method: http.MethodGet, URL: address})
				}
				startURL, err := url.Parse(start)
				if err != nil {
					t.Fatal(err)
				}
				target := *startURL
				target.Path = terminal
				other := target
				if terminal == "/" {
					other.Path = "/setup"
				} else {
					other.Path = "/"
				}
				ready := func(document, key string) int {
					headers := make(http.Header)
					headers.Set("X-Panel-Key", key)
					headers.Set("Origin", panelResourceOriginWindows)
					return resources.Serve(t.Context(), win.ResourceRequest{Method: http.MethodPost,
						URL: panelResourceOriginWindows + panelScreenshotReadyPath, Header: headers, Body: []byte(document)}).Status
				}
				hasMarker := func(page win.ResourceResponse) bool {
					return strings.Contains(string(page.Body), panelScreenshotReadyPath)
				}
				if hasMarker(get(target.String())) || ready(target.String(), run.key) != http.StatusForbidden {
					t.Error("landing captured before the authentic /start navigation")
				}
				redirect := get(start)
				if redirect.Status != http.StatusOK || !strings.Contains(string(redirect.Body), "location.replace(") || hasMarker(redirect) {
					t.Errorf("/start should emit only its native redirect: %d", redirect.Status)
				}
				if hasMarker(get(other.String())) {
					t.Error("the unselected landing page received the capture marker")
				}
				foreign := target
				foreign.RawQuery = "k=wrong"
				if hasMarker(get(foreign.String())) || ready(target.String(), run.key) != http.StatusForbidden {
					t.Error("an unkeyed or unserved document completed capture")
				}
				page := get(target.String())
				if page.Status != http.StatusOK || !hasMarker(page) {
					t.Errorf("the chosen landing page got no capture marker: %d", page.Status)
				}
				if ready(target.String(), "wrong") != http.StatusForbidden || ready(other.String(), run.key) != http.StatusForbidden {
					t.Error("a report from a different key or document was accepted")
				}
				paintErr := errors.New("not yet presented")
				paints := 0
				resources.BindPainted(func(ctx context.Context) error {
					paints++
					return paintErr
				})
				if ready(target.String(), run.key) != http.StatusServiceUnavailable || paints != 1 {
					t.Error("the page was announced before its frame was presented")
				}
				paintErr = nil
				if ready(target.String(), run.key) != http.StatusNoContent {
					t.Error("the exact landing document's paint signal was refused")
				}
				return true
			}
			if err := runResourceWindow(run, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Every exit of the native Panel window writes one line naming its page and
// why it ended.
func TestThePanelWindowLogsEachExit(t *testing.T) {
	previousStdout, available, open, logger := os.Stdout, resourceWindowAvailable, resourceWindowOpen, slog.Default()
	t.Cleanup(func() {
		os.Stdout, resourceWindowAvailable, resourceWindowOpen = previousStdout, available, open
		slog.SetDefault(logger)
	})
	devnull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devnull.Close()
	os.Stdout = devnull
	var lines bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&lines, nil)))
	resourceWindowAvailable = func() bool { return true }
	for _, how := range []string{"", "WebView2: CoInitializeEx: 0x80010106", "forwarded"} {
		resourceWindowOpen = func(_ string, _, _, _, _ int, _ string, resources *win.Resources, _ func(string), _ func() string) bool {
			if how != "" {
				resources.Ended(how)
			}
			return how != "WebView2: CoInitializeEx: 0x80010106"
		}
		_ = runServicePanel("127.0.0.1:0", false, true, "questions", true, applicationStart{})
	}
	resourceWindowAvailable = func() bool { return false }
	_ = runServicePanel("127.0.0.1:0", false, true, "questions", true, applicationStart{})
	text := lines.String()
	for _, want := range []string{`msg="panel window: closed" page=/rights`, `msg="panel window: could not open" page=/rights`, `cause="WebView2: CoInitializeEx: 0x80010106"`, `msg="panel window: handed to the open Panel window" page=/rights`, `msg="panel window: not opened: WebView2 is unavailable" page=/rights`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in\n%s", want, text)
		}
	}
}
