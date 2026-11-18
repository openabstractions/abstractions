package main

import (
	"context"
	"html"
	"log/slog"
	"net/http"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The app page's "Run in its box" row (ruling
// decisions/RULING-2026-11-23-box-by-declaration.md): the person's own
// choice of whether OpenAbstractions starts the app in its box. It reads and
// sets the state through the runtime's person door,
// abstraction.applications/operator@1 ReadBox and SetBox, which admits the
// Panel and refuses every app, agent and box.

// appBoxName is the box app name of a registered app: its registered name,
// the <app> of box:<app>/<workspace>. OpenAbstractions' agent connectors
// start no program of their own and have none.
func appBoxName(name string) string {
	for _, base := range integrations.Helpers() {
		if name == base || strings.HasPrefix(name, base+"-") {
			return ""
		}
	}
	if !identity.ValidBoxApp(name) {
		return ""
	}
	return name
}

// appBoxDoor is the runtime's person door for box state; a test replaces it.
var appBoxDoor = func(ctx context.Context) (appBoxOperator, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsOperatorClient(panelApplicationsTransport(binding.Transport()).WithContext(ctx)), nil
}

type appBoxOperator interface {
	ReadBox(application string) (applications.ApplicationBox, error)
	SetBox(application string, boxed bool) (applications.ApplicationBox, error)
}

// appBoxRead is the state the page shows on arrival, or nil when it cannot
// be read; the row then says so and its switch stays off and disabled.
func appBoxRead(ctx context.Context, app string) *applications.ApplicationBox {
	if app == "" {
		return nil
	}
	door, err := appBoxDoor(ctx)
	if err != nil {
		slog.Warn("the box state of {app} is unreadable: {cause}", "component", "app page", "app", app, "cause", err)
		return nil
	}
	state, err := door.ReadBox(app)
	if err != nil || state.Outcome != applications.OutcomePage {
		slog.Warn("the box state of {app} is unreadable: {outcome} {reason}{cause}", "component", "app page", "app", app, "outcome", state.Outcome, "reason", state.Reason, "cause", appBoxErr(err))
		return nil
	}
	return &state
}

func appBoxErr(err error) string {
	if err == nil {
		return ""
	}
	return ": " + err.Error()
}

// appBoxCaption is the row's one caption.
const appBoxCaption = "It sees only the folders you give it."

// appBoxGroup is the row for app on the page of title. state nil shows the
// row unavailable.
func appBoxGroup(app, title string, state *applications.ApplicationBox) string {
	if app == "" {
		return ""
	}
	checked, disabled, line := "", "", ""
	if state == nil {
		disabled = " disabled"
		line = "The box setting is unavailable right now."
	} else if state.Boxed {
		checked = " checked"
	}
	control := `<input id="app-box" type="checkbox" class="switch" data-app="` + html.EscapeString(app) + `" aria-label="Run ` + html.EscapeString(title) + ` in its box"` + checked + disabled + `>`
	row := oaRow("Run in its box", appBoxCaption, control, "app-box-status")
	if line != "" {
		row = strings.Replace(row, `data-state="idle"></p>`, `data-state="error">`+html.EscapeString(line)+`</p>`, 1)
	}
	return oaGroup("app-box", "Box", "", row)
}

// appBoxSet is POST /app/<name>/box: the person's switch on the app page.
func (p *servicePanel) appBoxSet(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppAction(w, r)
	if !ok {
		return
	}
	app := appBoxName(name)
	if app == "" || body.Boxed == nil {
		http.Error(w, "this app has no box", http.StatusBadRequest)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	door, err := appBoxDoor(ctx)
	if err != nil {
		panelJSON(w, appActionReply{Outcome: "unavailable", Message: "OpenAbstractions is unavailable right now; nothing was changed."})
		return
	}
	state, err := door.SetBox(app, *body.Boxed)
	if err != nil {
		panelJSON(w, appActionReply{Outcome: "unavailable", Message: "OpenAbstractions is unavailable right now; nothing was changed."})
		return
	}
	switch state.Outcome {
	case applications.OutcomeApplied:
		p.logAction(ctx, "application.box", map[string]string{"application.name": name, "box": appBoxWord(state.Boxed)})
		message := "It starts outside a box from its next start."
		if state.Boxed {
			message = "It starts in its box from its next start."
		}
		panelJSON(w, appActionReply{Outcome: "applied", Message: message})
	case applications.OutcomeForbidden:
		panelJSON(w, appActionReply{Outcome: "forbidden", Message: "OpenAbstractions did not let this Panel change it; nothing was changed."})
	default:
		panelJSON(w, appActionReply{Outcome: state.Outcome.String(), Message: "The box setting is unavailable right now; nothing was changed."})
	}
}

func appBoxWord(boxed bool) string {
	if boxed {
		return "on"
	}
	return "off"
}

// appBoxScript drives the switch: a change posts the person's choice and
// puts the switch back when it was not recorded.
const appBoxScript = `
const appBoxSwitch=el('app-box');
if(appBoxSwitch)appBoxSwitch.onchange=async()=>{const want=!!appBoxSwitch.checked;appBoxSwitch.disabled=true;oaSetStatus('app-box-status','loading','Saving…');
 try{const r=await appAction('box',{boxed:want});if(r.outcome!=='applied')appBoxSwitch.checked=!want;oaSetStatus('app-box-status',r.outcome==='applied'?'ok':'error',r.message)}catch(e){appBoxSwitch.checked=!want;oaShowError('app-box-status',e)}
 appBoxSwitch.disabled=false};
`
