package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity"
)

func TestLinuxDesktopPanelAdvertisesOnlyHeldLoopbacks(t *testing.T) {
	if host := desktopPanelHost(8123, false); host != "127.0.0.1:8123" {
		t.Fatal("IPv4-only Panel origin can resolve to an unheld address:", host)
	}
	if host := desktopPanelHost(8123, true); host != "localhost:8123" {
		t.Fatal("dual-loopback Panel origin differs:", host)
	}
}

// Exercise the real Linux socket owner and the actual Panel route. This
// fixture leaves the installed browser and runtime untouched.
func TestLinuxDesktopPanelBindsLoopbackBrowserAccount(t *testing.T) {
	if limits := identity.LoopbackCeiling(); !limits.Bindable {
		t.Skip(limits.Binding)
	}
	uid := os.Geteuid()
	run := &panelRun{panel: new(servicePanel), start: panelStartPage{path: "/rights"}}
	server, listeners, access, err := bindLinuxDesktopPanel(run, uid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	for _, listener := range listeners {
		t.Cleanup(func() { listener.Close() })
		go func() { server.Serve(listener) }()
	}
	call := func(client *http.Client, target, session string) (*http.Response, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		if session == "" {
			desktopPanelNavigation(request)
		} else {
			request.Header.Set("Sec-Fetch-Site", "same-origin")
			request.Header.Set("Sec-Fetch-Mode", "same-origin")
			request.Header.Set("Sec-Fetch-Dest", "empty")
			request.Header.Set("Authorization", "Bearer "+session)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response, string(body)
	}
	clientOn := func(listener net.Listener) *http.Client {
		dialer := net.Dialer{}
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", listener.Addr().String())
		}}
		t.Cleanup(transport.CloseIdleConnections)
		return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
	}
	response, body := call(clientOn(listeners[0]), access.openingURL(), "")
	start := readDesktopPanelStart(t, body)
	if response.StatusCode != http.StatusOK || len(response.Cookies()) != 0 || start == nil {
		t.Fatalf("same-account Linux connection did not redeem, status %d", response.StatusCode)
	}
	for _, listener := range listeners {
		client := clientOn(listener)
		shell, boot := call(client, start.Landing, "")
		if shell.StatusCode != http.StatusOK || readDesktopPanelStart(t, boot) != nil || strings.Contains(boot, "Questions waiting") {
			t.Fatalf("ordinary navigation disclosed the Panel document on %s", listener.Addr())
		}
		page, document := call(client, start.Landing, start.Session)
		if page.StatusCode != http.StatusOK || !strings.Contains(document, "Questions waiting") {
			t.Fatalf("the session was not admitted on %s, status %d", listener.Addr(), page.StatusCode)
		}
	}
}
