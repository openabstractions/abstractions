package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The Apps page draws every state of Your apps in the runtime's words with
// its one button, a fourth app from its own record included, and Add more
// from the list file: installed apps give way, ready rows come first, and an
// unreadable list reads as one line with Try again.
func TestAppsRowsDrawEveryStateAndTheList(t *testing.T) {
	own(t)
	dir := t.TempDir()
	listPath := filepath.Join(dir, releases.InstalledTableName)
	savedPath, savedStates := appCatalogPath, appStates
	t.Cleanup(func() { appCatalogPath, appStates = savedPath, savedStates })
	appCatalogPath = func() (string, error) { return listPath, nil }
	states := []applications.ConnectionState{applications.ConnectionStateConnected, applications.ConnectionStateNeedsRestart, applications.ConnectionStateConnecting,
		applications.ConnectionStateCouldntCheck, applications.ConnectionStateFailed, applications.ConnectionStateTurnedOff, applications.ConnectionStateNotTurnedOn,
		applications.ConnectionStateAppMissing, "unheard_of"}
	yours := applications.ConnectedByYourInstall
	rows := []applications.ApplicationConnection{}
	for i, state := range states {
		rows = append(rows, applications.ApplicationConnection{Application: "example.app" + string(rune('a'+i)), Title: "App " + string(rune('A'+i)), State: state,
			Running: true, Chats: 3, Reason: "The settings file is in use.", Publisher: "Example", ConnectedBy: &yours, InstalledAt: "2026-12-19T10:00:00Z", ConnectedAt: "2026-12-20T10:00:00Z"})
	}
	rows = append(rows, applications.ApplicationConnection{Application: "example.fourth", Title: "Fourth", State: applications.ConnectionStateNotTurnedOn})
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return rows, nil }
	want := []string{"Connected · Running in 3 chats|", "Restart App B to finish connecting.|", "Connecting|", "Couldn't check App D just now. The settings file is in use.|Try again",
		"The settings file is in use.|Try again", "Turned off|Turn on", "Not turned on yet|Turn on", "App H isn't installed|Get App H", "Something went wrong with App I|Try again",
		"Not turned on yet · Unknown publisher|Turn on"}
	list := `{"serial":1,"entries":[
	 {"application":"example.fourth","title":"Fourth","download":"https://example.test/fourth","installer_url":"https://example.test/f.exe","size":9437184},
	 {"application":"example.later","title":"Later","needs":"Not released yet"},
	 {"application":"example.voice","title":"Voice","download":"https://example.test/voice","installer_url":"https://example.test/v.exe","size":14680064},
	 {"application":"example.apph","title":"App H","app_download":"https://example.test/apph"}]}`
	if err := os.WriteFile(listPath, catalogDoc(list), 0o600); err != nil {
		t.Fatal(err)
	}
	h := (&servicePanel{}).handler("test-key")
	read := func() appsRowsPage {
		r := downloadsRequest(t, h, "GET", "/apps/rows", "")
		var page appsRowsPage
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
			t.Fatalf("%d %s", r.Code, r.Body)
		}
		return page
	}
	page := read()
	if len(page.Yours) != len(rows) {
		t.Fatalf("%+v", page)
	}
	for i, row := range page.Yours {
		if got := row.Line + "|" + row.Button; got != want[i] || !row.Page {
			t.Errorf("row %d = %q, want %q", i, got, want[i])
		}
	}
	if since := page.Yours[0].Since; since != "Connected when you installed it on 19 December" {
		t.Errorf("since: %q", since)
	}
	for by, want := range map[applications.ConnectedBy]string{applications.ConnectedByTurnOn: "Connected on 20 December", applications.ConnectedByInstall: "Connected on 20 December"} {
		row := rows[0]
		row.ConnectedBy = &by
		if since := appSince(row); since != want {
			t.Errorf("connected by %s reads %q, want %q", by, since, want)
		}
	}
	if since := page.Yours[1].Since; since != "" {
		t.Errorf("a row that needs a restart also reads a date: %q", since)
	}
	if missing := page.Yours[7]; missing.Href != "https://example.test/apph" {
		t.Errorf("an app that is missing opens its own page: %+v", missing)
	}
	var more []string
	for _, r := range page.More {
		more = append(more, r.Title+"|"+r.Line+"|"+r.Button)
	}
	if got := strings.Join(more, "\n"); got != "Voice|Adds OpenAbstractions to Voice · 14 MB|Get" {
		t.Errorf("Add more:\n%s", got)
	}
	if err := os.WriteFile(listPath, []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if page := read(); !page.Unread || len(page.More) != 0 || len(page.Yours) != len(rows) {
		t.Errorf("an unreadable list: %+v", page)
	}
}

// An installed integration registers under its helper's name and is listed
// under its app's. It stands under Your apps alone, and its row opens the
// app's own page when the app is missing.
func TestAnInstalledIntegrationIsNotOfferedAgain(t *testing.T) {
	listPath := filepath.Join(t.TempDir(), releases.InstalledTableName)
	savedPath, savedStates := appCatalogPath, appStates
	t.Cleanup(func() { appCatalogPath, appStates = savedPath, savedStates })
	appCatalogPath = func() (string, error) { return listPath, nil }
	var rows []applications.ApplicationConnection
	var entries []string
	for _, e := range integrations.All() {
		rows = append(rows, applications.ApplicationConnection{Application: integrations.HelperOf(e.Name), Title: e.Title, State: applications.ConnectionStateAppMissing})
		entries = append(entries, fmt.Sprintf(`{"application":%q,"title":%q,"app_download":"https://example.test/%s"}`, e.Name, e.Title, e.Name))
	}
	if len(rows) == 0 {
		t.Fatal("the catalogue has no integration")
	}
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return rows, nil }
	entries = append(entries, `{"application":"example.other","title":"Other","download":"https://example.test/other","installer_url":"https://example.test/other.exe"}`)
	if err := os.WriteFile(listPath, catalogDoc(`{"serial":1,"entries":[`+strings.Join(entries, ",")+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows", "")
	var page appsRowsPage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if len(page.More) != 1 || page.More[0].Application != "example.other" {
		t.Errorf("Add more offers an installed app: %+v", page.More)
	}
	for i, e := range integrations.All() {
		if want := "https://example.test/" + e.Name; page.Yours[i].Href != want {
			t.Errorf("%s opens %q, want %q", e.Title, page.Yours[i].Href, want)
		}
	}
}

// An installed engine leaves Add more, and an engine that isn't installed
// stays there.
func TestAnInstalledEngineIsNotOfferedAgain(t *testing.T) {
	root := t.TempDir()
	savedPath, savedStates := appCatalogPath, appStates
	t.Cleanup(func() { appCatalogPath, appStates = savedPath, savedStates })
	appCatalogPath = func() (string, error) { return filepath.Join(root, "catalog", releases.InstalledTableName), nil }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return nil, nil }
	engines := product.EngineInstallers()
	ids := slices.Sorted(maps.Keys(engines))
	if len(ids) < 2 {
		t.Fatalf("engines: %v", ids)
	}
	var entries []string
	for _, id := range ids {
		entries = append(entries, fmt.Sprintf(`{"application":%q,"title":%q,"kind":"engine","download":"https://example.test/%s","installer_url":"https://example.test/%s.exe"}`, id, engines[id].Title, id, id))
	}
	for path, text := range map[string]string{
		filepath.Join(root, "catalog", releases.InstalledTableName): `{"catalog":{"serial":1,"entries":[` + strings.Join(entries, ",") + `]}}`,
		filepath.Join(root, "tools", engines[ids[0]].Program):       "engine",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows", "")
	var page appsRowsPage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	var more []string
	for _, row := range page.More {
		more = append(more, row.Application)
	}
	slices.Sort(more)
	if !slices.Equal(more, ids[1:]) {
		t.Errorf("Add more = %v, want %v", more, ids[1:])
	}
}

// The Panel reads every page of one snapshot before it draws: 74 apps from
// two pages in name order, and when the snapshot changes between the pages,
// the new snapshot whole.
func TestAppsPageShowsMoreAppsThanOnePage(t *testing.T) {
	snapshot := func(cursor string, n int) []applications.ApplicationConnection {
		rows := make([]applications.ApplicationConnection, n)
		for i := range rows {
			rows[i] = applications.ApplicationConnection{Application: fmt.Sprintf("app%03d", i), Title: cursor}
		}
		return rows
	}
	serve := func(changeAfterFirst bool) func(string, int64) (applications.ApplicationConnectionPage, error) {
		current, rows := "s1", snapshot("s1", 74)
		return func(cursor string, _ int64) (applications.ApplicationConnectionPage, error) {
			start := 0
			if name, ok := strings.CutPrefix(cursor, current+":"); ok {
				start = slices.IndexFunc(rows, func(r applications.ApplicationConnection) bool { return r.Application == name }) + 1
			}
			end := min(len(rows), start+64)
			page := applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: current, Applications: rows[start:end]}
			if end < len(rows) {
				page.Next = current + ":" + rows[end-1].Application
			}
			if changeAfterFirst {
				changeAfterFirst = false
				current, rows = "s2", snapshot("s2", 70)
			}
			return page, nil
		}
	}
	for _, c := range []struct {
		change bool
		want   int
		title  string
	}{{false, 74, "s1"}, {true, 70, "s2"}} {
		got, err := readAppStatePages(serve(c.change))
		if err != nil || len(got) != c.want {
			t.Fatalf("change %v: %d apps, %v", c.change, len(got), err)
		}
		for i, r := range got {
			if r.Application != fmt.Sprintf("app%03d", i) || r.Title != c.title {
				t.Fatalf("change %v: row %d is %+v", c.change, i, r)
			}
		}
	}
}

// An installed integration whose app is missing or must restart names the
// app: the integration itself is installed.
func TestAnIntegrationsRowNamesTheAppThatIsMissing(t *testing.T) {
	for _, title := range []string{"Editor integration", "OpenAbstractions for Editor", "Editor"} {
		missing := yourAppRow(applications.ApplicationConnection{Application: "example.editor", Title: title, State: applications.ConnectionStateAppMissing}, "https://example.test/editor")
		if missing.Title != title || missing.Line != "Editor isn't installed" || missing.Button != "Get Editor" {
			t.Errorf("%s: %q, %q, %q", title, missing.Title, missing.Line, missing.Button)
		}
		restart := yourAppRow(applications.ApplicationConnection{Application: "example.editor", Title: title, State: applications.ConnectionStateNeedsRestart}, "")
		if restart.Line != "Restart Editor to finish connecting." {
			t.Errorf("%s: %q", title, restart.Line)
		}
	}
}

// Connecting ends on the page when it ends in the runtime: the read with
// ?settled= returns after the change, with the row the change left.
func TestAppsRowsWaitUntilAConnectionSettles(t *testing.T) {
	savedStates, savedObserver := appStates, appStatesObserver
	t.Cleanup(func() { appStates, appStatesObserver = savedStates, savedObserver })
	row := applications.ApplicationConnection{Application: "oa-claude-integration", Title: "Claude", State: applications.ConnectionStateConnecting}
	var waits []int64
	appStatesObserver = func(context.Context) (observeAppStates, error) {
		return func(cursor string, waitMs int64) (applications.ApplicationConnectionPage, error) {
			waits = append(waits, waitMs)
			switch len(waits) {
			case 2:
				if cursor != "s1" {
					t.Errorf("the wait names snapshot %q", cursor)
				}
				return applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: "s1", Applications: []applications.ApplicationConnection{row}}, nil
			case 3:
				row.State = applications.ConnectionStateCouldntCheck
				return applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: "s2", Applications: []applications.ApplicationConnection{row}}, nil
			}
			return applications.ApplicationConnectionPage{Outcome: applications.OutcomePage, Cursor: "s1", Applications: []applications.ApplicationConnection{row}}, nil
		}, nil
	}
	// A connection that starts again after the wait belongs to the next answer.
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		again := row
		again.State = applications.ConnectionStateConnecting
		return []applications.ApplicationConnection{again}, nil
	}
	body := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows?settled=oa-claude-integration", "").Body.String()
	if !slices.Equal(waits, []int64{0, appStatesWaitMs, appStatesWaitMs}) {
		t.Errorf("waits %v", waits)
	}
	if strings.Contains(body, `"line":"Connecting"`) || !strings.Contains(body, "Couldn't check Claude just now") {
		t.Errorf("rows after the connection settled: %s", body)
	}
}
