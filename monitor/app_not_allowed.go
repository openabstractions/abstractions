package main

import (
	"path/filepath"

	"context"
	"encoding/json"
	asks "github.com/openabstractions/abstraction-asks/go"
	"github.com/openabstractions/abstraction-facade/go/probe"
	rights "github.com/openabstractions/abstraction-rights/go"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"log/slog"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// appNotAllowed is one request the app's manifest makes that nothing allows
// yet: no rule of the person's, no Block and no account default. Such a
// request is asked for at its first use, and the app stays connected.
type appNotAllowed struct {
	Label   string `json:"label"`
	Caption string `json:"caption,omitempty"`
}

// answerQuestionsLabel names the answering right on the app's page, both
// where it is allowed and where it is not allowed yet.
const answerQuestionsLabel = "Answer other apps' questions for you"

// notAllowedRequests lists the manifest's requests that the rights operator
// decides on no step at all. A request whose resource is not one target
// (commands narrowed to the app's own) confers no right and is skipped. An
// explanation that fails ends the list with what was read: the page then
// shows fewer rows, never a wrong one. agentHost adds "Answer questions"
// while the app's host holds no answering right.
func notAllowedRequests(manifest *registration.Manifest, agentHost, answering bool, explain func(action, resource string) (rwire.DecisionExplanation, error)) []appNotAllowed {
	rows := []appNotAllowed{}
	if manifest != nil {
		seen := map[string]bool{}
		for _, request := range manifest.Requests {
			var resource string
			if json.Unmarshal([]byte(request.Resource), &resource) != nil || resource == "" {
				continue
			}
			key := request.Action + "\x00" + resource
			if seen[key] {
				continue
			}
			seen[key] = true
			explained, err := explain(request.Action, resource)
			if err != nil {
				slog.Warn("{manifest}: the permission for {action} is unreadable: {cause}", "component", "app page", "manifest", manifest.Name, "action", request.Action, "cause", err)
				break
			}
			if explained.Source == nil || *explained.Source != rwire.DecisionSourceNone || explained.Outcome == rwire.DecisionOutcomePermitted {
				continue
			}
			label := strings.TrimSpace(request.Purpose)
			if words, ok := grants.PersonWords(request.Action, resource); ok && label == "" && words != "" {
				label = strings.ToUpper(words[:1]) + words[1:]
			}
			if label == "" {
				label = request.Action
			}
			rows = append(rows, appNotAllowed{Label: label})
		}
	}
	if agentHost && !answering {
		rows = append(rows, appNotAllowed{Label: answerQuestionsLabel})
	}
	return rows
}

// appNotAllowedFacts fills NotAllowed from the app's native registration,
// its Panel manifest's agent host and the rights operator's decisions. An
// app outside applications@3, or any part unread, lists nothing. The
// answering right is the declared host's: the same reading sets the page's
// allowed answering row, so the right stands in exactly one list.
func (p *servicePanel) appNotAllowedFacts(ctx context.Context, name string, facts *appFacts) {
	facts.NotAllowed = []appNotAllowed{}
	if facts.RulesOutcome != "page" || facts.Subject == nil {
		return
	}
	reader, err := appDefaultsReader(ctx)
	if err != nil {
		return
	}
	host, hostAnswers, hostKnown := appHostAnswering(ctx, name, reader)
	if hostKnown && hostAnswers && facts.Assistant == nil {
		facts.Assistant = &assistantEntry{Program: host, Name: hostTitle(name)}
	}
	if !appAsksWhenUsed(ctx, name) {
		return
	}
	var manifest *registration.Manifest
	if apps, err := appPageNative(p, ctx, name); err == nil {
		if native, ok := apps.(*nativeApplications); ok {
			if _, err := native.Observe(ctx, "", 0); err == nil {
				manifest = native.manifest
			}
		}
	}
	subject := *facts.Subject
	facts.NotAllowed = notAllowedRequests(manifest, hostKnown, hostAnswers,
		func(action, resource string) (rwire.DecisionExplanation, error) {
			return reader.ExplainForContext(ctx, subject, action, resource)
		})
}

// appHostAnswering resolves the agent host the app's Panel manifest
// declares, as Setup does (declaredOfficialProgram), under this account's
// local app data, and asks whether that program may answer questions. known
// is false when no host resolves or the permission is unread.
func appHostAnswering(ctx context.Context, name string, reader appDefaultsRead) (program string, answers, known bool) {
	door, err := appPanelDoor(ctx)
	if err != nil {
		return "", false, false
	}
	reading, err := door.ReadPanel(name)
	if err != nil {
		return "", false, false
	}
	official, ok := declaredOfficialProgram(reading)
	if !ok {
		return "", false, false
	}
	local, err := appLocalAppData()
	if err != nil {
		return "", false, false
	}
	program = filepath.Join(local, filepath.FromSlash(official.LocalAppData))
	explained, err := reader.ExplainForContext(ctx, rightsclient.Subject{Account: probe.Self().Account, Program: program}, asks.AnswerAction, rights.MetaScopeApps)
	if err != nil || explained.Source == nil {
		return "", false, false
	}
	return program, explained.Outcome == rwire.DecisionOutcomePermitted, true
}

// appLocalAppData is this account's local app data folder; a test replaces it.
var appLocalAppData = layout.LocalAppData

// hostTitle names the host program for the answering row by its app.
func hostTitle(name string) string {
	if title, ok := integrations.TitleOf(name); ok {
		return title
	}
	return name
}

// appAsksWhenUsed is whether the app is on for this person, so that what it
// asks for reaches a question at its first use. An app turned off or not
// turned on yet asks nothing; an unread state counts as on.
func appAsksWhenUsed(ctx context.Context, name string) bool {
	rows, err := appStates(ctx)
	if err != nil {
		return true
	}
	for _, r := range rows {
		if r.Application == name {
			return r.State != applications.ConnectionStateTurnedOff && r.State != applications.ConnectionStateNotTurnedOn
		}
	}
	return true
}
