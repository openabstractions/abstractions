package main

import (
	"context"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type panelAgentEnrollment interface {
	ReadAgentEnrollment(context.Context, string) (applications.AgentEnrollmentResult, error)
	SetAgentEnrollment(context.Context, applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error)
}
type nativePanelAgentEnrollment struct{ transport listen.FrameClient }

func (n nativePanelAgentEnrollment) ReadAgentEnrollment(ctx context.Context, name string) (applications.AgentEnrollmentResult, error) {
	return applications.NewApplicationsClient(n.transport.WithContext(ctx)).ReadAgentEnrollment(name)
}
func (n nativePanelAgentEnrollment) SetAgentEnrollment(ctx context.Context, r applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
	return applications.NewApplicationsClient(n.transport.WithContext(ctx)).SetAgentEnrollment(r)
}
func (p *servicePanel) agentEnrollmentForPanel(ctx context.Context) (panelAgentEnrollment, error) {
	// Existing scoped fixture dependency; production uses actual @3 resolution.
	if apps, err := p.setupApplicationsForPanel(ctx); err == nil {
		if f, ok := apps.(panelAgentEnrollment); ok {
			return f, nil
		}
	}
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return nativePanelAgentEnrollment{transport: binding.Transport()}, nil
}

// appIsAgent is whether a registered name is an agent app (ruling
// 2026-11-28 adopters-declared-only 2.1): one of OpenAbstractions' own agent
// connectors, with or without its digest part, or the Claude and Codex
// agents they connect, which stay in the core (adopters-detached section 2);
// an app whose kept Panel manifest panel declares an agent section; or an
// app whose ReadAgentEnrollment answers pending or enrolled. enrollment
// reads that answer and is called only when the others do not decide; it
// answers nil when the read failed.
func appIsAgent(name string, panel *registrationwire.PanelManifest, enrollment func() *applications.AgentEnrollment) bool {
	for _, base := range nativecli.AgentApplicationBases() {
		if name == base || strings.HasPrefix(name, base+"-") {
			return true
		}
	}
	if name == string(setup.AgentClaude) || name == string(setup.AgentCodex) {
		return true
	}
	if panelDeclaresAgent(panel) {
		return true
	}
	if enrollment == nil {
		return false
	}
	v := enrollment()
	return v != nil && (v.State == applications.AgentEnrollmentStatePending || v.State == applications.AgentEnrollmentStateEnrolled)
}

// panelDeclaresAgent reports a kept Panel manifest's agent section.
func panelDeclaresAgent(panel *registrationwire.PanelManifest) bool {
	return panel != nil && panel.Panel != nil && slices.ContainsFunc(panel.Panel.Sections, func(s registrationwire.PanelSection) bool {
		return s.Kind == registrationwire.PanelSectionKindAgent
	})
}

// appEnrollmentReader reads name's assistant enrollment once, on its first
// call, through the Panel's applications@3 client. A failed read answers nil
// and writes one log line.
func (p *servicePanel) appEnrollmentReader(ctx context.Context, name string) func() *applications.AgentEnrollment {
	var once sync.Once
	var v *applications.AgentEnrollment
	return func() *applications.AgentEnrollment {
		once.Do(func() {
			client, err := p.agentEnrollmentForPanel(ctx)
			if err != nil {
				log.Printf("app page: the assistant enrollment of %s is unreadable: %v", name, err)
				return
			}
			r, err := client.ReadAgentEnrollment(ctx, name)
			switch {
			case err != nil:
				log.Printf("app page: the assistant enrollment of %s is unreadable: %v", name, err)
			case r.Outcome != applications.OutcomePage && r.Outcome != applications.OutcomeApplied || r.Enrollment == nil:
				log.Printf("app page: the assistant enrollment of %s reads %s %s", name, r.Outcome, r.Reason)
			default:
				v = r.Enrollment
			}
		})
		return v
	}
}

// appAgentGroup is the core's Assistant identity group with id: the state
// enrollment holds, when it was read, and the link to the person's
// enrollment page, where a request goes through SetAgentEnrollment and its
// person-only Keep.
func appAgentGroup(id, key, name string, enrollment *applications.AgentEnrollment) string {
	href := "/app/" + url.PathEscape(name) + "/agent?k=" + url.QueryEscape(key)
	state := "Keeping an app as an assistant grants no access or answering permission."
	if enrollment != nil {
		switch enrollment.State {
		case applications.AgentEnrollmentStatePending:
			state = "Waiting for your answer in the OpenAbstractions question."
		case applications.AgentEnrollmentStateEnrolled:
			state = "You kept this exact program as an assistant."
		default:
			state = "This app has no kept assistant identity."
		}
	}
	return oaGroup(id, "Assistant identity", "Each access permission is reviewed separately.", oaRowNav("Review assistant identity", state, href))
}

// Proposed P-J15 copy remains reserved for owner C-59 acceptance. This source
// control never accepts the native question itself or writes a permission.
func agentEnrollmentPageBody(name, key string, r applications.AgentEnrollmentResult) string {
	e := html.EscapeString
	if r.Enrollment == nil || r.Outcome != applications.OutcomePage && r.Outcome != applications.OutcomeApplied {
		if existing, ok := strings.CutPrefix(r.Reason, "enrollment:"); ok && validApplicationName(existing) {
			return `<p>This program already has an assistant enrollment. <a href="/app/` + url.PathEscape(existing) + `/agent?k=` + url.QueryEscape(key) + `">Review its existing enrollment</a>.</p>`
		}
		return `<p>Assistant identity is unavailable: ` + e(r.Outcome.String()) + `.</p>`
	}
	v := r.Enrollment
	state := "This app has no kept assistant identity."
	if v.State == applications.AgentEnrollmentStatePending {
		state = "Waiting for your answer in the OpenAbstractions question."
	}
	if v.State == applications.AgentEnrollmentStateEnrolled {
		state = "You kept this exact program as an assistant."
	}
	button := "Ask to keep as assistant…"
	enabled := true
	if v.State != applications.AgentEnrollmentStateNone {
		button = "Revoke assistant identity"
		enabled = false
	}
	clear := ""
	if v.State == applications.AgentEnrollmentStateNone && v.Revision != "" {
		clear = `<form method="post"><input type="hidden" name="revision" value="` + e(v.Revision) + `"><input type="hidden" name="enabled" value="false"><button type="submit">Revoke the previous assistant enrollment</button></form>`
	}
	return `<p>` + e(state) + `</p><p>Each access permission is reviewed separately. This choice grants no command, messaging or answering permission.</p><details><summary>Details</summary><p>Program: <code>` + e(v.Program) + `</code></p></details>` +
		`<form method="post"><input type="hidden" name="revision" value="` + e(v.Revision) + `"><input type="hidden" name="enabled" value="` + fmt.Sprint(enabled) + `"><button type="submit">` + e(button) + `</button></form>` + clear
}

func (p *servicePanel) appAgentEnrollment(key, name string) http.HandlerFunc {
	render := func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := panelCall(r)
		defer cancel()
		client, err := p.agentEnrollmentForPanel(ctx)
		if err != nil {
			http.Error(w, "Assistant identity requires the current local runtime: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		var result applications.AgentEnrollmentResult
		if r.Method == http.MethodPost {
			raw, readErr := io.ReadAll(io.LimitReader(r.Body, 4097))
			form, parseErr := url.ParseQuery(string(raw))
			if readErr != nil || parseErr != nil || len(raw) > 4096 || len(form) != 2 || len(form["revision"]) != 1 || len(form["enabled"]) != 1 || len(form.Get("revision")) > 256 || form.Get("enabled") != "true" && form.Get("enabled") != "false" {
				http.Error(w, "Invalid assistant identity change", http.StatusBadRequest)
				return
			}
			result, err = client.SetAgentEnrollment(ctx, applications.AgentEnrollmentRequest{Application: name, ExpectedRevision: form.Get("revision"), Enabled: form.Get("enabled") == "true"})
		} else {
			result, err = client.ReadAgentEnrollment(ctx, name)
		}
		if err != nil {
			http.Error(w, "Assistant identity could not be read or changed: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		body := `<div id="agent-enrollment" data-key="` + html.EscapeString(key) + `" data-route="/app/` +
			url.PathEscape(name) + `/agent">` + agentEnrollmentPageBody(name, key, result) +
			`</div><p id="agent-enrollment-status" role="status"></p>` + agentEnrollmentFormScript
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, panelPage(r, key, "application", "Assistant identity", body))
	}
	document, action := panelDocumentGuard(key, render), guard(key, render)
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			document(w, r)
		case http.MethodPost:
			action(w, r)
		default:
			http.Error(w, "GET or POST required", http.StatusMethodNotAllowed)
		}
	}
}

// Keep the response's exact revision and any link to an existing enrollment.
// The ordinary document links still use the Panel's document navigation.
const agentEnrollmentFormScript = `<script>
(() => {
  const view = document.getElementById('agent-enrollment');
  const status = document.getElementById('agent-enrollment-status');
  let busy = false;
  view.addEventListener('submit', async event => {
    event.preventDefault();
    if (busy) return;
    const form = event.target;
    const button = form.querySelector('button');
    busy = true;
    button.disabled = true;
    status.textContent = '';
    try {
      const response = await fetch(view.dataset.route, {
        method: 'POST',
        headers: {'X-Panel-Key': view.dataset.key},
        body: new URLSearchParams(new FormData(form))
      });
      const body = await response.text();
      if (!response.ok) throw new Error(body.trim());
      const reply = new DOMParser().parseFromString(body, 'text/html').getElementById('agent-enrollment');
      if (!reply) throw new Error('Assistant identity response was incomplete.');
      view.replaceChildren(...reply.childNodes);
    } catch (error) {
      status.textContent = error.message || 'Assistant identity could not be changed.';
    } finally {
      button.disabled = false;
      busy = false;
    }
  });
})();
</script>`
