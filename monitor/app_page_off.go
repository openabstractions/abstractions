package main

import (
	"context"
	"html"
	"log/slog"
	"net/url"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// appPageTurnedOff finds the Apps list's row for name when the app is turned
// off or not turned on yet: such an app has no registry entry, and the
// runtime's connection rows are the one place it is listed.
func appPageTurnedOff(ctx context.Context, name string) *applications.ApplicationConnection {
	rows, err := appStates(ctx)
	if err != nil {
		slog.Warn("{app}: the app states are unavailable: {cause}", "component", "app page", "app", name, "cause", err)
		return nil
	}
	for _, r := range rows {
		if r.Application != name {
			continue
		}
		if r.State == applications.ConnectionStateTurnedOff || r.State == applications.ConnectionStateNotTurnedOn {
			found := r
			return &found
		}
	}
	return nil
}

// appOffPageFragment is the page of an app that is turned off or not turned
// on yet: its tile, its name, the switch and the box above, filled from the
// same row the Apps list draws. Without a registry entry the page cannot
// list the app's permissions, so the box's caption names none.
func appOffPageFragment(key, skin string, r applications.ApplicationConnection) string {
	e := html.EscapeString
	title := strings.TrimSpace(r.Title)
	if title == "" {
		title = r.Application
	}
	documentTitle := "Apps › " + title
	if skin == "macos" {
		documentTitle = title
	}
	keyed := func(path string) string { return path + "?" + url.Values{"k": {key}}.Encode() }
	line, caption := title+" is turned off here", "It still runs, without its permissions. Turn it on to give them back."
	if !r.Running {
		caption = "Turn it on to give it its permissions."
	}
	if r.State == applications.ConnectionStateNotTurnedOn {
		line, caption = title+" is not turned on yet", "Turn it on to give it its permissions."
	}
	appSwitch := `<span class="oa-row-control app-switch" id="app-switch-wrap" hidden><input type="checkbox" class="switch" id="app-switch" aria-label="` + e(title) + `"></span>`
	head := `<a class="app-back" href="` + e(keyed("/")) + `">‹ Apps</a><div id="app-head"><header class="oa-pagehead"><span class="app-tile app-tile-head" id="app-tile" aria-hidden="true">` + e(appTileLetter(title)) +
		`</span><div class="oa-pagehead-text"><h1 class="oa-pagehead-title">` + e(title) + `</h1></div><div class="oa-pagehead-action">` + appSwitch + `</div></header></div>`
	data := `<div id="app-page" hidden data-name="` + e(r.Application) + `" data-title="` + e(title) + `"></div>`
	state := `<section id="app-state" class="oa-group" data-notice="" data-permissions="none"><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="app-state-line">` + e(line) +
		`</span><span class="oa-row-caption" id="app-state-caption">` + e(caption) + `</span></div><div class="oa-row-control"><button id="app-state-button" hidden></button></div>` +
		oaStatusLine("app-state-status", false) + `</div></section>`
	about := strings.Replace(oaGroup("app-about", "About", "", aboutRow("app-about-integration", appPackageTitle(r.Application, title))), `class="oa-group"`, `class="oa-group" hidden`, 1)
	return `<script>document.title=` + jsString(documentTitle) + `;</script>` + head + data + state + about +
		`<script>` + serviceCommonScript + appTileScript + appOffPageScript + appStateScript + `</script>`
}

// appOffPageScript is the part of the app page script the state read needs
// on a page without a registry entry. The switch there only turns the app on.
const appOffPageScript = `
const appData=el('app-page').dataset;
const appSubject={name:appData.name,title:appData.title};
const appPath='/app/'+encodeURIComponent(appSubject.name);
if(typeof oaAppTile==='function'&&el('app-tile'))oaAppTile(appSubject.name,appSubject.title,el('app-tile'));
function appSetOff(){}
// Once the app is no longer off, the full page replaces this one.
let appStateReloaded=false;
function appStateReload(){if(appStateReloaded)return;appStateReloaded=true;location.reload()}
function appDone(x){return x&&x.outcome==='applied'}
async function appAction(action,fields={}){return call(appPath+'/'+action,{confirm:true,...fields})}
`
