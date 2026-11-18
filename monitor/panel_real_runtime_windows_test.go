//go:build windows

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"regexp"
	"strings"
	"testing"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// panelNavPage reads each page's address and id from the Panel's navigation.
var panelNavPage = regexp.MustCompile(`class="oa-nav-item[^"]*" href="([^"?#]+)[^"]*" data-id="([^"]+)"`)

// panelWaitingCall matches a call that waits for a change before it answers.
var panelWaitingCall = regexp.MustCompile(`wait_ms=[1-9]|wait=[1-9]|follow=1`)

// panelInstalledHelperCall matches the calls that read the agent helpers
// OpenAbstractions installs. A runtime started from source has none, and they
// read unavailable there by design. The installed helpers' own test on the
// Apps page's connect flow covers these calls; this skip is no pass for them.
var panelInstalledHelperCall = regexp.MustCompile(`^/connections/(claude|codex|opencode)/state|^/activity/agent-exits`)

// The Serve test starts this Monitor binary as the Panel of a runtime that
// serve composed in full. Every page answers through the real handlers, every
// call a page script makes on arrival answers, no answer reads unavailable,
// and opening the pages adds no question.
func TestEveryPanelPageMeetsTheRealRuntimeFixture(t *testing.T) {
	endpoint := os.Getenv("OA_TEST_PANEL_PAGES_ENDPOINT")
	if endpoint == "" {
		t.Skip("runs as the Panel of the Serve test that starts the real runtime")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatal("node runs the page scripts")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	server := listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: account.Uid, UID: -1, GID: -1}, Program: os.Getenv("OA_TEST_PANEL_PAGES_PROGRAM")}
	previous := panelMachine
	panelMachine = func() *facade.Machine { return client.NewVerified(endpoint, server) }
	t.Cleanup(func() { panelMachine = previous })
	panel := (&servicePanel{}).handler("test-key")

	questions := func() int {
		t.Helper()
		reply := panelRequest(t, panel, "/questions", nil)
		var page struct{ Records []json.RawMessage }
		if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &page) != nil {
			t.Fatalf("/questions answered %d: %.300s", reply.Code, reply.Body.String())
		}
		return len(page.Records)
	}
	before := questions()

	home := panelRequest(t, panel, "/", nil)
	if home.Code != 200 {
		t.Fatalf("/ answered %d", home.Code)
	}
	routes := map[string]string{}
	for _, m := range panelNavPage.FindAllStringSubmatch(home.Body.String(), -1) {
		routes[m[2]] = m[1]
	}
	pages := panelPages()
	for id := range pages {
		route, ok := routes[id]
		if !ok {
			continue
		}
		if reply := panelRequest(t, panel, route, nil); reply.Code != 200 {
			t.Errorf("page %s (%s) answered %d: %.300s", id, route, reply.Code, reply.Body.String())
		}
	}
	if len(routes) == 0 {
		t.Fatal("the Panel's navigation names no page")
	}

	out, err := exec.CommandContext(t.Context(), "node", "panel_damaged_pages_test.js", writePanelPageManifest(t), "--calls").CombinedOutput()
	if err != nil {
		t.Fatalf("page scripts: %v\n%s", err, out)
	}
	sent := 0
	for _, line := range strings.Split(string(out), "\n") {
		id, list, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(line), "calls "), " ")
		if !ok || !strings.HasPrefix(strings.TrimSpace(line), "calls ") {
			continue
		}
		var calls []struct{ Method, URL string }
		if err := json.Unmarshal([]byte(list), &calls); err != nil {
			t.Fatalf("page %s calls: %v", id, err)
		}
		for _, call := range calls {
			if call.Method != "GET" || panelWaitingCall.MatchString(call.URL) || panelInstalledHelperCall.MatchString(call.URL) {
				continue
			}
			sent++
			reply := panelRequest(t, panel, call.URL, nil)
			if reply.Code >= 500 {
				t.Errorf("page %s: %s answered %d: %.300s", id, call.URL, reply.Code, reply.Body.String())
				continue
			}
			var body any
			if json.Unmarshal(reply.Body.Bytes(), &body) == nil {
				if where := unavailableIn(body, ""); where != "" {
					t.Errorf("page %s: %s reads unavailable at %s: %.300s", id, call.URL, where, reply.Body.String())
				}
			}
		}
	}
	if sent == 0 {
		t.Fatalf("the page scripts made no call:\n%s", out)
	}
	if after := questions(); after != before {
		t.Errorf("opening every page raised %d questions", after-before)
	}
}

// unavailableIn names the first field of a reply whose outcome, state or
// status reads unavailable or not_ready, or returns "".
func unavailableIn(value any, at string) string {
	switch v := value.(type) {
	case map[string]any:
		for key, field := range v {
			lower := strings.ToLower(key)
			if word, ok := field.(string); ok && (strings.HasSuffix(lower, "outcome") || strings.HasSuffix(lower, "state") || strings.HasSuffix(lower, "status")) && (word == "unavailable" || word == "not_ready") {
				return at + "." + key
			}
			if where := unavailableIn(field, at+"."+key); where != "" {
				return where
			}
		}
	case []any:
		for _, item := range v {
			if where := unavailableIn(item, at+"[]"); where != "" {
				return where
			}
		}
	}
	return ""
}
