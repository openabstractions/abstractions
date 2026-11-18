package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// appBoxFake is the runtime's person door: it records each SetBox.
type appBoxFake struct {
	state map[string]applications.ApplicationBox
	set   []string
}

func (f *appBoxFake) ReadBox(app string) (applications.ApplicationBox, error) {
	state, ok := f.state[app]
	if !ok {
		return applications.ApplicationBox{Outcome: applications.OutcomePage, Application: app, Source: applications.BoxSourceNone}, nil
	}
	return state, nil
}

func (f *appBoxFake) SetBox(app string, boxed bool) (applications.ApplicationBox, error) {
	f.set = append(f.set, app+"="+appBoxWord(boxed))
	state := applications.ApplicationBox{Outcome: applications.OutcomeApplied, Application: app, Boxed: boxed, Source: applications.BoxSourcePerson}
	f.state[app] = applications.ApplicationBox{Outcome: applications.OutcomePage, Application: app, Boxed: boxed, Source: applications.BoxSourcePerson}
	return state, nil
}

func useAppBoxDoor(t *testing.T, door appBoxOperator) {
	t.Helper()
	previous := appBoxDoor
	appBoxDoor = func(context.Context) (appBoxOperator, error) { return door, nil }
	t.Cleanup(func() { appBoxDoor = previous })
}

// The app page shows the app's box state on arrival: a third-party app's
// "Run in its box" switch is off until the person turns it on, and the
// person's switch reaches the runtime's person door. The page passes the
// Panel rules.
func TestAppPageShowsAndSetsTheBoxState(t *testing.T) {
	_, p := appPagePanel(t, true)
	door := &appBoxFake{state: map[string]applications.ApplicationBox{}}
	useAppBoxDoor(t, door)
	doc := appPageGet(t, p, "/app/example?k="+appPageKey+"&platform=windows").Body.String()
	off := `<section id="app-box" class="oa-group"><h2>Box</h2><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label">Run in its box</span><span class="oa-row-caption">It sees only the folders you give it.</span></div><div class="oa-row-control"><input id="app-box" type="checkbox" class="switch" data-app="example" aria-label="Run Example &lt;b&gt; in its box"></div>`
	if !strings.Contains(doc, off) {
		t.Fatalf("the page lacks the unboxed row %s", off)
	}
	if !inOrder(doc, []string{"app-permissions", "app-box", "app-activity"}) {
		t.Error("the box row is out of order")
	}
	if found := lintPanelPage(doc, loadRawValueShapes(t)); len(found) != 0 {
		t.Errorf("the app page breaks the Panel rules: %v", found)
	}

	rec := appPagePost(t, p, "/app/example/box", `{"confirm":true,"shown":"x","boxed":true}`)
	var reply appActionReply
	if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil || reply.Outcome != "applied" || reply.Message != "It starts in its box from its next start." {
		t.Fatalf("box on: %d %s", rec.Code, rec.Body)
	}
	if len(door.set) != 1 || door.set[0] != "example=on" {
		t.Fatalf("SetBox calls %v", door.set)
	}
	doc = appPageGet(t, p, "/app/example?k="+appPageKey+"&platform=windows").Body.String()
	if !strings.Contains(doc, `aria-label="Run Example &lt;b&gt; in its box" checked>`) {
		t.Fatal("the page does not show the person's box choice")
	}
}

// An adopter whose declaration boxes it arrives with the switch on; a state
// the Panel cannot read shows the row unavailable, switch off and disabled;
// an agent connector has no row.
func TestAppBoxRowStates(t *testing.T) {
	declared := &applications.ApplicationBox{Outcome: applications.OutcomePage, Application: "opencode", Boxed: true, Source: applications.BoxSourceDeclaration}
	if row := appBoxGroup("opencode", "OpenCode", declared); !strings.Contains(row, `aria-label="Run OpenCode in its box" checked>`) {
		t.Fatalf("declared row %s", row)
	}
	unread := appBoxGroup("thirdparty", "Third party", nil)
	if !strings.Contains(unread, `in its box" disabled>`) || !strings.Contains(unread, `data-state="error">The box setting is unavailable right now.</p>`) {
		t.Fatalf("unreadable row %s", unread)
	}
	for _, name := range []string{"oa-opencode-integration", "oa-claude-integration-0123abcd", "Not-A-Box"} {
		if appBoxName(name) != "" {
			t.Errorf("%s has a box row", name)
		}
	}
	if appBoxName("opencode") != "opencode" {
		t.Error("opencode has no box row")
	}
}
