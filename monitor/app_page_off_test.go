package main

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// An app the person turned off has no registry entry; the runtime lists it
// from its removal record as turned_off with its title, revision and no
// publisher. Its page opens with its name, the switch and the off box, read
// from the same rows as Apps. A name neither registered nor turned off still
// reads as no longer registered. A turned-off app whose programs have
// ended is not said to run.
func TestAppPageOfATurnedOffAppShowsItAndItsSwitch(t *testing.T) {
	_, p := appPagePanel(t, false)
	saved := appStates
	t.Cleanup(func() { appStates = saved })
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return []applications.ApplicationConnection{
			{Application: "oa-opencode-integration", Title: "OpenCode", State: applications.ConnectionStateTurnedOff, Revision: "r1"},
			{Application: "later", Title: "Later", State: applications.ConnectionStateNotTurnedOn, Revision: "r2"},
		}, nil
	}
	doc := appPageGet(t, p, "/app/oa-opencode-integration?k="+appPageKey+"&platform=windows").Body.String()
	for _, want := range []string{`document.title="Apps › OpenCode"`, `<h1 class="oa-pagehead-title">OpenCode</h1>`, `id="app-tile"`, `id="app-switch"`,
		`OpenCode is turned off here`, `<span class="oa-row-caption" id="app-state-caption">Turn it on to give it its permissions.</span>`, `data-name="oa-opencode-integration"`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the turned-off page lacks %s", want)
		}
	}
	if strings.Contains(doc, `id="app-state-caption">It still runs`) {
		t.Error("the page of a turned-off app whose programs ended says it still runs")
	}
	if strings.Contains(doc, "no longer registered") || strings.Contains(doc, "app-permissions") {
		t.Error("the turned-off page reads as missing or shows a permissions group it cannot fill")
	}
	if found := lintPanelPage(doc, loadRawValueShapes(t)); len(found) != 0 {
		t.Errorf("the turned-off page breaks the Panel rules: %v", found)
	}
	later := appPageGet(t, p, "/app/later?k="+appPageKey).Body.String()
	if !strings.Contains(later, "Later is not turned on yet") || !strings.Contains(later, "Turn it on to give it its permissions.") {
		t.Error("an app not turned on yet opens with its box")
	}
	appConnectAskingMark("oa-opencode-integration", 1)
	asking := appPageRead(t, p, "/apps/rows").Body.String()
	appConnectAskingMark("oa-opencode-integration", -1)
	if !strings.Contains(asking, `"asking":"`+appConnectAskingLine+`"`) {
		t.Errorf("the Apps rows carry the waiting question: %s", asking)
	}
	if after := appPageRead(t, p, "/apps/rows").Body.String(); strings.Contains(after, `"asking"`) {
		t.Error("the question is over once its enrollment ends")
	}
	if missing := appPageGet(t, p, "/app/nothing?k="+appPageKey).Body.String(); !strings.Contains(missing, `<p class="oa-empty">This app is no longer registered.</p>`) {
		t.Error("an unknown name still reads as no longer registered")
	}
}

// /apps/rows?answered=<application> replies once the question is over: while
// one of the app's enrollments runs it waits, and it ends with the last one or
// with the page that asked.
func TestTheRowsWaitForTheAnswerToATurnOnQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waits := func(ctx context.Context) *bool {
			returned := new(bool)
			go func() { appConnectAnswered(ctx, "example"); *returned = true }()
			synctest.Wait()
			return returned
		}
		if !*waits(t.Context()) {
			t.Error("no question runs and the reply waits")
		}
		appConnectAskingMark("example", 1)
		appConnectAskingMark("example", 1)
		page, closePage := context.WithCancel(t.Context())
		asked, gone := waits(t.Context()), waits(page)
		appConnectAskingMark("example", -1)
		closePage()
		synctest.Wait()
		if *asked || !*gone {
			t.Errorf("one question still runs: the open page has its reply %v, the closed page's request ended %v", *asked, *gone)
		}
		appConnectAskingMark("example", -1)
		synctest.Wait()
		if !*asked {
			t.Error("the question is over and the reply still waits")
		}
	})
}

// TestTheAppPageTurnsAnAppOnWithAConfirmedRequest runs the page's and the
// Apps list's own scripts: each action they send is one the Panel accepts.
func TestTheAppPageTurnsAnAppOnWithAConfirmedRequest(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, script := range []string{"app_state_page_test.js", "app_state_waits_page_test.js"} {
		if out, err := exec.CommandContext(t.Context(), node, script).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", script, err, out)
		}
	}
}

// noApplications is a directory that answers a current, empty page.
type noApplications struct{ setupApplications }

func (noApplications) Observe(context.Context, string, int64) (fwire.ApplicationPage, error) {
	return fwire.ApplicationPage{Outcome: fwire.ApplicationOutcomePage}, nil
}

// TestTurnOnBringsBackATurnedOffApp: Turn on for an app that is no agent and
// has no registration clears the person's removal and says when it returns.
func TestTurnOnBringsBackATurnedOffApp(t *testing.T) {
	_, p := appPagePanel(t, true)
	native, removed := appPageNative, appRemovedOperator
	t.Cleanup(func() { appPageNative, appRemovedOperator = native, removed })
	appPageNative = func(*servicePanel, context.Context, string) (setupApplications, error) { return noApplications{}, nil }
	f := &removedOperatorFixture{removals: []applications.Removal{{Application: "example", Title: "Example", Revision: "r1"}}}
	appRemovedOperator = func(*servicePanel, context.Context) (removedAppsOperator, error) { return f, nil }
	rec := appPagePost(t, p, "/app/example/connect", `{"confirm":true}`)
	if want := `{"outcome":"applied","message":"Example turns on the next time you open it.","later":true}`; strings.TrimSpace(rec.Body.String()) != want || !slices.Equal(f.connected, []string{"example"}) {
		t.Fatalf("turn on: %d %s, connected %v", rec.Code, rec.Body, f.connected)
	}
	// A turned-off agent goes the same way, and its enrollment follows.
	enrolled := make(chan setup.AgentParty, 1)
	step := appConnectEnrollStep
	appConnectEnrollStep = func(_ *servicePanel, _ context.Context, party setup.AgentParty) (string, error) {
		enrolled <- party
		return "enrolled", nil
	}
	t.Cleanup(func() { appConnectEnrollStep = step })
	presentHost(t)
	helper := integrations.HelperOf(string(setup.AgentClaude))
	f.removals = []applications.Removal{{Application: helper, Title: "Claude", Revision: "r2"}}
	if rec := appPagePost(t, p, "/app/"+helper+"/connect", `{"confirm":true}`); !strings.Contains(rec.Body.String(), `"applied"`) || !slices.Equal(f.connected, []string{"example", helper}) {
		t.Fatalf("turn on an agent: %d %s, connected %v", rec.Code, rec.Body, f.connected)
	}
	appConnectEnrollments.Wait()
	if party := <-enrolled; party != setup.AgentClaude {
		t.Fatalf("enrolled %s", party)
	}
	f.connected = f.connected[:1]
	if rec := appPagePost(t, p, "/app/example/connect", `{"confirm":true}`); !strings.Contains(rec.Body.String(), `"conflict"`) || len(f.connected) != 1 {
		t.Fatalf("an app without a removal: %d %s, connected %v", rec.Code, rec.Body, f.connected)
	}
}
