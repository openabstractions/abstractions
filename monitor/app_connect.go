package main

import (
	"encoding/json"
	"html"
	"log"
	"net/http"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

func appConnectGroup(n *nativeApplications) string {
	if n.manifest == nil || n.revision == "" || n.disabled {
		return ""
	}
	var rows []string
	for _, request := range n.manifest.Requests {
		var resource string
		if json.Unmarshal([]byte(request.Resource), &resource) != nil {
			// Requests that narrow the app's own commands confer no right.
			if target, err := grants.DecodeAppCommandTarget([]byte(request.Resource)); err == nil {
				resource = target.Command + " in " + target.App
			} else {
				continue
			}
		}
		caption := resource
		if definition, ok := grants.PermissionDefinition(request.Action); ok {
			caption = definition.Disclosure + " " + resource
		}
		if request.Action != "abstraction.asks/question.ask" && request.Action != grants.NotificationPostAction &&
			(strings.HasPrefix(request.Action, "abstraction.asks/") || strings.HasPrefix(request.Action, "abstraction.rights/")) {
			caption = "Asks you when " + n.manifest.Title + " first uses this."
		}
		rows = append(rows, oaRow(request.Purpose, caption, "", ""))
	}
	if len(rows) == 0 {
		return ""
	}
	caption := "Review the permissions " + n.manifest.Title + " is asking for."
	if n.scriptHost {
		caption = n.manifest.Title + " runs scripts. What you allow here covers any script it runs."
	}
	rows = append(rows, oaRow("Allow these requests", "",
		`<button id="app-connect" class="oa-primary" data-revision="`+html.EscapeString(n.revision)+`">Connect</button>`, "app-connect-status"))
	return oaGroup("app-connect-section", n.manifest.Title+" asks for permissions", caption, rows...)
}

func (p *servicePanel) appConnect(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppAction(w, r)
	if !ok {
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	// Connect acts on the native entry the page showed. A read that fails is
	// unavailable; only an entry that is gone or changed is a conflict.
	apps, err := appPageNative(p, ctx, name)
	var entry *fwire.ApplicationEntry
	if err == nil {
		entry, err = appPageObserve(ctx, apps, name)
	}
	if err != nil {
		log.Printf("app page: Connect for %s could not read the entry: %v", name, err)
		panelError(w, err)
		return
	}
	native, ok := apps.(*nativeApplications)
	if !ok || entry == nil || native.revision == "" || native.revision != body.Revision ||
		applicationDigest(&entry.Descriptor) != body.Shown {
		panelJSON(w, appActionReply{Outcome: "conflict", Message: "The app changed. Review its current requests."})
		return
	}
	result, err := native.connect(ctx, body.Revision)
	if err == nil && result.Outcome != applications.ConnectOutcomeApplied && result.Outcome != applications.ConnectOutcomeUnchanged {
		log.Printf("app page: Connect for %s: the runtime answered %s (%s)", name, result.Outcome, result.Reason)
	}
	if appUnknownMethod(err) {
		log.Printf("app page: Connect answered unknown_method for %s", name)
		panelJSON(w, appActionReply{Outcome: "unsupported", Message: "Restart OpenAbstractions to finish the update, then connect."})
		return
	}
	if err != nil {
		log.Printf("app page: Connect for %s failed: %v", name, err)
		panelError(w, err)
		return
	}
	message := "OpenAbstractions could not connect this app."
	switch result.Outcome {
	case applications.ConnectOutcomeApplied:
		message = appEntryTitle(*entry) + " is connected."
	case applications.ConnectOutcomeUnchanged:
		message = "The app's permissions stayed the same."
	case applications.ConnectOutcomeConflict:
		message = "The app changed. Review its current requests."
	}
	panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: message})
}
