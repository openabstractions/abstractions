//go:build windows

package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// The Serve test starts this actual Monitor binary as the pinned native Panel
// caller. Its resolver expectation comes from the parent's process image.
func TestMessageLoopPanelNativeReaderFixture(t *testing.T) {
	endpoint := os.Getenv("OA_TEST_LOOP_ACTIVITY_ENDPOINT")
	if endpoint == "" {
		t.Skip("runs as the isolated Serve fixture's native Panel")
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	program := os.Getenv("OA_TEST_LOOP_ACTIVITY_PROGRAM")
	server := listen.ServerExpectation{Principal: identity.User{Kind: "windows", SID: account.Uid, UID: -1, GID: -1}, Program: program}
	previous := panelMachine
	panelMachine = func() *facade.Machine { return client.NewVerified(endpoint, server) }
	t.Cleanup(func() { panelMachine = previous })
	panel := (&servicePanel{}).handler("test-key")
	const controlsRoute = "/activity/messages/loops"
	read := func() activityMessageLoopPage {
		t.Helper()
		reply := panelRequest(t, panel, controlsRoute, nil)
		page := decodePanel[activityMessageLoopPage](t, reply.Code, reply.Body.Bytes())
		if page.Outcome != "page" || !loopHex(page.Revision, 64) || len(page.Pairs) != 1 || strings.Contains(reply.Body.String(), "private loop reply") {
			t.Fatalf("unexpected native reply loop page: %s", reply.Body.String())
		}
		return page
	}
	edit := func(body activityMessageLoopEdit, want string) {
		t.Helper()
		reply := panelRequest(t, panel, controlsRoute, body)
		applied := decodePanel[struct{ Outcome string }](t, reply.Code, reply.Body.Bytes())
		if applied.Outcome != want {
			t.Fatalf("reply loop edit outcome %q, want %q", applied.Outcome, want)
		}
	}
	state := read()
	if os.Getenv("OA_TEST_LOOP_PANEL_PHASE") == "settings" {
		reply := panelRequest(t, panel, controlsRoute+"?cursor=unreadable", nil)
		gap := decodePanel[activityMessageLoopPage](t, reply.Code, reply.Body.Bytes())
		if gap.Outcome != "gap" || gap.Revision != "" || gap.Cursor != "" || len(gap.Pairs) != 0 {
			t.Fatalf("the negotiated native continuation leaked settings or failed to report the gap: %+v", gap)
		}
		six, off := int32(6), int32(0)
		edit(activityMessageLoopEdit{Action: "global", Revision: state.Revision, Replies: &six}, "applied")
		edit(activityMessageLoopEdit{Action: "global", Revision: state.Revision, Replies: &off}, "conflict")
		state = read()
		if state.Replies != six || state.Pairs[0].Replies != nil {
			t.Fatal("Panel did not read back the saved global threshold", state)
		}
		edit(activityMessageLoopEdit{Action: "pair", Revision: state.Revision, Pair: state.Pairs[0].ID, Replies: &off}, "applied")
		state = read()
		if state.Pairs[0].Replies == nil || *state.Pairs[0].Replies != off {
			t.Fatal("Panel did not read back the exact Off override", state)
		}
		edit(activityMessageLoopEdit{Action: "pair", Revision: state.Revision, Pair: state.Pairs[0].ID}, "applied")
		if state = read(); state.Pairs[0].Replies != nil || state.Replies != six {
			t.Fatal("Panel did not restore inheritance for the exact pair", state)
		}
		return
	}
	conversation, stop := os.Getenv("OA_TEST_LOOP_STOP_CONVERSATION"), os.Getenv("OA_TEST_LOOP_STOP_ID")
	stops := state.Pairs[0].Stops
	if len(stops) != 1 || stops[0].Conversation != conversation || stops[0].ID != stop {
		t.Fatalf("Panel did not show the exact live stop: %+v", stops)
	}
	edit(activityMessageLoopEdit{Action: "continue", Conversation: conversation, Stop: strings.Repeat("0", 48)}, "conflict")
	if output := os.Getenv("OA_TEST_LOOP_SCREENSHOT_DIR"); output != "" {
		server := httptest.NewServer(panel)
		defer server.Close()
		script, err := filepath.Abs(privateInput(t, "..", "scripts", "panel_screenshots.py"))
		if err != nil {
			t.Fatal(err)
		}
		// Exercise the rendered control against the same real native runtime.
		// The screenshot shows the state that the click read back.
		click := filepath.Join(t.TempDir(), "continue-loop.js")
		if err := os.WriteFile(click, []byte(`workReady.then(() => {
			const button = document.querySelector('#message-loop-controls button');
			if (button && button.textContent === 'Let it continue') button.click();
		});`), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), "py", "-3.12", script, "--run", "--panel-url", server.URL+"/?k=test-key",
			"--pages", "work", "--scroll-to", "message-loop-controls", "--page-script", click, "--output-dir", output)
		if evidence, err := cmd.CombinedOutput(); err != nil {
			// The render tool reports Work-page lint separately. Still require a
			// captured frame and prove the browser's actual mutation below.
			if info, statErr := os.Stat(filepath.Join(output, "work-windows-light.png")); statErr != nil || info.Size() == 0 {
				t.Fatalf("capture native Panel loop continuation: %v\n%s", err, evidence)
			}
			t.Logf("Work-page screenshot lint: %v\n%s", err, evidence)
		}
	} else {
		edit(activityMessageLoopEdit{Action: "continue", Conversation: conversation, Stop: stop}, "applied")
	}
	if state = read(); len(state.Pairs[0].Stops) != 0 {
		t.Fatal("Panel still shows the continued stop", state)
	}
	reply := panelRequest(t, panel, "/activity/messages", nil)
	page := decodePanel[activityMessagesPage](t, reply.Code, reply.Body.Bytes())
	if page.Outcome != "page" || strings.Contains(reply.Body.String(), "private loop reply") {
		t.Fatalf("unexpected native Activity response: %s", reply.Body.String())
	}
	wantID := os.Getenv("OA_TEST_LOOP_ACTIVITY_ID")
	wantAt, err := strconv.ParseInt(os.Getenv("OA_TEST_LOOP_ACTIVITY_STOPPED"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	matches := 0
	for _, row := range page.Events {
		if row.ID != wantID {
			continue
		}
		matches++
		if row.Outcome != "loop" || row.At != wantAt || row.ExpiresUnixMs != 0 || !row.MetadataOnly ||
			row.Technical["conversation"] != os.Getenv("OA_TEST_LOOP_ACTIVITY_THREAD") ||
			row.Technical["from_context"] != os.Getenv("OA_TEST_LOOP_ACTIVITY_FROM") ||
			row.Technical["to_context"] != os.Getenv("OA_TEST_LOOP_ACTIVITY_TO") || row.Technical["loop_replies"] != "6" {
			t.Fatalf("actual stop was projected incorrectly: %+v", row)
		}
	}
	if matches != 1 {
		t.Fatalf("wanted one native stop %s; received %+v", wantID, page.Events)
	}
}
