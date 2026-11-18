//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstractions/monitor/win"
)

func windowed() bool { return win.Windowed() }

func nativeWebView2Available() bool { return win.WebView2Available() }

// resourceWindowAvailable is win.WebView2Available; tests replace it.
var resourceWindowAvailable = win.WebView2Available
var resourceWindowOpen = win.OpenWebView2

// fail ends the Panel. A Panel that stops shows no popup (architect popup
// ruling 2026-11-10, row 33); the next open starts it again. A missing
// WebView2 Runtime, which only the person can install, is one notification:
// the Panel draws no native question (ARCHITECTURE.md).
func fail(native bool, err error) {
	if !native {
		panelFatal(err)
	}
	slog.Warn("panel failed", "component", "panel", "cause", err)
	if errors.Is(err, errNoWebView2) {
		ctx, cancel := context.WithTimeout(context.Background(), trayAnswerBudget)
		if err := postPresenterNotice(ctx, webView2MissingNotice); err != nil {
			slog.Warn("WebView2 notice failed", "component", "WebView2 notice", "cause", err)
		}
		cancel()
	}
	os.Exit(1)
}

// webView2MissingNotice is the notification a Panel without the WebView2
// Runtime posts.
var webView2MissingNotice = presenterNotice{Title: "The Panel can't open", Body: "Install the Microsoft Edge WebView2 Runtime to open the Panel."}

// The native window starts at the same size every time and remembers nothing
// between runs (research/panel-native/DECISION.md item 2). The minimum keeps
// its WebView content usable while a person resizes it.
const (
	panelWindowTitle     = "OpenAbstractions Panel"
	panelWindowWidth     = 1100
	panelWindowHeight    = 760
	panelWindowMinWidth  = 960
	panelWindowMinHeight = 640
)

// errNoWebView2 is what a person sees when Windows lacks the WebView2
// runtime. The Panel opens no listener and no browser then; the browser is
// the developer mode, -native=false.
var errNoWebView2 = errors.New("The Panel window needs the Microsoft Edge WebView2 Runtime, which is not installed on this PC.")

const panelScreenshotReadyPath = "/native-panel-screenshot-ready"
const panelScreenshotReadySignal = "oa-panel-page-ready"

// The installed screenshot waits for the page's readiness marker. The host
// then announces it once WebView2 has composited the page and DWM has
// presented that frame (BindPainted).
const panelScreenshotReadyScript = `<script>(function(){
 if(window.top!==window)return;
 var root=document.documentElement;
 var observer=new MutationObserver(ready);
 function ready(){
   if(document.readyState!=='complete'||root.dataset.ready!=='1')return;
   observer.disconnect();
   window.removeEventListener('load',ready);
   requestAnimationFrame(function(){requestAnimationFrame(function(){
     fetch('` + panelScreenshotReadyPath + `',{method:'POST',headers:{'X-Panel-Key':new URLSearchParams(location.search).get('k')},body:location.href}).catch(function(){});
   })});
 }
 observer.observe(root,{attributes:true,attributeFilter:['data-ready']});
 window.addEventListener('load',ready);
 ready();
})();</script>`

// runResourceWindow shows this run in a WebView2 window whose every request
// the Panel answers in process (panel_resource.go); nothing listens. It
// returns once the window closes.
func runResourceWindow(run *panelRun, quiet bool) error {
	if !resourceWindowAvailable() {
		slog.Warn("panel window: not opened: WebView2 is unavailable", "page", run.start.path)
		return errNoWebView2
	}
	resources, start := run.resources(panelResourceOriginWindows)
	screenshot := run.owned == nil && run.start.path == "/start" && os.Getenv("OA_PANEL_SCREENSHOT_READY") == "1"
	var screenshotReady sync.Once
	var screenshotMu sync.Mutex
	var screenshotLanding string
	var screenshotDocument bool
	var screenshotPainted func(context.Context) error
	// A Start-menu GUI launch has no console. Its optional announcement must
	// leave window creation independent of that missing output handle.
	//unchecked: the native window is the result; stdout is an optional announcement
	if run.owned == nil {
		writePanelURL(os.Stdout, panelWindowAnnouncement, quiet)
	}
	title := run.panel.windowTitle
	if title == "" {
		title = panelWindowTitle
	}
	serve := &win.Resources{Origin: panelResourceOriginWindows, Headers: panelResourceHeaders,
		BindPainted: func(painted func(context.Context) error) {
			screenshotMu.Lock()
			screenshotPainted = painted
			screenshotMu.Unlock()
		},
		BindDirectoryPicker: func(window context.Context, pick func(context.Context) (string, error)) {
			run.panel.mu.Lock()
			run.panel.directoryPicker = pick
			run.panel.mu.Unlock()
		},
		Serve: func(ctx context.Context, r win.ResourceRequest) win.ResourceResponse {
			if screenshot && r.URL == panelResourceOriginWindows+panelScreenshotReadyPath {
				origin := r.Header.Get("Origin")
				screenshotMu.Lock()
				fromLanding := screenshotDocument && string(r.Body) == screenshotLanding
				screenshotMu.Unlock()
				if !fromLanding || r.Method != http.MethodPost || (origin != "" && origin != panelResourceOriginWindows) ||
					subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Panel-Key")), []byte(run.key)) != 1 {
					return win.ResourceResponse{Status: http.StatusForbidden}
				}
				screenshotMu.Lock()
				painted := screenshotPainted
				screenshotMu.Unlock()
				if painted == nil || painted(ctx) != nil {
					return win.ResourceResponse{Status: http.StatusServiceUnavailable}
				}
				screenshotReady.Do(func() {
					//unchecked: the screenshot caller's closed pipe ends its own observation
					fmt.Fprintln(os.Stdout, panelScreenshotReadySignal)
				})
				return win.ResourceResponse{Status: http.StatusNoContent}
			}
			out := resources.serve(ctx, panelResourceRequest{Method: r.Method, URL: r.URL, Header: r.Header, Body: r.Body})
			if screenshot && r.Method == http.MethodGet && out.Status == http.StatusOK &&
				strings.HasPrefix(out.Header.Get("Content-Type"), "text/html") {
				screenshotMu.Lock()
				if r.URL == start && screenshotLanding == "" {
					target, err := url.Parse(out.redirectURL)
					if err == nil && resources.sameOrigin(target) && (target.Path == "/" || target.Path == "/setup") &&
						target.Query().Get("k") == run.key && target.Fragment == "" {
						screenshotLanding = target.String()
					}
				}
				if r.URL == screenshotLanding && bytes.Contains(out.Body, []byte("</body></html>")) {
					out.Body = bytes.Replace(out.Body, []byte("</body></html>"),
						[]byte(panelScreenshotReadyScript+"</body></html>"), 1)
					screenshotDocument = true
				}
				screenshotMu.Unlock()
			}
			return win.ResourceResponse{Status: out.Status, Header: out.Header, Body: out.Body, Aborted: out.Aborted}
		}}
	var ended string
	serve.Ended = func(how string) { ended = how }
	if run.owned == nil {
		serve.SettingsInstance = "installed"
		if panelExplicit != nil {
			serve.SettingsInstance = panelExplicit.Endpoint
		}
		serve.Page = run.start.name
		// While a click runs, closing the window hides it and keeps its
		// settings instance: opening the Panel again shows this window and
		// its running clicks.
		serve.HoldOnClose = panelClicks.running
		serve.OpenPage = run.pageHandoff(panelResourceOriginWindows)
	}
	if run.owned != nil {
		serve.DocumentURL = start
		serve.BindVisible = run.owned.bindVisible
		serve.BodyLimit = func(method, raw string) int {
			u, err := url.Parse(raw)
			if err == nil && strings.HasPrefix(u.Path, "/native-host/") {
				return panelOwnedFrameLimit
			}
			return 16 << 20
		}
	}
	// The window keeps DWM Mica behind a transparent WebView2 and pushes a
	// change of Windows accent colour onto the open page
	// (panelAccentScript) for static/skin-windows.css
	// (research/panel-redesign/SPEC.md §5).
	opened := time.Now()
	if !resourceWindowOpen(title, panelWindowWidth, panelWindowHeight,
		panelWindowMinWidth, panelWindowMinHeight, start, serve, openExternal, panelAccentScript) {
		slog.Warn("panel window: could not open", "page", run.start.path, "after", time.Since(opened).Round(time.Millisecond).String(), "cause", ended)
		return errors.New("The Panel window could not open.")
	}
	// Each exit of the window says when it closed, so an early exit shows.
	if ended == "forwarded" {
		slog.Info("panel window: handed to the open Panel window", "page", run.start.path)
		return nil
	}
	slog.Info("panel window: closed", "page", run.start.path, "open_for", time.Since(opened).Round(time.Millisecond).String())
	return nil
}

// openExternal is win.OpenWebView2's external callback: it is called with
// the target URI of a link or window.open() that would leave the Panel's
// own origin — a help link (target="_blank", per help.go) is the only kind
// this app ever shows. It only ever launches http(s) URLs through
// rundll32, and leaves the Panel window exactly where it was
// (commit 4608a4da). The one other target is Windows Settings at Apps,
// Setup uses that link for app removal.
func openExternal(rawURL string) {
	if !externalTarget(rawURL) {
		return
	}
	launch(rawURL)
}

// pageHandoff answers a page name another launch handed to this open window
// with that page's keyed URL under origin. Names outside the Panel's page
// list are ignored. Each handoff writes one log line.
func (run *panelRun) pageHandoff(origin string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		start, err := parsePanelStartPage(name)
		if err != nil {
			slog.Warn("panel window: handed page ignored", "page", name)
			return "", false
		}
		slog.Info("panel window: handed page", "page", name)
		u := origin + start.path + "?" + url.Values{"k": {run.key}}.Encode()
		return withStartOperation(u, start), true
	}
}
